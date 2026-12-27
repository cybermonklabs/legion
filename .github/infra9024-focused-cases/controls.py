#!/usr/bin/env python3
import argparse
import copy
import json
from pathlib import Path
import shutil
import sys

sys.dont_write_bytecode = True
import focused as f

SOURCE, ORCHESTRATION = '1' * 40, '2' * 40
BRANCH = 'refs/heads/scratch/infra-9024-collection-part-plan254'
COLLECTION = 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'
PAGE = 'TestAPageThatEndsAtItsSendsBeforeItsGapsCopyAnswersUnavailable'
PART = '//packages/envoy/internal/catchup:catchup_natslive_collection_cycles_test'
FIRST, SECOND = f.BASE, f.BASE + '_shard_2'


def write_rows(path, rows):
    Path(path).write_text(''.join(json.dumps(row, sort_keys=True) + '\n' for row in rows))


def begin(out, branch, names, state):
    out.mkdir()
    f.save(out / 'identities.json', dict(tested_source_sha=SOURCE, orchestration_sha=ORCHESTRATION,
                                         run_id='123', run_attempt='1', job='selected-tail-proof',
                                         historical_results_reused=False))
    f.save(out / 'roots.json', dict(out=str(out), root=str(out / 'source'), home=str(f.HOME)))
    f.save(out / 'binding.json', dict(source_sha=SOURCE, branch=branch, required_cases=names))
    f.save(out / 'state.json', state)
    (out / 'testlogs-path').write_text(str(out / 'testlogs') + '\n')
    return f.modules(out)


def add_run(p, identifier, label, name, log, xml, outputs):
    out, directory = p.OUT, p.OUT / 'runs' / identifier
    origin = out / 'testlogs' / label[2:].replace(':', '/')
    for path, text in dict({'test.log': log, 'test.xml': xml}, **outputs).items():
        (origin / path).parent.mkdir(parents=True, exist_ok=True)
        (origin / path).write_text(text)
    argv = f.invocation(p, identifier, name)
    command = dict(argv=argv, started=10, ended=11, exit_code=0, source_sha=SOURCE, orchestration_sha=ORCHESTRATION)
    f.save(directory / 'command.json', command)
    key = dict(label=label, configuration=dict(id='config'), run=1, shard=1, attempt=1)
    result = dict(status='PASSED', executionInfo=dict(strategy='linux-sandbox'), testAttemptDurationMillis='1000',
                  testActionOutput=[dict(name=filename, uri=(origin / filename).as_uri()) for filename in ('test.log', 'test.xml')])
    flags = [arg for arg in argv[2:] if arg.startswith('-')]
    options = [dict(combinedForm=arg, optionName=arg[2:].split('=', 1)[0], optionValue=arg.split('=', 1)[1] if '=' in arg else '') for arg in flags]
    canonical_options = copy.deepcopy(options)
    next(option for option in canonical_options if option['optionName'] == 'nocache_test_results').update(optionName='cache_test_results', optionValue='0')
    events = [dict(id=dict(started={}), started=dict(command='test')),
              dict(id=dict(buildMetadata={}), buildMetadata=dict(metadata=dict(COMMIT_SHA=SOURCE, ORCHESTRATION_SHA=ORCHESTRATION, REPO_URL=f.REPOSITORY_URL))),
              dict(id=dict(structuredCommandLine=dict(commandLineLabel='original')), structuredCommandLine=dict(commandLineLabel='original', sections=[
                  dict(sectionLabel='executable', chunkList=dict(chunk=['bazel'])),
                  dict(sectionLabel='command', chunkList=dict(chunk=['test'])),
                  dict(sectionLabel='command options', optionList=dict(option=options)),
                  dict(sectionLabel='residual', chunkList=dict(chunk=[label]))])),
              dict(id=dict(structuredCommandLine=dict(commandLineLabel='canonical')), structuredCommandLine=dict(commandLineLabel='canonical', sections=[dict(sectionLabel='command options', optionList=dict(option=canonical_options))])),
              dict(id=dict(testResult=key), testResult=result),
              dict(id=dict(testSummary=dict(label=label)), testSummary=dict(overallStatus='PASSED', totalRunCount=1, attemptCount=1, runCount=1)),
              dict(id=dict(buildFinished={}), finished=dict(overallSuccess=True, exitCode=dict(code=0, name='SUCCESS'))),
              dict(id=dict(buildToolLogs={}), lastMessage=True)]
    write_rows(directory / 'bep.json', events)
    f.collect(p, identifier)
    attempt = f.load(directory / 'attempts.json')[0]
    xml_uri = result['testActionOutput'][1]['uri']
    recorder = dict(event_file='complete', termination='exited', exit_code=0, head_sha=SOURCE,
                    run_id='cybermonklabs/legion/123/1/selected-tail-proof/' + identifier, unjudged_targets=[], failed_targets=[],
                    test_attempts=[dict(label=label, status='PASSED', cached=False, configuration='config', run=1, shard=1, attempt=1,
                                        xml_path=attempt['directory'] + '/test.xml', outputs={'test.xml': xml_uri})],
                    test_summaries=[dict(label=label, status='PASSED')])
    f.save(directory / 'ci-failed-targets.json', recorder)
    with (out / 'commands.jsonl').open('a') as stream:
        stream.write(json.dumps(dict(command, id=identifier), sort_keys=True) + '\n')


