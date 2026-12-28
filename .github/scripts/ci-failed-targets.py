#!/usr/bin/env python3
"""Write the diagnostic failed-target record for one Bazel invocation."""

import argparse
from dataclasses import dataclass, field
import json
from pathlib import Path
import re
import xml.etree.ElementTree as ET


TEST_FAILURES = {'FAILED', 'TIMEOUT'}
JUDGED_TESTS = TEST_FAILURES | {'PASSED', 'FLAKY'}
BUILD_STATUS = 'FAILED_TO_BUILD'
RETRY_TAGS = {'flakyFailure', 'flakyError', 'rerunFailure', 'rerunError'}
CASE_TAGS = RETRY_TAGS | {'failure', 'error', 'skipped'}
MAX_XML_BYTES = 16 << 20
# One error that Bazel printed, up to its next line of another kind. The errors left out say only that a command ended.
CONSOLE_ERROR = re.compile(
    r'^ERROR: (?!build interrupted|Build did NOT complete|No test targets were found).*?'
    r'(?=^(?:(?:ERROR|WARNING|INFO|DEBUG|FAILED|Target|Loading|Analyzing)\b|\[[\d,]+ / [\d,]+\])|\Z)', re.M | re.S)
MAX_CONSOLE = 64 << 10
MAX_ERROR = 4000


@dataclass
class Evidence:
    state: str = 'incomplete'
    tests: dict = field(default_factory=dict)
    failures: set = field(default_factory=set)
    unjudged: set = field(default_factory=set)
    attempts: dict = field(default_factory=dict)
    read: bool = False
    error: str = ''
    error_output: str = ''
    error_ended: bool = False

    def printed(self, stderr, stdout):
        # A long error comes in several events. What the failed action wrote to its standard output is apart.
        found = None if self.error_ended else CONSOLE_ERROR.search(self.error + stderr)
        if found:
            self.error = found[0]
            self.error_output += stdout
            self.error_ended = found.end() < len(found.string) or len(self.error) > MAX_CONSOLE

    def first_error(self):
        if not self.error:
            return None
        text = f'{self.error.rstrip()}\n{self.error_output}'.rstrip()
        # Bazel prints the failed command first, which can be long, and the action's own message last.
        return text if len(text) <= MAX_ERROR else f'{text[:MAX_ERROR // 4]}\n[...]\n{text[-MAX_ERROR * 3 // 4:]}'

    def target(self, kind, identity, event):
        label = identity.get('label')
        if not isinstance(label, str) or not label or identity.get('aspect'):
            return
        label = label[2:] if label.startswith('@@//') else label
        target = label, identity.get('configuration', {}).get('id') or ''
        if 'aborted' in event and kind != 'testResult':
            self.unjudged.add((*target, 'ABORTED:' + event['aborted'].get('reason', 'UNKNOWN')))
        elif kind == 'targetCompleted' and 'completed' in event:
            if event['completed'].get('success', False) is False:
                self.failures.add((*target, 'build_failure', BUILD_STATUS))
        elif kind == 'testSummary' and 'testSummary' in event:
            status = event['testSummary'].get('overallStatus') or 'NO_STATUS'
            if status in JUDGED_TESTS:
                self.tests[target] = status
                if status in TEST_FAILURES:
                    self.failures.add((*target, 'test_failure', status))
            elif status == BUILD_STATUS:
                self.failures.add((*target, 'build_failure', status))
            else:
                self.unjudged.add((*target, status))
        elif kind == 'testResult' and 'testResult' in event:
            coordinate = tuple(identity.get(key, 1) for key in ('run', 'shard', 'attempt'))
            if any(type(n) is not int or n < 1 for n in coordinate):
                raise ValueError('invalid test attempt coordinate')
            k = (*target, *coordinate)
            if k in self.attempts:
                raise ValueError('duplicate test attempt')
            self.attempts[k] = event['testResult']


