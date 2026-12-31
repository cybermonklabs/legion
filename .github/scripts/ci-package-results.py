"""Check that a Bazel event file of package tests holds one passing result for each selected test.

Usage: ci-package-results.py LABELS EVENTS PART
       ci-package-results.py report RECORDS REPORT

LABELS lists the selected test labels, one a line. EVENTS is the event file of one `bazel test`.
PART names the package worker whose run wrote EVENTS, or is empty for this job's own run. For a
worker's file, the script also checks the tested commit and the run receipt against TESTED_SHA,
GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT. It prints ::error::<reason> and exits 1 at the first fault.

A package worker runs the report form on its records directory RECORDS, which holds the receipt
part.json that `ci-package-parts.py take` wrote and, for a part with tests, the event file bep.json.
It checks bep.json against the receipt's labels and part as above, and makes the directory REPORT
with the receipt and a bep.json that keeps only the events and fields that the check reads (REPORTED):
no command-line event, and of the options only the commit metadata and whether a target file was
given. The ci job checks these reports, not the workers' full records.

The "Build and test" step of ci.yaml and main-cache.yaml runs this file from the tested checkout,
not from the comparison base at $GITHUB_WORKSPACE, as it ran this code when the code was in the
workflow: a pull request runs its own copy, and the base need not have the file. The "Write the
package report" step runs the same copy, so a report keeps what that copy's check reads.
"""

import json
import os
import sys
from pathlib import Path

PAYLOADS = {'targetConfigured': 'configured', 'targetCompleted': 'completed',
            'testResult': 'testResult', 'testSummary': 'testSummary'}
COMMIT_FLAG, PATTERN_FILE_FLAG = '--build_metadata=COMMIT_SHA=', '--target_pattern_file='
REPORTED = {
    'started': ('started', {'command': True, 'startTimeMillis': True}),
    'buildMetadata': ('buildMetadata', {'metadata': {'COMMIT_SHA': True, 'LEGION_PACKAGE_RECEIPT': True}}),
    'optionsParsed': ('optionsParsed', {'cmdLine': lambda flags: [
        flag if flag.startswith(COMMIT_FLAG) else PATTERN_FILE_FLAG
        for flag in flags if flag.startswith((COMMIT_FLAG, PATTERN_FILE_FLAG))]}),
    'pattern': ('expanded', {}),
    'configuration': ('configuration', {}),
    'targetConfigured': ('configured', {'testSize': True}),
    'targetCompleted': ('completed', {'success': True}),
    'testResult': ('testResult', {'status': True, 'cachedLocally': True, 'testAttemptStartMillisEpoch': True,
                                  'executionInfo': {'strategy': True, 'cachedRemotely': True}}),
    'testSummary': ('testSummary', dict.fromkeys(
        ('overallStatus', 'failed', 'runCount', 'attemptCount', 'totalRunCount', 'shardCount'), True)),
    'buildFinished': ('finished', {'overallSuccess': True, 'exitCode': {'name': True, 'code': True}}),
}

def require(ok, reason):
    if not ok:
        sys.exit(f'::error::{reason}')

def key(identity):
    return json.dumps(identity, sort_keys=True)

def kind_of(identity):
    (kind, _), = identity.items()
    return kind

