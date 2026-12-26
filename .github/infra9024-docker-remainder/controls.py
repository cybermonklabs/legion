#!/usr/bin/env python3
import argparse
import copy
import importlib.util
import json
from pathlib import Path
import shutil
import sys
import types

sys.dont_write_bytecode = True
HOME = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('remainder', HOME / 'remainder.py')
r = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = r
spec.loader.exec_module(r)


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def read_json(path):
    return json.loads(path.read_text())


def refusing(name, action, part):
    try:
        action()
    except r.ERRORS as error:
        if part not in str(error):
            raise AssertionError(f'{name}: wrong refusal: {error}') from error
        print('REFUSED ' + name + ': ' + str(error))
        return
    raise AssertionError(name + ': accepted')


def synthetic_packet(selected, out, graph):
    shutil.copytree(selected, out)
    shutil.rmtree(out / 'runs')
    (out / 'runs').mkdir()
    for name in ('graph', 'testlogs'):
        shutil.copytree(selected / 'runs' / name, out / 'runs' / name)
    shutil.copytree(selected / 'runs/baseline', out / 'runs/remainder')
    identity = read_json(out / 'identities.json')
    identity = dict(tested_source_sha=identity['tested_source_sha'], orchestration_sha=identity['orchestration_sha'],
                    run_id=identity['run_id'], run_attempt=identity['run_attempt'], job='docker-remainder', unit='control-baseline')
    write_json(out / 'identities.json', identity)
    values = (selected / 'baseline-targets.txt').read_text().splitlines()
    target_path = out / 'targets.txt'
    target_path.write_text(''.join(label + '\n' for label in values))
    row = dict(id='control-baseline', package='catchup', cpu_per_target=0.34,
               targets=dict(path='targets.txt', count=14, sha256=r.sha(target_path)))
    old = read_json(selected / 'runs/baseline/command.json')
    recorded_out = Path(next(arg.split('=', 1)[1] for arg in old['argv'] if arg.startswith('--build_event_json_file='))).parents[2]
    command = copy.deepcopy(old)
    command['argv'] = r.invocation('remainder', row, recorded_out, identity['orchestration_sha'])
    write_json(out / 'runs/remainder/command.json', command)
    events = [json.loads(line) for line in (selected / 'runs/baseline/bep.json').read_text().splitlines()]
    for event in events:
        structured = event.get('structuredCommandLine', {})
        if structured.get('commandLineLabel') == 'original':
            for section in structured['sections']:
                if section['sectionLabel'] == 'residual':
                    section['chunkList'] = {}
                if section['sectionLabel'] == 'command options':
                    options = section['optionList']['option']
                    for option in options:
                        option['combinedForm'] = option['combinedForm'].replace('/runs/baseline/', '/runs/remainder/')
                        if 'optionValue' in option:
                            option['optionValue'] = option['optionValue'].replace('/runs/baseline/', '/runs/remainder/')
                    options.append(dict(combinedForm='--target_pattern_file=' + str(recorded_out / 'targets.txt'),
                                        optionName='target_pattern_file', optionValue=str(recorded_out / 'targets.txt')))
    (out / 'runs/remainder/bep.json').write_text(''.join(json.dumps(event) + '\n' for event in events))
    recorder = read_json(out / 'runs/remainder/ci-failed-targets.json')
    recorder['run_id'] = f"cybermonklabs/legion/{identity['run_id']}/{identity['run_attempt']}/docker-remainder/remainder"
    write_json(out / 'runs/remainder/ci-failed-targets.json', recorder)
    build = copy.deepcopy(read_json(selected / 'runs/inventory/command.json'))
    build['argv'] = r.invocation('build', row, recorded_out, identity['orchestration_sha'])
    (out / 'runs/build').mkdir()
    write_json(out / 'runs/build/command.json', build)
    old_ledger = [json.loads(line) for line in (selected / 'commands.jsonl').read_text().splitlines()]
    ledger = [entry for entry in old_ledger if entry.get('id') in ('graph', 'testlogs') or
              entry.get('artifact', '').startswith(('source/', 'docker/', 'orchestration/'))]
    for identifier, value in (('build', build), ('remainder', command)):
        ledger.append(dict(argv=value['argv'], started=value['started'], ended=value['ended'] + 0.001,
                           exit_code=0, source_sha=r.SOURCE, id=identifier))
    ledger.sort(key=lambda entry: entry['started'])
    (out / 'commands.jsonl').write_text(''.join(json.dumps(entry) + '\n' for entry in ledger))
    write_json(out / 'budgets.json', r.LIMITS)
    write_json(out / 'source-inputs.json', r.binding()['source_inputs'])
    write_json(out / 'build-budget.json', dict(cpus=4, slots=11, required_seconds=150, remaining_seconds=850))
    historical_source = identity['tested_source_sha']
    metadata = ['identities.json', 'commands.jsonl', 'source-checks.jsonl', 'source/head.stdout.log',
                'runs/remainder/bep.json', 'runs/remainder/ci-failed-targets.json']
    metadata.extend(str(path.relative_to(out)) for path in (out / 'runs').glob('*/command.json'))
    for relative in metadata:
        path = out / relative
        path.write_text(path.read_text().replace(historical_source, r.SOURCE))
    identity['tested_source_sha'] = r.SOURCE
    state = read_json(HOME / 'catchup-state.json')
    write_json(out / 'state.json', state)
    write_json(out / 'compiled-deal.json', dict(shards=state['shards'], declared=state['source_names'], deal=state['deal']))
    shutil.copy2(graph, out / 'runs/graph/stdout.log')
    return row, identity, recorded_out


