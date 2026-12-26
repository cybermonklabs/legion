#!/usr/bin/env python3
import argparse
import copy
import json
from pathlib import Path
import shutil
import sys

sys.dont_write_bytecode = True
import focused as f

def write_rows(path, rows):
    Path(path).write_text(''.join(json.dumps(row, sort_keys=True) + '\n' for row in rows))



def packet(out):
    out.mkdir()
    source, orchestration = '1' * 40, '2' * 40
    name, label = 'TestObservation', f.BASE + '_shard_2'
    identity = dict(tested_source_sha=source, orchestration_sha=orchestration,
                    run_id='123', run_attempt='1', job='selected-tail-proof',
                    historical_results_reused=False)
    f.save(out / 'identities.json', identity)
    f.save(out / 'roots.json', dict(out=str(out), root=str(out / 'source'), home=str(f.HOME)))
    f.save(out / 'binding.json', dict(source_sha=source, required_cases=[name]))
    state = dict(labels={name: label}, source_names=[name], tagged_names=[name], deal={label: [name]})
    f.save(out / 'state.json', state)
    p, e = f.modules(out)
    directory = out / 'runs/case-000'
    origin = out / 'testlogs' / label[2:].replace(':', '/')
    (origin / 'test.outputs/casecap').mkdir(parents=True)
    (origin / 'test.xml').write_text('<testsuites><testsuite tests="2" failures="0" errors="0" skipped="0"><testcase name="TestObservation"/><testcase name="TestObservation/remote"/></testsuite></testsuites>\n')
    (origin / 'test.log').write_text('=== RUN   TestObservation\n--- PASS: TestObservation\n')
    (origin / 'test.outputs/casecap/go-1.jsonl').write_text('{"case":"TestObservation","status":"pass","seconds":0.1}\n{"complete":true}\n')
    (out / 'testlogs-path').write_text(str(out / 'testlogs') + '\n')
    argv = f.invocation(p, 'case-000', name)
    command = dict(argv=argv, started=10, ended=11, exit_code=0, source_sha=source, orchestration_sha=orchestration)
    f.save(directory / 'command.json', command)
    key = dict(label=label, configuration=dict(id='config'), run=1, shard=1, attempt=1)
    result = dict(status='PASSED', executionInfo=dict(strategy='linux-sandbox'),
                  testActionOutput=[dict(name=filename, uri=(origin / filename).as_uri()) for filename in ('test.log', 'test.xml')])
    flags = [arg for arg in argv[2:] if arg.startswith('-')]
    options = [dict(combinedForm=arg, optionName=arg[2:].split('=', 1)[0], optionValue=arg.split('=', 1)[1] if '=' in arg else '') for arg in flags]
    canonical_options = copy.deepcopy(options)
    next(option for option in canonical_options if option['optionName'] == 'nocache_test_results').update(optionName='cache_test_results', optionValue='0')
    events = [dict(id=dict(started={}), started=dict(command='test')),
              dict(id=dict(buildMetadata={}), buildMetadata=dict(metadata=dict(COMMIT_SHA=source, ORCHESTRATION_SHA=orchestration, REPO_URL=f.REPOSITORY_URL))),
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
    f.collect(p, 'case-000')
    attempt = f.load(directory / 'attempts.json')[0]
    xml_uri = result['testActionOutput'][1]['uri']
    recorder = dict(event_file='complete', termination='exited', exit_code=0, head_sha=source,
                    run_id='cybermonklabs/legion/123/1/selected-tail-proof/case-000', unjudged_targets=[], failed_targets=[],
                    test_attempts=[dict(label=label, status='PASSED', cached=False, configuration='config', run=1, shard=1, attempt=1,
                                        xml_path=attempt['directory'] + '/test.xml', outputs={'test.xml': xml_uri})],
                    test_summaries=[dict(label=label, status='PASSED')])
    f.save(directory / 'ci-failed-targets.json', recorder)
    write_rows(out / 'commands.jsonl', [dict(command, id='case-000', source_sha=source)])
    return p, e, name, label


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True)
    p, e, name, label = packet(args.out / 'synthetic-positive')
    positive = f.judge(p, e, 'case-000', name)
    if positive['classification'] != 'behavioral_pass' or positive['cases'] != [name, name + '/remote']:
        raise AssertionError('synthetic positive refused: ' + json.dumps(positive))
    print('PASS synthetic named-case interface through the unchanged collector and BEP binder; not product evidence')
    original = p.OUT
    attempt = f.load(original / 'runs/case-000/attempts.json')[0]
    xml = Path('runs/case-000') / attempt['directory'] / 'test.xml'
    ledger = next((original / 'runs/case-000' / attempt['directory']).rglob('casecap/go-*.jsonl')).relative_to(original)

    def change_json(path, action):
        value = f.load(path)
        action(value)
        f.save(path, value)

    def negative(title, change, fragment):
        destination = args.out / title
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
    negative('skipped-subcase', lambda out: (out / xml).write_text((out / xml).read_text().replace('name="TestObservation/remote"/>', 'name="TestObservation/remote"><skipped/></testcase>')), 'XML has skipped')
    negative('unknown-subcase', lambda out: (out / xml).write_text((out / xml).read_text().replace('TestObservation/remote', 'TestOther/remote')), 'XML case membership')
    negative('missing-xml', lambda out: (out / xml).unlink(), 'No such file')
    negative('duplicate-command', lambda out: (out / 'commands.jsonl').write_text((out / 'commands.jsonl').read_text() * 2), 'command ledger')
    negative('missing-command', lambda out: (out / 'commands.jsonl').write_text(''), 'command ledger')
    negative('wrong-selector', lambda out: change_json(out / 'runs/case-000/command.json', lambda row: row['argv'].append('--test_arg=-test.run=.*')), 'authorized invocation')
    negative('missing-subcase-parent', lambda out: (out / xml).write_text('<testsuites><testsuite><testcase name="TestObservation/remote"/></testsuite></testsuites>'), 'XML case membership')
    negative('skipped-ledger', lambda out: (out / ledger).write_text((out / ledger).read_text().replace('"pass"', '"skip"')), 'ledger status')
    failed = args.out / 'synthetic-completed-failure'
    shutil.copytree(original, failed)
    proof, evidence = f.modules(failed)
    change_json(failed / 'runs/case-000/command.json', lambda row: row.update(exit_code=3))
    change_json(failed / 'runs/case-000/ci-failed-targets.json', lambda row: row.update(
        exit_code=3, failed_targets=[dict(label=label, kind='test_failure', status='FAILED')]))
    recorder = f.load(failed / 'runs/case-000/ci-failed-targets.json')
    recorder['test_attempts'][0]['status'] = recorder['test_summaries'][0]['status'] = 'FAILED'
    f.save(failed / 'runs/case-000/ci-failed-targets.json', recorder)
    events = f.read_rows(failed / 'runs/case-000/bep.json')
    events[4]['testResult']['status'] = events[5]['testSummary']['overallStatus'] = 'FAILED'
    events[6]['finished'].update(overallSuccess=False, exitCode=dict(code=3, name='TESTS_FAILED'))
    write_rows(failed / 'runs/case-000/bep.json', events)
    changed = f.load(failed / 'runs/case-000/attempts.json')
    changed[0]['result']['status'] = 'FAILED'
    f.save(failed / 'runs/case-000/attempts.json', changed)
    rows = f.read_rows(failed / 'commands.jsonl')
    rows[0]['exit_code'] = 3
    write_rows(failed / 'commands.jsonl', rows)
    (failed / ledger).write_text('{"case":"TestObservation","status":"fail","seconds":0.1}\n')
    (failed / xml).write_text('<testsuites><testsuite tests="2" failures="1"><testcase name="TestObservation"><failure>wrong observed count</failure></testcase><testcase name="TestObservation/remote"/></testsuite></testsuites>\n')
    outcome = f.judge(proof, evidence, 'case-000', name)
    if outcome['qualified'] or outcome['classification'] != 'completed_test_failure':
        raise AssertionError('completed test failure lost its classification: ' + json.dumps(outcome))
    print('PASS synthetic completed assertion failure remains a failure, not missing evidence or a pass')
    for title, change in (
        ('collector-unknown-label', lambda events: events[4]['id']['testResult'].update(label=f.BASE + '_shard_9999')),
        ('collector-duplicate-label', lambda events: events.insert(5, copy.deepcopy(events[4]))),
    ):
        destination = args.out / title
        shutil.copytree(original, destination)
        proof, _ = f.modules(destination)
        events = f.read_rows(destination / 'runs/case-000/bep.json')
        change(events)
        write_rows(destination / 'runs/case-000/bep.json', events)
        try:
            f.collect(proof, 'case-000')
        except ValueError as error:
            if 'collector labels' not in str(error):
                raise
            print('REFUSED ' + title + ': collector labels')
        else:
            raise AssertionError(title + ': accepted')
    try:
        f.required_cases([f.FORBIDDEN])
    except ValueError:
        print('REFUSED unresolved thousand-cycle case before execution')
    else:
        raise AssertionError('unresolved case accepted')
    print('PASS all offline controls; no git, Bazel, Go, Docker, NATS, CI or product command executed')


if __name__ == '__main__':
    main()
