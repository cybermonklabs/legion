#!/usr/bin/env python3
import argparse
import collections
import contextlib
import hashlib
import importlib.util
import json
import math
import os
from pathlib import Path
import re
import shutil
import sys
import time
import xml.etree.ElementTree as ET
import zipfile

sys.dont_write_bytecode = True
HOME = Path(__file__).resolve().parent
SHARED = HOME.parent / 'infra9024-selected-tail-proof'
BOUND = json.loads((HOME / 'source-binding.json').read_text())
SOURCE, STATE_SHA = BOUND['source_sha'], BOUND['state_sha256']
EMPTY = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_437'
MEMBERS = ['TestHandBuiltSettingsRefuseAnInvalidFollowsRate', 'TestATurnEntryGoesWithItsLastRequest']
LIMITS = dict(job_minutes=45, measurement_minutes=20, bazel_seconds=1190, collection_minutes=4,
              public_seconds=60, test_timeout='60,300,900,4200')
ERRORS = (ValueError, OSError, KeyError, IndexError, TypeError, ET.ParseError)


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


def labels(path):
    values = Path(path).read_text().splitlines()
    require(values and len(values) == len(set(values)), 'empty or duplicate target selection')
    require(all(re.fullmatch(r'//[A-Za-z0-9_./-]+:[A-Za-z0-9_.+-]+', label) for label in values),
            'target selection has a pattern, exclusion or invalid label')
    return values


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


def units():
    return load(HOME / 'packing.json')['units']


def unit(identity=None):
    identity = identity or os.environ['REMAINDER_UNIT']
    matches = [row for row in units() if row['id'] == identity]
    require(len(matches) == 1, 'unknown remainder execution unit')
    return matches[0]


def effective_owners(state):
    public, deal, parts = state['public'], state['deal'], state['parts']
    require(set(deal) == set(public.values()) and len(public) == state['shards'],
            'compiled public labels or raw deal differ')
    require(all(deal[label] == state['source_names'][int(number) - 1::state['shards']]
                for number, label in public.items()), 'compiled raw deal differs from declaration order')
    require(len(state['source_names']) == len(set(state['source_names']))
            and set(state['tagged_names']) <= set(state['source_names'])
            and len(parts.values()) == len(set(parts.values()))
            and set(parts.values()) <= set(state['tagged_names'])
            and not set(parts) & set(deal), 'part or tagged ownership is invalid')
    owners = {name: label for label, members in deal.items() for name in members}
    owners.update({name: label for label, name in parts.items()})
    require(state['labels'] == owners, 'effective case owners differ from raw deal and parts')
    return owners


def empty_mapping(state_path=HOME / 'catchup-state.json', source=SOURCE):
    require(source == SOURCE and sha(state_path) == STATE_SHA, 'expected-empty source or retained state digest differs')
    state = load(state_path)
    effective_owners(state)
    empty = {label: members for label, members in state['deal'].items() if not OWED(state, label)}
    require(empty == {EMPTY: MEMBERS}, 'expected-empty compiled members or tagged declarations differ')
    return empty


def partition():
    held = binding()
    require(held['source_sha'] == SOURCE, 'product source differs')
    require(all(sha(SHARED / name) == digest for name, digest in held['shared'].items()), 'frozen selected-tail helper changed')
    require(sha(HOME / 'catchup-state.json') == held['state_sha256'] == STATE_SHA, 'retained compiled state changed')
    empty_mapping()
    selected = load(HOME / 'catchup-state.json')
    sets = {name: labels(HOME / row['path']) for name, row in held['inventories'].items()}
    for name, values in sets.items():
        row = held['inventories'][name]
        require(len(values) == row['count'] and sha(HOME / row['path']) == row['sha256'], 'D/S/R selection identity differs')
    require(held['inventories']['D']['sha256'] == BOUND['docker_inventory_sha256'],
            'D is not the source-bound expanded inventory')
    d, s, r = (set(sets[name]) for name in ('D', 'S', 'R'))
    require(s == set(selected['baseline'] + selected['reached']) and len(selected['baseline'] + selected['reached']) == len(s),
            'S differs from the retained complete compiled baseline/reached union')
    require(not s & r and s | r == d and r == d - s, 'D/S/R is not an exact disjoint partition')
    require(set(selected['deal']) | set(selected['parts']) == {label for label in d if '/catchup:' in label},
            'compiled catchup labels and parts differ from D')
    fixtures = set(held['fixture_public'])
    require(fixtures == {label for label in d if '/testnats:' in label} and fixtures <= r and len(fixtures) == 6
            and len(d) == selected['shards'] + len(selected['parts']) + len(fixtures),
            'exact remainder or all six fixtures differ')
    joined = []
    for row in units():
        values = labels(HOME / row['targets']['path'])
        require(len(values) == row['targets']['count'] and sha(HOME / row['targets']['path']) == row['targets']['sha256'],
                'packed target file differs')
        require(all(f'/{row["package"]}:' in label for label in values), 'packed package differs')
        require(row['cpu_per_target'] == (0.34 if row['package'] == 'catchup' else 1), 'package CPU resource differs')
        slots = max(1, math.floor(row['assumed_cpus'] / row['cpu_per_target']))
        cap = math.ceil(len(values) / slots) * 60
        require(row['assumed_cpus'] == 4 and row['assumed_slots'] == slots
                and row['execution_cap_seconds'] == cap and row['invocation_allowance_seconds'] == 30
                and row['preparation_allowance_seconds'] + row['execution_cap_seconds'] == 1190
                and row['preparation_allowance_seconds'] >= (470 if row['package'] == 'catchup' else 1070),
                'packing omits compile/inventory allowance or changes deadlines')
        joined.extend(values)
    require(collections.Counter(joined) == collections.Counter(sets['R']), 'packed units repeat or omit R')
    return sets


