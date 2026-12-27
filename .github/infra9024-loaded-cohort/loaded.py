#!/usr/bin/env python3
import collections
import contextlib
import gzip
import hashlib
import importlib.util
import json
import math
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
import zlib

sys.dont_write_bytecode = True
HOME = Path(__file__).resolve().parent
SHARED = HOME.parent / 'infra9024-selected-tail-proof'
PREFIX = '//packages/envoy/internal/catchup:'
PART = PREFIX + 'catchup_natslive_collection_cycles_test'
TARGETS = [PART] + [PREFIX + 'catchup_natslive_sharded_test_shard_' + str(n) for n in (650, 19, 59, 504, 330, 464)]
BRANCH = 'refs/heads/scratch/infra-9024-loaded-cohort-plan260'
WORKFLOW = '.github/workflows/infra9024-loaded-cohort.yaml'
LIMITS = dict(job_minutes=45, measurement_minutes=20, bazel_seconds=1190, collection_minutes=4,
              public_seconds=60, test_timeout='60,300,900,4200')
ERRORS = (ValueError, OSError, KeyError, IndexError, TypeError, RuntimeError, ET.ParseError, subprocess.SubprocessError)
OVERRUN = re.compile(r'^(?:panic: test timed out after |deadline\.sh: .* ran past its deadline of )', re.M)


def require(ok, message):
    if not ok:
        raise ValueError(message)


def load(path):
    return json.loads(Path(path).read_text())


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True, indent=2) + '\n')


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name + str(time.time_ns()), path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


@contextlib.contextmanager
def environment(values):
    old = {key: os.environ.get(key) for key in values}
    os.environ.update(values)
    try:
        yield
    finally:
        for key, value in old.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value


def binding():
    return load(HOME / 'binding.json')


def runtime(out=None):
    with environment(dict(PROOF_HOME=str(HOME), PROOF_OUT=str(out or os.environ['PROOF_OUT']))):
        proof = load_module('loaded_proof_', SHARED / 'proof.py')
    proof.binding = binding
    proof.SEEDS = []
    return proof


OWED = runtime(HOME).owed_cases
OBS = load_module('loaded_overlap_', HOME / 'overlap.py')


def effective_owners(state):
    require(len(state['public']) == state['shards'] and set(state['deal']) == set(state['public'].values()), 'raw public deal differs')
    require(all(state['deal'][label] == state['source_names'][int(number) - 1::state['shards']]
                for number, label in state['public'].items()), 'raw deal differs from declaration order')
    require(len(set(state['source_names'])) == len(state['source_names'])
            and len(set(state['tagged_names'])) == len(state['tagged_names'])
            and set(state['tagged_names']) <= set(state['source_names'])
            and len(set(state['parts'].values())) == len(state['parts'])
            and set(state['parts'].values()) <= set(state['tagged_names']), 'invalid compiled ownership')
    owners = {name: label for label, members in state['deal'].items() for name in members}
    owners.update({name: label for label, name in state['parts'].items()})
    require(state['labels'] == owners, 'effective owners differ from raw deal and parts')


def selection():
    held = binding()
    require(re.fullmatch('[a-f0-9]{40}', held['source_sha']), 'source identity is not a full commit')
    require(all(sha(SHARED / name) == digest for name, digest in held['shared'].items()), 'shared helper changed')
    require(sha(HOME / 'catchup-state.json') == held['state_sha256'], 'compiled state changed')
    state = load(HOME / 'catchup-state.json')
    effective_owners(state)
    values = (HOME / 'targets.txt').read_text().splitlines()
    require(values == TARGETS and sha(HOME / 'targets.txt') == held['targets_sha256'], 'loaded target order or identity differs')
    require(set(values) <= set(state['public'].values()) | set(state['parts']), 'selection names a non-public compiled label')
    require(all(OWED(state, label) for label in values), 'selection contains an expected-empty wrapper')
    return values


def source(proof):
    proof.source()
    require(all(sha(proof.ROOT / path) == digest for path, digest in binding()['source_inputs'].items()), 'source/dependency input differs')
    save(proof.OUT / 'source-inputs.json', binding()['source_inputs'])