def shard_line(state, label):
    number = next(int(number) for number, public in state['public'].items() if public == label)
    return f"wrapper.sh: shard {number - 1} of {state['shards']}: {len(state['deal'][label])} of the {len(state['source_names'])} tests inner declares\n"


def add_case(p, identifier, label, name, lists=None):
    outputs = {'test.outputs/casecap/go-1.jsonl': json.dumps(dict(case=name, status='pass', seconds=0.1)) + '\n{"complete":true}\n'}
    for filename, names in (lists or {}).items():
        outputs['test.outputs/' + filename] = ''.join(line + '\n' for line in names)
    log = (shard_line(p.state(), label) if lists else '') + f'\x16=== RUN   {name}\n' + f'\x16--- PASS: {name}\n'
    add_run(p, identifier, label, name, log,
            f'<testsuites><testsuite tests="2" failures="0" errors="0" skipped="0"><testcase name="{name}"/><testcase name="{name}/remote"/></testsuite></testsuites>\n',
            outputs)


def packet(out):
    name, label = 'TestObservation', SECOND
    p, e = begin(out, 'refs/heads/scratch/another-diagnostic', [name],
                 dict(labels={name: label}, source_names=[name], tagged_names=[name], deal={label: [name]}))
    add_case(p, 'case-000', label, name)
    return p, e, name, label


def compiled_packet(out, names, untagged=(), owned=COLLECTION):
    """The collection branch's packet up to its compiled inventory: two shards that deal names in turn, and the part."""
    p, e = begin(out, BRANCH, [COLLECTION, PAGE],
                 dict(shards=2, public={'1': FIRST, '2': SECOND}, parts={PART: owned}, source_names=names,
                      tagged_names=[name for name in names if name not in untagged]))
    deal = ''.join(f'shard-partition-check: deal {index % 2 + 1} {name}\n' for index, name in enumerate(names))
    add_run(p, 'inventory', p.INVENTORY, None,
            deal + f'each of the {len(names)} tests runs in exactly one of the 2 shards\n', '<testsuites/>\n', {})
    return p, e


def complete_packet(out):
    names = [COLLECTION, 'TestNeighbour', PAGE]
    p, e = compiled_packet(out, names)
    f.inventory(p, e)
    add_case(p, 'case-000', PART, COLLECTION)
    add_case(p, 'case-001', FIRST, PAGE, {'declared-tests.txt': names, 'shard-tests.txt': [COLLECTION, PAGE]})
    return p, e


def change_json(path, action):
    value = f.load(path)
    action(value)
    f.save(path, value)


