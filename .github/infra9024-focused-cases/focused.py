#!/usr/bin/env python3
import collections
import hashlib
import importlib.util
import json
import math
import os
from pathlib import Path
import re
import shutil
import sys
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
HOME = Path(__file__).resolve().parent
SHARED = HOME.parent / 'infra9024-selected-tail-proof'
BASE = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test'
COLLECTION = 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'
PAGE = 'TestAPageThatEndsAtItsSendsBeforeItsGapsCopyAnswersUnavailable'
COMPLETE_BRANCH = 'refs/heads/scratch/infra-9024-collection-part-plan254'
BASELINE = 'cabfb900dbff5584d2337073909d245d33dd319d'
REPOSITORY_URL = 'https://github.com/cybermonklabs/legion'
WORKFLOW = '.github/workflows/infra9024-focused-cases.yaml'
SHARED_HASHES = {'proof.py': 'e58f9e8b0d1d6736817d3968aed76ab5351ce76c28350c1392f2a29d05c245a7',
                 'evidence.py': '0ac5648fcb42c8911b9b5d743c1d18a76c49c05a1adc22f5b568cdd4fb4c1ab4'}
LIMITS = dict(job_minutes=45, run_minutes=20, bazel_seconds=1190, collection_minutes=4, public_seconds=60)
OVERRUN = re.compile(r'^(?:panic: test timed out after |deadline\.sh: .* ran past its deadline of )', re.M)
ERRORS = (ValueError, OSError, KeyError, IndexError, TypeError, RuntimeError, ET.ParseError)


def require(ok, message):
    if not ok:
        raise ValueError(message)


def load(path):
    return json.loads(Path(path).read_text())


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def read_rows(path):
    return [json.loads(line) for line in Path(path).read_text().splitlines() if line.strip()]


def complete_targets(held):
    return held.get('branch') == COMPLETE_BRANCH


def required_cases(names, complete=False):
    require(names and len(names) == len(set(names)), 'required cases are empty or repeated')
    require(all(re.fullmatch(r'Test[A-Za-z0-9_]+', name) for name in names), 'required cases must be exact top-level Test names')
    if complete:
        require(names == [COLLECTION, PAGE], 'this branch runs exactly the collection case and then the page case')
    else:
        require(COLLECTION not in names, 'the collection case must not execute outside its own branch')
    return names


def bound_cases(held):
    return required_cases(held['required_cases'], complete_targets(held))