def graph_resources(proof):
    rules = {event['rule']['name']: event['rule'] for event in proof.events(proof.OUT / 'runs/graph/stdout.log') if event.get('type') == 'RULE'}
    held = proof.state()
    for label in set(held['public'].values()) | set(held['parts']):
        tags = next(attr['stringListValue'] for attr in rules[label]['attribute'] if attr['name'] == 'tags')
        require([tag for tag in tags if tag.startswith('resources:cpu:')] == ['resources:cpu:' + ('3' if label == PART else '0.34')],
                'public CPU resource differs: ' + label)
        require(not {'local', 'no-sandbox', 'block-network'} & set(tags), 'public Docker isolation differs')
    require(set(TARGETS) <= set(held['public'].values()) | set(held['parts']), 'loaded selection is absent from public graph')


def graph(proof):
    proof.graph()
    graph_resources(proof)
    held, retained = proof.state(), load(HOME / 'catchup-state.json')
    require(all(held[key] == retained[key] for key in ('shards', 'source_names', 'tagged_names', 'public', 'parts')),
            'fresh source/graph differs from compiled mapping')
    held.update(deal=retained['deal'], labels=retained['labels'])
    effective_owners(held)
    save(proof.OUT / 'state.json', held)
    save(proof.OUT / 'compiled-deal.json', dict(shards=held['shards'], declared=held['source_names'], deal=held['deal']))


def invocation(identifier, out, orchestration):
    command = 'build' if identifier == 'build' else 'test'
    argv = ['bazel', command, '--config=ci', '--remote_download_minimal', '--jobs=64']
    if command == 'test':
        argv += ['--nocache_test_results']
    argv += [f'--build_metadata=COMMIT_SHA={binding()["source_sha"]}', f'--build_metadata=ORCHESTRATION_SHA={orchestration}',
             '--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion']
    if command == 'test':
        argv += ['--build_tests_only', '--test_tag_filters=-manual', '--test_size_filters=small',
                 '--test_timeout=60,300,900,4200', '--nozip_undeclared_test_outputs']
    argv += [f'--build_event_json_file={out}/runs/{identifier}/' + ('build.json' if command == 'build' else 'bep.json'),
             f'--execution_log_compact_file={out}/runs/{identifier}/exec.binpb.zst', f'--target_pattern_file={out}/targets.txt']
    if command == 'test':
        argv += [f'--profile={out}/runs/loaded/profile.gz', '--experimental_collect_pressure_stall_indicators',
                 '--experimental_profile_include_target_label']
    return argv


def allowance(cpus):
    require(type(cpus) is int and cpus > 0, 'CPU affinity is invalid')
    joining = max(0, min(6, math.floor((cpus - 3 - 0.6 * 0.34 + 1e-9) / 0.34) + 1))
    alone = max(1, math.floor((cpus - 0.6 * 0.34 + 1e-9) / 0.34) + 1)
    rounds = 1 + math.ceil(max(0, 6 - joining) / alone)
    return dict(cpus=cpus, joining_shards=joining, shard_only_capacity=alone, execution_rounds=rounds,
                required_seconds=rounds * 60 + 30,
                rule='Admission compares used + 0.6*request to CPUs, then charges the whole booking. Reserve one 60-second part wave, shard-only waves for remaining peers, and 30 seconds invocation overhead.')


