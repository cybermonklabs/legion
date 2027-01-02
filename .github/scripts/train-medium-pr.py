#!/usr/bin/env python3
"""Run on approval in a clean, detached build checkout at MAIN_BASE, with HEAD staged.

Usage: python3 -I .github/scripts/train-medium-pr.py PR HEAD MAIN_BASE
Standard output is one JSON record. Exit 0 means PASS, 1 means BLOCK, and 2 means
UNKNOWN. Only BLOCK stops the squash; UNKNOWN is not a block. A label that fails on
the squash is never PASS, because a failure that main already has can hide a test
that the pull request changed. It is BLOCK when main passed every selected label that
it has and one of its failing tests passed there, and UNKNOWN otherwise. A label that
main does not have (the range added or renamed it) has no result on main: it is BLOCK
when it fails on the squash and PASS when it passes. Use a record only for its exact
head and main base. A missing record (for example if the build job stops) is UNKNOWN.
"""

import argparse
from collections import defaultdict
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from typing import NamedTuple
from urllib.parse import unquote, urlsplit
from uuid import uuid4
from xml.etree import ElementTree as ET


SHA = re.compile(r'[0-9a-f]{40}')
LABEL = re.compile(r'//[^:\s]*:[^:\s]+')
GO_CASE = re.compile(r'(?:Test\w+|Fuzz\w+|Example\w*)(?:/[^\n]+)?')
RUNNER = Path(__file__).absolute().with_name('train-medium.sh')
EXIT = {'PASS': 0, 'BLOCK': 1, 'UNKNOWN': 2}
CLEAN_SECONDS = 1800
CASE_OUTCOMES = {'failure', 'error', 'skipped'}
UNCERTAIN_OUTCOMES = {'flakyFailure', 'flakyError', 'rerunFailure', 'rerunError'}
CASE_ATTRIBUTES = {'name', 'classname', 'time', 'assertions', 'file', 'line', 'timestamp', 'id', 'package'}
REPORT_CHILDREN = {
    'testsuites': {'testsuite', 'properties', 'system-out', 'system-err'},
    'testsuite': {'testsuite', 'testcase', 'properties', 'system-out', 'system-err'},
    'testcase': CASE_OUTCOMES | UNCERTAIN_OUTCOMES | {'properties', 'system-out', 'system-err'},
    'properties': {'property'},
}
INVALID_EVIDENCE = (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError, ET.ParseError)
# The event kinds of Bazel 8.9.0: the JSON names of the `oneof id` fields of BuildEventId in build_event_stream.proto.
BAZEL_EVENT_KINDS = frozenset({
    'unknown', 'progress', 'started', 'unstructuredCommandLine', 'structuredCommandLine', 'workspaceStatus',
    'optionsParsed', 'fetch', 'configuration', 'targetConfigured', 'pattern', 'patternSkipped', 'namedSet',
    'targetCompleted', 'actionCompleted', 'unconfiguredLabel', 'configuredLabel', 'testResult', 'testProgress',
    'testSummary', 'targetSummary', 'buildFinished', 'buildToolLogs', 'buildMetrics', 'workspace', 'buildMetadata',
    'convenienceSymlinksIdentified', 'execRequest',
})


def git(*args, env=None):
    return subprocess.check_output(['git', *args], env=env, text=True, timeout=90).strip()


def squash(head, base):
    tree = git('merge-tree', '--write-tree', '--no-messages', base, head)
    timestamp = git('show', '-s', '--format=%ct', base)
    identity = dict(GIT_AUTHOR_NAME='TRAIN', GIT_COMMITTER_NAME='TRAIN',
                    GIT_AUTHOR_EMAIL='train@invalid', GIT_COMMITTER_EMAIL='train@invalid',
                    GIT_AUTHOR_DATE=f'@{timestamp} +0000', GIT_COMMITTER_DATE=f'@{timestamp} +0000')
    return git('commit-tree', '--no-gpg-sign', tree, '-p', base, '-m', f'Squash {head} into {base}',
               env=os.environ | identity)


