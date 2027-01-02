import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name('train-medium-pr.py').resolve()
LABEL = '//pkg:go_test_shard_2'
CASE = 'TestChanged/first'
NEW_LABELS = ['//pkg:go_test_shard_3', '//added:go_test']
RUNNER = '''#!/usr/bin/env python3
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time
from xml.etree import ElementTree as ET

def write_report(path, text):
    path.write_text(text)
    written = time.time_ns()
    os.utime(path, ns=(written, written))


base, mode, output, *args = sys.argv[1:]
output = Path(output)
head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
replay = mode == '--replay'
variant = os.environ['FIXTURE']
tagged_go = variant not in ('wrong-class', 'untagged-junit', 'untagged-regression', 'untagged-renumbered')
calls = Path(os.environ['RUNNER_TEMP'], 'bazel-calls')
squash_paths = output.parent / 'squash/fixture-paths'
present = ({name: os.path.lexists(path) for name, path in json.loads(squash_paths.read_text()).items()}
           if replay else {})
with calls.open('a') as log:
    log.write(json.dumps(['runner', mode, os.getcwd(), present]) + chr(10))
workspace = hashlib.md5(os.getcwd().encode()).hexdigest()
output_base = (output / ('real' if variant == 'expunge-fails-linked' else 'user-root')
               / (workspace + ' ' if variant == 'expunge-fails-spaced' else workspace))
named_base = output / 'link' / workspace if variant == 'expunge-fails-linked' else output_base
logs_base = output / 'elsewhere' / workspace if variant == 'expunge-fails-elsewhere' else output_base
paths = dict(base=output_base, keep=output_base.parent / 'keep')
for path in (output_base, paths['keep'], logs_base):
    path.mkdir(parents=True, exist_ok=True)
if variant == 'expunge-fails-linked':
    paths['link'] = named_base.parent
    named_base.parent.symlink_to(output_base.parent)
if variant == 'expunge-fails-elsewhere':
    paths['elsewhere'] = logs_base
if variant == 'expunge-fails-spaced':
    paths['trimmed'] = output_base.with_name(workspace)
    paths['trimmed'].mkdir()
(output / 'fixture-paths').write_text(json.dumps({name: str(path) for name, path in paths.items()}))
fake_bazel = output / 'bazel'
fake_bazel.write_text(chr(10).join([
    '#!/usr/bin/env python3',
    'import json, os, shutil, sys, time',
    f'with open({str(calls)!r}, "a") as log:',
    '    log.write(json.dumps(["bazel", os.getcwd(), *sys.argv[1:]]) + chr(10))',
    'variant = os.environ["FIXTURE"]',
    'if sys.argv[1:] == ["info", "output_base"]:',
    f'    print({str(named_base)!r})',
    '    sys.exit(variant == "info-fails")',
    'if variant == "expunge-hangs":',
    '    time.sleep(60)',
    'if variant.startswith(("expunge-fails", "info-fails")):',
    '    sys.exit(1)',
    f'shutil.rmtree({str(output_base)!r})',
]) + chr(10))
fake_bazel.chmod(0o644 if variant == 'expunge-cannot-start' else 0o755)
new_labels = ['//pkg:go_test_shard_3', '//added:go_test']
new_variant = variant in ('new-label-fails', 'new-label-passes', 'new-labels-only', 'empty-replay-fails')
only_new = variant in ('new-labels-only', 'empty-replay-fails')
if replay:
    assert head == base, (head, base)
    if new_variant:
        assert args == ['//pkg:go_test_shard_2'] * (not only_new) + new_labels, args
    elif variant not in ('isolation-failure', 'unrelated-replay-label', 'dealt-rows'):
        assert args == ['//pkg:go_test_shard_2'], args
    if variant == 'main-query-fails':
        sys.exit(7)
    label = ('//pkg:unrelated' if variant == 'unrelated-replay-label'
             else '//pkg:go_test_shard_2' if new_variant else args[-1])
else:
    assert subprocess.check_output(['git', 'show', '-s', '--format=%P', head], text=True).strip() == base
    assert Path('head.txt').read_text() == 'change'
    label = '//pkg:go_test_shard_2'
    if variant == 'dirty-squash':
        Path('input.txt').write_text('green')

(output / 'labels').write_text(label + '\\n' if variant != 'empty' else '')
(output / 'go-labels').write_text(label + '\\n' if tagged_go and variant != 'empty' else '')
(output / 'skipped').write_text('' if variant != 'unsupported' else '//pkg:other (requires-docker)\\n')
if variant == 'empty':
    sys.exit(0)
if variant == 'missing' and not replay:
    sys.exit(0)
if replay and only_new:
    (output / 'labels').write_text('')
    sys.exit(3 if variant == 'empty-replay-fails' else 0)

logs = logs_base / 'execroot/_main/bazel-out/k8-fastbuild/testlogs'
xml = logs / 'pkg' / label.split(':')[1] / 'test.xml'
(output / 'testlogs-path').write_text(str(logs))
xml.parent.mkdir(parents=True)
if variant in ('expunge-fails', 'expunge-fails-linked') and not replay:
    (output_base / 'external/module/files').mkdir(parents=True)
    (output_base / 'external/module').chmod(0o555)
started = str(time.time_ns() // 1_000_000)
outputs = xml.parent / 'test.outputs'
if variant in ('listed-inherited', 'listed-moved-subtest', 'empty-list'):
    # A fresh Go wrapper test list, even one that names every test the report names, cannot make a label pass.
    (outputs / 'casecap').mkdir(parents=True)
    os.utime(outputs / 'casecap', ns=(time.time_ns(),) * 2)
    write_report(outputs / 'shard-tests.txt', '' if variant == 'empty-list' else 'TestChanged\\n')
root = ET.Element('testsuites')
if variant == 'wrong-class':
    root.set('name', 'JUnit')
suite = ET.SubElement(root, 'testsuite', name='go_test')
name = 'TestChanged/first'
if replay and variant == 'no-match':
    name = 'TestChanged/first_elsewhere'
case = ET.SubElement(suite, 'testcase', name=name)
if variant in ('wrong-class', 'bare-junit'):
    case.set('classname', 'MainSuite' if replay else 'HeadSuite')
failed = (not replay and variant not in ('unsupported', 'partial', 'stale', 'contradictory-exit', 'passed-label',
                                         'bad-squash-clock', 'dirty-squash', 'failed-false-squash',
                                         'success-false-squash', 'success-absent-squash', 'children-object',
                                         'output-false', 'failure-detail-squash', 'output-empty-item',
                                         'children-empty-identity', 'child-kind-false', 'child-unwritten',
                                         'group-false-squash', 'output-contents', 'real-completion', 'invented-kind',
                                         'new-label-fails')
          or variant in ('inherited', 'untagged-junit', 'masked-case', 'listed-inherited', 'listed-moved-subtest',
                         'empty-list', 'renumbered-row')
          # The case passes in its own Bazel action on main and fails only when the replay narrows that action.
          or replay and variant == 'isolation-failure' and args != ['//pkg:go_test_shard_2']
          or replay and variant == 'new-label-fails'
          or variant == 'dirty-squash' and Path('input.txt').read_text() == 'red')
if failed:
    ET.SubElement(case, 'failure')
elif replay and variant == 'skip':
    ET.SubElement(case, 'skipped')
suite.attrib.update(tests='1', errors='0', failures=str(int(failed)), skipped=str(int(replay and variant == 'skip')))
if variant == 'listed-moved-subtest':
    # The pull request moved a subtest that passes on main behind this failure, where it never starts, so the
    # report names the same cases as main's.
    parent = ET.SubElement(suite, 'testcase', name='TestChanged')
    ET.SubElement(parent, 'failure')
    suite.attrib.update(tests='2', failures='2')
if variant == 'renumbered-row':
    # Go numbers unnamed subtests by position. The pull request adds a passing row at the top, so the row that
    # fails on main as #00 fails on the squash as #01, a name that passed on main.
    suite.remove(case)
    for row_name, row_failed in (('TestChanged', True), ('TestChanged/#00', replay), ('TestChanged/#01', not replay)):
        element = ET.SubElement(suite, 'testcase', name=row_name)
        if row_failed:
            ET.SubElement(element, 'failure')
    suite.attrib.update(tests='3', failures='2')
if replay and variant == 'untagged-renumbered':
    # Another case of the label also fails on main, so a name that passed there may have moved.
    other = ET.SubElement(suite, 'testcase', name='TestChanged/second')
    ET.SubElement(other, 'failure')
    suite.attrib.update(tests='2', failures='1')
if replay and variant in ('wrong-count', 'hidden-outcome'):
    other = ET.SubElement(suite, 'testcase', name='TestChanged/second')
    ET.SubElement(other, 'failure')
    suite.attrib.update(tests='2', failures='2' if variant == 'wrong-count' else '1')
    if variant == 'hidden-outcome':
        ET.SubElement(ET.SubElement(case, 'outcome'), 'failure')
if replay and variant == 'masked-case':
    # On the squash a panic in the first case ends the Go binary, so the second case never runs there.
    ET.SubElement(suite, 'testcase', name='TestChanged/second')
    suite.attrib.update(tests='2')
if replay and variant == 'skipped-flaky':
    other = ET.SubElement(suite, 'testcase', name='TestChanged/second')
    ET.SubElement(other, 'skipped')
    ET.SubElement(other, 'flakyFailure')
    suite.attrib.update(tests='2', skipped='1')
report = ET.tostring(root, encoding='unicode')
if replay and variant == 'deep-report':
    depth = 2000
    report = ('<testsuites>' + '<testsuite>' * depth + '<testcase name="TestChanged/first"/>'
              + '</testsuite>' * depth + '</testsuites>')
elif replay and variant == 'hidden-case':
    report = '<testsuites><group><testcase name="TestChanged/first"/></group></testsuites>'
elif replay and variant == 'text-report':
    report = '<testsuites>test execution failed</testsuites>'
elif replay and variant == 'empty-report':
    report = '<testsuites></testsuites>'
write_report(xml, report)
if replay and variant == 'stale-report':
    os.utime(xml, (1, 1))
status = ('FAILED' if failed or (replay and variant in ('wrong-count', 'hidden-outcome', 'untagged-renumbered'))
          else 'PASSED')
code = 3 if status == 'FAILED' or variant == 'contradictory-exit' else 0
if variant == 'partial' or replay and variant == 'partial-replay':
    (output / 'labels').write_text(label + '\\n//pkg:unrun\\n')
config = {'id': 'cfg'}
identity = dict(label=label, configuration=config)
events = [
    {'id': {'started': {}}, 'started': {'uuid': os.environ.get('TRAIN_MEDIUM_INVOCATION', 'fixture'), 'command': 'test'}},
    {'id': {'buildMetadata': {}}, 'buildMetadata': {'metadata': {'COMMIT_SHA': base if variant == 'stale' else head}}},
    {'id': {'testResult': dict(identity, run=1, shard=1, attempt=1)}, 'testResult': {
        'status': status, 'testAttemptStartMillisEpoch': started,
        'testActionOutput': [{'name': 'test.xml', 'uri': xml.as_uri()}]}},
    {'id': {'testSummary': identity}, 'testSummary': {'overallStatus': status, 'totalRunCount': 1, 'runCount': 1,
                                                      'attemptCount': 1}},
    {'id': {'buildFinished': {}}, 'finished': {'exitCode': {'code': code}}},
    {'id': {'buildMetrics': {}}, 'lastMessage': True},
]
if replay and variant == 'reused-report':
    event = events[2]
    events.insert(3, event | {'id': {'testResult': dict(identity, run=1, shard=2, attempt=1)}})
    events[4]['testSummary'].update(shardCount=2, totalRunCount=2)
if replay and variant == 'aborted-replay':
    events.insert(3, {'id': events[2]['id'], 'aborted': {'reason': 'INTERNAL'}})
if replay and variant == 'failed-to-build-duplicate':
    events.insert(3, {'id': events[2]['id'], 'testResult': {'status': 'FAILED_TO_BUILD', 'executionInfo': {}}})
if variant == 'passed-label':
    del events[2]['testResult']['testActionOutput']
if replay and variant in ('old-attempt', 'overflow-attempt'):
    events[2]['testResult']['testAttemptStartMillisEpoch'] = '1' if variant == 'old-attempt' else 'OVERFLOW'
if variant == 'bad-squash-clock':
    events[2]['testResult']['testAttemptStartMillisEpoch'] = '999999999999999'
if variant == 'foreign-invocation':
    events[0]['started']['uuid'] = 'another-run'
exit_code = events[-2]['finished']['exitCode']
exit_code['name'] = 'SUCCESS' if code == 0 else 'TESTS_FAILED'
if replay and variant == 'wrong-exit-name':
    exit_code['name'] = 'TESTS_FAILED'
if replay and variant == 'negative-shards':
    events[3]['testSummary']['shardCount'] = -1
if replay and variant in ('run-count', 'attempt-count'):
    events[3]['testSummary']['runCount' if variant == 'run-count' else 'attemptCount'] = 2
if replay and variant == 'unemitted-child':
    events[0]['children'] = [{'testResult': dict(identity, run=1, shard=1, attempt=2)}]
if replay and variant == 'aborted-target':
    events.insert(4, {'id': {'targetCompleted': identity}, 'aborted': {'reason': 'INTERNAL'}})
if replay and variant == 'string-configuration':
    for event in events[2:4]:
        next(iter(event['id'].values()))['configuration'] = 'cfg'
if replay and variant == 'two-payloads':
    events[2]['testSummary'] = dict(events[3]['testSummary'])
if replay and variant == 'falsy-local-cache':
    events[2]['testResult']['cachedLocally'] = 0
if replay and variant == 'falsy-remote-cache':
    events[2]['testResult']['executionInfo'] = {'cachedRemotely': []}
if replay and variant == 'failed-log-on-pass':
    log = xml.with_name('test.log')
    write_report(log, 'log\\n')
    events[3]['testSummary']['failed'] = [{'name': 'test.log', 'uri': log.as_uri()}]
if replay and variant == 'failed-false-main' or not replay and variant == 'failed-false-squash':
    events[3]['testSummary']['failed'] = False
events.insert(-2, {'id': {'targetCompleted': identity}, 'completed': {'success': True}})
if replay and variant == 'string-target-id':
    events[0]['children'] = [{'targetCompleted': 'not-an-object'}]
    events.insert(-1, {'id': {'targetCompleted': 'not-an-object'}, 'completed': {'success': True}})
if replay and variant == 'target-without-completion':
    del events[-3]['completed']
if replay and variant == 'non-object-completion':
    events[-3]['completed'] = True
if variant == 'dealt-rows' and (not replay or '//pkg:go_test_shard_1' in args):
    # The test deals one table of rows to two labels. On main the failing row is in shard 1; the pull request deals
    # it to shard 2, under a name that passed there on main.
    dealt = '//pkg:go_test_shard_1'
    selected = ''.join(f'{name}\\n' for name in (args if replay else [dealt, label]))
    (output / 'labels').write_text(selected)
    (output / 'go-labels').write_text(selected)
    dealt_xml = logs / 'pkg/go_test_shard_1/test.xml'
    dealt_xml.parent.mkdir(parents=True)
    dealt_root = ET.Element('testsuites')
    dealt_suite = ET.SubElement(dealt_root, 'testsuite', name='go_test', tests='1', errors='0',
                                failures=str(int(replay)), skipped='0')
    dealt_case = ET.SubElement(dealt_suite, 'testcase', name='TestDealt/first')
    if replay:
        ET.SubElement(dealt_case, 'failure')
    write_report(dealt_xml, ET.tostring(dealt_root, encoding='unicode'))
    dealt_status = 'FAILED' if replay else 'PASSED'
    dealt_identity = dict(label=dealt, configuration=config)
    events[-2:-2] = [
        {'id': {'testResult': dict(dealt_identity, run=1, shard=1, attempt=1)}, 'testResult': {
            'status': dealt_status, 'testAttemptStartMillisEpoch': started,
            'testActionOutput': [{'name': 'test.xml', 'uri': dealt_xml.as_uri()}]}},
        {'id': {'testSummary': dealt_identity}, 'testSummary': {
            'overallStatus': dealt_status, 'totalRunCount': 1, 'runCount': 1, 'attemptCount': 1}},
        {'id': {'targetCompleted': dealt_identity}, 'completed': {'success': True}},
    ]
    if replay:
        code = 3
        events[-2]['finished']['exitCode'] = {'code': code, 'name': 'TESTS_FAILED'}
if new_variant and not replay:
    new_failed = variant != 'new-label-passes'
    selected = ''.join(f'{name}\\n' for name in ['//pkg:go_test_shard_2'] * (not only_new) + new_labels)
    (output / 'labels').write_text(selected)
    (output / 'go-labels').write_text(selected)
    if only_new:
        events = [event for event in events if label not in json.dumps(event['id'])]
    for new in new_labels:
        new_xml = logs / new[2:].replace(':', '/') / 'test.xml'
        new_xml.parent.mkdir(parents=True)
        new_root = ET.Element('testsuites')
        new_suite = ET.SubElement(new_root, 'testsuite', name='go_test', tests='1', errors='0',
                                  failures=str(int(new_failed)), skipped='0')
        new_case = ET.SubElement(new_suite, 'testcase', name='TestNew/first')
        if new_failed:
            ET.SubElement(new_case, 'failure')
        write_report(new_xml, ET.tostring(new_root, encoding='unicode'))
        new_status = 'FAILED' if new_failed else 'PASSED'
        new_identity = dict(label=new, configuration=config)
        events[-2:-2] = [
            {'id': {'testResult': dict(new_identity, run=1, shard=1, attempt=1)}, 'testResult': {
                'status': new_status, 'testAttemptStartMillisEpoch': started,
                'testActionOutput': [{'name': 'test.xml', 'uri': new_xml.as_uri()}]}},
            {'id': {'testSummary': new_identity}, 'testSummary': {
                'overallStatus': new_status, 'totalRunCount': 1, 'runCount': 1, 'attemptCount': 1}},
            {'id': {'targetCompleted': new_identity}, 'completed': {'success': True}},
        ]
    code = 3
    events[-2]['finished']['exitCode'] = {'code': code, 'name': 'TESTS_FAILED'}
# Contradictory or malformed event fields beside a passing squash (or, for -main, a passing main replay).
if not replay and variant == 'success-false-squash' or replay and variant == 'success-false-main':
    events[-3]['completed']['success'] = False
if not replay and variant == 'success-absent-squash':
    events[-3]['completed'] = {}
if not replay and variant == 'children-object':
    events[0]['children'] = {}
if not replay and variant == 'output-false':
    events[2]['testResult']['testActionOutput'] = False
if not replay and variant == 'failure-detail-squash' or replay and variant == 'failure-detail-main':
    events[-3]['completed']['failureDetail'] = {'message': 'the target failed'}
if not replay and variant == 'output-empty-item':
    events[2]['testResult']['testActionOutput'] = [{}]
if not replay and variant == 'children-empty-identity':
    events[0]['children'] = [{}]
if not replay and variant == 'child-kind-false':
    events[0].setdefault('children', []).append({'started': False})
if not replay and variant == 'child-unwritten':
    events[0].setdefault('children', []).append({'progress': {}})
if not replay and variant == 'group-false-squash' or replay and variant == 'group-false-main':
    events[-3]['completed']['outputGroup'] = False
if not replay and variant == 'output-contents':
    events[2]['testResult']['testActionOutput'] = [{'name': 'test.log', 'uri': 'file:///test.log', 'contents': 'YQ=='}]
if not replay and variant == 'invented-kind':
    # An event kind that Bazel 8 does not have, announced and written.
    events[0].setdefault('children', []).append({'notABazelEvent': {}})
    events.insert(-1, {'id': {'notABazelEvent': {}}, 'notABazelEvent': {}})
if variant == 'real-completion':
    # Every field that Bazel 8 writes in the completion of a built test target.
    events[-3]['completed'].update(outputGroup=[{'name': 'default', 'fileSets': [{'id': '0'}]}], tag=['medium'],
                                   testTimeout='300s', testTimeoutSeconds='300')
bep = ''.join(json.dumps(row) + '\\n' for row in events)
if replay and variant == 'duplicate-status':
    bep = bep.replace('"status": "PASSED"', '"status": "FAILED", "status": "PASSED"', 1)
if replay and variant == 'empty-replay-with-events':
    (output / 'labels').write_text('')
(output / 'bep.json').write_text(bep.replace('"OVERFLOW"', '1e309'))
sys.exit(code)
'''


class TrainMediumPRTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        cls.repo = root / 'repo'
        cls.repo.mkdir()
        tools = root / 'tools'
        tools.mkdir()
        cls.git('init', '-q')
        cls.git('config', 'user.name', 'Fixture')
        cls.git('config', 'user.email', 'fixture@example.invalid')
        (cls.repo / 'input.txt').write_text('red')
        cls.git('add', 'input.txt')
        cls.git('commit', '-qm', 'main')
        cls.base = cls.git('rev-parse', 'HEAD')
        (cls.repo / 'head.txt').write_text('change')
        cls.git('add', 'head.txt')
        cls.git('commit', '-qm', 'head')
        cls.head = cls.git('rev-parse', 'HEAD')
        cls.git('checkout', '-q', '--detach', cls.base)
        runner = tools / 'train-medium.sh'
        runner.write_text(RUNNER)
        runner.chmod(0o755)
        cls.command = Path(shutil.copyfile(SCRIPT, tools / SCRIPT.name))
        cls.env = os.environ | {'RUNNER_TEMP': str(root)}

    @classmethod
    def git(cls, *args):
        return subprocess.check_output(['git', *args], cwd=cls.repo, text=True).strip()

    def run_pr(self, variant, verdict, code):
        result = subprocess.run([sys.executable, self.command, '123', self.head, self.base],
                                cwd=self.repo, env=self.env | {'FIXTURE': variant}, capture_output=True, text=True)
        self.assertEqual(result.returncode, code, (result.stdout, result.stderr))
        record = json.loads(result.stdout)
        self.assertEqual((record['pr'], record['head'], record['main_base']), (123, self.head, self.base))
        self.assertEqual(self.git('show', '-s', '--format=%P', record['squash_commit']), self.base)
        self.assertEqual(self.git('rev-parse', 'HEAD'), self.base)
        self.assertEqual(record['verdict'], verdict)
        self.assertTrue(record['reason'])
        return record

    def test_a_named_case_passing_on_main_blocks(self):
        record = self.run_pr('regression', 'BLOCK', 1)
        self.assertEqual(record['selected_labels'], [LABEL])
        row, = record['labels']
        self.assertEqual(row['label'], LABEL)
        self.assertEqual(row['verdict'], 'BLOCK')
        self.assertEqual(row['failing_tests'], [CASE])
        self.assertEqual(row['also_failing_on_main'], [])

    def test_a_failing_label_never_passes(self):
        # A failure that main already has can hide a test that the pull request changed. The moved subtest sits
        # behind the failure and never starts, so the report names main's cases, and no test list can show it.
        for variant in ('inherited', 'listed-inherited', 'listed-moved-subtest', 'empty-list', 'masked-case'):
            with self.subTest(variant=variant):
                row, = self.run_pr(variant, 'UNKNOWN', 2)['labels']
                self.assertEqual(row['verdict'], 'UNKNOWN')
                self.assertTrue(row['failing_tests'])
                self.assertEqual(row['also_failing_on_main'], row['failing_tests'])
                self.assertEqual(row['passing_on_main'], [])

    def test_a_zero_exit_without_that_main_case_is_unknown(self):
        for variant in ('no-match', 'skip'):
            with self.subTest(variant=variant):
                row, = self.run_pr(variant, 'UNKNOWN', 2)['labels']
                self.assertEqual(row['failing_tests'], [CASE])
                self.assertEqual(row['also_failing_on_main'], [])

    def test_unreadable_or_incomplete_test_evidence_is_unknown(self):
        for variant in ('missing', 'partial', 'stale'):
            with self.subTest(variant=variant):
                record = self.run_pr(variant, 'UNKNOWN', 2)
                self.assertIn(LABEL, record['selected_labels'])

    def test_empty_enumeration_is_unknown(self):
        self.assertEqual(self.run_pr('empty', 'UNKNOWN', 2)['selected_labels'], [])

    def test_intentionally_unsupported_labels_are_reported(self):
        record = self.run_pr('unsupported', 'PASS', 0)
        self.assertEqual(record['unsupported_labels'], ['//pkg:other (requires-docker)'])

    def test_unbound_or_conflicting_evidence_cannot_decide(self):
        for variant in ('stale-report', 'reused-report', 'partial-replay', 'wrong-class',
                        'contradictory-exit', 'foreign-invocation'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_main_replays_each_selected_label_as_its_own_whole_action(self):
        record = self.run_pr('isolation-failure', 'BLOCK', 1)
        self.assertEqual(record['labels'][0]['passing_on_main'], [CASE])

    def test_a_replay_of_another_label_is_unknown(self):
        self.run_pr('unrelated-replay-label', 'UNKNOWN', 2)

    def test_bare_junit_reports_must_match_class(self):
        self.run_pr('bare-junit', 'UNKNOWN', 2)

    def test_an_invalid_or_empty_main_report_is_unknown(self):
        for variant in ('hidden-case', 'text-report', 'empty-report'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_declared_failure_count_must_match_cases(self):
        self.run_pr('wrong-count', 'UNKNOWN', 2)

    def test_an_outcome_nested_inside_a_case_is_unknown(self):
        self.run_pr('hidden-outcome', 'UNKNOWN', 2)

    def test_a_main_attempt_that_also_aborted_is_unknown(self):
        self.run_pr('aborted-replay', 'UNKNOWN', 2)

    def test_a_main_attempt_that_also_failed_to_build_is_unknown(self):
        self.run_pr('failed-to-build-duplicate', 'UNKNOWN', 2)

    def test_a_skipped_case_cannot_hide_an_uncertain_result(self):
        self.run_pr('skipped-flaky', 'UNKNOWN', 2)

    def test_a_fresh_passing_label_needs_no_case_level_comparison(self):
        self.run_pr('passed-label', 'PASS', 0)

    def test_a_squash_run_that_rewrites_tracked_files_is_unknown(self):
        self.run_pr('dirty-squash', 'UNKNOWN', 2)

    def test_go_shaped_junit_on_an_untagged_label_replays_the_exact_label(self):
        row, = self.run_pr('untagged-junit', 'UNKNOWN', 2)['labels']
        self.assertEqual(row['also_failing_on_main'], row['failing_tests'])
        self.assertEqual(len(row['failing_tests']), 1)

    def test_impossible_attempt_times_are_unknown(self):
        for variant in ('old-attempt', 'overflow-attempt', 'bad-squash-clock'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_a_duplicate_status_in_the_build_event_json_is_unknown(self):
        self.run_pr('duplicate-status', 'UNKNOWN', 2)

    def test_a_deep_replay_report_with_no_matching_case_is_unknown(self):
        self.run_pr('deep-report', 'UNKNOWN', 2)

    def test_failed_exit_name_cannot_support_a_passing_replay(self):
        self.run_pr('wrong-exit-name', 'UNKNOWN', 2)

    def test_negative_shard_count_is_unknown(self):
        self.run_pr('negative-shards', 'UNKNOWN', 2)

    def test_a_summary_of_more_than_one_run_or_attempt_is_unknown(self):
        for variant in ('run-count', 'attempt-count'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_announced_or_aborted_test_events_must_complete(self):
        for variant in ('unemitted-child', 'aborted-target'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_a_test_event_must_have_the_build_event_protocol_shape(self):
        for variant in ('string-configuration', 'two-payloads', 'string-target-id', 'target-without-completion',
                        'non-object-completion'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_cache_and_failed_log_fields_must_say_fresh_pass(self):
        for variant in ('falsy-local-cache', 'falsy-remote-cache', 'failed-log-on-pass', 'failed-false-main',
                        'failed-false-squash'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_a_contradictory_completion_or_malformed_event_list_is_unknown(self):
        for variant in ('success-false-squash', 'success-false-main', 'success-absent-squash', 'children-object',
                        'output-false'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_a_completion_failure_detail_or_an_incomplete_list_entry_is_unknown(self):
        for variant in ('failure-detail-squash', 'failure-detail-main', 'output-empty-item',
                        'children-empty-identity'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_an_event_id_completion_or_output_outside_the_real_shape_is_unknown(self):
        for variant in ('child-kind-false', 'child-unwritten', 'group-false-squash', 'group-false-main',
                        'output-contents', 'invented-kind'):
            with self.subTest(variant=variant):
                self.run_pr(variant, 'UNKNOWN', 2)

    def test_a_completion_with_every_real_field_passes(self):
        self.run_pr('real-completion', 'PASS', 0)

    def test_a_failure_main_already_has_that_moved_to_a_passing_name_is_not_a_block(self):
        # Go numbers unnamed and repeated subtests by position, so a row added above a failing row renames it.
        for variant in ('renumbered-row', 'untagged-renumbered'):
            with self.subTest(variant=variant):
                row, = self.run_pr(variant, 'UNKNOWN', 2)['labels']
                self.assertEqual(row['passing_on_main'], [])
                self.assertTrue(row['unjudged_on_main'])

    def test_a_failure_main_already_has_dealt_to_another_label_is_not_a_block(self):
        # Some tests deal one table of rows to several labels, so a pull request can move a row that fails on main to
        # a label where a row of that name passed. Main replays every selected label that it has, and its red there is
        # seen.
        record = self.run_pr('dealt-rows', 'UNKNOWN', 2)
        self.assertEqual(record['selected_labels'], ['//pkg:go_test_shard_1', LABEL])
        passed, failed = record['labels']
        self.assertEqual((passed['label'], passed['verdict']), ('//pkg:go_test_shard_1', 'PASS'))
        self.assertEqual((failed['label'], failed['verdict']), (LABEL, 'UNKNOWN'))
        self.assertEqual(failed['passing_on_main'], [])
        self.assertEqual(failed['unjudged_on_main'], [CASE])

    def test_a_failing_case_blocks_when_main_passed_every_selected_label(self):
        row, = self.run_pr('untagged-regression', 'BLOCK', 1)['labels']
        self.assertEqual(len(row['passing_on_main']), 1)

    def test_a_failing_label_that_main_does_not_have_blocks(self):
        for variant, selected in (('new-label-fails', [LABEL, *NEW_LABELS]), ('new-labels-only', NEW_LABELS)):
            with self.subTest(variant=variant):
                record = self.run_pr(variant, 'BLOCK', 1)
                self.assertEqual(record['selected_labels'], selected)
                rows = {row['label']: row for row in record['labels']}
                self.assertEqual([rows[label]['verdict'] for label in selected],
                                 ['PASS'] * (LABEL in selected) + ['BLOCK', 'BLOCK'])
                for label in NEW_LABELS:
                    self.assertEqual(rows[label]['failing_tests'], ['TestNew/first'])
                    self.assertEqual(rows[label]['also_failing_on_main'] + rows[label]['passing_on_main']
                                     + rows[label]['unjudged_on_main'], [])

    def test_a_passing_label_that_main_does_not_have_passes_and_main_judges_the_rest(self):
        rows = {row['label']: row for row in self.run_pr('new-label-passes', 'BLOCK', 1)['labels']}
        self.assertEqual([rows[label]['verdict'] for label in NEW_LABELS], ['PASS', 'PASS'])
        self.assertEqual((rows[LABEL]['verdict'], rows[LABEL]['passing_on_main']), ('BLOCK', [CASE]))

    def test_a_replay_that_cannot_say_which_labels_main_has_is_unknown(self):
        row, = self.run_pr('main-query-fails', 'UNKNOWN', 2)['labels']
        self.assertEqual(row['reason'], 'cannot compare with main: the main replay did not complete (exit 7)')

    def test_a_replay_that_ran_no_label_but_reports_failed_tests_or_events_is_unknown(self):
        for variant in ('empty-replay-fails', 'empty-replay-with-events'):
            with self.subTest(variant=variant):
                self.assertEqual({row['reason'] for row in self.run_pr(variant, 'UNKNOWN', 2)['labels']},
                                 {'cannot compare with main: the main replay ran no label, but did not exit 0 or '
                                  'wrote test events'})

    def bazel_calls(self, variant, verdict, code):
        calls = Path(self.env['RUNNER_TEMP'], 'bazel-calls')
        calls.unlink(missing_ok=True)
        self.run_pr(variant, verdict, code)
        return [json.loads(line) for line in calls.read_text().splitlines()]

    def squash_disk_at_replay(self, variant):
        calls = self.bazel_calls(variant, 'BLOCK', 1)
        record, replay = calls[0], calls[-1]
        self.assertEqual(record[:2], ['runner', '--record'])
        self.assertEqual(replay[:2], ['runner', '--replay'])
        self.assertNotEqual(replay[2], record[2])
        for call in calls[1:-1]:
            self.assertEqual(call[:2], ['bazel', record[2]])
        return [call[2:] for call in calls[1:-1]], replay[3]

    def test_the_squash_output_base_is_removed_before_the_main_replay(self):
        for variant in ('regression', 'expunge-fails', 'expunge-fails-elsewhere', 'expunge-fails-linked',
                        'expunge-fails-spaced'):
            with self.subTest(variant=variant):
                commands, present = self.squash_disk_at_replay(variant)
                self.assertEqual(commands, [['info', 'output_base'], ['clean', '--expunge']])
                self.assertEqual({name for name, exists in present.items() if not exists}, {'base'}, present)

    def test_a_clean_that_times_out_still_frees_the_squash_disk(self):
        text = self.command.read_text()
        self.assertEqual(text.count('\nCLEAN_SECONDS = 1800\n'), 1)
        self.command = self.command.with_name('train-medium-pr-quick-clean.py')
        self.command.write_text(text.replace('\nCLEAN_SECONDS = 1800\n', '\nCLEAN_SECONDS = 5\n'))
        commands, present = self.squash_disk_at_replay('expunge-hangs')
        self.assertEqual(commands, [['info', 'output_base'], ['clean', '--expunge']])
        self.assertEqual({name for name, exists in present.items() if not exists}, {'base'}, present)

    def test_a_failed_clean_deletes_nothing_when_bazel_cannot_name_the_output_base(self):
        for variant, commands in (('expunge-cannot-start', []),
                                  ('info-fails', [['info', 'output_base'], ['clean', '--expunge']])):
            with self.subTest(variant=variant):
                self.assertEqual(self.squash_disk_at_replay(variant), (commands, {'base': True, 'keep': True}))

    def test_a_squash_that_needs_no_replay_keeps_its_output_base(self):
        self.assertEqual([call[:2] for call in self.bazel_calls('passed-label', 'PASS', 0)], [['runner', '--record']])


SHELL = Path(__file__).with_name('train-medium.sh').resolve()
NPM_CACHE = '/work/bin/rt-npm-cache'
FAKE_BAZEL = '''#!/usr/bin/env python3
import json
import os
import sys

with open(os.environ['BAZEL_LOG'], 'a') as log:
    log.write(json.dumps(sys.argv[1:]) + '\\n')
command = next(argument for argument in sys.argv[1:] if not argument.startswith('-'))
if command == 'info':
    print(os.environ['BAZEL_LOG'] + '.testlogs')
if command == 'query' and '--output=label_kind' in sys.argv:
    targets = os.environ.get('FAKE_TARGETS_FILE')
    sys.stdout.write(open(targets).read() if targets else os.environ['FAKE_TARGETS'] + '\\n')
    sys.exit(int(os.environ.get('FAKE_QUERY_EXIT', '0')))
'''
FAKE_SELECTOR = '''import os
import subprocess

signs_in = os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
    os.environ.get(name) for name in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'))
startup = ['--host_jvm_args=-Xmx8g'] if signs_in else []
subprocess.run([os.environ['BAZEL'], *startup, 'query', '--output=streamed_jsonproto', 'kind(test, //pkg:*)'],
               check=True)
print('//pkg:go_test_shard_2')
'''


class TrainMediumShellTest(unittest.TestCase):
    """train-medium.sh itself, with fakes for the programs it runs."""

    @classmethod
    def setUpClass(cls):
        cls.root = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        cls.repo = cls.root / 'repo'
        tools = cls.root / 'tools'
        tools.mkdir()
        files = {
            '.bazelversion': '8.9.0\n',
            '.github/changelog-packages': '',
            '.github/scripts/ci-required.py': FAKE_SELECTOR,
            '.github/scripts/ci-tools.sh': 'ci_tools_field() { cat .bazelversion; }\n'
                                           'ci_tools_fetch() { cp "$FAKE_BAZEL" "$2"; }\n',
            '.github/actions/setup-bazel/day-old-release.sh': 'echo v1.0.0\n',
            'bazel/full-suite.sh': 'full_suite_resource_args() { echo --local_resources=cpu=2; }\n',
            'bazel/stage-change-base.py': 'import pathlib, sys\npathlib.Path(sys.argv[-1]).mkdir(parents=True)\n',
            'pkg/BUILD.bazel': '',
        }
        for name, text in files.items():
            (cls.repo / name).parent.mkdir(parents=True, exist_ok=True)
            (cls.repo / name).write_text(text)
        for args in (('init', '-q'), ('config', 'user.name', 'Fixture'),
                     ('config', 'user.email', 'fixture@example.invalid'), ('add', '-A'), ('commit', '-qm', 'main')):
            cls.git(*args)
        cls.base = cls.git('rev-parse', 'HEAD')
        (cls.repo / 'head.txt').write_text('change')
        cls.git('add', 'head.txt')
        cls.git('commit', '-qm', 'head')
        fake_bazel = tools / 'bazel'
        fake_bazel.write_text(FAKE_BAZEL)
        npm_cache = tools / 'rt-npm-cache'
        npm_cache.write_text('#!/usr/bin/env bash\n')
        script = SHELL.read_text()
        assert script.count(NPM_CACHE) == 1, script.count(NPM_CACHE)
        cls.script = tools / SHELL.name
        cls.script.write_text(script.replace(NPM_CACHE, shlex.quote(str(npm_cache))))
        for program in (fake_bazel, npm_cache, cls.script):
            program.chmod(0o755)
        cls.env = os.environ | {'RUNNER_TEMP': str(cls.root), 'FAKE_BAZEL': str(fake_bazel),
                                'TRAIN_MEDIUM_INVOCATION': '00000000-0000-4000-8000-000000000000',
                                'LEGION_TESTED_BUILD_SERVICE': 'true',
                                'ACTIONS_ID_TOKEN_REQUEST_URL': 'https://example.invalid',
                                'ACTIONS_ID_TOKEN_REQUEST_TOKEN': 'fixture',
                                'FAKE_TARGETS': '\n'.join(('source file //pkg:BUILD.bazel',
                                                           'go_test rule //pkg:go_test_shard_1',
                                                           f'go_test rule {LABEL}',
                                                           f'filegroup rule {NEW_LABELS[0]}'))}

    @classmethod
    def git(cls, *args):
        return subprocess.check_output(['git', *args], cwd=cls.repo, text=True).strip()

    def shell_run(self, *args, env=()):
        scratch = Path(tempfile.mkdtemp(dir=self.root))
        work = scratch / 'work'
        work.mkdir()
        log = scratch / 'bazel.log'
        log.touch()
        args = [str(work) if arg == 'WORK' else arg for arg in args]
        result = subprocess.run([str(self.script), self.base, *args], cwd=self.repo,
                                env=self.env | {'BAZEL_LOG': str(log)} | dict(env), capture_output=True, text=True)
        calls = [json.loads(line) for line in log.read_text().splitlines()]
        commands = [next(index for index, argument in enumerate(call) if not argument.startswith('-')) for call in calls]
        return result, work, [(tuple(call[:index]), call[index], call[index + 1:]) for call, index in zip(calls, commands)]

    def bazel_calls(self, *args):
        result, _, calls = self.shell_run(*args)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        return calls

    def test_each_bazel_command_gives_the_same_larger_heap(self):
        for args, commands in ((('--record', 'WORK'), ['query', 'query', 'info', 'test']),
                               (('--replay', 'WORK', LABEL), ['query', 'info', 'test']),
                               ((), ['query', 'test'])):
            with self.subTest(mode=args[:1]):
                calls = self.bazel_calls(*args)
                self.assertEqual([command for _, command, _ in calls], commands)
                startups = {startup for startup, _, _ in calls}
                self.assertEqual(len(startups), 1, startups)
                heaps = [option.removeprefix('--host_jvm_args=-Xmx') for option in startups.pop()
                         if option.startswith('--host_jvm_args=-Xmx')]
                self.assertEqual(len(heaps), 1, heaps)
                self.assertRegex(heaps[0], r'^[0-9]+g$')
                self.assertGreater(int(heaps[0][:-1]), 1)

    def test_no_bazel_command_keeps_a_second_copy_of_its_outputs(self):
        for args in (('--record', 'WORK'), ('--replay', 'WORK', LABEL), ()):
            with self.subTest(mode=args[:1]):
                for _, command, arguments in self.bazel_calls(*args):
                    self.assertEqual([argument for argument in arguments if argument.startswith('--disk_cache')], [],
                                     command)

    def test_the_replay_runs_only_the_selected_labels_that_main_has(self):
        result, work, calls = self.shell_run('--replay', 'WORK', LABEL, *NEW_LABELS)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        queries = [arguments for _, command, arguments in calls if command == 'query']
        self.assertEqual(queries, [['--lockfile_mode=error', '--noline_terminator_null', '--output=label_kind',
                                    'set("//pkg:*")']])
        test, = [arguments for _, command, arguments in calls if command == 'test']
        self.assertEqual([argument for argument in test if argument.startswith('//')], [LABEL])
        self.assertEqual((work / 'labels').read_text(), f'{LABEL}\n')
        for label in NEW_LABELS:
            self.assertIn(f'Not at main, so not replayed: {label}\n', result.stderr)

    def test_a_replay_of_labels_that_main_does_not_have_runs_no_test(self):
        for labels, commands in ((NEW_LABELS, ['query']), (NEW_LABELS[1:], [])):
            with self.subTest(labels=labels):
                result, work, calls = self.shell_run('--replay', 'WORK', *labels)
                self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
                self.assertEqual([command for _, command, _ in calls], commands)
                self.assertEqual((work / 'labels').read_text(), '')

    def test_a_replay_stops_when_bazel_cannot_say_which_labels_main_has(self):
        result, work, calls = self.shell_run('--replay', 'WORK', LABEL, env={'FAKE_QUERY_EXIT': '7'})
        self.assertEqual(result.returncode, 7, (result.stdout, result.stderr))
        self.assertEqual([command for _, command, _ in calls], ['query'])
        self.assertFalse((work / 'labels').exists())

    def test_a_replay_stops_when_a_target_named_star_hides_the_other_targets_of_its_package(self):
        result, _, calls = self.shell_run('--replay', 'WORK', LABEL, env={'FAKE_TARGETS': 'filegroup rule //pkg:*'})
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn('UNKNOWN: //pkg:* is a target named *', result.stderr)
        self.assertEqual([command for _, command, _ in calls], ['query'])

    def test_a_replay_stops_when_a_build_file_is_there_but_cannot_be_read(self):
        for package, make in (('loop', lambda path: path.symlink_to(path.name)),
                              ('dangling', lambda path: path.symlink_to('missing')),
                              ('folder', lambda path: path.mkdir())):
            with self.subTest(package=package):
                (self.repo / package).mkdir()
                self.addCleanup(shutil.rmtree, self.repo / package)
                make(self.repo / package / 'BUILD.bazel')
                result, work, calls = self.shell_run('--replay', 'WORK', LABEL, f'//{package}:go_test')
                self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
                self.assertRegex(result.stderr, rf'(?m)^UNKNOWN: .*\b{package}/BUILD\.bazel\b')
                self.assertEqual(calls, [])
                self.assertFalse((work / 'labels').exists())

    def targets_file(self, text):
        targets = Path(tempfile.mkdtemp(dir=self.root)) / 'targets'
        targets.write_text(text)
        return {'FAKE_TARGETS_FILE': str(targets)}

    def test_a_replay_reads_a_query_output_larger_than_one_argument_can_hold(self):
        text = ''.join(f'source file //pkg:generated_{index:06}.go\n' for index in range(8000))
        result, work, calls = self.shell_run('--replay', 'WORK', LABEL,
                                             env=self.targets_file(text + self.env['FAKE_TARGETS'] + '\n'))
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        self.assertEqual([command for _, command, _ in calls], ['query', 'info', 'test'])
        self.assertEqual((work / 'labels').read_text(), f'{LABEL}\n')

    def test_a_replay_keeps_a_test_beside_a_target_whose_name_has_a_space(self):
        targets = self.env['FAKE_TARGETS'] + '\nsource file //pkg:test data.txt'
        result, work, _ = self.shell_run('--replay', 'WORK', LABEL, env={'FAKE_TARGETS': targets})
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        self.assertEqual((work / 'labels').read_text(), f'{LABEL}\n')

    def test_a_replay_stops_when_the_query_output_is_not_one_target_of_a_queried_package_per_line(self):
        lines = self.env['FAKE_TARGETS'].split('\n')
        printed = "UNKNOWN: the Bazel query printed '"
        for name, text, message in (('nul', '\0'.join(lines) + '\0', 'UNKNOWN: the Bazel query printed a NUL byte'),
                                    ('blank', '\n'.join([lines[0], '', *lines[1:]]) + '\n', printed),
                                    ('no-kind', '\n'.join([*lines, LABEL]) + '\n', printed),
                                    ('other-package', '\n'.join([*lines, 'go_test rule //other:go_test']) + '\n',
                                     printed),
                                    ('joined', '\n'.join([lines[0], f'{lines[2]} {lines[1]}', lines[3]]) + '\n',
                                     printed)):
            with self.subTest(output=name):
                result, _, calls = self.shell_run('--replay', 'WORK', LABEL, env=self.targets_file(text))
                self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
                self.assertTrue(result.stderr.startswith(message), (result.stdout, result.stderr))
                self.assertEqual([command for _, command, _ in calls], ['query'])

    def test_a_replay_stops_when_bazel_does_not_list_the_build_file_of_a_queried_package(self):
        result, _, calls = self.shell_run('--replay', 'WORK', LABEL, env={'FAKE_TARGETS': f'go_test rule {LABEL}'})
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn('UNKNOWN: Bazel did not list //pkg:BUILD.bazel', result.stderr)
        self.assertEqual([command for _, command, _ in calls], ['query'])

    def test_a_replay_reads_build_bazel_and_not_build_where_both_are_there(self):
        (self.repo / 'both').mkdir()
        self.addCleanup(shutil.rmtree, self.repo / 'both')
        (self.repo / 'both/BUILD.bazel').write_text('')
        (self.repo / 'both/BUILD').mkdir()
        targets = '\n'.join((self.env['FAKE_TARGETS'], 'source file //both:BUILD.bazel', 'go_test rule //both:go_test'))
        result, work, calls = self.shell_run('--replay', 'WORK', LABEL, '//both:go_test', env={'FAKE_TARGETS': targets})
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        query, = [arguments for _, command, arguments in calls if command == 'query']
        self.assertEqual(query[-1], 'set("//pkg:*" "//both:*")')
        self.assertEqual((work / 'labels').read_text(), f'{LABEL}\n//both:go_test\n')


if __name__ == '__main__':
    unittest.main()