def command_binding(proof):
    directory = proof.OUT / 'runs/loaded'
    command = load(directory / 'command.json')
    identity = load(proof.OUT / 'identities.json')
    require(command['argv'] == invocation('loaded', proof.RECORDED_OUT, identity['orchestration_sha']), 'authorized invocation differs')
    require(command['source_sha'] == binding()['source_sha'] and command['orchestration_sha'] == identity['orchestration_sha'], 'command identity differs')
    require(command['exit_code'] in (0, 3), 'command did not complete as a test verdict')
    require((directory / 'bep.json').read_text().endswith('\n'), 'BEP has incomplete final line')
    events = proof.events(directory / 'bep.json')
    require(events and events[-1].get('lastMessage') is True and sum(event.get('lastMessage') is True for event in events) == 1, 'BEP has no unique final event')
    require(not any('aborted' in event for event in events), 'BEP has aborted/setup event')
    require([event['buildMetadata']['metadata'] for event in events if 'buildMetadata' in event] ==
            [dict(COMMIT_SHA=binding()['source_sha'], ORCHESTRATION_SHA=identity['orchestration_sha'], REPO_URL='https://github.com/cybermonklabs/legion')], 'BEP metadata differs')
    finished = [event['finished'] for event in events if 'finished' in event]
    require(len(finished) == 1 and finished[0]['exitCode'].get('code', 0) == command['exit_code']
            and bool(finished[0].get('overallSuccess')) == (command['exit_code'] == 0), 'BEP command outcome differs')
    original = [event['structuredCommandLine'] for event in events if event.get('structuredCommandLine', {}).get('commandLineLabel') == 'original']
    require(len(original) == 1, 'BEP has no unique original command')
    sections = {section['sectionLabel']: section for section in original[0]['sections']}
    require(sections['executable']['chunkList']['chunk'] == ['bazel'] and sections['command']['chunkList']['chunk'] == ['test']
            and [option['combinedForm'] for option in sections['command options']['optionList']['option']] == [arg for arg in command['argv'][2:] if arg.startswith('-')]
            and sections.get('residual', {}).get('chunkList', {}).get('chunk', []) == [arg for arg in command['argv'][2:] if not arg.startswith('-')], 'BEP original argv differs')
    canonical = [event['structuredCommandLine'] for event in events if event.get('structuredCommandLine', {}).get('commandLineLabel') == 'canonical']
    require(len(canonical) == 1, 'BEP has no unique effective command')
    options = [option for section in canonical[0]['sections'] if section['sectionLabel'] == 'command options' for option in section['optionList']['option']]
    require(not any(option.get('optionName') in ('test_arg', 'test_filter', 'flaky_test_attempts', 'runs_per_test', 'test_sharding_strategy') for option in options), 'BEP has filter, retry or outer shard override')
    require(not any(option.get('optionName') == 'test_env' and option.get('optionValue', '').split('=', 1)[0] in
            ('TESTBRIDGE_TEST_ONLY', 'GO_TEST_DECLARED_TESTS', 'GO_TEST_SHARD_TESTS', 'TEST_TOTAL_SHARDS', 'TEST_SHARD_INDEX', 'LEGION_GO_SHARD_FILTER') for option in options), 'BEP has competing selection environment')
    require([option['optionValue'] for option in options if option.get('optionName') == 'test_timeout'] == ['60,300,900,4200']
            and [option['optionValue'] for option in options if option.get('optionName') == 'cache_test_results'] == ['0'], 'BEP effective deadline or cache mode differs')
    recorder = load(directory / 'ci-failed-targets.json')
    require(recorder['event_file'] == 'complete' and recorder['termination'] == 'exited' and recorder['exit_code'] == command['exit_code']
            and recorder['head_sha'] == binding()['source_sha'] and recorder['run_id'] ==
            f"cybermonklabs/legion/{identity['run_id']}/{identity['run_attempt']}/loaded-cohort/loaded", 'CI recorder identity or completion differs')
    return events, recorder


def complete_set(events, recorder):
    for key in ('testResult', 'testSummary'):
        require(collections.Counter(event['id'][key]['label'] for event in events if key in event) == collections.Counter(TARGETS), 'BEP missing or duplicate target/result')
    require(not recorder['unjudged_targets'] and not any(row['kind'] == 'build_failure' for row in recorder['failed_targets']), 'CI recorder has unjudged target or build failure')
    return dict(targets=len(TARGETS))


def ran_as_owned(directory, label, state):
    log = (directory / 'test.log').read_text()
    lists = [[path.read_text().splitlines() for path in directory.rglob(name)] for name in ('declared-tests.txt', 'shard-tests.txt')]
    if label in state['parts']:
        require(lists == [[], []] and 'wrapper.sh: shard ' not in log, 'part has shard lists or logged shard mode')
    else:
        require(lists == [[state['source_names']], [state['deal'][label]]], 'shard inventories differ from raw deal')
        number = next(int(number) for number, public in state['public'].items() if public == label)
        mode = f"wrapper.sh: shard {number - 1} of {state['shards']}: {len(state['deal'][label])} of the {len(state['source_names'])} tests "
        require(log.count('wrapper.sh: shard ') == log.count(mode) == 1, 'complete shard-mode log line is missing or repeated')
    return log