def synthetic_empty(selected, out):
    out.mkdir()
    reports = out / 'reports/empty'
    reports.mkdir(parents=True)
    state = read_json(HOME / 'catchup-state.json')
    (reports / 'declared-tests.txt').write_text(''.join(name + '\n' for name in state['source_names']))
    (reports / 'shard-tests.txt').write_text(''.join(name + '\n' for name in r.MEMBERS))
    (reports / 'casecap').mkdir()
    (reports / 'casecap/go-1.jsonl').write_text('{"complete":true}\n')
    (reports / 'test.xml').write_text('<testsuites></testsuites>\n')
    (reports / 'test.log').write_text(
        f"wrapper.sh: shard 436 of {state['shards']}: {len(r.MEMBERS)} of the {len(state['source_names'])} tests catchup_inner declares\n")
    attempt = dict(identity=dict(label=r.EMPTY, attempt=1, run=1, shard=1), result=dict(status='PASSED'), directory='reports/empty')
    return attempt, state, reports


def historical_selected(selected):
    with r.environment(dict(PROOF_HOME=str(selected / 'orchestration'), PROOF_OUT=str(selected))):
        proof = r.load_module('historical_proof_', selected / 'orchestration/proof.py')
    r.recorded_roots(proof, 'inventory')
    proof.RECORDED_HOME = proof.RECORDED_OUT.parent / 'selected-tail-driver'
    evidence = r.load_module('historical_evidence_', selected / 'orchestration/evidence.py')
    identity = read_json(selected / 'identities.json')
    with r.environment(dict(GITHUB_SHA=identity['orchestration_sha'], GITHUB_RUN_ID=identity['run_id'],
                            GITHUB_RUN_ATTEMPT=identity['run_attempt'], GITHUB_REPOSITORY='cybermonklabs/legion',
                            GITHUB_JOB='selected-tail-proof')):
        if evidence.qualify(proof) != 0:
            raise AssertionError('original frozen selected-tail qualifier refused the historical packet')
    print('PASS frozen original qualifier at the historical source only; no current-source credit')