def proof_module(out, selected_home=None):
    with environment(dict(PROOF_HOME=str(selected_home or HOME), PROOF_OUT=str(out))):
        proof = load_module('selected_proof_', SHARED / 'proof.py')
    if selected_home is None:
        proof.binding = binding
    return proof


OWED = proof_module(HOME).owed_cases


def runtime(out=None, row=None):
    row = row or unit()
    out = Path(out or os.environ['PROOF_OUT']).resolve()
    proof = proof_module(out)
    proof.PACKAGE = 'packages/envoy/internal/' + row['package']
    proof.BASE = f'//{proof.PACKAGE}:{row["package"]}_natslive_sharded_test'
    proof.INVENTORY = proof.BASE + '_shards_test'
    if row['package'] == 'testnats':
        proof.PARTS = {}
    proof.SEEDS = []
    command = proof.command
    def package_command(argv, *args, **kwargs):
        if argv[:2] == ['go', 'list']:
            argv = [*argv[:-1], './internal/' + row['package']]
        return command(argv, *args, **kwargs)
    proof.command = package_command
    return proof


def recorded_roots(proof, identifier='remainder'):
    command = load(proof.OUT / 'runs' / identifier / 'command.json')
    proof.RECORDED_OUT = Path(next(arg.split('=', 1)[1] for arg in command['argv']
                                   if arg.startswith('--build_event_json_file='))).parents[2]
    proof.RECORDED_ROOT = Path(load(proof.OUT / 'source/go-list.stdout.log')['Dir']).parents[3]


def selected_evidence(artifact, out):
    require(sha(artifact) == binding()['selected']['artifact_sha256']
            == '93dd279640de6868e9b2f83faaee6a9b5c99022d1daaad913a345ae1e0379192', 'selected-tail artifact digest differs')
    out = Path(out)
    require(not out.exists(), 'selected inspection output already exists')
    out.mkdir(parents=True)
    with zipfile.ZipFile(artifact) as archive:
        require(len(archive.namelist()) == len(set(archive.namelist())) == 490, 'selected artifact file set differs')
        for name in archive.namelist():
            target = out / name
            require(not Path(name).is_absolute() and '..' not in Path(name).parts, 'selected artifact path escapes output')
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(archive.read(name))
    identity = load(out / 'identities.json')
    expected = binding()['selected']
    require(identity['tested_source_sha'] == SOURCE and all(identity[key] == expected[key]
            for key in ('run_id', 'run_attempt', 'orchestration_sha')), 'selected source/orchestration/run differs')
    require(sha(out / 'state.json') == STATE_SHA and (out / 'state.json').read_bytes() == (HOME / 'catchup-state.json').read_bytes(),
            'selected compiled state differs')
    for name in ('baseline', 'reached'):
        require(sha(out / (name + '-targets.txt')) == expected[name + '_sha256'], 'selected complete target list differs')
    for name in ('proof.py', 'evidence.py', 'run.sh', 'manifest.json', 'binding.json'):
        require(sha(out / 'orchestration' / name) == binding()['shared'][name], 'executed selected helper differs')
    proof = proof_module(out, out / 'orchestration')
    recorded_roots(proof, 'inventory')
    proof.RECORDED_HOME = proof.RECORDED_OUT.parent / 'selected-tail-driver'
    evidence = load_module('selected_evidence_', SHARED / 'evidence.py')
    with environment(dict(GITHUB_SHA=identity['orchestration_sha'], GITHUB_RUN_ID=identity['run_id'],
                          GITHUB_RUN_ATTEMPT=identity['run_attempt'], GITHUB_REPOSITORY='cybermonklabs/legion',
                          GITHUB_JOB='selected-tail-proof')):
        require(evidence.qualify(proof) == 0, 'complete original selected-tail evidence did not requalify')
    actual_s = labels(out / 'baseline-targets.txt') + labels(out / 'reached-targets.txt')
    require(sorted(actual_s) == labels(HOME / 'selection/S.txt'), 'S differs from actual complete baseline/reached files')
    return dict(qualified=True, source_sha=SOURCE, run_id=identity['run_id'], run_attempt=identity['run_attempt'],
                qualification_sha256=sha(out / 'qualification.json'), targets=sorted(actual_s))


def source(proof):
    proof.source()
    inputs = binding()['source_inputs']
    require(all(sha(proof.ROOT / path) == digest for path, digest in inputs.items()), 'source/dependency input differs')
    save(proof.OUT / 'source-inputs.json', inputs)