def judge_target(proof, label, events, recorder):
    verdict = dict(label=label, classification='incomplete', qualified=False)
    directory = proof.OUT / 'runs/loaded'
    try:
        raw = [(event['id']['testResult'], event['testResult']) for event in events if 'testResult' in event and event['id']['testResult']['label'] == label]
        summaries = [event['testSummary'] for event in events if 'testSummary' in event and event['id']['testSummary']['label'] == label]
        attempts = [attempt for attempt in load(directory / 'attempts.json') if attempt['identity']['label'] == label]
        require(len(raw) == len(summaries) == len(attempts) == 1, 'target result is missing or repeated')
        key, result = raw[0]
        status = result['status']
        verdict['raw_status'] = status
        require((attempts[0]['identity'], attempts[0]['result']) == raw[0], 'retained attempt differs from BEP')
        require(all(key.get(axis, 1) == 1 for axis in ('attempt', 'run', 'shard')) and not result.get('cachedLocally')
                and not result.get('executionInfo', {}).get('cachedRemotely') and result.get('executionInfo', {}).get('strategy') == 'linux-sandbox'
                and result.get('testActionOutput'), 'cached, retried or unsandboxed target')
        summary = summaries[0]
        require(summary['overallStatus'] == status and all(summary.get(axis, 1) == 1 for axis in ('totalRunCount', 'attemptCount', 'runCount')), 'target summary differs')
        kept = [row for row in recorder['test_attempts'] if row['label'] == label]
        sums = [row for row in recorder['test_summaries'] if row['label'] == label]
        require(len(kept) == len(sums) == 1 and kept[0]['status'] == sums[0]['status'] == status and kept[0].get('cached') is False
                and kept[0]['configuration'] == key['configuration']['id']
                and all(kept[0].get(axis, 1) == key.get(axis, 1) for axis in ('attempt', 'run', 'shard')), 'CI recorder target differs')
        reports = (directory / attempts[0]['directory']).resolve()
        require(reports.is_relative_to(directory.resolve()), 'report path escapes invocation')
        log = ran_as_owned(reports, label, proof.state())
        expected = OWED(proof.state(), label)
        require(expected, 'expected-empty wrapper selected')
        require(any(re.search(r'^(?:\x16)?=== RUN   ' + re.escape(name) + r'\r?$', log, re.M) for name in expected), 'target failed before a required case started')
        verdict['public_seconds'] = int(result['testAttemptDurationMillis']) / 1000
        verdict['phase_lines'] = [line for line in log.splitlines() if 'collection workload' in line]
        verdict['reports'] = str(reports.relative_to(proof.OUT))
        if status == 'TIMEOUT' or status == 'FAILED' and OVERRUN.search(log):
            verdict.update(classification='timeout', reason='public target limit, Go alarm or deadline.sh ended the target')
            return verdict
        require(status in ('PASSED', 'FAILED') and verdict['public_seconds'] <= 60, 'target did not finish within its public limit')
        require(kept[0]['xml_path'] == attempts[0]['directory'] + '/test.xml' and kept[0]['outputs']['test.xml'] in
                [output['uri'] for output in result['testActionOutput'] if output['name'] == 'test.xml'], 'CI recorder XML differs')
        records = list(reports.rglob('casecap/go-*.jsonl'))
        require(len(records) == 1, 'Go ledger is missing or repeated')
        ledger = [json.loads(line) for line in records[0].read_text().splitlines()]
        if status == 'PASSED':
            require(ledger and ledger[-1] == {'complete': True} and sum('complete' in row for row in ledger) == 1, 'Go ledger is incomplete')
            ledger = ledger[:-1]
        else:
            require(ledger and not any('complete' in row for row in ledger), 'failed ledger is missing or has a passing footer')
        require(collections.Counter(row.get('case') for row in ledger) == collections.Counter(expected), 'Go ledger case membership differs')
        for row in ledger:
            seconds, wait = row.get('seconds'), row.get('wait', 0)
            require(set(row) in ({'case', 'status', 'seconds'}, {'case', 'status', 'seconds', 'wait'})
                    and type(seconds) in (int, float) and math.isfinite(seconds) and 0 <= seconds <= 60
                    and type(wait) in (int, float) and math.isfinite(wait) and 0 <= wait <= seconds, 'Go ledger schema or duration differs')
        if any(row['status'] == 'skip' for row in ledger):
            verdict['classification'] = 'skipped'
        require(all(row['status'] == 'pass' for row in ledger) if status == 'PASSED' else
                all(row['status'] in ('pass', 'fail') for row in ledger) and any(row['status'] == 'fail' for row in ledger), 'Go ledger status differs')
        xml = ET.parse(reports / 'test.xml').getroot()
        require(xml.tag == 'testsuites', 'XML is not Go testsuites')
        if list(xml.iter('skipped')):
            verdict['classification'] = 'skipped'
        cases = [case.get('name') for case in xml.iter('testcase')]
        require(cases and len(cases) == len(set(cases)) and all(cases) and {name for name in cases if '/' not in name} == expected
                and all(name.split('/', 1)[0] in expected for name in cases), 'XML case membership differs')
        require(not any(list(xml.iter(tag)) for tag in ('error', 'skipped', 'flakyFailure', 'flakyError', 'rerunFailure', 'rerunError'))
                and all(float(suite.get(axis, '0')) == 0 for suite in xml.iter('testsuite') for axis in ('errors', 'skipped')), 'XML has skipped, setup-error or retry cases')
        failed = list(xml.iter('failure'))
        require((not failed and all(float(suite.get('failures', '0')) == 0 for suite in xml.iter('testsuite'))) if status == 'PASSED' else bool(failed), 'XML assertion status differs')
        require(not re.search(r'panic:|fatal error:|test timed out|ran past its deadline|testwait: the test binary still runs|no tests to run', log, re.I), 'panic, deadline or empty-selection diagnostic')
        verdict.update(classification='behavioral_pass' if status == 'PASSED' else 'completed_test_failure', qualified=status == 'PASSED', cases=cases,
                       xml_sha256=sha(reports / 'test.xml'), ledger_sha256=sha(records[0]), log_sha256=sha(reports / 'test.log'))
    except ERRORS as error:
        verdict['reason'] = str(error)
    return verdict