def import_file(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def modules(out):
    out = Path(out).resolve()
    require(all(sha(SHARED / name) == digest for name, digest in SHARED_HASHES.items()), 'unchanged shared helper digest differs')
    old = {key: os.environ.get(key) for key in ('PROOF_HOME', 'PROOF_OUT')}
    os.environ.update(PROOF_HOME=str(HOME), PROOF_OUT=str(out))
    try:
        proof = import_file('focused_shared_proof', SHARED / 'proof.py')
    finally:
        for key, value in old.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
    proof.binding = lambda: load(out / 'binding.json')
    proof.SEEDS = []
    if (out / 'roots.json').is_file():
        roots = load(out / 'roots.json')
        proof.RECORDED_OUT, proof.RECORDED_ROOT = Path(roots['out']), Path(roots['root'])
        proof.RECORDED_HOME = Path(roots['home'])
    evidence = import_file('focused_shared_evidence', SHARED / 'evidence.py')
    evidence.expected_identity = lambda _: load(out / 'identities.json')
    return proof, evidence


def invocation(proof, identifier, name=None):
    identity = load(proof.OUT / 'identities.json')
    source, orchestration = identity['tested_source_sha'], identity['orchestration_sha']
    argv = ['bazel', 'test', '--config=ci', '--remote_download_minimal', '--jobs=64', '--nocache_test_results',
            f'--build_metadata=COMMIT_SHA={source}', f'--build_metadata=ORCHESTRATION_SHA={orchestration}',
            '--build_metadata=REPO_URL=' + REPOSITORY_URL, '--build_tests_only', '--test_tag_filters=-manual',
            '--test_size_filters=small', '--test_timeout=60,300,900,4200', '--nozip_undeclared_test_outputs',
            f'--build_event_json_file={proof.RECORDED_OUT}/runs/{identifier}/bep.json',
            f'--execution_log_compact_file={proof.RECORDED_OUT}/runs/{identifier}/exec.binpb.zst']
    if name is None:
        require(identifier == 'inventory', 'unknown nonbehavior invocation')
        return argv + [proof.INVENTORY]
    held = proof.binding()
    require(name in bound_cases(held), 'unbound case')
    argv.append(proof.state()['labels'][name])
    return argv if complete_targets(held) else argv + [f'--test_arg=-test.run=^{name}$', '--test_arg=-test.count=1']


def collect(proof, identifier):
    directory = proof.OUT / 'runs' / identifier
    if not (directory / 'bep.json').is_file():
        return
    expected = proof.INVENTORY if identifier == 'inventory' else proof.state()['labels'][case_name(proof, identifier)]
    keys = [event['id']['testResult'] for event in proof.events(directory / 'bep.json') if 'testResult' in event]
    require(len(keys) <= 1 and all(key['label'] == expected for key in keys), 'collector labels are unknown or repeated')
    proof.collect(identifier)


def case_name(proof, identifier):
    names = bound_cases(proof.binding())
    require(re.fullmatch(r'case-[0-9]{3,}', identifier) is not None, 'unknown case command identifier')
    index = int(identifier.split('-')[1])
    require(index < len(names) and identifier == f'case-{index:03d}', 'unknown case ordinal')
    return names[index]


def command_binding(proof, identifier, name=None):
    command = load(proof.OUT / 'runs' / identifier / 'command.json')
    identity = load(proof.OUT / 'identities.json')
    require(command['source_sha'] == identity['tested_source_sha'] and command['orchestration_sha'] == identity['orchestration_sha'],
            'command source/orchestration binding differs')
    require(command['argv'] == invocation(proof, identifier, name), 'authorized invocation differs')
    entries = [row for row in read_rows(proof.OUT / 'commands.jsonl') if row.get('id') == identifier]
    require(len(entries) == 1 and all(entries[0][key] == command[key] for key in ('argv', 'exit_code', 'started', 'source_sha'))
            and command.get('ended') is not None and command['started'] < command['ended'] <= entries[0]['ended'],
            'command ledger is missing, repeated or conflicting')
    return command


def bep_binding(proof, evidence, identifier, label, failed=False):
    provenance = evidence.bep_binding(proof, identifier, [label], mutant=failed)
    events = proof.events(proof.OUT / 'runs' / identifier / 'bep.json')
    canonical = next(event['structuredCommandLine'] for event in events
                     if event.get('structuredCommandLine', {}).get('commandLineLabel') == 'canonical')
    options = [option for section in canonical['sections'] if section['sectionLabel'] == 'command options'
               for option in section['optionList']['option']]
    require([option['optionValue'] for option in options if option.get('optionName') == 'test_timeout'] == ['60,300,900,4200']
            and [option['optionValue'] for option in options if option.get('optionName') == 'cache_test_results'] == ['0'],
            'BEP effective timeout or uncached mode differs')
    return provenance


def ran_as_owned(proof, label, reports):
    """The wrapper names each run it narrows to a shard, in the log and in two lists. A page shard has all three, any other target none."""
    held, log = proof.state(), (reports / 'test.log').read_text()
    lists = [[path.read_text().splitlines() for path in reports.rglob(filename)] for filename in ('declared-tests.txt', 'shard-tests.txt')]
    if complete_targets(proof.binding()) and label not in held['parts']:
        require(lists == [[held['source_names']], [held['deal'][label]]], 'shard lists are missing, repeated or differ from the compiled raw deal')
        number = next(int(number) for number, public in held['public'].items() if public == label)
        mode = f"wrapper.sh: shard {number - 1} of {held['shards']}: {len(held['deal'][label])} of the {len(held['source_names'])} tests "
        require(log.count('wrapper.sh: shard ') == log.count(mode) == 1, 'the log does not name exactly the page shard')
    else:
        require(lists == [[], []], 'a target that runs one selected case has shard lists')
        require('wrapper.sh: shard ' not in log, 'a target that runs one selected case logged shard mode')
    return log


def judge(proof, evidence, identifier, name):
    verdict = dict(name=name, classification='incomplete', qualified=False)
    directory = proof.OUT / 'runs' / identifier
    try:
        command = command_binding(proof, identifier, name)
        code = command['exit_code']
        require(code in (0, 3), 'command did not complete as a test verdict')
        held = proof.state()
        label = held['labels'][name]
        bep_binding(proof, evidence, identifier, label, failed=code == 3)
        attempt = load(directory / 'attempts.json')[0]
        verdict['public_seconds'] = int(attempt['result']['testAttemptDurationMillis']) / 1000
        reports = (directory / attempt['directory']).resolve()
        require(reports.is_relative_to(directory.resolve()), 'report path escapes invocation')
        if code == 3 and OVERRUN.search((reports / 'test.log').read_text()):
            verdict['classification'] = 'timeout'
            raise ValueError('the target ran past its own alarm or deadline, which Bazel reports as FAILED')
        require(verdict['public_seconds'] <= LIMITS['public_seconds'], 'target ran past its public limit')
        records = list(reports.rglob('casecap/go-*.jsonl'))
        require(len(records) == 1, 'Go ledger is missing or repeated')
        ledger = read_rows(records[0])
        if code == 0:
            require(ledger and ledger[-1] == {'complete': True} and sum('complete' in row for row in ledger) == 1, 'Go ledger is incomplete')
            ledger = ledger[:-1]
        else:
            require(ledger and not any('complete' in row for row in ledger), 'failed Go ledger has no rows or a passing footer')
        require(collections.Counter(row.get('case') for row in ledger) == collections.Counter([name]), 'Go ledger case membership differs')
        for row in ledger:
            seconds, wait = row.get('seconds'), row.get('wait', 0)
            require(set(row) in ({'case', 'status', 'seconds'}, {'case', 'status', 'seconds', 'wait'})
                    and type(seconds) in (int, float) and math.isfinite(seconds) and 0 <= seconds <= 60
                    and type(wait) in (int, float) and math.isfinite(wait) and 0 <= wait <= seconds, 'Go ledger duration or schema differs')
            if row['status'] == 'skip':
                verdict['classification'] = 'skipped'
            require(row['status'] == ('pass' if code == 0 else 'fail'), 'Go ledger status differs')
        log = ran_as_owned(proof, label, reports)
        xml_path = reports / 'test.xml'
        xml = ET.parse(xml_path).getroot()
        require(xml.tag == 'testsuites', 'XML is not a Go runner report')
        cases = [case.get('name') for case in xml.iter('testcase')]
        require(cases and len(cases) == len(set(cases)) and all(cases)
                and {case for case in cases if '/' not in case} == {name}
                and all(case == name or case.startswith(name + '/') for case in cases), 'XML case membership differs')
        if list(xml.iter('skipped')):
            verdict['classification'] = 'skipped'
        require(not any(list(xml.iter(tag)) for tag in ('skipped', 'error', 'flakyFailure', 'flakyError', 'rerunFailure', 'rerunError')),
                'XML has skipped, setup-error or retried subcases')
        for suite in xml.iter('testsuite'):
            require(all(float(suite.get(key, '0')) == 0 for key in ('errors', 'skipped')), 'XML suite has errors or skips')
        failed = list(xml.iter('failure'))
        if code == 0:
            require(not failed and all(float(suite.get('failures', '0')) == 0 for suite in xml.iter('testsuite')), 'passing XML has failed subcases')
        else:
            require(failed, 'completed failed test has no assertion report')
        require(not re.search(r'panic:|fatal error:|test timed out|ran past its deadline|testwait: the test binary still runs|no tests to run', log, re.I),
                'test has a panic, deadline or empty-selection diagnostic')
        verdict.update(classification='behavioral_pass' if code == 0 else 'completed_test_failure', qualified=code == 0,
                       label=label, raw_deal=held['deal'].get(label), cases=cases,
                       xml_sha256=sha(xml_path), ledger_sha256=sha(records[0]), log_sha256=sha(reports / 'test.log'))
    except ERRORS as error:
        verdict['reason'] = str(error)
        if (directory / 'ci-failed-targets.json').is_file():
            recorder = load(directory / 'ci-failed-targets.json')
            verdict['observed'] = dict(termination=recorder.get('termination'), exit_code=recorder.get('exit_code'),
                                       event_file=recorder.get('event_file'), failed_targets=recorder.get('failed_targets'),
                                       test_summaries=recorder.get('test_summaries'))
            if recorder.get('termination') == 'timed_out' or any(row.get('status') == 'TIMEOUT' for row in recorder.get('test_summaries', [])):
                verdict['classification'] = 'timeout'
            elif any(row.get('kind') == 'build_failure' for row in recorder.get('failed_targets', [])):
                verdict['classification'] = 'build_failure'
            elif any('SKIP' in row.get('status', '') for row in recorder.get('unjudged_targets', [])):
                verdict['classification'] = 'skipped'
    save(directory / 'focused-result.json', verdict)
    return verdict


def started(proof, identifier):
    """Bazel exits 3 both for a failed case and for a target whose own setup failed. Go writes \\x16 before each line it frames."""
    directory = proof.OUT / 'runs' / identifier
    log = (directory / load(directory / 'attempts.json')[0]['directory'] / 'test.log').read_text()
    require(f'\x16=== RUN   {case_name(proof, identifier)}\n' in log, 'target failed before its case started')


def timed_out(proof, identifier, name):
    """The target ran past a limit, and every record of that is whole and agrees. Bazel reports TIMEOUT for its own limit, and FAILED for Go's alarm and deadline.sh, which end first."""
    directory = proof.OUT / 'runs' / identifier
    command, label = command_binding(proof, identifier, name), proof.state()['labels'][name]
    recorder, attempts = load(directory / 'ci-failed-targets.json'), load(directory / 'attempts.json')
    status = attempts[0]['result']['status'] if attempts else None
    require(status in ('TIMEOUT', 'FAILED') and command['exit_code'] == 3 and recorder['event_file'] == 'complete' and recorder['termination'] == 'exited'
            and recorder['exit_code'] == 3 and recorder['head_sha'] == command['source_sha'] and not recorder['unjudged_targets']
            and [(row['label'], row['status'], row['cached']) for row in recorder['test_attempts']] == [(label, status, False)]
            and [(row['label'], row['status']) for row in recorder['test_summaries']] == [(label, status)]
            and [(row['identity']['label'], row['result']['status']) for row in attempts] == [(label, status)], 'timeout record is incomplete')
    ran_as_owned(proof, label, directory / attempts[0]['directory'])


def settled(proof, evidence, identifier):
    """The next target may start once this one's retained outcome is a pass, a completed failure or a timeout, each after its case started."""
    name = case_name(proof, identifier)
    verdict = judge(proof, evidence, identifier, name)
    kept = dict(classification=verdict['classification'], starts=False)
    try:
        if verdict['classification'] == 'timeout':
            timed_out(proof, identifier, name)
        else:
            require(verdict['classification'] in ('behavioral_pass', 'completed_test_failure'), verdict.get('reason', 'no whole outcome'))
        started(proof, identifier)
        kept['starts'] = True
    except ERRORS as error:
        kept['reason'] = str(error)
    save(proof.OUT / 'runs' / identifier / 'next-target.json', kept)
    require(kept['starts'], f"no later target starts after {identifier}, {kept['classification']}: {kept.get('reason')}")


def source(proof):
    proof.source()
    require(all(sha(proof.ROOT / path) == digest for path, digest in proof.binding()['source_inputs'].items()), 'bound source input differs')


def inventory(proof, evidence):
    command_binding(proof, 'inventory')
    bep_binding(proof, evidence, 'inventory', proof.INVENTORY)
    held = proof.state()
    attempt = load(proof.OUT / 'runs/inventory/attempts.json')[0]
    log = (proof.OUT / 'runs/inventory' / attempt['directory'] / 'test.log').read_text()
    deal = {index: [] for index in range(1, held['shards'] + 1)}
    for number, name in re.findall(r'^shard-partition-check: deal ([1-9][0-9]*) (\S+)$', log, re.M):
        require(int(number) in deal, 'compiled inventory names an unknown shard')
        deal[int(number)].append(name)
    require(f"each of the {len(held['source_names'])} tests runs in exactly one of the {held['shards']} shards" in log
            and all(names == held['source_names'][index - 1::held['shards']] for index, names in deal.items()),
            'compiled inventory and current source declaration deal differ')
    labels = {name: held['public'][str(index)] for index, names in deal.items() for name in names}
    labels.update(proof.owned_by_parts(held, labels))
    complete, names = complete_targets(proof.binding()), bound_cases(proof.binding())
    require(set(names) <= set(labels) and set(names) <= set(held['tagged_names']), 'a required case is missing or not natslive')
    held.update(labels=labels, deal={held['public'][str(index)]: names for index, names in deal.items()})
    if complete:
        require(COLLECTION in held['deal'][labels[PAGE]], 'the page shard is not dealt the collection case, so it cannot show that its skip works')
        require(proof.owed_cases(held, labels[PAGE]) == {PAGE}, 'the page case is not the only tagged case that its shard owes')
    save(proof.OUT / 'state.json', held)
    save(proof.OUT / 'compiled-deal.json', dict(shards=held['shards'], declared=held['source_names'], deal=held['deal']))
    save(proof.OUT / 'effective-owners.json', {label: sorted(proof.owed_cases(held, label)) for label in [*held['public'].values(), *held['parts']]})
    (proof.OUT / 'selections.tsv').write_text(''.join(f"case-{index:03d}\t{name}\t{labels[name]}\t{'complete' if complete else 'filtered'}\n"
                                                      for index, name in enumerate(names)))


def bind(proof):
    held = load(HOME / 'binding.json')
    names = required_cases((HOME / 'required-cases.txt').read_text().splitlines(), complete_targets(held))
    require(held['schema'] == 1 and held['required_cases'] == names and sha(HOME / 'required-cases.txt') == held['required_cases_sha256'], 'bound required-case file differs')
    require(re.fullmatch('[a-f0-9]{40}', held['source_sha']) and held['source_sha'] != BASELINE, 'changed source SHA is required')
    event, orchestration = load(os.environ['GITHUB_EVENT_PATH']), os.environ['GITHUB_SHA']
    require(os.environ['GITHUB_EVENT_NAME'] == 'push' and os.environ['GITHUB_REF'] == held['branch']
            and event['ref'] == held['branch'] and event['after'] == orchestration, 'only the bound scratch push may execute')
    require(re.fullmatch('[a-f0-9]{40}', orchestration) and orchestration != held['source_sha']
            and os.environ['GITHUB_REPOSITORY'] == 'cybermonklabs/legion' and os.environ['GITHUB_JOB'] == 'selected-tail-proof'
            and os.environ['GITHUB_RUN_ID'].isdigit() and int(os.environ['GITHUB_RUN_ID']) > 0
            and os.environ['GITHUB_RUN_ATTEMPT'] == '1', 'run identity differs or this is a retry')
    proof.OUT.mkdir(parents=True, exist_ok=True)
    save(proof.OUT / 'binding.json', held)
    require(proof.command(['git', 'rev-parse', 'HEAD'], 'orchestration/head').stdout.strip() == orchestration
            and not proof.command(['git', 'status', '--porcelain=v1', '--untracked-files=all'], 'orchestration/status').stdout, 'orchestration is not exact and clean')
    require(all(sha(proof.ROOT / path) == digest for path, digest in held['orchestration_files'].items()), 'bound orchestration file differs')
    shutil.copytree(HOME, proof.OUT / 'orchestration/driver')
    shutil.copytree(SHARED, proof.OUT / 'orchestration/shared')
    shutil.copy2(proof.ROOT / WORKFLOW, proof.OUT / 'orchestration/workflow.yaml')
    save(proof.OUT / 'identities.json', dict(tested_source_sha=held['source_sha'], orchestration_sha=orchestration,
         run_id=os.environ['GITHUB_RUN_ID'], run_attempt='1', job=os.environ['GITHUB_JOB'], historical_results_reused=False))
    save(proof.OUT / 'budgets.json', LIMITS)
    print('source-sha=' + held['source_sha'])


def lifecycle(proof):
    work, identity = proof.OUT, load(proof.OUT / 'identities.json')
    require(identity['tested_source_sha'] == proof.binding()['source_sha'] and identity['run_attempt'] == '1'
            and identity['job'] == 'selected-tail-proof' and identity['historical_results_reused'] is False, 'run/source identity differs')
    require(load(work / 'budgets.json') == LIMITS and load(work / 'cleanup.json')['ok'] is True, 'budgets or cleanup differ')
    names = proof.binding()['required_cases']
    identifiers = ['graph', 'testlogs', 'inventory'] + [f'case-{index:03d}' for index in range(len(names))]
    require(collections.Counter(row['id'] for row in read_rows(work / 'commands.jsonl') if 'id' in row)
            == collections.Counter(identifiers), 'command ledger has missing, duplicate or unknown identifiers')
    require({path.name for path in (work / 'runs').iterdir() if path.is_dir()} == set(identifiers), 'missing or unknown command directories')
    ledger, checks, statuses = (read_rows(work / name) for name in ('commands.jsonl', 'source-checks.jsonl', 'source-status.jsonl'))
    require(checks and all(row['clean'] is True and row['sha'] == identity['tested_source_sha'] for row in checks)
            and statuses and all(row['exit_code'] == 0 and row['output'] == '' for row in statuses), 'source checks are not clean and bound')
    previous = 0
    for identifier in identifiers:
        command = load(work / 'runs' / identifier / 'command.json')
        entries = [row for row in ledger if row.get('id') == identifier]
        require(len(entries) == 1 and entries[0]['argv'] == command['argv'] and entries[0]['exit_code'] == command['exit_code'] == 0
                and command['source_sha'] == identity['tested_source_sha'] and command['orchestration_sha'] == identity['orchestration_sha']
                and previous <= command['started'] < command['ended'] <= entries[0]['ended']
                and any(row['at'] <= command['started'] for row in checks), 'command chronology, outcome or identity differs')
        previous = command['ended']
    start, stop = ([row for row in ledger if row.get('artifact') == 'docker/' + action] for action in ('start', 'stop'))
    require(len(start) == len(stop) == 1 and start[0]['exit_code'] == stop[0]['exit_code'] == 0
            and start[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'start'] and stop[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'stop']
            and start[0]['ended'] <= load(work / 'runs/graph/command.json')['started']
            and previous <= checks[-1]['at'] <= stop[0]['started'] < stop[0]['ended'] <= load(work / 'cleanup.json')['at'], 'Docker lifecycle differs')
    require(previous - load(work / 'runs/graph/command.json')['started'] <= 1190 and not (work / 'bounded-runner/deadline-exit').exists(), 'shared run budget expired')
    for path in ('docker/start-attempted', 'docker/dockerd.log', 'docker/containerd.log', 'docker/daemon.json', 'docker/containerd.toml',
                 'bounded-runner/test.exit', 'oom-kills.stdout.log'):
        require((work / path).is_file(), 'missing lifecycle report: ' + path)
    oom = load(work / 'oom-kills.stdout.log')
    require(all(row['before'] is None or row['after'] is None or row['after'] <= row['before'] for row in (oom['vmstat'], oom['cgroup'])), 'an OOM kill was recorded')
    return dict(source_checks=len(checks), cleanup=True, shared_seconds=previous - load(work / 'runs/graph/command.json')['started'])


def finish(proof, evidence):
    scope = ('The complete collection part and the complete page shard, once each and alone on one runner. No concurrent-load, full-suite, model, recording, matrix or acceptance verdict.'
             if complete_targets(proof.binding()) else
             'Filtered plan232 named-case diagnostics only. No complete-shard, full-suite, model, recording, matrix or acceptance verdict.')
    result = dict(qualified=False, scope=scope, outcomes={})
    if (proof.OUT / 'runs').is_dir():
        for directory in sorted((proof.OUT / 'runs').iterdir()):
            if directory.is_dir() and (directory / 'bep.json').is_file():
                try:
                    collect(proof, directory.name)
                except ERRORS as error:
                    save(directory / 'collection-error.json', dict(error=str(error)))
    snapshot = Path(os.environ['RUNNER_TEMP']) / 'ci-build-and-test'
    if snapshot.is_dir():
        shutil.copytree(snapshot, proof.OUT / 'bounded-runner', dirs_exist_ok=True)
    before = Path(os.environ['RUNNER_TEMP']) / 'oom-kills-before'
    if before.is_file():
        proof.command(['bash', '.github/scripts/ci-oom-kills.sh', str(before)], 'oom-kills', check=False)
    names = bound_cases(proof.binding())
    for index, name in enumerate(names):
        result['outcomes'][name] = judge(proof, evidence, f'case-{index:03d}', name)
    selected = proof.binding().get('control')
    if selected is not None:
        result['control'] = selected
        result['control_detection_qualified'] = False
        result['control_review'] = 'Parent must compare the declared marker and diagnostic with the original log and confirm the exact independent patch. A generic failed assertion is not control detection.'
        result['outcomes'][selected['case']]['qualified'] = False
    try:
        result['identities'] = load(proof.OUT / 'identities.json')
        result['lifecycle'] = lifecycle(proof)
        result['graph'] = evidence.graph_binding(proof)
        prior = sha(proof.OUT / 'compiled-deal.json')
        inventory(proof, evidence)
        require(sha(proof.OUT / 'compiled-deal.json') == prior, 'compiled deal changed at collection')
        require(selected is None, 'source control results require parent marker, diagnostic and patch review')
        require(all(row['qualified'] for row in result['outcomes'].values()), 'one or more required named cases did not pass')
        result['qualified'] = True
    except ERRORS as error:
        result['reason'] = str(error)
    save(proof.OUT / 'qualification.json', result)
    print(json.dumps(result, sort_keys=True))
    return int(not result['qualified'])


def main():
    action, *args = sys.argv[1:]
    proof, evidence = modules(os.environ['PROOF_OUT'])
    if action == 'bind':
        bind(proof)
    elif action == 'source':
        source(proof)
    elif action == 'source-sha':
        print(proof.binding()['source_sha'])
    elif action == 'docker-start':
        proof.docker_start()
    elif action == 'graph':
        proof.graph()
    elif action == 'inventory':
        inventory(proof, evidence)
    elif action == 'testlogs':
        proof.testlogs()
    elif action == 'command-begin':
        proof.command_begin(args[0], args[1:])
    elif action == 'command-end':
        proof.command_end(*args)
    elif action == 'collect':
        collect(proof, args[0])
    elif action == 'settled':
        settled(proof, evidence, args[0])
    elif action == 'cleanup':
        return proof.cleanup()
    elif action == 'finish':
        return finish(proof, evidence)
    elif action == 'roots':
        save(proof.OUT / 'roots.json', dict(out=str(proof.OUT), root=str(proof.ROOT), home=str(HOME)))
    else:
        raise ValueError('unknown focused runner action')
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main() or 0)
    except ERRORS as error:
        print('Focused hosted runner: ' + str(error), file=sys.stderr)
        sys.exit(1)