def change_text(path, old, new):
    text = Path(path).read_text()
    if old not in text:
        raise AssertionError(f'{path} has no {old!r} to change')
    Path(path).write_text(text.replace(old, new))


def change_result(directory, **values):
    """Change the raw BEP result and the attempt record that must equal it."""
    rows = f.read_rows(directory / 'bep.json')
    next(row for row in rows if 'testResult' in row)['testResult'].update(values)
    write_rows(directory / 'bep.json', rows)
    change_json(directory / 'attempts.json', lambda attempts: attempts[0]['result'].update(values))


def expect_refusal(title, fragment, action):
    try:
        action()
    except f.ERRORS as error:
        if fragment not in str(error):
            raise AssertionError(f'{title}: wrong refusal: {error}') from error
        print('REFUSED ' + title + ': ' + fragment)
    else:
        raise AssertionError(title + ': accepted')


def reports(out, identifier):
    directory = Path(out) / 'runs' / identifier
    return directory / f.load(directory / 'attempts.json')[0]['directory']


def fail_run(out, identifier, name, status='FAILED'):
    """Rewrite one passing run as a completed test that failed an assertion, or as one that Bazel killed at its limit."""
    directory = out / 'runs' / identifier
    label = f.load(directory / 'attempts.json')[0]['identity']['label']
    change_json(directory / 'command.json', lambda row: row.update(exit_code=3))
    recorder = f.load(directory / 'ci-failed-targets.json')
    recorder.update(exit_code=3, failed_targets=[dict(label=label, kind='test_failure', status=status)])
    recorder['test_attempts'][0]['status'] = recorder['test_summaries'][0]['status'] = status
    f.save(directory / 'ci-failed-targets.json', recorder)
    events = f.read_rows(directory / 'bep.json')
    events[4]['testResult']['status'] = events[5]['testSummary']['overallStatus'] = status
    events[6]['finished'].update(overallSuccess=False, exitCode=dict(code=3, name='TESTS_FAILED'))
    write_rows(directory / 'bep.json', events)
    change_json(directory / 'attempts.json', lambda attempts: attempts[0]['result'].update(status=status))
    rows = f.read_rows(out / 'commands.jsonl')
    next(row for row in rows if row['id'] == identifier)['exit_code'] = 3
    write_rows(out / 'commands.jsonl', rows)
    held = reports(out, identifier)
    if status == 'TIMEOUT':
        next(held.rglob('casecap/go-*.jsonl')).unlink()
        change_text(held / 'test.log', f'\x16--- PASS: {name}\n', '')
        (held / 'test.xml').write_text('<testsuites/>\n')
        return
    change_text(held / 'test.log', f'\x16--- PASS: {name}', f'\x0f    observed_test.go:9: wrong observed count\x0e\n\x16--- FAIL: {name}')
    next(held.rglob('casecap/go-*.jsonl')).write_text(json.dumps(dict(case=name, status='fail', seconds=0.1)) + '\n')
    (held / 'test.xml').write_text(f'<testsuites><testsuite tests="2" failures="1"><testcase name="{name}"><failure>wrong observed count</failure></testcase><testcase name="{name}/remote"/></testsuite></testsuites>\n')