class BazelRun:
    def __init__(self, runner, base, mode, output, args, *, cwd=None):
        self.output = output
        self.invocation = str(uuid4())
        self.files = set()
        output.mkdir()
        self.started = time.time_ns()
        env = os.environ | {'TRAIN_MEDIUM_INVOCATION': self.invocation}
        self.code = subprocess.run([runner, base, mode, output, *args], cwd=cwd, env=env,
                                   stdout=sys.stderr).returncode
        self.finished = time.time_ns()

    def attempt_start(self, result):
        value = result['testAttemptStartMillisEpoch']
        if isinstance(value, str) and re.fullmatch(r'[0-9]{1,19}', value):
            value = int(value)
        if type(value) is not int or not self.started // 1_000_000 <= value <= self.finished // 1_000_000:
            raise ValueError('Bazel attempt timestamp is outside the invocation')
        return value * 1_000_000

    def report(self, label, result, shard, shards, name):
        item, = (item for item in result.get('testActionOutput', ()) if item['name'] == name)
        uri = urlsplit(item['uri'])
        path = Path(unquote(uri.path))
        logs = Path((self.output / 'testlogs-path').read_text().strip())
        package, target = label[2:].split(':')
        expected = logs / package / target
        if shards > 1:
            expected /= f'shard_{shard}_of_{shards}'
        if (uri.scheme != 'file' or uri.netloc or uri.query or uri.fragment or not logs.is_absolute()
                or path != expected / name or path.resolve(strict=True) != path or not path.is_relative_to(logs)):
            raise ValueError(f'Bazel did not provide the expected {name} for {label} shard {shard}')
        started = max(self.started, self.attempt_start(result))
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), 'rb') as stream:
            info = os.fstat(stream.fileno())
            inode = info.st_dev, info.st_ino
            if not stat.S_ISREG(info.st_mode) or info.st_mtime_ns < started or inode in self.files:
                raise ValueError(f'Bazel report for {label} shard {shard} is stale or reused')
            self.files.add(inode)
            return stream.read()


class Case(NamedTuple):
    scopes: tuple[str, ...]
    classname: str
    name: str

    def display(self, is_go):
        if is_go:
            return self.name
        parts = (*self.scopes, self.classname, self.name)
        return ' > '.join(part.replace('\\', '\\\\').replace('>', '\\>') for part in parts)