def collection_controls(out):
    state = read_json(HOME / 'catchup-state.json')
    case = 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'
    page = 'TestAPageThatEndsAtItsSendsBeforeItsGapsCopyAnswersUnavailable'
    part = '//packages/envoy/internal/catchup:catchup_natslive_collection_cycles_test'
    shard = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_210'
    if state['parts'] != {part: case} or state['labels'][page] != shard:
        raise AssertionError('collection/page effective owners differ')
    if set(state['deal'][shard]) & set(state['tagged_names']) != {case, page}:
        raise AssertionError('raw page-shard deal differs')
    directory = out / 'synthetic-collection-interface'
    directory.mkdir()
    def report(label, names):
        reports = directory / label.rsplit(':', 1)[1]
        reports.mkdir()
        (reports / 'casecap').mkdir()
        (reports / 'casecap/go-1.jsonl').write_text(
            ''.join(json.dumps(dict(case=name, status='pass', seconds=1)) + '\n' for name in names)
            + '{"complete":true}\n')
        (reports / 'test.xml').write_text('<testsuites><testsuite>' +
            ''.join(f'<testcase name="{name}"/>' for name in names) + '</testsuite></testsuites>\n')
        (reports / 'test.log').write_text('')
        attempt = dict(identity=dict(label=label), result=dict(status='PASSED'), directory=reports.name)
        return reports, attempt
    reports, attempt = report(shard, [case, page])
    (reports / 'declared-tests.txt').write_text(''.join(name + '\n' for name in state['source_names']))
    (reports / 'shard-tests.txt').write_text(''.join(name + '\n' for name in state['deal'][shard]))
    (reports / 'test.log').write_text(
        f"wrapper.sh: shard 209 of {state['shards']}: {len(state['deal'][shard])} of the {len(state['source_names'])} tests catchup_inner declares\n")
    refusing('shard 210 reports collection case', lambda: r.judge_case(directory, attempt, state, {}),
             'Go ledger missing, duplicate or unexpected case')
    (reports / 'casecap/go-1.jsonl').write_text(json.dumps(dict(case=page, status='pass', seconds=1)) + '\n{"complete":true}\n')
    (reports / 'test.xml').write_text(f'<testsuites><testsuite><testcase name="{page}"/></testsuite></testsuites>\n')
    if r.judge_case(directory, attempt, state, {})['cases'] != [page]:
        raise AssertionError('complete page-only shard refused')
    print('PASS synthetic complete page-only shard with unchanged raw lists')
    reports, attempt = report(part, [case])
    if r.judge_case(directory, attempt, state, {})['cases'] != [case]:
        raise AssertionError('complete single-case collection part refused')
    print('PASS synthetic complete collection part without shard lists or shard wrapper mode')
    (reports / 'declared-tests.txt').write_text(''.join(name + '\n' for name in state['source_names']))
    (reports / 'shard-tests.txt').write_text(case + '\n')
    refusing('collection part writes shard lists', lambda: r.judge_case(directory, attempt, state, {}),
             'part unexpectedly has shard inventory or wrapper mode')
    (reports / 'declared-tests.txt').unlink()
    (reports / 'shard-tests.txt').unlink()
    (reports / 'test.log').write_text('wrapper.sh: shard 209 of 679: 2 tests\n')
    refusing('collection part reports shard wrapper mode', lambda: r.judge_case(directory, attempt, state, {}),
             'part unexpectedly has shard inventory or wrapper mode')
    (reports / 'test.log').write_text('')
    (reports / 'casecap/go-1.jsonl').write_text(json.dumps(dict(case=page, status='pass', seconds=1)) + '\n{"complete":true}\n')
    refusing('collection part reports page case', lambda: r.judge_case(directory, attempt, state, {}),
             'Go ledger missing, duplicate or unexpected case')


def packing_controls(out):
    original_home = r.HOME
    changed = out / 'synthetic-overfull-packing'
    changed.mkdir()
    for name in ('binding.json', 'catchup-state.json', 'packing.json'):
        shutil.copy2(original_home / name, changed / name)
    shutil.copytree(original_home / 'selection', changed / 'selection')
    packing = read_json(changed / 'packing.json')
    full = next(row for row in packing['units'] if row['id'] == 'catchup-1')
    part = '//packages/envoy/internal/catchup:catchup_natslive_collection_cycles_test'
    values = r.labels(changed / full['targets']['path']) + [part]
    (changed / full['targets']['path']).write_text(''.join(label + '\n' for label in values))
    full['targets'].update(count=len(values), sha256=r.sha(changed / full['targets']['path']))
    packing['units'] = [row for row in packing['units'] if row['id'] != 'collection']
    write_json(changed / 'packing.json', packing)
    r.HOME = changed
    try:
        refusing('collection part added to full unit', r.partition,
                 'packing omits compile/inventory allowance or changes deadlines')
        full['execution_cap_seconds'] += 60
        full['preparation_allowance_seconds'] -= 60
        write_json(changed / 'packing.json', packing)
        refusing('full unit steals preparation allowance', r.partition,
                 'packing omits compile/inventory allowance or changes deadlines')
        full.update(assumed_cpus=8, assumed_slots=23, execution_cap_seconds=360,
                    preparation_allowance_seconds=830)
        write_json(changed / 'packing.json', packing)
        refusing('full unit invents more runner slots', r.partition,
                 'packing omits compile/inventory allowance or changes deadlines')
    finally:
        r.HOME = original_home