def named_case_controls(root):
    p, e, name, label = packet(root / 'synthetic-positive')
    positive = f.judge(p, e, 'case-000', name)
    if positive['classification'] != 'behavioral_pass' or positive['cases'] != [name, name + '/remote']:
        raise AssertionError('synthetic positive refused: ' + json.dumps(positive))
    print('PASS synthetic named-case interface through the shared collector and BEP binder; not product evidence')
    original = p.OUT
    xml = (reports(original, 'case-000') / 'test.xml').relative_to(original)
    ledger = next(reports(original, 'case-000').rglob('casecap/go-*.jsonl')).relative_to(original)

    def negative(title, change, fragment):
        destination = root / title
        shutil.copytree(original, destination)
        change(destination)
        proof, evidence = f.modules(destination)
        verdict = f.judge(proof, evidence, 'case-000', name)
        if verdict['classification'] == 'behavioral_pass' or fragment not in verdict.get('reason', ''):
            raise AssertionError(title + ': wrong refusal: ' + json.dumps(verdict))
        print('REFUSED ' + title + ': ' + fragment)

    negative('missing-requested-case', lambda out: (out / ledger).write_text('{"complete":true}\n'), 'ledger case membership')
    negative('wrong-source', lambda out: change_json(out / 'runs/case-000/command.json', lambda row: row.update(source_sha='3' * 40)), 'command source/orchestration')
    negative('wrong-attempt', lambda out: change_json(out / 'runs/case-000/attempts.json', lambda rows: rows[0]['identity'].update(attempt=2)), 'attempts.json differs')
    negative('wrong-status', lambda out: change_json(out / 'runs/case-000/attempts.json', lambda rows: rows[0]['result'].update(status='FAILED')), 'attempts.json differs')
    negative('skipped-subcase', lambda out: change_text(out / xml, 'name="TestObservation/remote"/>', 'name="TestObservation/remote"><skipped/></testcase>'), 'XML has skipped')
    negative('unknown-subcase', lambda out: change_text(out / xml, 'TestObservation/remote', 'TestOther/remote'), 'XML case membership')
    negative('missing-xml', lambda out: (out / xml).unlink(), 'No such file')
    negative('duplicate-command', lambda out: (out / 'commands.jsonl').write_text((out / 'commands.jsonl').read_text() * 2), 'command ledger')
    negative('missing-command', lambda out: (out / 'commands.jsonl').write_text(''), 'command ledger')
    negative('wrong-selector', lambda out: change_json(out / 'runs/case-000/command.json', lambda row: row['argv'].append('--test_arg=-test.run=.*')), 'authorized invocation')
    negative('missing-subcase-parent', lambda out: (out / xml).write_text('<testsuites><testsuite><testcase name="TestObservation/remote"/></testsuite></testsuites>'), 'XML case membership')
    negative('skipped-ledger', lambda out: change_text(out / ledger, '"pass"', '"skip"'), 'ledger status')
    failed = root / 'synthetic-completed-failure'
    shutil.copytree(original, failed)
    fail_run(failed, 'case-000', name)
    outcome = f.judge(*f.modules(failed), 'case-000', name)
    if outcome['qualified'] or outcome['classification'] != 'completed_test_failure':
        raise AssertionError('completed test failure lost its classification: ' + json.dumps(outcome))
    print('PASS synthetic completed assertion failure remains a failure, not missing evidence or a pass')
    for title, change in (
        ('collector-unknown-label', lambda events: events[4]['id']['testResult'].update(label=f.BASE + '_shard_9999')),
        ('collector-duplicate-label', lambda events: events.insert(5, copy.deepcopy(events[4]))),
    ):
        destination = root / title
        shutil.copytree(original, destination)
        proof, _ = f.modules(destination)
        events = f.read_rows(destination / 'runs/case-000/bep.json')
        change(events)
        write_rows(destination / 'runs/case-000/bep.json', events)
        expect_refusal(title, 'collector labels', lambda: f.collect(proof, 'case-000'))


def selection_controls():
    f.required_cases([COLLECTION, PAGE], f.complete_targets(dict(branch=BRANCH)))
    print('PASS the collection branch takes the collection case and then the page case')
    for title, names in {
        'collection-case-alone': [COLLECTION], 'page-case-alone': [PAGE], 'page-case-first': [PAGE, COLLECTION],
        'a-third-case': [COLLECTION, PAGE, 'TestObservation'], 'other-cases': ['TestObservation', 'TestNeighbour'],
    }.items():
        expect_refusal(title + ' on the collection branch', 'exactly the collection case and then the page case',
                       lambda: f.required_cases(names, f.complete_targets(dict(branch=BRANCH))))
    for branch in ('refs/heads/scratch/infra-9024-thousand-cycle-plan250', BRANCH + '-2', None):
        for names in ([COLLECTION], [COLLECTION, PAGE]):
            expect_refusal(f'{len(names)} with the collection case on {branch}', 'collection case must not execute',
                           lambda: f.required_cases(names, f.complete_targets(dict(branch=branch))))