def cases_from_xml(data):
    root = ET.fromstring(data)
    for element in root.iter():
        allowed = REPORT_CHILDREN.get(element.tag, ())
        if any(child.tag not in allowed for child in element):
            raise ValueError(f'test.xml has unsupported elements under {element.tag}')
        if element.tag in REPORT_CHILDREN and (
                (element.text or '').strip() or any((child.tail or '').strip() for child in element)):
            raise ValueError(f'test.xml has unexpected text under {element.tag}')

    entries = list(root.iter('testcase'))
    if root.tag == 'testsuites' and not root.attrib and not len(root):
        return True, {}
    if root.tag not in ('testsuite', 'testsuites') or not entries:
        return None, {}
    if len(entries) == 1 and (entries[0].get('duration') is not None or root.get('name') == 'command'):
        return None, {}
    is_go = root.tag == 'testsuites' and not root.attrib and all(
        GO_CASE.fullmatch(case.get('name', '')) for case in entries)
    cases = defaultdict(set)
    pending = [(root, ())]
    while pending:
        element, scopes = pending.pop()
        if element.tag == 'testcase':
            name = element.attrib['name']
            if not name:
                raise ValueError('test.xml has an unnamed case')
            if element.attrib.keys() - CASE_ATTRIBUTES:
                raise ValueError(f'test.xml has unsupported attributes for {name!r}')
            key = Case(scopes, element.get('classname', ''), name)
            if key in cases:
                raise ValueError(f'test.xml repeats case {key!r}')
            result_tags = {child.tag for child in element}
            if len(result_tags & CASE_OUTCOMES) > 1:
                raise ValueError(f'test.xml gives conflicting outcomes for {key!r}')
            if result_tags & UNCERTAIN_OUTCOMES:
                cases[key].add('UNKNOWN')
            elif 'skipped' in result_tags:
                cases[key].add('SKIPPED')
            else:
                cases[key].add('FAILED' if result_tags & {'failure', 'error'} else 'PASSED')
            continue
        if element.tag == 'testsuite':
            scopes = (*scopes, element.get('name', ''))
        pending.extend((child, scopes) for child in reversed(element) if child.tag in ('testsuite', 'testcase'))

    if len(cases) != len(entries):
        raise ValueError('test.xml contains a testcase outside its supported structure')
    for suite in root.iter():
        if suite.tag not in ('testsuite', 'testsuites'):
            continue
        fields = [(name, tag) for name, tag in (('tests', None), ('failures', 'failure'),
                                                ('errors', 'error'), ('skipped', 'skipped'))
                  if name in suite.attrib]
        if not fields:
            continue
        suite_cases = list(suite.iter('testcase'))
        for name, tag in fields:
            count = len(suite_cases) if tag is None else sum(case.find(tag) is not None for case in suite_cases)
            if int(suite.attrib[name]) != count:
                raise ValueError(f'test.xml declares a {name} count that does not match its cases')
    return is_go, cases


def unique_json_object(pairs):
    values = dict(pairs)
    if len(values) != len(pairs):
        raise ValueError('Bazel event contains duplicate JSON keys')
    return values


def valid_event_id(kind, identity):
    if kind not in ('targetCompleted', 'testSummary', 'testResult'):
        return identity == {}
    keys = {'label', 'configuration'} | ({'run', 'shard', 'attempt'} if kind == 'testResult' else set())
    configuration = identity.get('configuration')
    return (set(identity) == keys and type(identity['label']) is str and type(configuration) is dict
            and set(configuration) == {'id'} and type(configuration['id']) is str)


def valid_event_ids(ids):
    """Whether a Build Event Protocol event ID names one Bazel 8 event kind, whose value is an object."""
    return (type(ids) is dict and len(ids) == 1 and ids.keys() <= BAZEL_EVENT_KINDS
            and all(type(value) is dict for value in ids.values()))


def valid_completion(payload):
    """Whether a targetCompleted payload has exactly the shape Bazel 8 writes for a test target that it built."""
    groups, tags = payload.get('outputGroup', []), payload.get('tag', [])
    timeout, seconds = payload.get('testTimeout', '0s'), payload.get('testTimeoutSeconds', '0')
    return (payload.keys() <= {'success', 'outputGroup', 'tag', 'testTimeout', 'testTimeoutSeconds'}
            and payload.get('success') is True
            and type(tags) is list and all(type(tag) is str for tag in tags)
            and type(groups) is list and all(
                type(group) is dict and group.keys() <= {'name', 'fileSets'} and type(group.get('name')) is str
                and type(group.get('fileSets', [])) is list
                and all(type(file_set) is dict and file_set.keys() == {'id'} and type(file_set['id']) is str
                        for file_set in group.get('fileSets', []))
                for group in groups)
            and type(timeout) is str and re.fullmatch('[0-9]+(\\.[0-9]+)?s', timeout) is not None
            and type(seconds) is str and re.fullmatch('[0-9]+', seconds) is not None)