def graph_resources(proof, row):
    rules = {event['rule']['name']: event['rule'] for event in proof.events(proof.OUT / 'runs/graph/stdout.log') if event.get('type') == 'RULE'}
    held = proof.state()
    for label in set(held['public'].values()) | set(held['parts']):
        attrs = {attr['name']: attr for attr in rules[label]['attribute']}
        tags = attrs['tags']['stringListValue']
        require([tag for tag in tags if tag.startswith('resources:cpu:')] ==
                (['resources:cpu:0.34'] if row['package'] == 'catchup' else []), 'public CPU resource differs')
        require(not {'local', 'no-sandbox', 'block-network'} & set(tags), 'public Docker isolation differs')
    require(set(held['public'].values()) | set(held['parts']) ==
            {label for label in labels(HOME / 'selection/D.txt') if f'/{row["package"]}:' in label},
            'actual package public graph differs from D')


def graph(proof, row):
    proof.graph()
    graph_resources(proof, row)
    if row['package'] == 'catchup':
        held, retained = proof.state(), load(HOME / 'catchup-state.json')
        require(all(held[key] == retained[key] for key in ('shards', 'source_names', 'tagged_names', 'public', 'parts')),
                'fresh catchup source/graph differs from retained compiled mapping')
        held.update(deal=retained['deal'], labels=retained['labels'])
        effective_owners(held)
        save(proof.OUT / 'state.json', held)
        save(proof.OUT / 'compiled-deal.json', dict(shards=held['shards'], declared=held['source_names'], deal=held['deal']))


def invocation(identifier, row, out, orchestration):
    command = 'build' if identifier == 'build' else 'test'
    argv = ['bazel', command, '--config=ci', '--remote_download_minimal', '--jobs=64']
    if command == 'test':
        argv += ['--nocache_test_results']
    argv += [f'--build_metadata=COMMIT_SHA={SOURCE}', f'--build_metadata=ORCHESTRATION_SHA={orchestration}',
             '--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion']
    if command == 'test':
        argv += ['--build_tests_only', '--test_tag_filters=-manual', '--test_size_filters=small',
                 '--test_timeout=60,300,900,4200', '--nozip_undeclared_test_outputs']
    argv += [f'--build_event_json_file={out}/runs/{identifier}/' + ('build.json' if command == 'build' else 'bep.json'),
             f'--execution_log_compact_file={out}/runs/{identifier}/exec.binpb.zst']
    argv += [f'//packages/envoy/internal/{row["package"]}:{row["package"]}_natslive_sharded_test_shards_test'] if identifier == 'inventory' else [f'--target_pattern_file={out}/targets.txt']
    return argv