def lifecycle(proof, identity):
    work = proof.OUT
    require(identity['tested_source_sha'] == binding()['source_sha'] and identity['unit'] == 'loaded' and identity['job'] == 'loaded-cohort'
            and identity['run_attempt'] == '1' and identity['run_id'].isdigit() and int(identity['run_id']) > 0
            and re.fullmatch('[a-f0-9]{40}', identity['orchestration_sha']) and identity['orchestration_sha'] != identity['tested_source_sha'], 'run/source/orchestration identity differs')
    require(load(work / 'budgets.json') == LIMITS and load(work / 'source-inputs.json') == binding()['source_inputs'], 'budgets or source inputs differ')
    checks, statuses, ledger = ([json.loads(line) for line in (work / name).read_text().splitlines()] for name in
                                ('source-checks.jsonl', 'source-status.jsonl', 'commands.jsonl'))
    require(checks and all(row['sha'] == binding()['source_sha'] and row['clean'] is True for row in checks)
            and statuses and all(row['exit_code'] == 0 and row['output'] == '' for row in statuses), 'source checks are not clean and bound')
    require((work / 'source/head.stdout.log').read_text().strip() == binding()['source_sha'] and not (work / 'source/status.stdout.log').read_text(), 'final clean source differs')
    identifiers = ['graph', 'testlogs', 'build', 'loaded']
    require({path.name for path in (work / 'runs').iterdir() if path.is_dir()} == set(identifiers)
            and collections.Counter(row['id'] for row in ledger if 'id' in row) == collections.Counter(identifiers), 'missing, duplicate or unexpected command')
    previous = 0
    for identifier in identifiers:
        command = load(work / 'runs' / identifier / 'command.json')
        entries = [row for row in ledger if row.get('id') == identifier]
        require(len(entries) == 1 and entries[0]['argv'] == command['argv'] and entries[0]['exit_code'] == command['exit_code']
                and command['exit_code'] in ((0, 3) if identifier == 'loaded' else (0,))
                and entries[0]['started'] == command['started'] and command['source_sha'] == binding()['source_sha']
                and command['orchestration_sha'] == identity['orchestration_sha']
                and previous <= command['started'] < command['ended'] <= entries[0]['ended']
                and any(row['at'] <= command['started'] for row in checks), 'command ledger is incomplete or conflicting')
        if identifier in ('build', 'loaded'):
            require(command['argv'] == invocation(identifier, proof.RECORDED_OUT, identity['orchestration_sha']), 'authorized invocation differs')
        previous = command['ended']
    require(load(work / 'cleanup.json').get('ok') is True, 'successful cleanup is missing')
    start, stop = ([row for row in ledger if row.get('artifact') == 'docker/' + action] for action in ('start', 'stop'))
    require(len(start) == len(stop) == 1 and all(row['exit_code'] == 0 for row in start + stop)
            and start[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'start'] and stop[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'stop']
            and start[0]['ended'] <= load(work / 'runs/graph/command.json')['started']
            and previous <= checks[-1]['at'] <= stop[0]['started'] < stop[0]['ended'] <= load(work / 'cleanup.json')['at'], 'Docker lifecycle differs')
    for name in ('docker/start-attempted', 'docker/dockerd.log', 'docker/containerd.log', 'docker/daemon.json', 'docker/containerd.toml',
                 'docker/start.stdout.log', 'docker/stop.stdout.log', 'bounded-runner/test.exit', 'oom-kills.stdout.log', 'zstd.json'):
        require((work / name).is_file(), 'missing lifecycle record: ' + name)
    settings = dict(line.split('=', 1) for line in (work / 'docker/start.stdout.log').read_text().splitlines() if '=' in line)
    require(set(settings) == {'LEGION_TEST_DOCKER_HOST', 'LEGION_TEST_NET_CGROUP'}
            and settings['LEGION_TEST_DOCKER_HOST'] == 'unix://' + str(proof.RECORDED_OUT.parent / 'legion-test-docker/docker.sock')
            and settings['LEGION_TEST_NET_CGROUP'].endswith('/legion-test-net/tests'), 'Docker isolation settings differ')
    require(not (work / 'bounded-runner/deadline-exit').exists() and previous - load(work / 'runs/graph/command.json')['started'] <= 1190, 'shared Bazel deadline expired')
    gate = load(work / 'build-budget.json')
    require(gate == dict(allowance(gate['cpus']), remaining_seconds=gate['remaining_seconds']) and gate['required_seconds'] <= gate['remaining_seconds'] <= 1190,
            'compile consumed required execution allowance')
    return dict(cleanup=True, source_checks=len(checks), budget=gate)