def read_run(run, commit, labels):
    code = run.code
    if code not in (0, 3):
        raise ValueError(f'Bazel did not complete a test run (exit {code})')
    exit_name = 'SUCCESS' if code == 0 else 'TESTS_FAILED'
    summaries, attempts, completions = defaultdict(list), defaultdict(list), defaultdict(list)
    starts, commits, exits, last = [], [], [], False
    announced, emitted = set(), set()
    payload_names = {'started': 'started', 'buildMetadata': 'buildMetadata', 'buildFinished': 'finished',
                     'targetCompleted': 'completed', 'testSummary': 'testSummary', 'testResult': 'testResult'}
    with (run.output / 'bep.json').open() as stream:
        for line in stream:
            if last:
                raise ValueError('Bazel wrote events after its last event')
            event = json.loads(line, object_pairs_hook=unique_json_object)
            ids = event['id']
            if not valid_event_ids(ids):
                raise ValueError('Bazel wrote an event ID that does not name one event kind')
            last = event.get('lastMessage') is True
            emitted.add(json.dumps(ids, sort_keys=True))
            children = event.get('children', [])
            if type(children) is not list or not all(valid_event_ids(child) for child in children):
                raise ValueError('Bazel event children are not a list of event identities')
            announced.update(json.dumps(child, sort_keys=True) for child in children)
            if 'targetCompleted' in ids and 'aborted' in event:
                raise ValueError('Bazel aborted a selected target')
            tracked = payload_names.keys() & ids.keys()
            if not tracked:
                continue
            kind, = tracked
            payload_name = payload_names[kind]
            if len(ids) != 1 or set(event) - {'id', 'children', 'lastMessage'} != {payload_name}:
                raise ValueError(f'Bazel {kind} event lacks completed, unambiguous evidence')
            identity, payload = ids[kind], event[payload_name]
            if not valid_event_id(kind, identity):
                raise ValueError(f'Bazel {kind} event has an unsupported identity')
            if kind == 'started':
                starts.append((payload['uuid'], payload['command']))
            elif kind == 'buildMetadata':
                commits.append(payload['metadata'].get('COMMIT_SHA'))
            elif kind == 'buildFinished':
                exit_code = payload['exitCode']
                reported_code = exit_code.get('code', 0)
                if type(reported_code) is not int or exit_code.get('name', exit_name) != exit_name:
                    raise ValueError('Bazel build exit fields contradict the process exit')
                exits.append(reported_code)
            elif kind == 'testSummary':
                summaries[identity['label']].append((identity['configuration'], payload))
            elif kind == 'testResult':
                attempts[identity['label']].append((identity, payload))
            elif type(payload) is not dict:
                raise ValueError('Bazel targetCompleted event has no completion record')
            elif not valid_completion(payload):
                raise ValueError('Bazel targetCompleted event is not a successful completion in the supported shape')
            else:
                completions[identity['label']].append(identity['configuration'])
    if announced - emitted:
        raise ValueError('Bazel announced an event that it did not write')
    if not last or starts != [(run.invocation, 'test')] or commits != [commit] or exits != [code]:
        raise ValueError('Bazel event stream is incomplete or belongs to another invocation, revision or exit')
    if (summaries.keys() | attempts.keys()) - set(labels):
        raise ValueError('Bazel emitted test events for an unselected label')
    for label, rows in summaries.items():
        if completions.get(label, []) != [configuration for configuration, _ in rows]:
            raise ValueError(f'Bazel did not report one successful completion of {label}')
    statuses = {summary['overallStatus'] for rows in summaries.values() for _, summary in rows}
    if (code == 0 and statuses - {'PASSED'}) or (code == 3 and statuses <= {'PASSED'}):
        raise ValueError('Bazel exit contradicts the test summaries')
    return summaries, attempts


