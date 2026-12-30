"""Check that a Bazel event file of package tests holds one passing result for each selected test.

Usage: ci-package-results.py LABELS EVENTS PART

LABELS lists the selected test labels, one a line. EVENTS is the event file of one `bazel test`.
PART names the package worker whose run wrote EVENTS, or is empty for this job's own run. For a
worker's file, the script also checks the tested commit and the run receipt against TESTED_SHA,
GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT. It prints ::error::<reason> and exits 1 at the first fault.

The "Build and test" step of ci.yaml and main-cache.yaml runs this file from the tested checkout,
not from the comparison base at $GITHUB_WORKSPACE, as it ran this code when the code was in the
workflow: a pull request runs its own copy, and the base need not have the file.
"""

import json
import os
import sys
from pathlib import Path

def require(ok, reason):
    if not ok:
        sys.exit(f'::error::{reason}')

def key(identity):
    return json.dumps(identity, sort_keys=True)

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

payloads = {'targetConfigured': 'configured', 'targetCompleted': 'completed',
            'testResult': 'testResult', 'testSummary': 'testSummary'}
labels = Path(sys.argv[1]).read_text().splitlines()
pending = {key({'targetConfigured': {'label': label}}) for label in labels}
require(pending and len(pending) == len(labels), 'Empty or duplicate package selection.')
announced = set()
seen = set()
shards = {}
part = sys.argv[3]
metadata = None
started = finished = last = False
with open(sys.argv[2]) as events:
    for line in events:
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
            commits = {flag for flag in flags if flag.startswith('--build_metadata=COMMIT_SHA=')}
            require(commits == {f"--build_metadata=COMMIT_SHA={os.environ['TESTED_SHA']}"},
                    'Bazel command line and package commit disagree.')
            if any(flag.startswith('--target_pattern_file=') for flag in flags):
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
        if kind not in payloads:
            require(not children and not event.keys() & payloads.values(), f'Unexpected test evidence in {kind}')
            if not started:
                require(isinstance(identity, dict) and isinstance(event.get(kind), dict)
                        and event.keys() <= {'id', 'children', 'lastMessage', kind},
                        f'Malformed Bazel {kind} event before test start.')
            continue

        require(not finished and current in pending, f'Unexpected or duplicate test event: {current}')
        pending.remove(current)
        require(event.keys() & payloads.values() == {payloads[kind]}, f'Wrong payload for {current}')
        expected = sorted(map(key, test_children(kind, identity, event, children)))
        require(sorted(map(key, children)) == expected, f'{identity["label"]}: wrong children of {kind}')
        pending.update(expected)
require(finished and last, 'Incomplete Bazel test event file.')
require(not part or metadata is not None, 'Missing package metadata.')
require(not pending, f'Missing test events: {sorted(pending)}')
require(announced <= seen, f'Missing announced events: {sorted(announced - seen)}')