def cpu_total(events):
    rows = [row for event in events for row in event.get('buildMetrics', {}).get('actionSummary', {}).get('actionData', []) if row.get('mnemonic') == 'TestRunner']
    require(len(rows) == 1 and int(rows[0]['actionsExecuted']) == len(TARGETS), 'BEP TestRunner aggregate is missing or not all seven')
    def duration(value):
        require(re.fullmatch(r'[0-9]+(?:\.[0-9]+)?s', value) is not None, 'BEP CPU duration is invalid')
        return float(value[:-1])
    user, system = (duration(rows[0][key]) for key in ('userTime', 'systemTime'))
    return dict(scope='Sum of TestRunner user and system CPU time for all seven targets, not per-target or Docker-daemon CPU.',
                user_seconds=user, system_seconds=system, total_seconds=user + system)


def profile_record(path):
    names = ('CPU usage (total)', 'System load average', 'CPU pressure stall level')
    result = dict(series={name: dict(present=False, samples=None) for name in names}, missing=list(names))
    try:
        with gzip.open(path, 'rt') as stream:
            events = json.load(stream)['traceEvents']
        for name in names:
            counters = [event for event in events if event.get('name') == name and event.get('ph') == 'C' and isinstance(event.get('args'), dict)]
            found = [event for event in counters if any(type(value) in (int, float) and math.isfinite(value) for value in event['args'].values())]
            result['series'][name] = dict(present=bool(found), samples=len(found) if found else None,
                                         arg_names=sorted({key for event in counters for key in event['args']}))
            if counters and not found:
                result['series'][name]['reason'] = 'counter events contain no finite numeric argument'
        result['missing'] = [name for name in names if not result['series'][name]['present']]
        result['sha256'] = sha(path)
    except (OSError, EOFError, zlib.error, ValueError, KeyError, TypeError, AttributeError) as error:
        result['reason'] = str(error)
    return result