def label_attempts(run, label, summaries, attempts):
    (configuration, summary), = summaries[label]
    status = summary['overallStatus']
    shard_count = summary.get('shardCount', 0)
    if type(shard_count) is not int or shard_count < 0:
        raise ValueError('Bazel summary has an invalid shard count')
    shards = shard_count or 1
    if any(type(count) is not int or count != 1
           for count in (summary.get('runCount', 1), summary.get('attemptCount', 1))):
        raise ValueError('Bazel summary does not describe the one run and one attempt the runner requests')
    total = summary['totalRunCount']
    cached = summary.get('totalNumCached', 0)
    failed_logs = summary.get('failed', [])
    if (status not in ('PASSED', 'FAILED') or type(total) is not int or total != shards
            or type(cached) is not int or cached or type(failed_logs) is not list
            or status == 'PASSED' and failed_logs):
        raise ValueError(f'Bazel summary is {status} or did not describe one fresh run of every shard')
    results = []
    seen = set()
    for identity, result in attempts[label]:
        shard = identity['shard']
        execution = result.get('executionInfo', {})
        outputs = result.get('testActionOutput', [])
        if (identity['configuration'] != configuration
                or type(identity['run']) is not int or identity['run'] != 1
                or type(identity['attempt']) is not int or identity['attempt'] != 1
                or type(shard) is not int or not 1 <= shard <= shards
                or shard in seen or result['status'] not in ('PASSED', 'FAILED')
                or result.get('cachedLocally', False) is not False or type(execution) is not dict
                or execution.get('cachedRemotely', False) is not False
                or type(outputs) is not list
                or any(type(item) is not dict or item.keys() != {'name', 'uri'} or type(item['name']) is not str
                       or type(item['uri']) is not str for item in outputs)):
            raise ValueError('Bazel did not give one fresh verdict for each shard')
        run.attempt_start(result)
        seen.add(shard)
        results.append((shard, result))
    if len(seen) != shards or (status == 'FAILED') != any(r['status'] == 'FAILED' for _, r in results):
        raise ValueError('Bazel test results do not account for the summary')
    return status, shards, results


def reported_cases(run, label, shards, attempts):
    observed = defaultdict(set)
    kinds = set()
    for shard, result in attempts:
        is_go, cases = cases_from_xml(run.report(label, result, shard, shards, 'test.xml'))
        if not cases:
            raise ValueError('the test report has no executed or skipped cases')
        if (result['status'] == 'FAILED') != any('FAILED' in statuses for statuses in cases.values()):
            raise ValueError('the test report does not name the failed cases')
        kinds.add(is_go)
        for case, statuses in cases.items():
            observed[case].update(statuses)
    if len(kinds) > 1 or any(len(statuses) != 1 or 'UNKNOWN' in statuses for statuses in observed.values()):
        raise ValueError('the test reports disagree on case results')
    return True in kinds, {case: next(iter(statuses)) for case, statuses in observed.items()}


def read_labels(output):
    labels = output.read_text().splitlines()
    if any(not LABEL.fullmatch(label) for label in labels) or len(labels) != len(set(labels)):
        raise ValueError('selection did not give a unique list of Bazel labels')
    return labels


def require_clean_checkout(commit, checkout='.'):
    location = ('-C', str(checkout))
    if git(*location, 'status', '--porcelain') or git(*location, 'rev-parse', 'HEAD') != commit:
        raise ValueError(f'expected a clean build checkout at {commit}')