def read_events(path, command, exit_code, head_sha, stopped_at=None):
    """Read the event file of a command that exited, or the first stopped_at bytes of one that was stopped."""
    evidence = Evidence()
    started = finished = last = False
    size = 0
    try:
        with path.open('rb') as source:
            for line in source:
                size += len(line)
                if stopped_at is not None and size > stopped_at:
                    return evidence
                event = json.loads(line)
                if last or not isinstance(event, dict) or not isinstance(event.get('id'), dict):
                    return evidence
                ids = event['id']
                if 'started' in ids:
                    if started or event.get('started', {}).get('command') != command:
                        return Evidence()
                    started = True
                if 'buildMetadata' in ids:
                    commit = event.get('buildMetadata', {}).get('metadata', {}).get('COMMIT_SHA')
                    if commit is not None and commit != head_sha:
                        return Evidence()
                if 'buildFinished' in ids:
                    code = event.get('finished', {}).get('exitCode', {})
                    if finished or not code.get('name') or stopped_at is None and code.get('code', 0) != exit_code:
                        return Evidence()
                    finished = True
                last = event.get('lastMessage') is True
                if not started:
                    continue
                evidence.read = True
                if 'progress' in ids:
                    progress = event.get('progress', {})
                    evidence.printed(progress.get('stderr', ''), progress.get('stdout', ''))
                for kind in ('targetConfigured', 'targetCompleted', 'targetSummary', 'testSummary', 'testResult'):
                    if kind in ids and (command == 'test' or kind.startswith('target')):
                        evidence.target(kind, ids[kind], event)
                        break
    except FileNotFoundError:
        return Evidence(state='missing')
    except (OSError, ValueError, AttributeError, TypeError):
        return evidence
    if started and finished and last and stopped_at is None:
        evidence.state = 'complete'
    return evidence


class ReportTree(ET.TreeBuilder):
    def doctype(self, name, pubid, system):
        raise ValueError('test reports cannot declare a document type')


def case_evidence(path):
    if path is None:
        return 'missing_xml', []
    try:
        with path.open('rb') as source:
            xml = source.read(MAX_XML_BYTES + 1)
        if len(xml) > MAX_XML_BYTES:
            return 'unreadable_xml', []
        root = ET.fromstring(xml, parser=ET.XMLParser(target=ReportTree()))
    except FileNotFoundError:
        return 'missing_xml', []
    except (OSError, ET.ParseError, ValueError, LookupError):
        return 'unreadable_xml', []
    if root.tag not in ('testsuites', 'testsuite'):
        return 'unreadable_xml', []
    count = skipped = 0
    signals = []
    marks = set()
    for case in root.iter('testcase'):
        count += 1
        for tag in sorted({child.tag for child in case} & CASE_TAGS):
            marks.add(tag)
            if tag == 'skipped':
                skipped += 1
            else:
                signal = dict(kind=tag, **{key: case.get(key) for key in ('name', 'classname', 'file', 'line') if key in case.attrib})
                signals.append(signal)
    if not count:
        return 'no_cases', signals
    if marks & RETRY_TAGS:
        return 'framework_retry', signals
    if marks & {'failure', 'error'}:
        return 'case_failure', signals
    if skipped == count:
        return 'all_cases_skipped', signals
    return 'reported_cases', signals


def test_attempts(attempts, xml_index):
    if not attempts:
        return
    files = {}
    bad_index = False
    if xml_index:
        try:
            files = json.loads(xml_index.read_text(encoding='utf-8'))
            if not isinstance(files, dict):
                raise ValueError('XML index is not an object')
        except (OSError, ValueError):
            files, bad_index = {}, True
    root = xml_index.parent.resolve() if xml_index else None
    for (label, configuration, run, shard, attempt), result in sorted(attempts.items()):
        outputs = {item['name']: item['uri'] for item in result.get('testActionOutput', ())
                   if item.get('name') in ('test.log', 'test.xml') and item.get('uri')}
        uri = outputs.get('test.xml')
        xml_path = files.get(uri)
        if xml_path is None:
            state, signals = ('unreadable_xml' if uri and bad_index else 'missing_xml'), []
        else:
            try:
                relative = Path(xml_path)
                path = (root / relative).resolve()
                if relative.is_absolute() or not path.is_relative_to(root):
                    raise ValueError('XML path leaves its report directory')
            except (OSError, ValueError, RuntimeError, TypeError):
                xml_path, state, signals = None, 'unreadable_xml', []
            else:
                state, signals = case_evidence(path)
        yield dict(label=label, configuration=configuration or None, run=run, shard=shard, attempt=attempt,
                   status=result.get('status') or 'NO_STATUS', case_evidence=state, case_signals=signals,
                   cached=bool(result.get('cachedLocally') or result.get('executionInfo', {}).get('cachedRemotely')),
                   outputs=outputs, xml_path=xml_path)