def bep_binding(proof, identifier, targets, identity):
    work = proof.OUT / 'runs' / identifier
    command = load(work / 'command.json')
    require(command['exit_code'] == 0 and command['source_sha'] == SOURCE
            and command['orchestration_sha'] == identity['orchestration_sha'], 'command source or completed success differs')
    require((work / 'bep.json').read_text().endswith('\n'), 'BEP has incomplete final line')
    events = proof.events(work / 'bep.json')
    require(events and events[-1].get('lastMessage') is True and sum(event.get('lastMessage') is True for event in events) == 1,
            'BEP has no unique final event')
    require(not any('aborted' in event for event in events), 'BEP contains aborted/setup event')
    require([event['buildMetadata']['metadata'] for event in events if 'buildMetadata' in event] ==
            [dict(COMMIT_SHA=SOURCE, ORCHESTRATION_SHA=identity['orchestration_sha'], REPO_URL='https://github.com/cybermonklabs/legion')],
            'BEP source/orchestration metadata differs')
    finished = [event['finished'] for event in events if 'finished' in event]
    require(len(finished) == 1 and finished[0].get('overallSuccess') is True
            and finished[0]['exitCode'].get('code', 0) == 0, 'BEP outcome is not completed success')
    original = [event['structuredCommandLine'] for event in events if event.get('structuredCommandLine', {}).get('commandLineLabel') == 'original']
    require(len(original) == 1, 'BEP has no unique original command')
    sections = {section['sectionLabel']: section for section in original[0]['sections']}
    require(sections['executable']['chunkList']['chunk'] == ['bazel'] and sections['command']['chunkList']['chunk'] == ['test']
            and [option['combinedForm'] for option in sections['command options']['optionList']['option']] ==
                [arg for arg in command['argv'][2:] if arg.startswith('-')]
            and sections.get('residual', {}).get('chunkList', {}).get('chunk', []) ==
                [arg for arg in command['argv'][2:] if not arg.startswith('-')], 'BEP original argv differs')
    canonical = [event['structuredCommandLine'] for event in events if event.get('structuredCommandLine', {}).get('commandLineLabel') == 'canonical']
    require(len(canonical) == 1, 'BEP has no unique effective command')
    options = [option for section in canonical[0]['sections'] if section['sectionLabel'] == 'command options' for option in section['optionList']['option']]
    require(not any(option.get('optionName') in ('test_arg', 'test_filter', 'flaky_test_attempts', 'runs_per_test', 'test_sharding_strategy') for option in options),
            'BEP has name filter, retry or outer shard override')
    require(not any(option.get('optionName') == 'test_env' and option.get('optionValue', '').split('=', 1)[0] in
            ('TESTBRIDGE_TEST_ONLY', 'GO_TEST_DECLARED_TESTS', 'GO_TEST_SHARD_TESTS', 'TEST_TOTAL_SHARDS', 'TEST_SHARD_INDEX', 'LEGION_GO_SHARD_FILTER')
            for option in options), 'BEP has competing selection environment')
    require([option['optionValue'] for option in options if option.get('optionName') == 'test_timeout'] == ['60,300,900,4200']
            and [option['optionValue'] for option in options if option.get('optionName') == 'cache_test_results'] == ['0'],
            'BEP effective deadline or uncached mode differs')
    require(not any('completed' in event and event['completed'].get('success') is not True for event in events), 'BEP build failure')
    raw = [(event['id']['testResult'], event['testResult']) for event in events if 'testResult' in event]
    summaries = [(event['id']['testSummary'], event['testSummary']) for event in events if 'testSummary' in event]
    require(collections.Counter(key['label'] for key, _ in raw) == collections.Counter(targets)
            and collections.Counter(key['label'] for key, _ in summaries) == collections.Counter(targets), 'BEP missing or duplicate target/result')
    for key, result in raw:
        require(all(key.get(axis, 1) == 1 for axis in ('attempt', 'run', 'shard')) and result['status'] == 'PASSED'
                and not result.get('cachedLocally') and not result.get('executionInfo', {}).get('cachedRemotely')
                and result.get('testActionOutput') and result.get('executionInfo', {}).get('strategy') == 'linux-sandbox',
                'BEP target failed, skipped, cached, retried or lost sandbox outputs')
    require(all(summary['overallStatus'] == 'PASSED' and all(summary.get(key, 1) == 1 for key in
                ('totalRunCount', 'attemptCount', 'runCount')) for _, summary in summaries), 'BEP summary failed, skipped or retried')
    attempts = load(work / 'attempts.json')
    require([(attempt['identity'], attempt['result']) for attempt in attempts] == raw, 'retained attempts differ from raw BEP')
    recorder = load(work / 'ci-failed-targets.json')
    require(recorder['event_file'] == 'complete' and recorder['termination'] == 'exited' and recorder['exit_code'] == 0
            and recorder['head_sha'] == SOURCE and recorder['run_id'] ==
                f"cybermonklabs/legion/{identity['run_id']}/{identity['run_attempt']}/{identity['job']}/{identifier}"
            and not recorder['failed_targets'] and not recorder['unjudged_targets'], 'CI recorder identity or complete success differs')
    require(collections.Counter(row['label'] for row in recorder['test_attempts']) == collections.Counter(targets)
            and collections.Counter(row['label'] for row in recorder['test_summaries']) == collections.Counter(targets), 'CI recorder missing or duplicate result')
    by_label = {key['label']: (key, result) for key, result in raw}
    for record in recorder['test_attempts']:
        key, result = by_label[record['label']]
        attempt = next(attempt for attempt in attempts if attempt['identity']['label'] == record['label'])
        require(record['status'] == 'PASSED' and record.get('cached') is False
                and record['configuration'] == key['configuration']['id']
                and all(record.get(axis, 1) == key.get(axis, 1) for axis in ('attempt', 'run', 'shard'))
                and record['xml_path'] == attempt['directory'] + '/test.xml'
                and record['outputs']['test.xml'] in [output['uri'] for output in result['testActionOutput'] if output['name'] == 'test.xml'],
                'CI recorder attempt/XML conflicts with BEP')
    require(all(row['status'] == 'PASSED' for row in recorder['test_summaries']), 'CI recorder summary differs')
    return dict(bep_sha256=sha(work / 'bep.json'), recorder_sha256=sha(work / 'ci-failed-targets.json'), attempts_sha256=sha(work / 'attempts.json'))


def inventory(proof, row, identity):
    command = load(proof.OUT / 'runs/inventory/command.json')
    require(command['argv'] == invocation('inventory', row, proof.RECORDED_OUT, identity['orchestration_sha']), 'inventory argv differs')
    bep_binding(proof, 'inventory', [proof.INVENTORY], identity)
    held = proof.state()
    attempts = load(proof.OUT / 'runs/inventory/attempts.json')
    text = (proof.OUT / 'runs/inventory' / attempts[0]['directory'] / 'test.log').read_text()
    deal = {index: [] for index in range(1, held['shards'] + 1)}
    for index, name in re.findall(r'^shard-partition-check: deal ([1-9][0-9]*) (\S+)$', text, re.M):
        require(int(index) in deal, 'compiled fixture inventory names unknown shard')
        deal[int(index)].append(name)
    require(f"each of the {len(held['source_names'])} tests runs in exactly one of the {held['shards']} shards" in text
            and all(names == held['source_names'][index - 1::held['shards']] for index, names in deal.items()),
            'compiled fixture/source declarations differ')
    held['deal'] = {held['public'][str(index)]: names for index, names in deal.items()}
    save(proof.OUT / 'state.json', held)
    save(proof.OUT / 'compiled-deal.json', dict(shards=held['shards'], declared=held['source_names'], deal=held['deal']))
    return held