def qualify(proof):
    targets = selection()
    result = dict(qualified=False, loaded=None, exposure=dict(classification='unknown'), outcomes={}, checks={},
                  scope='One seven-target loaded observation only. No remainder, full-suite, baseline, recording, matrix or acceptance verdict.')
    events, recorder, common_error = [], {}, None
    try:
        events, recorder = command_binding(proof)
        result['checks']['command'] = dict(ok=True)
    except ERRORS as error:
        common_error = str(error)
        result['checks']['command'] = dict(ok=False, reason=common_error)
        try:
            events = proof.events(proof.OUT / 'runs/loaded/bep.json')
            recorder = load(proof.OUT / 'runs/loaded/ci-failed-targets.json')
        except ERRORS:
            pass
    for label in targets:
        verdict = judge_target(proof, label, events, recorder)
        if common_error and verdict['qualified']:
            verdict.update(qualified=False, classification='incomplete', reason=common_error)
        result['outcomes'][label] = verdict
    def check(name, action):
        try:
            result['checks'][name] = dict(ok=True, record=action())
        except ERRORS as error:
            result['checks'][name] = dict(ok=False, reason=str(error))
    check('lifecycle', lambda: lifecycle(proof, load(proof.OUT / 'identities.json')))
    check('target_set', lambda: complete_set(events, recorder))
    check('oom', lambda: check_oom(proof.OUT))
    def graph_check():
        require(load(proof.OUT / 'state.json') == load(HOME / 'catchup-state.json'), 'compiled mapping differs')
        state = proof.state()
        require(load(proof.OUT / 'compiled-deal.json') == dict(shards=state['shards'], declared=state['source_names'], deal=state['deal']), 'compiled-deal record differs')
        graph_resources(proof)
        evidence = load_module('loaded_evidence_', SHARED / 'evidence.py')
        evidence.expected_identity = lambda _: load(proof.OUT / 'identities.json')
        return evidence.graph_binding(proof)
    check('graph', graph_check)
    result['profile'] = profile_record(proof.OUT / 'runs/loaded/profile.gz')
    try:
        result['cpu_total'] = dict(available=True, **cpu_total(events))
    except ERRORS as error:
        result['cpu_total'] = dict(available=False, reason=str(error))
    try:
        attempts = load(proof.OUT / 'runs/loaded/attempts.json')
        part = [attempt for attempt in attempts if attempt['identity']['label'] == PART]
        require(len(part) == 1, 'part report is missing or repeated')
        reports = proof.OUT / 'runs/loaded' / part[0]['directory']
        observation = OBS.observe(proof.OUT / 'runs/loaded/exec.binpb.zst', targets, PART, reports / 'test.log', reports / 'test.xml')
        result.update(loaded=observation['loaded'], exposure=observation)
    except ERRORS as error:
        result['exposure'] = dict(classification='unknown', loaded=None, reason=str(error))
    save(proof.OUT / 'load-observation.json', dict(exposure=result['exposure'], profile=result['profile'], cpu_total=result['cpu_total']))
    result['qualified'] = all(row['qualified'] for row in result['outcomes'].values()) and all(row['ok'] for row in result['checks'].values())
    part = result['outcomes'][PART]
    part['observation'] = ('passed, limited observation' if part['qualified'] and result['loaded'] is not True else
                           'passed, loaded' if part['qualified'] else part['classification'] + (', loaded' if result['loaded'] else ', exposure ' + result['exposure']['classification']))
    save(proof.OUT / 'qualification.json', result)
    print(json.dumps(dict(qualified=result['qualified'], loaded=result['loaded'], outcomes={label: row['classification'] for label, row in result['outcomes'].items()}), sort_keys=True))
    return result


def check_oom(out):
    oom = load(out / 'oom-kills.stdout.log')
    require(all(row['before'] is None or row['after'] is None or row['after'] <= row['before'] for row in (oom['vmstat'], oom['cgroup'])), 'runner recorded an OOM kill')
    return oom