def inventory_controls(root):
    def rows(proof):
        return (proof.OUT / 'selections.tsv').read_text().splitlines()

    p, e = compiled_packet(root / 'compiled-second-shard', ['TestNeighbour', COLLECTION, 'TestOther', PAGE, 'TestLast', 'TestUntagged'], ['TestUntagged'])
    f.inventory(p, e)
    if rows(p) != [f'case-000\t{COLLECTION}\t{PART}\tcomplete', f'case-001\t{PAGE}\t{SECOND}\tcomplete']:
        raise AssertionError('wrong targets: ' + json.dumps(rows(p)))
    owners = f.load(p.OUT / 'effective-owners.json')
    if owners != {FIRST: ['TestLast', 'TestNeighbour', 'TestOther'], SECOND: [PAGE], PART: [COLLECTION]} or p.state()['deal'][SECOND] != [COLLECTION, PAGE, 'TestUntagged']:
        raise AssertionError('raw deal and effective owners are not kept apart: ' + json.dumps(owners))
    print('PASS the page label follows the compiled deal, and an untagged neighbour is not a second tagged case')
    for title, names, owned, fragment in (
        ('page-shard-owes-another-tagged-case', [COLLECTION, 'TestNeighbour', PAGE, 'TestOther', 'TestThird'], COLLECTION, 'only tagged case'),
        ('page-shard-without-the-collection-case', [COLLECTION, PAGE, 'TestNeighbour'], COLLECTION, 'is not dealt the collection case'),
        ('part-owns-an-unknown-case', [COLLECTION, 'TestNeighbour', PAGE], 'TestRenamed', 'names a case the binary lacks'),
    ):
        proof, evidence = compiled_packet(root / title, names, owned=owned)
        expect_refusal(title, fragment, lambda: f.inventory(proof, evidence))
        if (proof.OUT / 'selections.tsv').exists():
            raise AssertionError(title + ': refused after it wrote its selections')