def judge_case(directory, attempt, state, empty_allowed):
    label = attempt['identity']['label']
    require(attempt['result']['status'] == 'PASSED', 'target failed or skipped')
    reports = (directory / attempt['directory']).resolve()
    require(reports.is_relative_to(directory.resolve()), 'report path escapes invocation')
    declared, shard, records = (list(reports.rglob(pattern)) for pattern in
                                ('declared-tests.txt', 'shard-tests.txt', 'casecap/go-*.jsonl'))
    require(len(records) == 1, 'missing or duplicate inventory/ledger report')
    log = (reports / 'test.log').read_text()
    if label in state['parts']:
        require(not declared and not shard and 'wrapper.sh: shard ' not in log,
                'part unexpectedly has shard inventory or wrapper mode')
    else:
        require(len(declared) == len(shard) == 1, 'missing or duplicate inventory/ledger report')
        require(declared[0].read_text().splitlines() == state['source_names']
                and shard[0].read_text().splitlines() == state['deal'][label], 'compiled declaration/deal mismatch')
        number = next(int(number) for number, public in state['public'].items() if public == label)
        require(log.count(f"wrapper.sh: shard {number - 1} of {state['shards']}: {len(state['deal'][label])} of the {len(state['source_names'])} tests ") == 1,
                'complete unfiltered public wrapper mode is missing')
    expected = OWED(state, label)
    ledger = [json.loads(line) for line in records[0].read_text().splitlines()]
    require(ledger and ledger[-1] == {'complete': True} and sum('complete' in row for row in ledger) == 1, 'incomplete Go case ledger')
    ledger = ledger[:-1]
    is_empty = not expected
    require(not is_empty or (empty_allowed == {EMPTY: MEMBERS} and label == EMPTY and state['deal'][label] == MEMBERS),
            'unexpected empty tagged intersection')
    require(collections.Counter(row.get('case') for row in ledger) == collections.Counter(expected), 'Go ledger missing, duplicate or unexpected case')
    for row in ledger:
        seconds, wait = row.get('seconds'), row.get('wait', 0)
        require(set(row) in ({'case', 'status', 'seconds'}, {'case', 'status', 'seconds', 'wait'})
                and row['status'] == 'pass'
                and type(seconds) in (int, float) and math.isfinite(seconds) and seconds >= 0
                and type(wait) in (int, float) and math.isfinite(wait) and 0 <= wait <= seconds
                and seconds <= 60, 'Go case failed, skipped or exceeded deadline')
    xml = ET.parse(reports / 'test.xml').getroot()
    require(xml.tag == 'testsuites', 'XML is not Go testsuites')
    require(not any(list(xml.iter(tag)) for tag in ('failure', 'error', 'skipped')),
            'XML has failed, skipped or setup-error case')
    cases = [case.get('name') for case in xml.iter('testcase')]
    require(len(cases) == len(set(cases)) and all(cases) and {case for case in cases if '/' not in case} == expected
            and all(case.split('/', 1)[0] in expected for case in cases), 'XML case membership differs')
    require(not any(case.find(tag) is not None for case in xml.iter('testcase') for tag in ('failure', 'error', 'skipped')),
            'XML has failed, skipped or setup-error case')
    require(not any(float(suite.get(key, '0')) != 0 for suite in xml.iter('testsuite') for key in ('failures', 'errors', 'skipped')),
            'XML suite has failure, error or skip')
    if is_empty:
        require(not cases and not ledger and not any(float(suite.get('tests', '0')) != 0 for suite in xml.iter('testsuite')),
                'expected-empty wrapper has unexpected cases')
    else:
        require(cases, 'all compiled cases were filtered away')
    return dict(classification='expected empty tagged intersection' if is_empty else 'behavioral pass', behavioral_pass=not is_empty,
                cases=cases, xml_sha256=sha(reports / 'test.xml'), log_sha256=sha(reports / 'test.log'),
                ledger_sha256=sha(records[0]), declared_sha256=sha(declared[0]) if declared else None,
                shard_sha256=sha(shard[0]) if shard else None)


def case_evidence(directory, targets, state, empty_allowed):
    require(targets and len(targets) == len(set(targets)), 'empty or duplicate target selection')
    attempts = load(directory / 'attempts.json')
    require(collections.Counter(attempt['identity']['label'] for attempt in attempts) == collections.Counter(targets),
            'missing or duplicate selected result')
    outcomes = {}
    for attempt in attempts:
        label = attempt['identity']['label']
        try:
            outcomes[label] = judge_case(directory, attempt, state, empty_allowed) | dict(qualified=True)
        except ERRORS as error:
            outcomes[label] = dict(qualified=False, reason=str(error), behavioral_pass=False)
    return outcomes