def compare_main(runner, base, work, labels, pending):
    if not pending:
        return
    output = work / 'main'
    try:
        require_clean_checkout(base)
        # A range can add or rename a test target, and Bazel refuses a whole test run that names a target main does
        # not have. So the runner asks Bazel at main which selected labels main has, and replays only those; it fails,
        # and so gives no comparison, when Bazel cannot say.
        run = BazelRun(runner, base, '--replay', output, labels)
        require_clean_checkout(base)
        if run.code not in (0, 3):
            raise ValueError(f'Bazel did not complete a test run (exit {run.code})')
        held = read_labels(output / 'labels')
        kept = set(held)
        if held != [label for label in labels if label in kept]:
            raise ValueError('the main replay ran a label that was not selected')
        if held:
            summaries, attempts = read_run(run, base, held)
        elif run.code:
            raise ValueError('the main replay ran no label, but did not exit 0')
        main = {label: label_attempts(run, label, summaries, attempts) for label in held}
    except INVALID_EVIDENCE as error:
        for _, row, *_ in pending:
            row.update(reason=f'cannot compare with main: {error}')
        return
    # A pull request can move a failure that main already has to a name that passed on main: Go numbers some
    # subtests by position, and some tests deal one table of rows to several top-level tests and labels. So a
    # failing case is new only when main passed every selected label that it has.
    main_red = any(status == 'FAILED' for status, _, _ in main.values())

    for label, row, is_go, failures in pending:
        if label not in main:
            # The range added or renamed this label, so main has no result for it, and its failures are the range's
            # own, also where main failed a selected label: main cannot show that a failure the range moved into a
            # new label is one that main already has.
            row.update(verdict='BLOCK', unjudged_on_main=[],
                       reason="main does not have this label, so its failing tests are the range's own")
            continue
        _, shards, results = main[label]
        try:
            go_report, cases = reported_cases(run, label, shards, results)
            if is_go and not go_report:
                raise ValueError('the Go test did not give a Go case report on main')
        except INVALID_EVIDENCE as error:
            row.update(reason=f'cannot compare with main: {error}')
            continue
        known, new, moved, missing = [], [], [], []
        for case in failures:
            status = cases.get(case)
            if status == 'PASSED':
                (moved if main_red else new).append(case.display(is_go))
            else:
                (known if status == 'FAILED' else missing).append(case.display(is_go))
        row['also_failing_on_main'] = known
        row['passing_on_main'] = new
        row['unjudged_on_main'] = moved + missing
        if new:
            row.update(verdict='BLOCK', reason='a failing test passed on main, which passed every selected label that '
                                               'it has')
        elif moved:
            row.update(reason='a failing test passed on main, but main failed a selected label, so a failure it '
                              'already has may have moved to that name')
        elif missing:
            row.update(reason='main did not give a verdict for every failing test')
        else:
            row.update(reason='every failing test also failed on main, and a failure that main already has can '
                              'hide a test that the pull request changed, so the label cannot pass')


def squash_output_base(bazel, checkout):
    """Return the real path of the output base that Bazel names for the checkout, or None if Bazel cannot say."""
    try:
        info = subprocess.run([bazel, 'info', 'output_base'], cwd=checkout, stdout=subprocess.PIPE,
                              timeout=CLEAN_SECONDS)
    except (OSError, subprocess.SubprocessError) as error:
        print(f'Bazel cannot name the squash output base: {error}', file=sys.stderr)
        return None
    named = os.fsdecode(info.stdout.removesuffix(b'\n'))
    if info.returncode or not os.path.isabs(named) or not os.path.isdir(named):
        print(f'Bazel cannot name the squash output base (exit {info.returncode}, {named!r})', file=sys.stderr)
        return None
    return Path(os.path.realpath(named))


def drop_output_base(output, checkout):
    """Delete the squash's Bazel output base, so the main replay, which builds in a new one, has its disk."""
    bazel = str(output / 'bazel')
    base = squash_output_base(bazel, checkout)
    try:
        code = subprocess.run([bazel, 'clean', '--expunge'], cwd=checkout, stdout=sys.stderr,
                              timeout=CLEAN_SECONDS).returncode
        failure = code and f'exit {code}'
    except (OSError, subprocess.SubprocessError) as error:
        failure = str(error)
    if not failure:
        return
    if base is None:
        print(f'Bazel could not delete the squash output base ({failure}); the main replay builds beside it',
              file=sys.stderr)
        return
    print(f'Bazel could not delete the squash output base ({failure}); deleting {base}', file=sys.stderr)
    try:
        subprocess.run(['chmod', '-R', 'u+w', str(base)], stdout=sys.stderr, timeout=CLEAN_SECONDS)
        shutil.rmtree(base)
    except (OSError, subprocess.SubprocessError) as error:
        print(f'Cannot delete the squash output base ({error}); the main replay builds beside it', file=sys.stderr)