def bind(proof):
    selection()
    require(binding().get('prepared_only') is False, 'source is a preparation stand-in; no product work may start')
    event, orchestration = load(os.environ['GITHUB_EVENT_PATH']), os.environ['GITHUB_SHA']
    require(os.environ['GITHUB_EVENT_NAME'] == 'push' and os.environ['GITHUB_REF'] == BRANCH
            and event['ref'] == BRANCH and event['after'] == orchestration, 'only exact loaded-cohort scratch push may run')
    require(re.fullmatch('[a-f0-9]{40}', orchestration) and orchestration != binding()['source_sha']
            and os.environ['GITHUB_REPOSITORY'] == 'cybermonklabs/legion' and os.environ['GITHUB_JOB'] == 'loaded-cohort'
            and os.environ['GITHUB_RUN_ID'].isdigit() and int(os.environ['GITHUB_RUN_ID']) > 0 and os.environ['GITHUB_RUN_ATTEMPT'] == '1', 'run/source identity differs or unchanged retry')
    require(proof.command(['git', 'rev-parse', 'HEAD'], 'orchestration/head').stdout.strip() == orchestration
            and not proof.command(['git', 'status', '--porcelain=v1', '--untracked-files=all'], 'orchestration/status').stdout, 'orchestration checkout differs or is changed')
    require(shutil.which('zstd') is not None, 'zstd is required before the loaded run')
    version = proof.command(['zstd', '--version'], 'zstd-version')
    save(proof.OUT / 'zstd.json', dict(path=shutil.which('zstd'), version=version.stdout.strip()))
    shutil.copytree(HOME, proof.OUT / 'orchestration/driver')
    shutil.copytree(SHARED, proof.OUT / 'orchestration/selected-tail')
    shutil.copy2(proof.ROOT / WORKFLOW, proof.OUT / 'orchestration/workflow.yaml')
    save(proof.OUT / 'budgets.json', LIMITS)
    save(proof.OUT / 'identities.json', dict(tested_source_sha=binding()['source_sha'], orchestration_sha=orchestration,
         run_id=os.environ['GITHUB_RUN_ID'], run_attempt='1', job='loaded-cohort', unit='loaded'))
    print('source-sha=' + binding()['source_sha'])


def finish(proof):
    for directory in sorted((proof.OUT / 'runs').glob('*')):
        if directory.is_dir():
            try:
                proof.collect(directory.name)
            except ERRORS as error:
                save(directory / 'collection-error.json', dict(reason=str(error)))
    snapshot = Path(os.environ['RUNNER_TEMP']) / 'ci-build-and-test'
    if snapshot.is_dir():
        shutil.copytree(snapshot, proof.OUT / 'bounded-runner', dirs_exist_ok=True)
    before = Path(os.environ['RUNNER_TEMP']) / 'oom-kills-before'
    if before.is_file():
        proof.command(['bash', '.github/scripts/ci-oom-kills.sh', str(before)], 'oom-kills', check=False)
    return int(not qualify(proof)['qualified'])


def main():
    action, *args = sys.argv[1:]
    require(os.environ.get('LOADED_UNIT') == 'loaded', 'only the loaded unit is allowed')
    proof = runtime()
    if action == 'bind':
        bind(proof)
    elif action == 'source':
        source(proof)
    elif action == 'source-sha':
        print(binding()['source_sha'])
    elif action == 'docker-start':
        proof.docker_start()
    elif action == 'graph':
        graph(proof)
    elif action == 'testlogs':
        proof.testlogs()
    elif action == 'command-begin':
        proof.command_begin(args[0], args[1:])
    elif action == 'command-end':
        proof.command_end(*args)
    elif action == 'collect':
        proof.collect(args[0])
    elif action == 'targets':
        selection()
        shutil.copy2(HOME / 'targets.txt', proof.OUT / 'targets.txt')
    elif action == 'budget':
        gate = dict(allowance(len(os.sched_getaffinity(0))), remaining_seconds=int(args[0]))
        save(proof.OUT / 'build-budget.json', gate)
        require(gate['remaining_seconds'] >= gate['required_seconds'], 'compile consumed required execution allowance; no behavior started')
    elif action == 'cleanup':
        return proof.cleanup()
    elif action == 'finish':
        return finish(proof)
    else:
        raise ValueError('unknown loaded-cohort action')
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main() or 0)
    except ERRORS as error:
        print('Loaded cohort: ' + str(error), file=sys.stderr)
        sys.exit(1)