def lifecycle(proof, row, identity):
    work = proof.OUT
    require(load(work / 'budgets.json') == LIMITS, 'budget override or missing budget')
    require(identity['tested_source_sha'] == SOURCE and identity['unit'] == row['id']
            and re.fullmatch('[a-f0-9]{40}', identity['orchestration_sha']) and identity['orchestration_sha'] != SOURCE
            and identity['run_id'].isdigit() and int(identity['run_id']) > 0 and identity['run_attempt'] == '1'
            and identity['job'] == 'docker-remainder', 'run/source/orchestration identity differs')
    require(load(work / 'source-inputs.json') == binding()['source_inputs'], 'source/dependency binding differs')
    checks = [json.loads(line) for line in (work / 'source-checks.jsonl').read_text().splitlines()]
    statuses = [json.loads(line) for line in (work / 'source-status.jsonl').read_text().splitlines()]
    require(checks and all(check['sha'] == SOURCE and check['clean'] is True for check in checks)
            and statuses and all(status['exit_code'] == 0 and status['output'] == '' for status in statuses), 'source is not clean/source-bound')
    require((work / 'source/head.stdout.log').read_text().strip() == SOURCE and (work / 'source/status.stdout.log').read_text() == '',
            'final clean source outputs differ')
    ledger = [json.loads(line) for line in (work / 'commands.jsonl').read_text().splitlines()]
    identifiers = ['graph', 'testlogs'] + (['inventory'] if row['package'] == 'testnats' else []) + ['build', 'remainder']
    require({path.name for path in (work / 'runs').iterdir() if path.is_dir()} == set(identifiers), 'unexpected or missing invocation')
    previous = 0
    for identifier in identifiers:
        command = load(work / 'runs' / identifier / 'command.json')
        entries = [entry for entry in ledger if entry.get('id') == identifier]
        require(len(entries) == 1 and entries[0]['argv'] == command['argv'] and entries[0]['started'] == command['started']
                and entries[0]['exit_code'] == command['exit_code'] == 0 and command['source_sha'] == SOURCE
                and command['orchestration_sha'] == identity['orchestration_sha']
                and previous <= command['started'] < command['ended'] <= entries[0]['ended'], 'incomplete, duplicate or conflicting command ledger')
        require(any(check['at'] <= command['started'] for check in checks), 'command has no preceding clean source check')
        previous = command['ended']
    require(load(work / 'cleanup.json').get('ok') is True, 'successful source/Docker cleanup is missing')
    start = [entry for entry in ledger if entry.get('artifact') == 'docker/start']
    stop = [entry for entry in ledger if entry.get('artifact') == 'docker/stop']
    require(len(start) == len(stop) == 1 and all(entry['exit_code'] == 0 for entry in start + stop)
            and start[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'start']
            and stop[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'stop']
            and start[0]['ended'] <= load(work / 'runs/graph/command.json')['started']
            and previous <= checks[-1]['at'] <= stop[0]['started'] < stop[0]['ended'] <= load(work / 'cleanup.json')['at'],
            'Docker lifecycle or cleanup chronology differs')
    for path in ('docker/start-attempted', 'docker/dockerd.log', 'docker/containerd.log', 'docker/daemon.json', 'docker/containerd.toml',
                 'docker/start.stdout.log', 'docker/stop.stdout.log', 'bounded-runner/test.exit', 'oom-kills.stdout.log'):
        require((work / path).is_file(), 'missing lifecycle report: ' + path)
    settings = dict(line.split('=', 1) for line in (work / 'docker/start.stdout.log').read_text().splitlines() if '=' in line)
    require(set(settings) == {'LEGION_TEST_DOCKER_HOST', 'LEGION_TEST_NET_CGROUP'}
            and settings['LEGION_TEST_DOCKER_HOST'] == 'unix://' + str(proof.RECORDED_OUT.parent / 'legion-test-docker/docker.sock')
            and settings['LEGION_TEST_NET_CGROUP'].endswith('/legion-test-net/tests'), 'empty or changed Docker isolation settings')
    require(not (work / 'bounded-runner/deadline-exit').exists(), 'shared Bazel deadline expired')
    oom = load(work / 'oom-kills.stdout.log')
    require(all(value['before'] is None or value['after'] is None or value['after'] <= value['before']
                for value in (oom['vmstat'], oom['cgroup'])), 'runner recorded an OOM kill')
    graph_start = load(work / 'runs/graph/command.json')['started']
    require(previous - graph_start <= 1190, 'shared Bazel budget was exceeded')
    gate = load(work / 'build-budget.json')
    require(isinstance(gate['cpus'], int) and gate['cpus'] > 0 and 0 <= gate['remaining_seconds'] <= 1190,
            'build-budget measurement is invalid')
    slots = max(1, math.floor(gate['cpus'] / row['cpu_per_target']))
    required = math.ceil(row['targets']['count'] / slots) * 60 + 30
    require(gate['required_seconds'] == required and gate['remaining_seconds'] >= required,
            'compile/inventory consumed assigned test allowance')
    return dict(source_checks=len(checks), cleanup=True, budget=gate)