def examine(record, work):
    base, head = record['main_base'], record['head']
    require_clean_checkout(base)
    branch = subprocess.run(['git', 'symbolic-ref', '-q', 'HEAD'], capture_output=True)
    if branch.returncode != 1:
        raise ValueError('expected a detached build checkout')
    record['squash_commit'] = squash(head, base)
    runner = work / RUNNER.name
    shutil.copy2(RUNNER, runner)
    checkout = work / 'squash-source'
    git('worktree', 'add', '--quiet', '--detach', str(checkout), record['squash_commit'])
    try:
        output = work / 'squash'
        run = BazelRun(runner, base, '--record', output, (), cwd=checkout)
        labels = record['selected_labels'] = read_labels(output / 'labels')
        record['unsupported_labels'] = (output / 'skipped').read_text().splitlines()
        if not labels:
            return 'UNKNOWN', 'the selector returned no runnable medium labels'
        rows = record['labels'] = [dict(label=label, verdict='UNKNOWN', reason='no verdict', failing_tests=[],
                                         also_failing_on_main=[], passing_on_main=[], unjudged_on_main=[])
                                    for label in labels]
        try:
            require_clean_checkout(record['squash_commit'], checkout)
            go_labels = set(read_labels(output / 'go-labels'))
            if go_labels - set(labels):
                raise ValueError('Bazel emitted Go metadata for an unselected label')
            summaries, attempts = read_run(run, record['squash_commit'], labels)
        except INVALID_EVIDENCE as error:
            for row in rows:
                row.update(reason=str(error))
            raise
        pending = []
        for row in rows:
            label = row['label']
            try:
                status, shards, results = label_attempts(run, label, summaries, attempts)
                if status == 'PASSED':
                    row.update(verdict='PASS', reason='Bazel reported a pass on the squash')
                    continue
                is_go = label in go_labels
                go_report, cases = reported_cases(run, label, shards, results)
                if is_go and not go_report:
                    raise ValueError('the Go test did not give a Go case report')
                failed = sorted((case for case, status in cases.items() if status == 'FAILED'),
                                key=lambda case: case.display(is_go))
                names = [case.display(is_go) for case in failed]
                row['failing_tests'] = names
                row['unjudged_on_main'] = names
                pending.append((label, row, is_go, failed))
            except INVALID_EVIDENCE as error:
                row.update(reason=f'cannot read the squash test verdict: {error}')
        if pending:
            drop_output_base(output, checkout)
    finally:
        git('worktree', 'remove', '--force', str(checkout))

    compare_main(runner, base, work, labels, pending)
    verdicts = {row['verdict'] for row in rows}
    if 'BLOCK' in verdicts:
        return 'BLOCK', 'at least one failing test passed on main, or is in a label that main does not have'
    if 'UNKNOWN' in verdicts:
        return 'UNKNOWN', 'at least one selected label failed with no test that passed on main, or has no verdict'
    return 'PASS', 'every selected label passed on the squash'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('pr', type=int)
    parser.add_argument('head')
    parser.add_argument('main_base')
    args = parser.parse_args()
    record = dict(pr=args.pr, head=args.head, main_base=args.main_base, squash_commit=None,
                  selected_labels=[], unsupported_labels=[], labels=[])
    try:
        if args.pr < 1 or not all(SHA.fullmatch(commit) for commit in (args.head, args.main_base)):
            raise ValueError('expected a positive pull request number and full head and main commit IDs')
        with tempfile.TemporaryDirectory(prefix='train-medium-pr.', dir=os.environ.get('RUNNER_TEMP')) as temp:
            verdict, reason = examine(record, Path(temp))
    except (*INVALID_EVIDENCE, subprocess.SubprocessError) as error:
        verdict, reason = 'UNKNOWN', str(error)
    print(json.dumps(record | dict(verdict=verdict, reason=reason), sort_keys=True))
    return EXIT[verdict]


if __name__ == '__main__':
    sys.exit(main())