def check(labels, lines, part):
    pending = {key({'targetConfigured': {'label': label}}) for label in labels}
    require(pending and len(pending) == len(labels), 'Empty or duplicate package selection.')
    announced = set()
    seen = set()
    shards = {}
    metadata = None
    started = finished = last = False

    def test_children(kind, identity, event, children):
        label = identity['label']
        if kind == 'targetConfigured':
            require(event['configured'].get('testSize') and len(children) == 1 and 'targetCompleted' in children[0],
                    f'{label}: expected one configured test')
            config = children[0]['targetCompleted'].get('configuration', {}).get('id')
            require(isinstance(config, str) and config, f'{label}: missing configuration')
            announced.add(key({'configuration': {'id': config}}))
            return [{'targetCompleted': {'label': label, 'configuration': {'id': config}}}]
        if kind == 'targetCompleted':
            count = sum('testResult' in child for child in children)
            require(event['completed'].get('success') is True and count, f'{label}: no successful test build')
            shards[label] = count
            return [{'testSummary': identity}] + [
                {'testResult': dict(identity, run=1, shard=shard, attempt=1)} for shard in range(1, count + 1)]
        if kind == 'testResult':
            status = event['testResult'].get('status')
            require(status == 'PASSED', f'{label}: shard {identity["shard"]} reported {status}')
        else:
            summary = event['testSummary']
            status = summary.get('overallStatus')
            require(status == 'PASSED' and not summary.get('failed'), f'{label}: non-passing summary ({status})')
            counts = [summary.get(name) for name in ('runCount', 'attemptCount', 'totalRunCount')]
            count = summary.get('shardCount', 0)
            require(all(type(value) is int for value in [count, *counts]) and count >= 0
                    and counts == [1, 1, shards[label]] and (count or 1) == shards[label],
                    f'{label}: expected one pass per shard, got runs, attempts, total {counts} for {count} shards')
        return []

    for line in lines:
        event = json.loads(line)
        (kind, identity), = event['id'].items()
        if part and kind == 'buildMetadata':
            require(metadata is None and identity == {}, 'Duplicate or malformed package metadata.')
            metadata = event['buildMetadata']['metadata']
            require(metadata.get('COMMIT_SHA') == os.environ['TESTED_SHA'], 'Package tests ran on a different commit.')
            receipt = f"{os.environ['GITHUB_RUN_ID']}:{os.environ['GITHUB_RUN_ATTEMPT']}:{part}"
            require(metadata.get('LEGION_PACKAGE_RECEIPT') == receipt, 'Wrong package job, run or attempt.')
        require(not last and 'aborted' not in event, 'Aborted or concatenated Bazel test event file.')
        last = event.get('lastMessage') is True
        if kind == 'started':
            require(not started and event['started']['command'] == 'test', 'Expected one Bazel test command.')
            start_ms = event['started'].get('startTimeMillis')
            started = True
        require(started or kind in ('progress', 'fetch'), 'Missing Bazel test start.')
        if part and kind == 'optionsParsed':
            flags = event['optionsParsed']['cmdLine']
            commits = {flag for flag in flags if flag.startswith(COMMIT_FLAG)}
            require(commits == {f"{COMMIT_FLAG}{os.environ['TESTED_SHA']}"},
                    'Bazel command line and package commit disagree.')
            if any(flag.startswith(PATTERN_FILE_FLAG) for flag in flags):
                require(key({'pattern': {'pattern': labels}}) in announced,
                        'Bazel did not announce the selected package tests.')
        if part and kind == 'testResult':
            result = event['testResult']
            execution = result.get('executionInfo', {})
            if (execution.get('strategy') == 'linux-sandbox' and not result.get('cachedLocally')
                    and not execution.get('cachedRemotely')):
                require(int(result['testAttemptStartMillisEpoch']) >= int(start_ms),
                        f'{identity["label"]}: uncached local test predates this Bazel command.')
        if kind == 'buildFinished':
            exit_code = event['finished']['exitCode']
            require(not finished and event['finished'].get('overallSuccess') is True
                    and exit_code.get('name') == 'SUCCESS' and exit_code.get('code', 0) == 0,
                    'Expected one successful Bazel finish.')
            finished = True
        current = key(event['id'])
        if kind == 'configuration':
            require('configuration' in event and current not in seen, 'Invalid or duplicate configuration.')
        seen.add(current)
        announced.update(map(key, event.get('children', [])))
        children = [child for child in event.get('children', [])
                    if 'targetCompleted' in child or 'testResult' in child or 'testSummary' in child]
        if kind not in PAYLOADS:
            require(not children and not event.keys() & PAYLOADS.values(), f'Unexpected test evidence in {kind}')
            if not started:
                require(isinstance(identity, dict) and isinstance(event.get(kind), dict)
                        and event.keys() <= {'id', 'children', 'lastMessage', kind},
                        f'Malformed Bazel {kind} event before test start.')
            continue

        require(not finished and current in pending, f'Unexpected or duplicate test event: {current}')
        pending.remove(current)
        require(event.keys() & PAYLOADS.values() == {PAYLOADS[kind]}, f'Wrong payload for {current}')
        expected = sorted(map(key, test_children(kind, identity, event, children)))
        require(sorted(map(key, children)) == expected, f'{identity["label"]}: wrong children of {kind}')
        pending.update(expected)
    require(finished and last, 'Incomplete Bazel test event file.')
    require(not part or metadata is not None, 'Missing package metadata.')
    require(not pending, f'Missing test events: {sorted(pending)}')
    require(announced <= seen, f'Missing announced events: {sorted(announced - seen)}')

def kept(value, fields):
    if fields is True:
        return value
    if callable(fields):
        return fields(value)
    if not isinstance(value, dict):
        return {}
    return {name: kept(value[name], inner) for name, inner in fields.items() if name in value}

def reduce(lines):
    """The lines of a checked event file's REPORTED events, each with the fields that check reads and
    the children of REPORTED kinds. The last of them ends the file in place of the file's last event."""
    report = None
    ended = False
    for line in lines:
        event = json.loads(line)
        ended = event.get('lastMessage') is True
        kind = kind_of(event['id'])
        if kind not in REPORTED:
            continue
        if report is not None:
            yield json.dumps(report) + '\n'
        name, fields = REPORTED[kind]
        report = {'id': event['id']}
        children = [child for child in event.get('children', []) if kind_of(child) in REPORTED]
        if children:
            report['children'] = children
        if name in event:
            report[name] = kept(event[name], fields)
    if report is not None:
        if ended:
            report['lastMessage'] = True
        yield json.dumps(report) + '\n'

def read_lines(path):
    with open(path) as events:
        yield from events

def report(records, destination):
    taken = json.loads((records / 'part.json').read_bytes())
    labels, part = taken['labels'], taken['part']
    reduced = []
    if labels:
        events = list(read_lines(records / 'bep.json'))
        check(labels, events, part)
        reduced = list(reduce(events))
        check(labels, reduced, part)
    receipt = json.dumps(taken) + '\n'
    require(not any('--client_env' in line for line in [receipt, *reduced]),
            'The package report would hold --client_env text.')
    destination.mkdir()
    if reduced:
        (destination / 'bep.json').write_text(''.join(reduced))
    (destination / 'part.json').write_text(receipt)

def main():
    if sys.argv[1:2] == ['report']:
        records, destination = sys.argv[2:]
        report(Path(records), Path(destination))
        return
    labels, events, part = sys.argv[1:]
    check(Path(labels).read_text().splitlines(), read_lines(events), part)

if __name__ == '__main__':
    main()