def ownership_controls(out):
    state = read_json(HOME / 'catchup-state.json')
    r.effective_owners(state)
    stale = copy.deepcopy(state)
    case = 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'
    stale['labels'][case] = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_210'
    refusing('raw deal used as effective owner', lambda: r.effective_owners(stale),
             'effective case owners differ from raw deal and parts')
    reordered = copy.deepcopy(state)
    label = reordered['public']['1']
    reordered['deal'][label].reverse()
    refusing('reordered raw compiled deal', lambda: r.effective_owners(reordered),
             'compiled raw deal differs from declaration order')
    duplicate = copy.deepcopy(state)
    second = '//packages/envoy/internal/catchup:duplicate_part_test'
    duplicate['parts'][second] = case
    duplicate['labels'][case] = second
    refusing('two parts own the same tagged case', lambda: r.effective_owners(duplicate),
             'part or tagged ownership is invalid')


def source_pin_controls(out):
    original_home = r.HOME
    changed = out / 'synthetic-changed-binding'
    changed.mkdir()
    for name in ('binding.json', 'catchup-state.json', 'packing.json'):
        shutil.copy2(original_home / name, changed / name)
    shutil.copytree(original_home / 'selection', changed / 'selection')
    held = read_json(changed / 'binding.json')
    original = copy.deepcopy(held)
    held['source_sha'] = '0' * 40
    write_json(changed / 'binding.json', held)
    r.HOME = changed
    try:
        refusing('binding changes source without source pin', r.partition, 'product source differs')
        held = copy.deepcopy(original)
        values = r.labels(changed / held['inventories']['D']['path'])
        values.reverse()
        target = changed / held['inventories']['D']['path']
        target.write_text(''.join(label + '\n' for label in values))
        held['inventories']['D']['sha256'] = r.sha(target)
        write_json(changed / 'binding.json', held)
        refusing('binding changes D without inventory pin', r.partition,
                 'D is not the source-bound expanded inventory')
    finally:
        r.HOME = original_home


def bind_controls(out):
    original_home = r.HOME
    work = out / 'synthetic-push'
    (work / '.github/workflows').mkdir(parents=True)
    shutil.copy2(HOME.parent / 'workflows/infra9024-docker-remainder.yaml', work / '.github/workflows')
    orchestration = 'b' * 40
    held = r.binding()
    write_json(work / 'event.json', dict(ref=held['branch'], after=orchestration))
    push = dict(GITHUB_EVENT_PATH=str(work / 'event.json'), GITHUB_EVENT_NAME='push', GITHUB_REF=held['branch'],
                GITHUB_SHA=orchestration, GITHUB_REPOSITORY='cybermonklabs/legion', GITHUB_JOB='docker-remainder',
                GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='1')
    def checkout(name):
        return types.SimpleNamespace(OUT=work / name, ROOT=work, command=lambda argv, stem: types.SimpleNamespace(
            stdout=orchestration + '\n' if 'rev-parse' in argv else ''))
    row = r.unit('collection')
    renewed = work / 'renewed-home'
    renewed.mkdir()
    for name in ('catchup-state.json', 'packing.json'):
        shutil.copy2(original_home / name, renewed / name)
    shutil.copytree(original_home / 'selection', renewed / 'selection')
    held['selected']['source_sha'] = r.SOURCE
    write_json(renewed / 'binding.json', held)
    with r.environment(push):
        refusing('push while S is at an older source', lambda: r.bind(checkout('refused'), row), 'no test may start')
        if (work / 'refused').exists():
            raise AssertionError('refused push wrote a packet')
        r.HOME = renewed
        try:
            r.bind(checkout('renewed'), row)
        finally:
            r.HOME = original_home
    if read_json(work / 'renewed/identities.json')['tested_source_sha'] != r.SOURCE:
        raise AssertionError('renewed S did not bind')
    print('PASS the same synthetic push binds once S is declared at the bound source')