def revision(text):
    if not re.fullmatch('[a-f0-9]{40}', text):
        raise argparse.ArgumentTypeError('expected a full 40-hex commit')
    return text


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bep', type=Path)
    parser.add_argument('output', type=Path)
    parser.add_argument('--command', choices=('build', 'test'))
    parser.add_argument('--termination', required=True, choices=('exited', 'timed_out', 'interrupted', 'not_started'))
    parser.add_argument('--phase', help='name of the command in its CI step, if that is not the command')
    parser.add_argument('--exit-code', type=int)
    parser.add_argument('--stopped-at', type=int, metavar='BYTES',
                        help='size of the event file when the command was stopped; without it no event of a stopped command counts')
    parser.add_argument('--earlier', type=Path, help='record of the build before these tests, whose other failures this record also names')
    parser.add_argument('--head-sha', required=True, type=revision)
    parser.add_argument('--base-sha', type=revision)
    parser.add_argument('--producer', required=True)
    parser.add_argument('--run-id', required=True)
    parser.add_argument('--xml-index', type=Path, help='JSON object mapping BEP XML URIs to paths relative to this index')
    args = parser.parse_args()
    if args.termination == 'exited' and (args.command is None or args.exit_code is None or not 0 <= args.exit_code < 124 or args.exit_code == 8):
        parser.error('exited requires the Bazel command and its non-interrupted exit code')
    if args.termination == 'exited' or args.stopped_at is not None:
        evidence = read_events(args.bep, args.command, args.exit_code, args.head_sha, args.stopped_at)
    else:
        evidence = Evidence(state='incomplete' if args.bep.exists() else 'missing')
    tests = len(evidence.tests)
    if args.command == 'test' and evidence.state != 'complete' and not tests:
        tests = None
    phase = args.phase or args.command
    failed = [dict(label=label, configuration=config or None, kind=kind, status=status, phase=phase)
              for label, config, kind, status in sorted(evidence.failures)]
    error = evidence.first_error()
    first_error = error and dict(phase=phase, text=error)
    if args.earlier:
        earlier = json.loads(args.earlier.read_text(encoding='utf-8'))
        # Bazel gives one target different configurations in a build and in a test.
        named = {(row['label'], row['kind']) for row in failed}
        failed[:0] = [row for row in earlier['failed_targets'] if (row['label'], row['kind']) not in named]
        first_error = earlier['first_error'] or first_error
    record = {
        'version': 1,
        'producer': args.producer,
        'run_id': args.run_id,
        'head_sha': args.head_sha,
        'base_sha': args.base_sha,
        'command': args.command,
        'termination': args.termination,
        'exit_code': args.exit_code,
        'event_file': evidence.state,
        'events_read': evidence.read,
        'tests_judged': tests,
        'test_summaries': [dict(label=label, configuration=config or None, status=status)
                           for (label, config), status in sorted(evidence.tests.items())],
        'failed_targets': failed,
        'first_error': first_error,
        'unjudged_targets': [dict(label=label, configuration=config or None, status=status)
                             for label, config, status in sorted(evidence.unjudged)],
        'test_attempts': list(test_attempts(evidence.attempts, args.xml_index)),
    }
    # A full disk must not cut a record that an earlier call wrote.
    partial = args.output.with_suffix('.part')
    partial.write_text(json.dumps(record, indent=2, sort_keys=True) + '\n', encoding='utf-8')
    partial.replace(args.output)


if __name__ == '__main__':
    main()