def complete_target_controls(root):
    p, e = complete_packet(root / 'complete-positive')
    original = p.OUT
    for identifier, name, label, dealt in (('case-000', COLLECTION, PART, None), ('case-001', PAGE, FIRST, [COLLECTION, PAGE])):
        verdict = f.judge(p, e, identifier, name)
        if verdict['classification'] != 'behavioral_pass' or (verdict['label'], verdict['raw_deal'], verdict['public_seconds']) != (label, dealt, 1.0):
            raise AssertionError('complete target refused: ' + json.dumps(verdict))
        argv = f.load(original / 'runs' / identifier / 'command.json')['argv']
        if argv[-1] != label or any(arg.startswith(('--test_arg', '--test_filter')) for arg in argv) or '--nocache_test_results' not in argv:
            raise AssertionError('a complete target has a selector or a cached result: ' + json.dumps(argv))
        f.settled(p, e, identifier)
    print('PASS the complete part and the complete page shard, each uncached and with no selector')

    def negative(title, identifier, change, fragment):
        destination = root / title
        shutil.copytree(original, destination)
        change(destination / 'runs' / identifier, reports(destination, identifier))
        verdict = f.judge(*f.modules(destination), identifier, COLLECTION if identifier == 'case-000' else PAGE)
        if verdict['qualified'] or fragment not in verdict.get('reason', ''):
            raise AssertionError(title + ': wrong refusal: ' + json.dumps(verdict))
        print('REFUSED ' + title + ': ' + fragment)

    def two_cases(run, held):
        ledger = next(held.rglob('casecap/go-*.jsonl'))
        ledger.write_text(''.join(json.dumps(dict(case=name, status='pass', seconds=0.1)) + '\n' for name in (COLLECTION, PAGE)) + '{"complete":true}\n')

    def narrowed(run, held):
        change_json(run / 'command.json', lambda row: row['argv'].append(f'--test_arg=-test.run=^{PAGE}$'))

    negative('page-shard-ledger-has-the-collection-case', 'case-001', two_cases, 'Go ledger case membership')
    negative('part-ledger-has-the-page-case', 'case-000', two_cases, 'Go ledger case membership')
    negative('page-shard-xml-has-the-collection-case', 'case-001',
             lambda run, held: change_text(held / 'test.xml', '</testsuite>', f'<testcase name="{COLLECTION}"/></testsuite>'), 'XML case membership')
    negative('page-shard-dealt-the-page-case-alone', 'case-001',
             lambda run, held: change_text(held / 'test.outputs/shard-tests.txt', COLLECTION + '\n', ''), 'compiled raw deal')
    negative('page-shard-binary-declares-other-cases', 'case-001',
             lambda run, held: change_text(held / 'test.outputs/declared-tests.txt', 'TestNeighbour', 'TestRenamed'), 'compiled raw deal')
    negative('page-shard-with-no-shard-list', 'case-001', lambda run, held: (held / 'test.outputs/shard-tests.txt').unlink(), 'compiled raw deal')
    negative('part-ran-as-a-shard', 'case-000',
             lambda run, held: (held / 'test.outputs/shard-tests.txt').write_text(COLLECTION + '\n'), 'has shard lists')
    page_line = shard_line(p.state(), FIRST)
    negative('part-logged-shard-mode-and-left-no-list', 'case-000',
             lambda run, held: change_text(held / 'test.log', '\x16=== RUN', page_line + '\x16=== RUN'), 'logged shard mode')
    for title, line in (('no-shard-mode', ''), ('another-shards-mode', page_line.replace('shard 0 of', 'shard 1 of')),
                        ('another-deals-mode', page_line.replace(': 2 of', ': 1 of')),
                        ('two-shard-modes', page_line + page_line.replace('shard 0 of', 'shard 1 of'))):
        negative('page-shard-logged-' + title, 'case-001', lambda run, held: change_text(held / 'test.log', page_line, line), 'log does not name exactly the page shard')
    negative('part-ran-longer-than-its-public-limit', 'case-000',
             lambda run, held: change_result(run, testAttemptDurationMillis='60001'), 'public limit')
    negative('page-shard-result-was-cached', 'case-001', lambda run, held: change_result(run, cachedLocally=True), 'cached test result')
    negative('complete-shard-was-narrowed', 'case-001', narrowed, 'authorized invocation')

    failed = root / 'complete-part-failed'
    shutil.copytree(original, failed)
    fail_run(failed, 'case-000', COLLECTION)
    proof, evidence = f.modules(failed)
    outcomes = [f.judge(proof, evidence, identifier, name)['classification'] for identifier, name in (('case-000', COLLECTION), ('case-001', PAGE))]
    if outcomes != ['completed_test_failure', 'behavioral_pass']:
        raise AssertionError('a failed part changed the page verdict: ' + json.dumps(outcomes))
    f.settled(proof, evidence, 'case-000')
    print('PASS a failed part keeps its own verdict, the page shard may start and keeps its own')
    timed_out = root / 'complete-part-timed-out'
    shutil.copytree(original, timed_out)
    fail_run(timed_out, 'case-000', COLLECTION, 'TIMEOUT')
    proof, evidence = f.modules(timed_out)
    f.settled(proof, evidence, 'case-000')
    if f.load(timed_out / 'runs/case-000/focused-result.json')['classification'] != 'timeout':
        raise AssertionError('a timeout lost its classification')
    print('PASS the page shard may start after a part that Bazel killed at its limit after its case started')

    alarm = f'panic: test timed out after 54s\n\trunning tests:\n\t\t{COLLECTION} (52s)\n'
    killed = 'deadline.sh: with-tools.sh ran past its deadline of 60 s (setup and cleanup included): it was sent TERM at 60 s, and KILL 30 s later if it still ran\n'
    outcome = f'\x0f    observed_test.go:9: wrong observed count\x0e\n\x16--- FAIL: {COLLECTION}\n'
    for title, line, milliseconds in (('go-alarm', alarm, '54400'), ('deadline-term', killed, '60300')):
        overran = root / ('complete-part-ended-by-' + title)
        shutil.copytree(failed, overran)
        held = reports(overran, 'case-000')
        change_text(held / 'test.log', outcome, line)
        next(held.rglob('casecap/go-*.jsonl')).unlink()
        (held / 'test.xml').write_text('<testsuites/>\n')
        change_result(overran / 'runs/case-000', testAttemptDurationMillis=milliseconds)
        proof, evidence = f.modules(overran)
        f.settled(proof, evidence, 'case-000')
        verdict = f.load(overran / 'runs/case-000/focused-result.json')
        if verdict['classification'] != 'timeout' or verdict['qualified']:
            raise AssertionError(title + ': ' + json.dumps(verdict))
    print('PASS the page shard may start after a part that its own alarm or deadline.sh ended, which Bazel reports as FAILED')

    def stops(title, base, classification, change, fragment):
        destination = root / ('stops-' + title)
        shutil.copytree(base, destination)
        run = destination / 'runs/case-000'
        change(run, reports(destination, 'case-000'))
        proof, evidence = f.modules(destination)
        expect_refusal(title, fragment, lambda: f.settled(proof, evidence, 'case-000'))
        got, kept = f.load(run / 'focused-result.json')['classification'], f.load(run / 'next-target.json')
        if got != classification or kept['starts'] or fragment not in kept['reason']:
            raise AssertionError(f'{title}: kept {got}, {kept}')

    def log(old, new):
        return lambda run, held: change_text(held / 'test.log', old, new)

    def recorded(**values):
        return lambda run, held: change_json(run / 'ci-failed-targets.json', lambda row: row.update(values))

    unstarted = log('\x16=== RUN   ' + COLLECTION, 'with-tools.sh: no runfile image under runfiles')
    stops('passed-with-no-event-file', original, 'incomplete', lambda run, held: [(run / name).unlink() for name in ('bep.json', 'attempts.json')], 'No such file')
    stops('passed-with-no-attempt', original, 'incomplete', lambda run, held: f.save(run / 'attempts.json', []), 'attempts.json differs')
    stops('passed-with-a-missing-event-record', original, 'incomplete', recorded(event_file='missing'), 'CI recorder')
    stops('passed-as-a-shard', original, 'incomplete', log('\x16=== RUN', page_line + '\x16=== RUN'), 'logged shard mode')
    stops('failed-before-its-case-started', failed, 'completed_test_failure', unstarted, 'before its case started')
    stops('timed-out-before-its-case-started', timed_out, 'timeout', unstarted, 'before its case started')
    stops('timed-out-as-a-shard', timed_out, 'timeout', log('\x16=== RUN', page_line + '\x16=== RUN'), 'logged shard mode')
    stops('timed-out-with-an-incomplete-event-record', timed_out, 'timeout', recorded(event_file='incomplete'), 'timeout record is incomplete')
    stops('overran-before-its-case-started', overran, 'timeout', unstarted, 'before its case started')
    stops('overran-as-a-shard', overran, 'timeout', log('\x16=== RUN', page_line + '\x16=== RUN'), 'logged shard mode')
    stops('overran-with-an-incomplete-event-record', overran, 'incomplete', recorded(event_file='incomplete'), 'CI recorder')
    stops('ended-by-another-panic', failed, 'incomplete', log(outcome, 'panic: runtime error: index out of range [3] with length 3\n'), 'has a panic')
    stops('quoted-an-alarm', failed, 'incomplete', log(outcome, '    observed_test.go:9: ' + alarm + outcome), 'has a panic')
    stops('timed-out-with-no-attempt', timed_out, 'timeout', lambda run, held: f.save(run / 'attempts.json', []), 'timeout record is incomplete')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True)
    named_case_controls(args.out)
    selection_controls()
    inventory_controls(args.out)
    complete_target_controls(args.out)
    print('PASS all offline controls; no git, Bazel, Go, Docker, NATS, CI or product command executed')


if __name__ == '__main__':
    main()