def qualify(proof, row, identity):
    targets = labels(HOME / row['targets']['path'])
    result = dict(qualified=False, source_sha=SOURCE, unit=row['id'], targets=targets, outcomes={}, behavioral_passes=[], expected_empty_wrappers=[])
    try:
        require(labels(proof.OUT / 'targets.txt') == targets and sha(proof.OUT / 'targets.txt') == row['targets']['sha256'], 'assigned target file differs')
        for identifier in ('build', 'remainder'):
            require(load(proof.OUT / 'runs' / identifier / 'command.json')['argv'] ==
                    invocation(identifier, row, proof.RECORDED_OUT, identity['orchestration_sha']), 'authorized invocation differs')
        state = proof.state()
        if row['package'] == 'catchup':
            retained = load(HOME / 'catchup-state.json')
            require(all(state[key] == retained[key] for key in ('shards', 'public', 'parts', 'source_names', 'tagged_names', 'deal', 'labels')),
                    'catchup compiled declaration/deal mismatch')
            allowed = empty_mapping()
        else:
            inventory(proof, row, identity)
            state = proof.state()
            allowed = {}
        require(load(proof.OUT / 'compiled-deal.json') == dict(shards=state['shards'], declared=state['source_names'], deal=state['deal']),
                'compiled deal record differs')
        result['outcomes'] = case_evidence(proof.OUT / 'runs/remainder', targets, state, allowed)
        result['lifecycle'] = lifecycle(proof, row, identity)
        graph_resources(proof, row)
        evidence = load_module('graph_evidence_', SHARED / 'evidence.py')
        evidence.expected_identity = lambda _: identity
        result['graph'] = evidence.graph_binding(proof)
        result['bep'] = bep_binding(proof, 'remainder', targets, identity)
        require(all(value['qualified'] for value in result['outcomes'].values()), 'one or more selected targets refused qualification')
        result['behavioral_passes'] = sorted(label for label, value in result['outcomes'].items() if value['behavioral_pass'])
        result['expected_empty_wrappers'] = sorted(label for label, value in result['outcomes'].items() if not value['behavioral_pass'])
        result.update(qualified=True, compiled_deal_sha256=sha(proof.OUT / 'compiled-deal.json'),
                      scope='Assigned complete unmutated public Docker wrappers; expected-empty wrapper is not behavior.')
    except ERRORS as error:
        result.update(qualified=False, reason=str(error))
    directory = proof.OUT / 'runs/remainder'
    if (directory / 'attempts.json').is_file():
        attempted = [attempt['identity']['label'] for attempt in load(directory / 'attempts.json')]
    else:
        attempted = []
    result['missing_or_unexecuted_labels'] = sorted(set(targets) - set(attempted))
    result['unexpected_labels'] = sorted(set(attempted) - set(targets))
    result['duplicate_result_labels'] = sorted(label for label, count in collections.Counter(attempted).items() if count > 1)
    result['refused_labels'] = sorted(label for label, outcome in result['outcomes'].items() if not outcome['qualified'])
    save(proof.OUT / 'qualification.json', result)
    print(json.dumps(dict(unit=row['id'], qualified=result['qualified'], reason=result.get('reason')), sort_keys=True))
    return result


def bind(proof, row):
    sets = partition()
    require(not sets['S'] or binding()['selected']['source_sha'] == SOURCE,
            'selected labels have no evidence at the bound source; no test may start')
    event = load(os.environ['GITHUB_EVENT_PATH'])
    orchestration = os.environ['GITHUB_SHA']
    require(os.environ['GITHUB_EVENT_NAME'] == 'push' and os.environ['GITHUB_REF'] == binding()['branch']
            and event['ref'] == binding()['branch'] and event['after'] == orchestration, 'only exact authorized scratch push may run')
    require(re.fullmatch('[a-f0-9]{40}', orchestration) and orchestration != SOURCE
            and os.environ['GITHUB_REPOSITORY'] == 'cybermonklabs/legion' and os.environ['GITHUB_JOB'] == 'docker-remainder'
            and os.environ['GITHUB_RUN_ID'].isdigit() and os.environ['GITHUB_RUN_ATTEMPT'] == '1', 'run/source identity differs or unchanged retry')
    require(proof.command(['git', 'rev-parse', 'HEAD'], 'orchestration/head').stdout.strip() == orchestration
            and not proof.command(['git', 'status', '--porcelain=v1', '--untracked-files=all'], 'orchestration/status').stdout,
            'orchestration checkout is changed or not the push')
    shutil.copytree(HOME, proof.OUT / 'orchestration/driver')
    shutil.copytree(SHARED, proof.OUT / 'orchestration/selected-tail')
    shutil.copy2(proof.ROOT / '.github/workflows/infra9024-docker-remainder.yaml', proof.OUT / 'orchestration/workflow.yaml')
    save(proof.OUT / 'budgets.json', LIMITS)
    save(proof.OUT / 'identities.json', dict(tested_source_sha=SOURCE, orchestration_sha=orchestration,
         run_id=os.environ['GITHUB_RUN_ID'], run_attempt=os.environ['GITHUB_RUN_ATTEMPT'], job=os.environ['GITHUB_JOB'], unit=row['id']))
    print('source-sha=' + SOURCE)


def finish(proof, row):
    proof.result = lambda: int(not qualify(proof, row, load(proof.OUT / 'identities.json'))['qualified'])
    return proof.collect_pending()


def merge_results(sets, results, expected_units):
    result = dict(qualified=False, source_sha=SOURCE, D=len(sets['D']), S=len(sets['S']), R=len(sets['R']),
                  units=results, behavioral_passes=sorted(sets['S'] + [label for row in results for label in row['behavioral_passes']]),
                  expected_empty_wrappers=[label for row in results for label in row['expected_empty_wrappers']],
                  ordinary_behavior_obligations=[dict(target='//packages/envoy/internal/catchup:catchup_test', case=name,
                                                      status='pending native recording') for name in MEMBERS],
                  all_behavior_obligations_closed=False)
    result['missing_or_unqualified_labels'] = sorted(set(sets['D']) -
        set(result['behavioral_passes']) - set(result['expected_empty_wrappers']))
    try:
        require(collections.Counter(row['unit'] for row in results) == collections.Counter(expected_units), 'missing or duplicate execution unit')
        require(all(row['qualified'] and row['source_sha'] == SOURCE for row in results), 'missing, failed or source-changed unit')
        require(collections.Counter(label for row in results for label in row['targets']) == collections.Counter(sets['R']), 'missing or duplicate remainder target')
        require(result['expected_empty_wrappers'] == [EMPTY], 'expected-empty wrapper join differs')
        require(collections.Counter(result['behavioral_passes'] + result['expected_empty_wrappers']) == collections.Counter(sets['D']),
                'behavioral and expected-empty coverage does not equal D')
        result['qualified'] = True
    except ERRORS as error:
        result.update(qualified=False, reason=str(error))
    return result