def old_selected_control(artifact, selected):
    refusing('old-source selected evidence', lambda: r.selected_evidence(artifact, selected),
             'selected source/orchestration/run differs')
    source = read_json(selected / 'identities.json')['tested_source_sha']
    if source == r.SOURCE:
        raise AssertionError('old-source control uses the current source')
    return source


def join_controls(out, old_source):
    sets = r.partition()
    real_units = r.units()
    fabricated = [dict(qualified=True, source_sha=r.SOURCE, unit=item['id'], targets=r.labels(HOME / item['targets']['path']),
                 behavioral_passes=[label for label in r.labels(HOME / item['targets']['path']) if label != r.EMPTY],
                 expected_empty_wrappers=[r.EMPTY] if r.EMPTY in r.labels(HOME / item['targets']['path']) else []) for item in real_units]
    joined = r.merge_results(sets, fabricated, [item['id'] for item in real_units])
    if not joined['qualified'] or len(joined['behavioral_passes']) != len(sets['D']) - 1 or joined['all_behavior_obligations_closed']:
        raise AssertionError('positive synthetic final join differs')
    if r.merge_results(sets, fabricated[:-1], [item['id'] for item in real_units])['qualified']:
        raise AssertionError('missing execution unit accepted')
    changed_source = copy.deepcopy(fabricated)
    changed_source[0]['source_sha'] = old_source
    if r.merge_results(sets, changed_source, [item['id'] for item in real_units])['qualified']:
        raise AssertionError('old-source remainder unit accepted')
    print('REFUSED old-source remainder unit')
    write_json(out / 'synthetic-join.json', joined)
    print(f"PASS explicitly synthetic complete {len(sets['D'])}-label interface join: "
          f"{len(sets['D']) - 1} behavior labels, 1 expected-empty wrapper, 2 pending ordinary cases")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--selected-artifact', required=True)
    parser.add_argument('--out', required=True)
    parser.add_argument('--graph', type=Path, required=True)
    args = parser.parse_args()
    out = Path(args.out)
    if out.exists():
        raise ValueError('controls output already exists')
    out.mkdir(parents=True)
    selected = out / 'selected'
    r.partition()
    if r.sha(args.graph) != r.binding()['inventory_inputs']['catchup_graph_sha256']:
        raise AssertionError('control graph differs from prepared inventory input')
    print('PASS graph-derived D/S/R partition and bounded seven-unit packing')
    packing_controls(out)
    collection_controls(out)
    ownership_controls(out)
    source_pin_controls(out)
    bind_controls(out)
    historical = old_selected_control(args.selected_artifact, selected)
    historical_selected(selected)
    packet = out / 'synthetic-target-file-packet'
    row, identity, recorded_out = synthetic_packet(selected, packet, args.graph)
    original_home = r.HOME
    control_home = out / 'control-home'
    control_home.mkdir()
    shutil.copy2(packet / 'targets.txt', control_home / 'targets.txt')
    shutil.copy2(original_home / 'binding.json', control_home / 'binding.json')
    shutil.copy2(original_home / 'catchup-state.json', control_home / 'catchup-state.json')
    shutil.copytree(original_home / 'selection', control_home / 'selection')
    r.HOME = control_home
    def inspect(path):
        proof = r.runtime(path, row)
        proof.RECORDED_OUT = recorded_out
        proof.RECORDED_ROOT = Path(read_json(path / 'source/go-list.stdout.log')['Dir']).parents[3]
        return r.qualify(proof, row, read_json(path / 'identities.json'))
    positive = inspect(packet)
    if not positive['qualified']:
        raise AssertionError('positive target-file interface: ' + positive.get('reason', 'refused'))
    print('PASS synthetic target-file interface over retained real baseline reports; not a new product result')
    attempt = read_json(packet / 'runs/remainder/attempts.json')[0]
    relative_xml = Path('runs/remainder') / attempt['directory'] / 'test.xml'
    relative_ledger = next((packet / 'runs/remainder' / attempt['directory']).rglob('casecap/go-*.jsonl')).relative_to(packet)
    def mutate_json(path, change):
        value = read_json(path)
        change(value)
        write_json(path, value)
    def negative(name, mutate, reason):
        destination = out / ('negative-' + name)
        shutil.copytree(packet, destination)
        mutate(destination)
        result = inspect(destination)
        all_reasons = [result.get('reason', '')] + [value.get('reason', '') for value in result['outcomes'].values()]
        if result['qualified'] or not any(reason in value for value in all_reasons):
            raise AssertionError(name + ': wrong verdict ' + json.dumps(result))
        print('REFUSED ' + name + ': ' + reason)
    negative('missing-target', lambda p: mutate_json(p / 'runs/remainder/attempts.json', lambda value: value.pop()), 'missing or duplicate selected result')
    negative('duplicate-result', lambda p: mutate_json(p / 'runs/remainder/attempts.json', lambda value: value.append(copy.deepcopy(value[0]))), 'missing or duplicate selected result')
    negative('duplicate-target', lambda p: (p / 'targets.txt').write_text((p / 'targets.txt').read_text() * 2), 'empty or duplicate target selection')
    negative('missing-report', lambda p: (p / relative_xml).unlink(), 'No such file')
    for status in ('FAILED', 'SKIPPED'):
        negative(status.lower() + '-target', lambda p, status=status: mutate_json(p / 'runs/remainder/attempts.json',
                 lambda value: value[0]['result'].update(status=status)), 'target failed or skipped')
    for tag in ('failure', 'skipped'):
        negative(tag + '-case', lambda p, tag=tag: (p / relative_xml).write_text(
                 (p / relative_xml).read_text().replace('</testcase>', '<' + tag + '/></testcase>', 1)), 'XML has failed, skipped or setup-error case')
    negative('wrong-source', lambda p: mutate_json(p / 'identities.json', lambda value: value.update(tested_source_sha='0' * 40)), 'run/source/orchestration identity differs')
    negative('name-filter', lambda p: mutate_json(p / 'runs/remainder/command.json', lambda value: value['argv'].append('--test_arg=-test.run=TestOne')), 'authorized invocation differs')
    negative('compiled-deal', lambda p: mutate_json(p / 'state.json', lambda value: value['deal'][attempt['identity']['label']].append('TestNotCompiled')), 'catchup compiled declaration/deal mismatch')
    negative('missing-cleanup', lambda p: (p / 'cleanup.json').unlink(), 'No such file')
    negative('budget-override', lambda p: mutate_json(p / 'budgets.json', lambda value: value.update(bazel_seconds=1191)), 'budget override or missing budget')
    negative('failed-case-ledger', lambda p: (p / relative_ledger).write_text((p / relative_ledger).read_text().replace('"pass"', '"skip"', 1)), 'Go case failed, skipped or exceeded deadline')
    held = read_json(packet / 'state.json')
    part = next(iter(held['parts']))
    def change_graph(path, change):
        rows = [json.loads(line) for line in path.read_text().splitlines()]
        change(rows)
        path.write_text(''.join(json.dumps(row) + '\n' for row in rows))
    def rule(rows, label):
        return next(row['rule'] for row in rows if row.get('type') == 'RULE' and row['rule']['name'] == label)
    def filter_first(rows, label, flag):
        arguments = next(attr['stringListValue'] for attr in rule(rows, label)['attribute'] if attr['name'] == 'args')
        arguments[1:1] = [flag, '^TestOther$$']
    for name, label, flag in (('filter-before-shard-binary', held['public']['1'], '-test.skip'),
                              ('filter-before-part-binary', part, '-test.run')):
        negative(name, lambda p, label=label, flag=flag: change_graph(p / 'runs/graph/stdout.log',
                 lambda rows: filter_first(rows, label, flag)), 'a test filter stands before the compiled binary')
    negative('another-binary-runner', lambda p: change_graph(p / 'runs/graph/stdout.log', lambda rows: rows.append(
             dict(type='RULE', rule=dict(copy.deepcopy(rule(rows, part)), name=part + '_again')))),
             'graph has another target that runs the compiled binary')
    wait_packet = out / 'synthetic-slot-wait-packet'
    shutil.copytree(packet, wait_packet)
    wait_ledger = wait_packet / relative_ledger
    wait_original = [json.loads(line) for line in wait_ledger.read_text().splitlines()]
    wait_attempt = copy.deepcopy(attempt)
    wait_state = read_json(wait_packet / 'state.json')
    def waited(seconds, wait):
        entries = copy.deepcopy(wait_original)
        entries[0].update(seconds=seconds, wait=wait)
        wait_ledger.write_text(''.join(json.dumps(entry) + '\n' for entry in entries))
        return r.judge_case(wait_packet / 'runs/remainder', wait_attempt, wait_state, {})
    if not waited(60, 1)['behavioral_pass']:
        raise AssertionError('valid optional slot wait rejected')
    print('PASS explicitly synthetic optional-wait ledger within the unchanged 60-second total cap')
    for name, seconds, wait in (
        ('total duration over cap despite wait', 61, 1),
        ('wait exceeds duration', 1, 2),
        ('negative wait', 1, -1),
        ('nonfinite wait', 1, float('nan')),
        ('Boolean wait', 1, True),
        ('null wait', 1, None),
        ('Boolean duration', True, 0),
        ('nonfinite duration', float('inf'), 0),
    ):
        refusing(name, lambda seconds=seconds, wait=wait: waited(seconds, wait),
                 'Go case failed, skipped or exceeded deadline')
    r.HOME = original_home
    empty_out = out / 'synthetic-empty-interface'
    empty_attempt, state, reports = synthetic_empty(selected, empty_out)
    allowed = r.empty_mapping()
    verdict = r.judge_case(empty_out, empty_attempt, state, allowed)
    if verdict['behavioral_pass'] or verdict['classification'] != 'expected empty tagged intersection':
        raise AssertionError('empty classified as behavior')
    print('PASS explicitly synthetic expected-empty report interface; not an executed wrapper result')
    refusing('empty with no source/mapping authorization', lambda: r.judge_case(empty_out, empty_attempt, state, {}), 'unexpected empty tagged intersection')
    changed = copy.deepcopy(empty_attempt)
    changed['result']['status'] = 'FAILED'
    refusing('failed expected-empty wrapper', lambda: r.judge_case(empty_out, changed, state, allowed), 'target failed or skipped')
    xml = reports / 'test.xml'
    xml.unlink()
    refusing('missing expected-empty report', lambda: r.judge_case(empty_out, empty_attempt, state, allowed), 'No such file')
    xml.write_text('<testsuites><testsuite skipped="1"/></testsuites>')
    refusing('skipped expected-empty report', lambda: r.judge_case(empty_out, empty_attempt, state, allowed), 'XML suite has failure, error or skip')
    xml.write_text('<testsuites/>')
    (reports / 'test.log').write_text('filtered run')
    refusing('filtered expected-empty wrapper', lambda: r.judge_case(empty_out, empty_attempt, state, allowed), 'complete unfiltered public wrapper mode is missing')
    state_copy = out / 'changed-state.json'
    altered = copy.deepcopy(state)
    altered['tagged_names'].append(r.MEMBERS[0])
    write_json(state_copy, altered)
    refusing('changed mapping', lambda: r.empty_mapping(state_copy), 'expected-empty source or retained state digest differs')
    refusing('wrong empty source', lambda: r.empty_mapping(source='0' * 40), 'expected-empty source or retained state digest differs')
    additional = copy.deepcopy(empty_attempt)
    additional['identity']['label'] = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_438'
    (reports / 'test.log').write_text(
        f"wrapper.sh: shard 437 of {state['shards']}: {len(r.MEMBERS)} of the {len(state['source_names'])} tests catchup_inner declares\n")
    altered = copy.deepcopy(state)
    altered['deal'][additional['identity']['label']] = r.MEMBERS
    refusing('additional empty', lambda: r.judge_case(empty_out, additional, altered, allowed), 'unexpected empty tagged intersection')
    join_controls(out, historical)
    print('PASS all offline controls; no product command executed')


if __name__ == '__main__':
    main()