def preflight(artifact, out):
    out = Path(out)
    require(not out.exists(), 'preflight output already exists')
    out.mkdir(parents=True)
    sets = partition()
    workflow = HOME.parent / 'workflows/infra9024-docker-remainder.yaml'
    match = re.search(r'^        unit: \[([^]]+)\]$', workflow.read_text(), re.M)
    require(match and [value.strip() for value in match[1].split(',')] == [row['id'] for row in units()],
            'workflow matrix differs from exact packed execution units')
    result = dict(counts={name: len(values) for name, values in sets.items()}, selected=selected_evidence(artifact, out / 'selected'),
                  packing=load(HOME / 'packing.json'), expected_empty=empty_mapping(), execution_claim=False)
    save(out / 'preflight.json', result)
    print(json.dumps(dict(counts=result['counts'], execution_claim=False), sort_keys=True))


def join(args):
    out = Path(args.out)
    require(not out.exists(), 'join output already exists')
    out.mkdir(parents=True)
    result = dict(qualified=False)
    try:
        sets = partition()
        selected = selected_evidence(args.selected_artifact, out / 'selected')
        results, seen, run_identity = [], set(), None
        for original in map(Path, args.packet):
            identity = load(original / 'identities.json')
            row = unit(identity['unit'])
            require(row['id'] not in seen and identity['orchestration_sha'] == args.orchestration_sha, 'duplicate unit or wrong orchestration')
            seen.add(row['id'])
            current = {key: identity[key] for key in ('tested_source_sha', 'orchestration_sha', 'run_id', 'run_attempt')}
            require(run_identity is None or current == run_identity, 'packets do not share one source/orchestration/run')
            run_identity = current
            packet = out / 'packets' / row['id']
            shutil.copytree(original, packet)
            driver = packet / 'orchestration/driver'
            expected_files = {str(path.relative_to(HOME)): sha(path) for path in HOME.rglob('*') if path.is_file()}
            require({str(path.relative_to(driver)): sha(path) for path in driver.rglob('*') if path.is_file()} == expected_files,
                    'executed remainder driver differs from reviewed source')
            shared = packet / 'orchestration/selected-tail'
            require({str(path.relative_to(shared)): sha(path) for path in shared.rglob('*') if path.is_file()} == binding()['shared'],
                    'executed shared helpers differ from frozen source')
            workflow = HOME.parent / 'workflows/infra9024-docker-remainder.yaml'
            require(sha(packet / 'orchestration/workflow.yaml') == sha(workflow), 'executed workflow differs from reviewed source')
            proof = runtime(packet, row)
            recorded_roots(proof)
            results.append(qualify(proof, row, identity))
        result = merge_results(sets, results, [row['id'] for row in units()])
        result.update(selected=selected, identities=run_identity,
                      scope='Joined Docker service wrapper evidence. Expected-empty classification is not behavior. No native GLOBAL_RULE, recording ingestion, model, matrix, G or acceptance claim.')
    except ERRORS as error:
        result.update(qualified=False, reason=str(error))
    save(out / 'qualification.json', result)
    print(json.dumps(dict(qualified=result['qualified'], reason=result.get('reason')), sort_keys=True))
    return int(not result['qualified'])


def main():
    action, *args = sys.argv[1:]
    if action in ('preflight', 'join'):
        parser = argparse.ArgumentParser()
        parser.add_argument('--selected-artifact', required=True)
        parser.add_argument('--out', required=True)
        if action == 'join':
            parser.add_argument('--packet', action='append', default=[])
            parser.add_argument('--orchestration-sha', required=True)
        parsed = parser.parse_args(args)
        return preflight(parsed.selected_artifact, parsed.out) if action == 'preflight' else join(parsed)
    row = unit()
    proof = runtime(row=row)
    if action == 'bind':
        bind(proof, row)
    elif action == 'source':
        source(proof)
    elif action == 'source-sha':
        print(SOURCE)
    elif action == 'docker-start':
        proof.docker_start()
    elif action == 'graph':
        graph(proof, row)
    elif action == 'inventory':
        inventory(proof, row, load(proof.OUT / 'identities.json'))
    elif action == 'testlogs':
        proof.testlogs()
    elif action == 'command-begin':
        proof.command_begin(args[0], args[1:])
    elif action == 'command-end':
        proof.command_end(*args)
    elif action == 'collect':
        proof.collect(args[0])
    elif action == 'targets':
        shutil.copy2(HOME / row['targets']['path'], proof.OUT / 'targets.txt')
    elif action == 'budget':
        remaining = int(args[0])
        cpus = len(os.sched_getaffinity(0))
        slots = max(1, math.floor(cpus / row['cpu_per_target']))
        required = math.ceil(row['targets']['count'] / slots) * 60 + 30
        save(proof.OUT / 'build-budget.json', dict(cpus=cpus, slots=slots, required_seconds=required, remaining_seconds=remaining))
        require(remaining >= required, 'compile/inventory consumed required execution allowance; no behavior started')
    elif action == 'cleanup':
        return proof.cleanup()
    elif action == 'finish':
        return finish(proof, row)
    else:
        raise ValueError('unknown remainder action')
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main() or 0)
    except ERRORS as error:
        print('Docker remainder: ' + str(error), file=sys.stderr)
        sys.exit(1)
