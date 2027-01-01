"""Behaviour of bazel/slow_tests.py on small fixture reports and rule graphs."""

import contextlib
import io
import hashlib
import json
import sys
import tempfile
import unittest
from unittest import mock
from pathlib import Path

import slow_tests
from bazel_patterns import QueryFailed, RuleGraph

LISTED = "# label\tcase\tseconds\tnote\n//pkg:go_test\tTestSlow\t75\tINFRA-0 cuts it\n"


def go_report(suite_seconds, *cases):
    rows = "".join(f'<testcase classname="pkg" name="{name}" time="{took}"></testcase>' for name, took in cases)
    return (f'<testsuites><testsuite tests="{len(cases)}" time="{suite_seconds}" name="example.com/pkg.TestSlow" '
            f'timestamp="2026-12-28T00:00:00Z">{rows}</testsuite></testsuites>')


BUN_REPORT = ('<testsuites name="bun test"><testsuite name="a.test.ts" time="61"><testsuite name="group" time="61">'
              '<testcase name="slow" classname="group" time="61.5" /></testsuite></testsuite></testsuites>')


def command_report(took, deadline=None, failed=False):
    """A report as a command-result writer writes it, with the legion.command-deadline property where
    deadline.sh gave the command a deadline."""
    limit = f'<properties><property name="legion.command-deadline" value="{deadline}"/></properties>' if deadline is not None else ""
    failure = '<failure message="command exited 124"/>' if failed else ""
    return (f'<testsuites name="command" tests="1" failures="{int(failed)}" time="{took}">'
            f'<testsuite name="command" tests="1" failures="{int(failed)}" time="{took}">'
            f'<testcase name="command" time="{took}">{limit}{failure}</testcase></testsuite></testsuites>\n')


COMMAND_XML = "logs/docs/site/build/test.xml"
COMMAND_COUNTS = "(Go 0, Bun 0, command 1, other runners' 0;"


ROWS_FILE = "bazel/slow-tests.tsv"  # the path the step must read, written here, not imported
LAST_EVENT = {"id": {"buildMetrics": {}}, "buildMetrics": {}, "lastMessage": True}


def summary(label, status):
    return {"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}}


def result(label, shard=1, attempt=1, **fields):
    return {"id": {"testResult": {"label": label, "run": 1, "shard": shard, "attempt": attempt}},
            "testResult": {"testActionOutput": [{"name": "test.xml"}], **fields}}


class CaseTimes(unittest.TestCase):
    def judge(self, files, rows="", bep=None, bep_text=None, dirs=("logs",), last=True):
        with tempfile.TemporaryDirectory() as top:
            for path, text in files.items():
                Path(top, path).parent.mkdir(parents=True, exist_ok=True)
                Path(top, path).write_text(text)
            events = None
            if bep is not None or bep_text is not None:
                events = Path(top, "bep.json")
                bep = [*(bep or []), *([LAST_EVENT] if last else [])]
                events.write_text(bep_text if bep_text is not None else "".join(json.dumps(e) + "\n" for e in bep))
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                status = slow_tests.judge([Path(top, d) for d in dirs], slow_tests.read_rows(rows, "rows"), events)
        return status, output.getvalue()

    def test_an_unlisted_go_case_over_60_s_is_refused_by_name(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(61, ("TestSlow", 61))})
        self.assertEqual(status, 1)
        self.assertIn("//pkg:go_test TestSlow took 61.0 s", output)

    def test_a_listed_case_over_60_s_passes_in_any_shard_target(self):
        status, _ = self.judge({"logs/pkg/go_test_shard_3/test.xml": go_report(61, ("TestSlow", 61))}, LISTED)
        self.assertEqual(status, 0)

    def test_a_listed_case_over_the_seconds_of_its_row_is_refused(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(80, ("TestSlow", 80))}, LISTED)
        self.assertEqual(status, 1)
        self.assertIn("//pkg:go_test TestSlow took 80.0 s, over the 75 s its row", output)

    def test_an_unpaused_test_is_timed_with_its_parallel_subtests(self):
        report = go_report(70, ("TestSlow", 1), ("TestSlow/a", 40), ("TestSlow/b", 40))
        status, _ = self.judge({"logs/pkg/go_test/test.xml": report, "logs/pkg/go_test/test.log": "=== RUN   TestSlow\n"})
        self.assertEqual(status, 1)

    def test_a_paused_test_is_timed_by_its_longest_case(self):
        report = go_report(70, ("TestSlow", 1), ("TestSlow/a", 40))
        log = "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n"
        status, _ = self.judge({"logs/pkg/go_test/test.xml": report, "logs/pkg/go_test/test.log": log})
        self.assertEqual(status, 0)

    def test_a_missing_log_reads_the_test_as_paused_and_says_so(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(70, ("TestSlow", 1), ("TestSlow/a", 40))})
        self.assertEqual(status, 0)
        self.assertIn("test.log is missing", output)

    def test_native_go_clocks_charge_work_excluding_slot_wait(self):
        files = {
            "logs/pkg/go_test/test.xml": (
                "<testsuites>"
                '<testsuite time="92.1"><testcase name="TestWaiting" time="84.5" /></testsuite>'
                '<testsuite time="59"><testcase name="TestSlow" time="59" /></testsuite>'
                "</testsuites>"
            ),
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestWaiting","status":"pass","seconds":84.5,"wait":65}\n'
                '{"case":"TestSlow","status":"pass","seconds":70,"wait":8}\n'
                '{"complete":true}\n'
            ),
        }
        attempt = result("//pkg:go_test", status="PASSED",
                         testActionOutput=[{"name": "test.xml"}, {"name": "test.outputs/casecap/go-cases.jsonl"}])
        status, output = self.judge(files, bep=[attempt])
        self.assertEqual(status, 1, output)
        self.assertIn("//pkg:go_test TestSlow took 62.0 s", output)
        self.assertNotIn("slow test case: //pkg:go_test TestWaiting", output)
        self.assertIn("2 from native Go case clocks", output)

    def test_native_go_clock_belongs_to_its_attempt_configuration(self):
        label = "//pkg:go_test"
        files, attempts = {}, []
        for config, cached, seconds in (("cached", True, 20), ("fresh", False, 62)):
            folder = "logs/pkg/go_test/" + hashlib.sha256(config.encode()).hexdigest()
            files[folder + "/test.xml"] = go_report(1, ("TestSlow", 1))
            files[folder + "/test.outputs/casecap/go-cases.jsonl"] = (
                json.dumps({"case": "TestSlow", "status": "pass", "seconds": seconds}) + '\n{"complete":true}\n'
            )
            attempt = result(label, cachedLocally=cached, status="PASSED")
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            attempts.append(attempt)
        status, output = self.judge(files, bep=attempts)
        self.assertEqual(status, 1, output)
        refusal, = [line for line in output.splitlines() if line.removeprefix("::error::").startswith("slow test case:")]
        self.assertIn("TestSlow took 62.0 s", refusal)
        self.assertNotIn("cached result", refusal)

    def test_native_go_clock_does_not_discard_an_xml_case_it_omits(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestOther","status":"pass","seconds":3}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)
        self.assertIn("timed 2 cases", output)

    def test_an_xml_copy_uses_the_clock_collected_for_the_same_attempt(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestWaiting", 84)),
            "extra/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestWaiting","status":"pass","seconds":84,"wait":65}\n{"complete":true}\n'
            ),
        }
        attempt = result("//pkg:go_test", status="PASSED",
                         testActionOutput=[{"name": "test.xml"}, {"name": "test.outputs/casecap/go-cases.jsonl"}])
        status, output = self.judge(files, bep=[attempt], dirs=("logs", "extra"))
        self.assertEqual(status, 0, output)
        self.assertIn("timed 1 cases", output)
        self.assertIn("1 from native Go case clocks", output)

    def test_a_native_clock_does_not_hide_another_go_invocation_with_the_same_case_name(self):
        files = {
            "logs/pkg/go_test/test.xml": (
                "<testsuites>"
                '<testsuite time="10"><testcase name="TestShared" time="10" /></testsuite>'
                '<testsuite time="80"><testcase name="TestShared" time="80" /></testsuite>'
                "</testsuites>"
            ),
            "logs/pkg/go_test/test.outputs/first.replay/casecap/go-cases.jsonl": (
                '{"case":"TestShared","status":"pass","seconds":10}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("TestShared took 80.0 s", output)

    def test_a_clock_in_one_report_copy_does_not_hide_a_slow_case_in_another(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(10, ("TestShared", 10)),
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestShared","status":"pass","seconds":10}\n{"complete":true}\n'
            ),
            "extra/pkg/go_test/test.xml": go_report(80, ("TestShared", 80)),
        }
        status, output = self.judge(files, dirs=("logs", "extra"))
        self.assertEqual(status, 1, output)
        self.assertIn("TestShared took 80.0 s", output)

    def test_an_unowned_clock_copy_does_not_replace_another_roots_xml(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(80, ("TestShared", 80)),
            "extra/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestShared","status":"pass","seconds":10}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files, dirs=("logs", "extra"))
        self.assertEqual(status, 1, output)
        self.assertIn("TestShared took 80.0 s", output)

    def test_a_target_named_like_an_attempt_output_keeps_its_xml(self):
        files = {
            "logs/pkg/attempt_1.outputs/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/other/test.xml": go_report(3, ("TestFast", 3)),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("//pkg:attempt_1.outputs TestSlow took 84.0 s", output)

    def test_an_attempt_like_target_under_a_test_attempts_package_keeps_its_own_clock(self):
        target = "logs/pkg/test_attempts/attempt_1.outputs"
        files = {
            f"{target}/test.xml": go_report(10, ("TestSlow", 10)),
            f"{target}/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":62}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("//pkg/test_attempts:attempt_1.outputs TestSlow took 62.0 s", output)
        self.assertIn("1 refused", output)

    def test_an_incomplete_native_go_clock_cannot_replace_xml(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":84,"wait":65}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)
        self.assertIn("missing completion footer", output)

    def test_a_complete_replay_clock_cannot_cover_an_incomplete_xml_clock(self):
        own = "test.outputs/casecap/go-cases.jsonl"
        replay = "test.outputs/foreign.replay/casecap/go-cases.jsonl"
        root = "logs/pkg/go_test"
        files = {
            f"{root}/test.xml": ('<testsuites><testsuite time="84">'
                                 '<testcase name="TestSlow" time="84"><failure/></testcase>'
                                 '</testsuite></testsuites>'),
            f"{root}/{own}": '{"case":"TestSlow","status":"fail","seconds":84}\n',
            f"{root}/{replay}": '{"case":"TestSlow","status":"pass","seconds":1}\n{"complete":true}\n',
        }
        label = "//pkg:go_test"
        events = [result(label, status="FAILED",
                         testActionOutput=[{"name": name} for name in ("test.xml", own, replay)]),
                  summary(label, "FAILED")]
        status, output = self.judge(files, bep=events)
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)
        self.assertIn("missing completion footer", output)

    def test_an_unlisted_replay_clock_cannot_replace_an_xml_time(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/go_test/test.outputs/foreign.replay/casecap/go-cases.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":1}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files, bep=[result("//pkg:go_test", status="PASSED")])
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)

    def test_a_numbered_native_clock_cannot_replace_a_go_xml_time(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/go_test/test.outputs/casecap/go-1234.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":1}\n'
                '{"case":"TestIndependent","status":"pass","seconds":61}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)
        self.assertIn("TestIndependent took 61.0 s", output)

    def test_a_clock_that_the_attempt_did_not_write_cannot_replace_an_xml_time(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(84, ("TestSlow", 84)),
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":1}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files, bep=[result("//pkg:go_test", status="PASSED")])
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 84.0 s", output)

    def test_a_native_clock_does_not_hide_an_empty_xml_report(self):
        files = {
            "logs/pkg/go_test/test.xml": "<testsuites/>",
            "logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl": (
                '{"case":"TestFast","status":"pass","seconds":3}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files, bep=[result("//pkg:go_test", status="PASSED", testAttemptDurationMillis="80000")])
        self.assertEqual(status, 1, output)
        self.assertIn("took 80.0 s in one attempt", output)
        self.assertIn("holds no case", output)
        self.assertIn("1 from native Go case clocks", output)

    def test_a_complete_native_clock_survives_missing_or_unparseable_xml(self):
        for xml in (None, "<testsuites>"):
            with self.subTest(xml=xml):
                files = {"logs/pkg/go_test/test.outputs/casecap/go-cases.jsonl":
                         '{"case":"TestSlow","status":"pass","seconds":61}\n{"complete":true}\n'}
                if xml is not None:
                    files["logs/pkg/go_test/test.xml"] = xml
                attempt = result("//pkg:go_test", status="PASSED", testAttemptDurationMillis="80000")
                status, output = self.judge(files, bep=[attempt])
                self.assertEqual(status, 1, output)
                self.assertIn("TestSlow took 61.0 s, over 60 s", output)
                self.assertIn("took 80.0 s in one attempt", output)

    def test_a_failed_retrys_incomplete_clock_keeps_xml_and_complete_sibling_clocks(self):
        first = "logs/pkg/go_test/run-1-shard-1-attempt-1/"
        retry = "logs/pkg/go_test/run-1-shard-1-attempt-2/"
        files = {
            first + "test.xml": go_report(31, ("TestFast", 31)),
            first + "test.outputs/casecap/go-111.jsonl": '{"case":"TestFast","status":"fail","seconds":31}\n',
            first + "test.outputs/casecap/go-222.jsonl": (
                '{"case":"TestOther","status":"pass","seconds":30}\n{"complete":true}\n'
            ),
            retry + "test.xml": go_report(32, ("TestFast", 32)),
        }
        label = "//pkg:go_test"
        events = [result(label, status="FAILED", testAttemptDurationMillis="93000"),
                  result(label, attempt=2, status="PASSED"), summary(label, "FLAKY")]
        status, output = self.judge(files, bep=events)
        self.assertEqual(status, 0, output)
        self.assertIn("missing completion footer", output)
        self.assertIn("1 from native Go case clocks", output)

    def test_a_collected_retrys_unsuffixed_report_belongs_to_its_first_attempt(self):
        files = {
            "logs/pkg/go_test/test.xml": go_report(31, ("TestFast", 31)),
            "logs/pkg/go_test/run-1-shard-1-attempt-2/test.xml": go_report(32, ("TestFast", 32)),
        }
        label = "//pkg:go_test"
        events = [result(label, status="FAILED", testAttemptDurationMillis="93000"),
                  result(label, attempt=2, status="PASSED"), summary(label, "FLAKY")]
        status, output = self.judge(files, bep=events)
        self.assertEqual(status, 0, output)
        self.assertIn("1, 1, 1) FAILED", output)

    def test_a_legacy_collected_first_report_keeps_its_identity_when_the_retry_report_is_missing(self):
        files = {"failed-tests/pkg/go_test/test.xml": go_report(31, ("TestFast", 31))}
        label = "//pkg:go_test"
        events = [result(label, status="FAILED", testAttemptDurationMillis="93000"),
                  result(label, attempt=2, status="PASSED", testAttemptDurationMillis="32000"), summary(label, "FLAKY")]
        status, output = self.judge(files, bep=events, dirs=("failed-tests",))
        self.assertEqual(status, 0, output)
        self.assertIn("attempt (1, 1, 1) FAILED", output)
        self.assertIn("judged by its attempt time: 32.0 s", output)

    def test_an_advertised_missing_go_clock_is_reported_before_xml_fallback(self):
        clock = "test.outputs/casecap/go-cases.jsonl"
        attempt = result("//pkg:go_test", status="PASSED", testActionOutput=[{"name": "test.xml"}, {"name": clock}])
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(59, ("TestFast", 59))}, bep=[attempt])
        self.assertEqual(status, 0, output)
        self.assertIn("Go clock unavailable", output)
        self.assertIn(clock, output)
        self.assertIn("timed 1 cases", output)

    def test_an_unlisted_bun_case_over_60_s_is_refused_by_name(self):
        status, output = self.judge({"logs/pkg/bun_test/shard_1_of_2/test.xml": BUN_REPORT})
        self.assertEqual(status, 1)
        self.assertIn("//pkg:bun_test a.test.ts > group > slow took 61.5 s", output)

    def test_a_target_that_ran_and_left_no_report_is_unreadable(self):
        status, output = self.judge({"logs/pkg/go_test/test.log": "PASS\n"})
        self.assertEqual(status, 2)
        self.assertIn("//pkg:go_test", output)

    def test_a_report_with_no_case_is_unreadable(self):
        status, _ = self.judge({"logs/pkg/go_test/test.xml": "<testsuites></testsuites>"})
        self.assertEqual(status, 2)

    def test_no_report_at_all_is_unreadable(self):
        status, output = self.judge({"logs/README": ""})
        self.assertEqual(status, 2)
        self.assertIn("read no test.xml", output)

    def test_bep_reports_targets_without_results_and_judges_a_cached_one(self):
        interrupted = {"id": {"testSummary": {"label": "//pkg:interrupted"}}, "aborted": {"reason": "USER_INTERRUPTED"}}
        events = [result("//pkg:go_test", cachedLocally=True), summary("//pkg:unknown", "NO_STATUS"), interrupted]
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(61, ("TestSlow", 61))}, bep=events)
        self.assertEqual(status, 1)
        self.assertIn("this job did not run it", output)
        self.assertIn("2 target(s) without a test result, not judged: //pkg:interrupted, //pkg:unknown", output)
        self.assertNotIn("never started", output)

    def test_a_build_event_file_cut_inside_an_event_is_unreadable(self):
        started = json.dumps({"id": {"started": {}}, "started": {"command": "test"}}) + "\n"
        status, output = self.judge({"logs/README": ""}, bep_text=started + '{"id": {"testResult": {"label"')
        self.assertEqual(status, 2)
        self.assertIn("ends before Bazel's last event", output)

    def test_one_report_under_two_directories_counts_once(self):
        def shard(number):
            return {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": number, "attempt": 1}},
                    "testResult": {"testActionOutput": [{"name": "test.xml"}]}}
        report = go_report(5, ("TestFast", 5))
        status, output = self.judge({"passed/pkg/go_test/test.xml": report, "failed/pkg/go_test/test.xml": report},
                                    bep=[shard(1), shard(2)], dirs=("passed", "failed"))
        self.assertEqual(status, 2)
        self.assertIn("attempt (1, 2, 1) wrote a test.xml that the directories do not hold", output)

    def test_with_a_build_event_file_an_absent_directory_is_no_error(self):
        result = {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": 1, "attempt": 1}},
                  "testResult": {"testActionOutput": [{"name": "test.xml"}]}}
        status, _ = self.judge({"logs/pkg/go_test/test.xml": go_report(5, ("TestFast", 5))}, bep=[result],
                               dirs=("logs", "absent"))
        self.assertEqual(status, 0)

    def test_an_all_passing_run_with_no_failed_reports_still_checks_the_case_clock(self):
        label = "//pkg:go_test"
        reports = "test-reports/pkg/go_test"
        clock = "test.outputs/casecap/go-cases.jsonl"
        events = [result(label, status="PASSED", testActionOutput=[{"name": "test.xml"}, {"name": clock}]),
                  summary(label, "PASSED")]
        files = {f"{reports}/test.xml": go_report(62.7, ("TestMargin", 62.7))}
        status, output = self.judge(files, bep=events, dirs=("test-reports", "failed-tests"))
        self.assertEqual(status, 1, output)
        self.assertIn("TestMargin took 62.7 s, over 60 s", output)
        files[f"{reports}/{clock}"] = '{"case":"TestMargin","status":"pass","seconds":62.7,"wait":3.7}\n{"complete":true}\n'
        status, output = self.judge(files, bep=events, dirs=("test-reports", "failed-tests"))
        self.assertEqual(status, 0, output)
        self.assertIn("1 from native Go case clocks", output)

    def test_a_result_with_no_outputs_is_unreadable_not_an_error(self):
        result = {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": 1, "attempt": 1}},
                  "testResult": {"testActionOutput": None, "executionInfo": None}}
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(5, ("TestFast", 5))}, bep=[result])
        self.assertEqual(status, 2)
        self.assertIn("attempt (1, 1, 1) ran and left no test.xml", output)

    def test_a_build_event_file_without_its_last_event_is_unreadable(self):
        started = {"id": {"started": {}}, "started": {"command": "test"},
                   "children": [{"pattern": {"pattern": ["//pkg:go_test"]}}]}
        status, output = self.judge({}, bep=[started], dirs=("absent",), last=False)
        self.assertEqual(status, 2)
        self.assertIn("ends before Bazel's last event", output)

    def test_a_row_under_60_s_is_the_case_limit(self):
        rows = "//pkg:go_test\tTestSlow\t40\tINFRA-0 cuts it\n"
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(45, ("TestSlow", 45))}, rows)
        self.assertEqual(status, 1)
        self.assertIn("over the 40 s its row", output)

    def test_of_two_reports_of_one_case_the_slower_counts(self):
        fast, slow = go_report(4, ("TestSlow", 4)), go_report(90, ("TestSlow", 90))
        status, output = self.judge({"fast/pkg/go_test/test.xml": fast, "slow/pkg/go_test/test.xml": slow}, LISTED,
                                    bep=[result("//pkg:go_test")], dirs=("fast", "slow"))
        self.assertEqual(status, 1)
        self.assertIn("TestSlow took 90.0 s", output)

    def test_a_time_that_is_no_finite_number_is_unreadable(self):
        for time in ("NaN", "inf", "-1"):
            with self.subTest(time=time):
                status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(time, ("TestSlow", time))}, LISTED)
                self.assertEqual(status, 2)
                self.assertIn("no finite number of seconds", output)

    def test_a_report_in_an_unknown_encoding_is_unreadable(self):
        report = '<?xml version="1.0" encoding="no-such-encoding"?>' + go_report(5, ("TestFast", 5))
        status, output = self.judge({"logs/pkg/go_test/test.xml": report})
        self.assertEqual(status, 2)
        self.assertIn("does not parse", output)

    def test_only_a_cached_attempt_is_called_cached(self):
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": go_report(3, ("TestFast", 3)),
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml": go_report(90, ("TestSlow", 90))}
        status, output = self.judge(files, LISTED, bep=[result("//pkg:go_test", 1, cachedLocally=True),
                                                        result("//pkg:go_test", 2)])
        self.assertEqual(status, 1)
        refusal = next(line for line in output.splitlines() if "TestSlow took" in line)
        self.assertNotIn("cache", refusal)

    def test_a_timed_out_target_with_bazels_report_alone_is_unreadable(self):
        report = ('<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" status="run" '
                  'duration="300" time="300"></testcase></testsuite></testsuites>')
        status, output = self.judge({"logs/pkg/go_test/test.xml": report}, bep=[result("//pkg:go_test", status="TIMEOUT")])
        self.assertEqual(status, 2)
        self.assertIn("timed out", output)

    def test_a_target_whose_report_holds_no_case_is_judged_by_its_time(self):
        empty = {"logs/pkg/go_test/test.xml": "<testsuites></testsuites>"}
        whole = "//pkg:go_test\t*\t75\tINFRA-0 cuts it\n"
        for millis, rows, expected, line in (("10000", "", 0, "holds no case; judged by its attempt time: 10.0 s"),
                                             ("61000", "", 1, "took 61.0 s in one attempt"),
                                             ("61000", whole, 0, "listed in bazel/slow-tests.tsv for 75 s")):
            with self.subTest(millis=millis, rows=rows):
                status, output = self.judge(empty, rows, bep=[result("//pkg:go_test", testAttemptDurationMillis=millis)])
                self.assertEqual(status, expected)
                self.assertIn(line, output)

    def test_a_passing_target_whose_report_is_missing_is_judged_by_its_attempt_time(self):
        for millis, expected in (("1000", 0), (None, 2)):
            with self.subTest(millis=millis):
                fields = {"testAttemptDurationMillis": millis} if millis else {}
                status, output = self.judge({"logs/README": ""}, bep=[result("//pkg:go_test", **fields),
                                                                      summary("//pkg:go_test", "PASSED")])
                self.assertEqual(status, expected)
                self.assertIn("wrote a test.xml that the directories do not hold", output)

    def test_a_row_matches_its_own_label_not_one_with_the_same_path(self):
        rows = "//pkg:nested/go_test\tTestSlow\t75\tslow\n"
        status, _ = self.judge({"logs/pkg/nested/go_test/test.xml": go_report(70, ("TestSlow", 70))}, rows,
                               bep=[result("//pkg/nested:go_test")])
        self.assertEqual(status, 1)

    def test_a_timed_out_shard_is_unreadable_beside_a_shard_with_cases(self):
        bazel_report = ('<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" '
                        'status="run" duration="300" time="300"></testcase></testsuite></testsuites>')
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": go_report(3, ("TestFast", 3)),
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml": bazel_report}
        status, output = self.judge(files, bep=[result("//pkg:go_test", 1), result("//pkg:go_test", 2, status="TIMEOUT")])
        self.assertEqual(status, 2)
        self.assertIn("timed out", output)

    def test_a_paused_test_under_a_row_below_60_s_is_timed_by_its_longest_case(self):
        rows = "//pkg:go_test\tTestSlow\t40\tslow\n"
        files = {"logs/pkg/go_test/test.xml": go_report(50, ("TestSlow", 10)),
                 "logs/pkg/go_test/test.log": "=== RUN   TestSlow\n=== PAUSE TestSlow\n=== CONT  TestSlow\n"}
        status, _ = self.judge(files, rows)
        self.assertEqual(status, 0)

    def test_a_key_shared_by_two_configurations_is_not_called_cached(self):
        cached = result("//pkg:go_test", cachedLocally=True)
        cached["id"]["testResult"]["configuration"] = {"id": "one"}
        fresh = result("//pkg:go_test")
        fresh["id"]["testResult"]["configuration"] = {"id": "two"}
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(90, ("TestOther", 90))}, bep=[cached, fresh])
        refusal = next(line for line in output.splitlines() if "TestOther took" in line)
        self.assertNotIn("cache", refusal)

    def test_another_runners_case_over_60_s_is_refused(self):
        report = ('<testsuites id="" name="" tests="1" failures="0" time="71"><testsuite name="a.spec.ts" hostname="chromium" '
                  'tests="1" time="70.5"><testcase name="slow step" classname="a.spec.ts" time="70.5"></testcase>'
                  '</testsuite></testsuites>')
        status, output = self.judge({"logs/pkg/e2e_test/test.xml": report}, bep=[result("//pkg:e2e_test", status="PASSED")])
        self.assertEqual(status, 1)
        self.assertIn("//pkg:e2e_test a.spec.ts > slow step took 70.5 s", output)

    def test_a_command_case_may_take_up_to_the_deadline_its_report_records(self):
        status, output = self.judge({COMMAND_XML: command_report(101.8, 800)}, bep=[result("//docs/site:build")])
        self.assertEqual(status, 0, output)
        self.assertIn("//docs/site:build command > command took 101.8 s, within the 800 s deadline its command "
                      "report records", output)
        self.assertIn(COMMAND_COUNTS, output)

    def test_a_go_case_does_not_inherit_its_commands_deadline(self):
        files = {
            COMMAND_XML: command_report(101.8, 800),
            "logs/docs/site/build/test.outputs/casecap/go-1234.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":61}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("command > command took 101.8 s, within the 800 s deadline", output)
        self.assertIn("TestSlow took 61.0 s, over 60 s", output)

    def test_a_model_replay_clock_survives_a_bad_command_deadline(self):
        files = {
            COMMAND_XML: command_report(101.8, "800s"),
            "logs/docs/site/build/test.outputs/stall-notice-envoy.replay/casecap/go-cases.jsonl": (
                '{"case":"TestSlow","status":"pass","seconds":61}\n{"complete":true}\n'
            ),
        }
        status, output = self.judge(files)
        self.assertEqual(status, 1, output)
        self.assertIn("TestSlow took 61.0 s, over 60 s", output)
        self.assertIn("legion.command-deadline", output)

    def test_a_command_case_without_a_deadline_keeps_the_60_s_limit(self):
        for took, expected in ((59.9, 0), (101.8, 1)):
            with self.subTest(took=took):
                status, output = self.judge({COMMAND_XML: command_report(took)})
                self.assertEqual(status, expected, output)
                self.assertIn(COMMAND_COUNTS, output)
                if expected:
                    self.assertIn("//docs/site:build command > command took 101.8 s, over 60 s, and "
                                  "bazel/slow-tests.tsv does not name it", output)

    def test_a_command_case_over_its_recorded_deadline_is_refused(self):
        killed = [result("//docs/site:build", status="FAILED"), summary("//docs/site:build", "FAILED")]
        status, output = self.judge({COMMAND_XML: command_report(801.5, 800, failed=True)}, bep=killed)
        self.assertEqual(status, 1, output)
        self.assertIn("//docs/site:build command > command took 801.5 s, over the 800 s deadline its command report "
                      "records: cut it to 800 s or less", output)
        self.assertIn("attempt (1, 1, 1) FAILED, failing command > command", output)
        self.assertIn(COMMAND_COUNTS, output)

    def test_a_passing_command_case_recorded_just_over_its_deadline_is_refused(self):
        passed = [result("//docs/site:build", status="PASSED"), summary("//docs/site:build", "PASSED")]
        status, output = self.judge({COMMAND_XML: command_report(61.68, 61)}, bep=passed)
        self.assertEqual(status, 1, output)
        self.assertIn("//docs/site:build command > command took 61.7 s, over the 61 s deadline its command report "
                      "records: cut it to 61 s or less", output)
        self.assertIn(COMMAND_COUNTS, output)

    def test_a_command_deadline_of_60_s_or_less_keeps_the_60_s_limit(self):
        for took, deadline, expected in ((45, 30, 0), (60, 60, 0), (61.5, 30, 1), (61.5, 60, 1)):
            with self.subTest(took=took, deadline=deadline):
                status, output = self.judge({COMMAND_XML: command_report(took, deadline)})
                self.assertEqual(status, expected, output)
                self.assertNotIn("deadline its command report records", output)
                self.assertIn(COMMAND_COUNTS, output)
                if expected:
                    self.assertIn("//docs/site:build command > command took 61.5 s, over 60 s, and "
                                  "bazel/slow-tests.tsv does not name it: cut it to 60 s or less", output)

    def test_a_flaky_command_case_whose_first_attempt_reached_a_short_deadline_passes(self):
        files = {"logs/pkg/command_test/run-1-shard-1-attempt-1/test.xml": command_report(30.4, 30, failed=True),
                 "logs/pkg/command_test/run-1-shard-1-attempt-2/test.xml": command_report(5.2, 30)}
        status, output = self.judge(files, bep=[result("//pkg:command_test", status="FAILED"),
                                                result("//pkg:command_test", attempt=2, status="PASSED"),
                                                summary("//pkg:command_test", "FLAKY")])
        self.assertEqual(status, 0, output)
        self.assertNotIn("slow test case:", output)
        self.assertIn("(Go 0, Bun 0, command 2, other runners' 0;", output)

    def test_the_command_report_furthest_over_its_own_limit_counts_and_on_a_tie_the_lower_limit(self):
        first = "logs/pkg/command_test/run-1-shard-1-attempt-1/test.xml"
        second = "logs/pkg/command_test/run-1-shard-1-attempt-2/test.xml"
        flaky = [result("//pkg:command_test", status="FAILED"), result("//pkg:command_test", attempt=2, status="PASSED"),
                 summary("//pkg:command_test", "FLAKY")]
        for (took, deadline), (took2, deadline2), within in (((100, 800), (50, None), None),  # 50 s of 60 s: nearer its limit
                                                             ((790, 800), (30, None), "took 790.0 s, within the 800 s"),
                                                             ((800, 800), (60, None), None)):  # a tie: the lower limit's
            with self.subTest(first=(took, deadline), second=(took2, deadline2)):
                files = {first: command_report(took, deadline, failed=True), second: command_report(took2, deadline2)}
                status, output = self.judge(files, bep=flaky)
                self.assertEqual(status, 0, output)
                if within:
                    self.assertIn(f"//pkg:command_test command > command {within} deadline its command report records",
                                  output)
                else:
                    self.assertNotIn("deadline its command report records", output)
        for (took, deadline), (took2, deadline2), message in (((100, 800), (90, None), "took 90.0 s, over 60 s, and"),
                                                              ((100, None), (100.5, 800), "took 100.0 s, over 60 s, and"),
                                                              ((70, 61), (70.5, 800), "took 70.0 s, over the 61 s deadline"),
                                                              ((59, 30), (61, None), "took 61.0 s, over 60 s, and"),
                                                              ((810, 800), (70, None), "took 70.0 s, over 60 s, and"),
                                                              ((100, 800), (100, None), "took 100.0 s, over 60 s, and"),
                                                              ((100, None), (100, 800), "took 100.0 s, over 60 s, and")):
            with self.subTest(first=(took, deadline), second=(took2, deadline2)):
                files = {first: command_report(took, deadline, failed=True), second: command_report(took2, deadline2)}
                status, output = self.judge(files, bep=flaky)
                self.assertEqual(status, 1, output)
                self.assertIn(f"//pkg:command_test command > command {message}", output)
                self.assertNotIn("within the 800 s deadline", output)
        files = {first: command_report(150, 800, failed=True), second: command_report(70)}
        status, output = self.judge(files, rows="//pkg:command_test\tcommand > command\t100\tslow\n", bep=flaky)
        self.assertEqual(status, 1, output)  # the row is each report's limit, so the 150 s report counts
        self.assertIn("//pkg:command_test command > command took 150.0 s, over the 100 s its row", output)

    def test_a_skipped_command_case_with_no_time_holds_no_case(self):
        report = command_report(70, 800).replace('<testcase name="command" time="70">', '<testcase name="command"><skipped/>')
        status, output = self.judge({COMMAND_XML: report})
        self.assertEqual(status, 2, output)
        self.assertIn("test.xml holds no case", output)
        self.assertIn(COMMAND_COUNTS, output)

    def test_a_malformed_command_deadline_is_unreadable(self):
        duplicate = command_report(101.8, 800).replace("</properties>", '<property name="legion.command-deadline" '
                                                         'value="900"/></properties>')
        reports = {value: command_report(101.8, value)
                   for value in ("0", "-1", "8.5", "", "800s", " 800", "\u0668\u0660\u0660", "8\u0660\u0660", "86401",
                                 "1" + "0" * 309, "9" * 5000)}
        reports["no value"] = command_report(101.8, 800).replace(' value="800"', "")
        for value, report in (*reports.items(), ("twice", duplicate)):
            with self.subTest(value=value):
                status, output = self.judge({COMMAND_XML: report})
                self.assertEqual(status, 2, output)
                self.assertIn("slow tests UNREADABLE: //docs/site:build: <testcase name='command'> has", output)
                self.assertIn("properties, not one" if value == "twice" else "no whole number of seconds above 0", output)
                self.assertIn(COMMAND_COUNTS, output)
        status, output = self.judge({COMMAND_XML: reports["8.5"]},
                                    bep=[result("//docs/site:build", testAttemptDurationMillis="101800")])
        self.assertEqual(status, 1, output)
        self.assertIn("//docs/site:build took 101.8 s in one attempt (<testcase name='command'> has "
                      "legion.command-deadline '8.5'", output)
        for value in ("1" + "0" * 309, "9" * 5000):  # past a float's range, and past int()'s 4300 digits
            with self.subTest(digits=len(value)):
                status, output = self.judge({COMMAND_XML: reports[value]})
                self.assertEqual(status, 2, output[:2000])
                self.assertIn(f"legion.command-deadline {value[:40]!r}... ({len(value)} characters), no whole number "
                              "of seconds above 0 and up to 86400", output)
                self.assertNotIn(value[:100], output)
                self.assertNotIn("Exceeds the limit", output)
        status, output = self.judge({COMMAND_XML: command_report(101.8, 86400)})
        self.assertEqual(status, 0, output)
        self.assertIn("command > command took 101.8 s, within the 86400 s deadline its command report records", output)

    def test_a_row_over_a_day_or_in_other_digits_is_malformed_with_the_readers_own_message(self):
        for seconds, shown in (("86401", "'86401'"), ("1" + "0" * 400, f"{'1' + '0' * 39!r}... (401 characters)"),
                               ("9" * 5000, f"{'9' * 40!r}... (5000 characters)"),
                               ("1\u0660", "'1\u0660'")):  # an Arabic-Indic zero: int() reads it as 10
            with self.subTest(seconds=seconds[:12]), tempfile.TemporaryDirectory() as top:
                Path(top, "logs/pkg/go_test").mkdir(parents=True)
                Path(top, "logs/pkg/go_test/test.xml").write_text(go_report(75, ("TestSlow", 75)))
                Path(top, "rows.tsv").write_text(f"//pkg:go_test\tTestSlow\t{seconds}\tINFRA-0 cuts it\n")
                argv = ["slow_tests.py", "cases", "--exceptions", f"{top}/rows.tsv", f"{top}/logs"]
                output = io.StringIO()
                with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(output):
                    status = slow_tests.main()
                self.assertEqual(status, 2, output.getvalue()[:2000])
                self.assertIn(f"slow tests UNREADABLE: {top}/rows.tsv:1: {shown} is no whole number of seconds above 0 "
                              "and up to 86400", output.getvalue())
                self.assertNotIn("Exceeds the limit", output.getvalue())
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(75, ("TestSlow", 75))},
                                    "//pkg:go_test\tTestSlow\t86400\tINFRA-0 cuts it\n")
        self.assertEqual(status, 0, output)

    def test_only_the_cases_own_deadline_property_raises_its_limit(self):
        deadline = '<properties><property name="legion.command-deadline" value="800"/></properties>'
        on_suite = command_report(70).replace('<testcase name="command"', f'{deadline}<testcase name="command"')
        renamed = command_report(70, 800).replace('name="legion.command-deadline"', 'name="legion.command-timeout"')
        deeper = command_report(70).replace('time="70"></testcase>', f'time="70"><system-out>{deadline}</system-out></testcase>')
        for place, report in (("on the testsuite", on_suite), ("another name", renamed), ("below the case's properties", deeper)):
            with self.subTest(place=place):
                self.assertIn("800", report)
                status, output = self.judge({COMMAND_XML: report})
                self.assertEqual(status, 1, output)
                self.assertIn("//docs/site:build command > command took 70.0 s, over 60 s, and bazel/slow-tests.tsv "
                              "does not name it", output)
                self.assertNotIn("deadline its command report records", output)
                self.assertIn(COMMAND_COUNTS, output)

    def test_a_row_decides_a_command_case_whose_report_also_records_a_deadline(self):
        for row, took, deadline, expected, message in (
                (100, 101.8, 800, 1, "took 101.8 s, over the 100 s its row in bazel/slow-tests.tsv gives: cut it to 100 s"),
                (900, 850.0, 800, 0, "took 850.0 s and is listed in bazel/slow-tests.tsv for 900 s"),
                (100, 90.0, 30, 0, "took 90.0 s and is listed in bazel/slow-tests.tsv for 100 s"),
                (900, 850.0, "8.5", 0, "took 850.0 s and is listed in bazel/slow-tests.tsv for 900 s")):
            with self.subTest(row=row, deadline=deadline):
                rows = f"//docs/site:build\tcommand > command\t{row}\tINFRA-0 cuts it\n"
                status, output = self.judge({COMMAND_XML: command_report(took, deadline)}, rows)
                self.assertEqual(status, expected, output)
                self.assertIn(f"//docs/site:build command > command {message}", output)
                self.assertNotIn("deadline its command report records", output)
                self.assertNotIn("UNREADABLE", output)
                self.assertIn(COMMAND_COUNTS, output)

    def test_only_the_shape_command_result_sh_writes_is_a_command_report(self):
        deadline = '<properties><property name="legion.command-deadline" value="800"/></properties>'
        two_cases = command_report(70, 800).replace("</testsuite>", '<testcase name="other" time="1"/></testsuite>')
        nested = command_report(70, 800).replace('<testsuite name="command"', '<testsuite name="outer"><testsuite name="command"')
        nested = nested.replace("</testsuite>", "</testsuite></testsuite>")
        renamed = command_report(70, 800).replace('<testsuites name="command"', '<testsuites name="other"')
        beside = (f'<testsuites name="command"><testsuite name="command"/>'
                  f'<testcase name="command" time="70">{deadline}</testcase></testsuites>')
        wrapped = command_report(70, 800).replace('<testsuite name="command"', '<wrapper><testsuite name="command"')
        wrapped = wrapped.replace("</testsuite>", "</testsuite></wrapper>")
        sibling = command_report(70, 800).replace("</testsuites>", '<testsuite name="command"/></testsuites>')
        suite_named = command_report(70, 800).replace('<testsuite name="command"', '<testsuite name="x"')
        case_named = command_report(70, 800).replace('<testcase name="command"', '<testcase name="y"')
        root_tag = command_report(70, 800).replace('<testsuites name="command"', '<report name="command"')
        root_tag = root_tag.replace("</testsuites>", "</report>")
        over = "took 70.0 s, over 60 s, and bazel/slow-tests.tsv does not name it"
        for shape, report, expected, message in (("two cases", two_cases, 1, over), ("nested suite", nested, 1, over),
                                                 ("another root name", renamed, 1, over),
                                                 ("case beside the suite", beside, 1, f"//docs/site:build command {over}"),
                                                 ("suite under another element", wrapped, 2, "test.xml holds no case"),
                                                 ("a second, empty suite", sibling, 1, f"command > command {over}"),
                                                 ("another suite name", suite_named, 1, f"x > command {over}"),
                                                 ("another case name", case_named, 1, f"command > y {over}"),
                                                 ("another root tag", root_tag, 1, f"command > command {over}")):
            with self.subTest(shape=shape):
                status, output = self.judge({COMMAND_XML: report})
                self.assertEqual(status, expected, output)
                self.assertIn(message, output)
                self.assertNotIn("deadline its command report records", output)
                self.assertIn("(Go 0, Bun 0, command 0, other runners' 1;", output)

    def test_a_timed_out_target_with_no_report_is_named_not_unreadable(self):
        timed_out = result("//pkg:go_test", status="TIMEOUT", testActionOutput=[], testAttemptDurationMillis="300000")
        status, output = self.judge({"logs/README": ""}, bep=[timed_out, summary("//pkg:go_test", "TIMEOUT")])
        self.assertEqual(status, 0)
        self.assertIn("//pkg:go_test (TIMEOUT)", output)

    def test_a_passing_shard_of_a_failed_target_is_judged_and_the_failure_stays_named(self):
        broken = ('<testsuites><testsuite tests="2" time="4.3" name="example.com/pkg">'
                  '<testcase classname="pkg" name="TestBroken" time="4.2"><failure message="Failed">the fixture is broken'
                  '</failure></testcase><testcase classname="pkg" name="TestFine" time="0.1"></testcase>'
                  '</testsuite></testsuites>')
        failed_shard = result("//pkg:go_test", 1, status="FAILED", testAttemptDurationMillis="5000")
        passed_shard = result("//pkg:go_test", 2, status="PASSED", testAttemptDurationMillis="61000")
        bep = [failed_shard, passed_shard, summary("//pkg:go_test", "FAILED")]
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": broken,
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.log": "PASS\n"}
        for sibling, expected in ((None, 1), (go_report(59, ("TestSibling", 59)), 0)):
            with self.subTest(sibling_report=sibling is not None):
                given = dict(files)
                if sibling is not None:
                    given["logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml"] = sibling
                status, output = self.judge(given, bep=bep)
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 1) FAILED, failing TestBroken", output)
                if sibling is None:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_in_a_failed_target_only_an_attempt_that_failed_itself_is_named_not_judged(self):
        failed_shard = result("//pkg:go_test", 1, status="FAILED", testAttemptDurationMillis="5000", testActionOutput=[])
        failed = summary("//pkg:go_test", "FAILED")
        no_status = result("//pkg:go_test", 2, testActionOutput=[], testAttemptDurationMillis="61000")
        named_no_status = result("//pkg:go_test", 2, status="NO_STATUS", testActionOutput=[], testAttemptDurationMillis="61000")
        slow = result("//pkg:go_test", 2, status="PASSED", testActionOutput=[], testAttemptDurationMillis="61000")
        untimed = result("//pkg:go_test", 3, status="PASSED", testActionOutput=[])
        for name, bep in (("no status", [failed_shard, no_status, failed]),
                          ("NO_STATUS", [failed_shard, named_no_status, failed]),
                          ("a known time beside an unknown one", [failed_shard, slow, untimed, failed])):
            with self.subTest(name):
                status, output = self.judge({"logs/README": ""}, bep=bep)
                self.assertEqual(status, 1)
                self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_an_attempt_whose_configurations_disagree_keeps_the_failed_targets_rule(self):
        events = []
        for config, status in (("a", "FAILED"), ("b", "PASSED")):
            attempt = result("//pkg:go_test", status=status, testActionOutput=[], testAttemptDurationMillis="61000")
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            final = summary("//pkg:go_test", "FAILED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events += [attempt, final]
        status, output = self.judge({"logs/README": ""}, bep=events)
        self.assertEqual(status, 0)
        self.assertIn("has the statuses FAILED, PASSED", output)
        self.assertIn("Bazel failed it, so it is named, not judged", output)

    def test_an_unreadable_failed_report_does_not_stop_its_sibling_from_being_judged(self):
        encoded = '<?xml version="1.0" encoding="Shift_JIS"?><testsuites></testsuites>'
        bep = [result("//pkg:go_test", 1, status="FAILED", testAttemptDurationMillis="5000"),
               result("//pkg:go_test", 2, status="PASSED", testAttemptDurationMillis="61000"),
               summary("//pkg:go_test", "FAILED")]
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": encoded,
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml": go_report(61, ("TestSlow", 61))}
        status, output = self.judge(files, bep=bep)
        self.assertEqual(status, 1)
        self.assertIn("//pkg:go_test TestSlow took 61.0 s", output)

    def test_a_missing_status_is_no_disagreement_between_configurations(self):
        events = []
        for config, fields in (("a", {}), ("b", {"status": "PASSED"})):
            attempt = result("//pkg:go_test", testActionOutput=[], testAttemptDurationMillis="61000", **fields)
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            final = summary("//pkg:go_test", "FAILED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events += [attempt, final]
        status, output = self.judge({"logs/README": ""}, bep=events)
        self.assertEqual(status, 1)
        self.assertNotIn("has the statuses", output)
        self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_a_failed_report_of_deeply_nested_go_suites_still_names_its_failing_case(self):
        depth = 1200
        nested = ('<testsuites>' + '<testsuite name="s">' * depth +
                  '<testcase classname="pkg" name="TestNestedFailure" time="1"><failure>broken</failure></testcase>' +
                  '</testsuite>' * depth + '</testsuites>')
        bep = [result("//pkg:go_test", 1, status="FAILED", testAttemptDurationMillis="5000"),
               result("//pkg:go_test", 2, status="PASSED", testAttemptDurationMillis="61000"),
               summary("//pkg:go_test", "FAILED")]
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": nested,
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml": go_report(61, ("TestSlow", 61))}
        status, output = self.judge(files, bep=bep)
        self.assertEqual(status, 1)
        self.assertIn("failing TestNestedFailure", output)
        self.assertIn("//pkg:go_test TestSlow took 61.0 s", output)

    def test_a_failed_target_with_a_case_over_60_s_and_no_row_is_refused(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(61, ("TestSlow", 61))},
                                    bep=[result("//pkg:go_test", status="FAILED"), summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 1)
        self.assertIn("TestSlow took 61.0 s", output)

    def test_a_flaky_targets_attempt_without_a_report_is_judged_by_its_time(self):
        for millis, expected in (("61000", 1), ("30000", 0)):
            with self.subTest(millis=millis):
                first = result("//pkg:go_test", status="FAILED", testActionOutput=[], testAttemptDurationMillis=millis)
                second = result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="5000")
                status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(5, ("TestFast", 5))},
                                            bep=[first, second, summary("//pkg:go_test", "FLAKY")])
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 1) ran and left no test.xml", output)

    def test_two_configurations_of_one_attempt_each_need_a_time(self):
        first, second = result("//pkg:go_test", testAttemptDurationMillis="31000"), result("//pkg:go_test")
        first["id"]["testResult"]["configuration"], second["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
        files = {f"logs/pkg/go_test/{digit * 64}/test.xml": "<testsuites></testsuites>" for digit in "ab"}
        status, output = self.judge(files, bep=[first, second, summary("//pkg:go_test", "PASSED")])
        self.assertEqual(status, 2)
        self.assertIn("gives no time for attempt(s) (1, 1, 1)", output)

    def test_a_huge_attempt_time_is_unreadable_not_a_crash(self):
        with self.assertRaisesRegex(ValueError, "no whole number of milliseconds"):  # main() exits 2 on it
            self.judge({"logs/pkg/go_test/test.xml": "<testsuites></testsuites>"},
                       bep=[result("//pkg:go_test", testAttemptDurationMillis="9" * 400)])

    def test_one_attempt_with_two_statuses_is_unreadable_unless_bazel_failed_it(self):
        for final, expected in (("PASSED", 2), ("FAILED", 0)):
            with self.subTest(final=final):
                first = result("//pkg:go_test", status="TIMEOUT", testAttemptDurationMillis="42000")
                second = result("//pkg:go_test", status="PASSED", testAttemptDurationMillis="31000")
                first["id"]["testResult"]["configuration"], second["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
                files = {f"logs/pkg/go_test/{digit * 64}/test.xml": go_report(3, ("TestFast", 3)) for digit in "ab"}
                status, output = self.judge(files, bep=[first, second, summary("//pkg:go_test", final)])
                self.assertEqual(status, expected)
                self.assertIn("has the statuses PASSED, TIMEOUT", output)

    def test_a_playwright_case_over_60_s_needs_its_row_and_a_skipped_case_is_not_timed(self):
        report = ('<testsuites id="" name="" tests="2" failures="0" skipped="1" errors="0" time="71.0">'
                  '<testsuite name="board.e2e.ts" hostname="chromium" tests="2" failures="0" skipped="1" time="70.0" errors="0">'
                  '<testcase name="[chromium] the board draws" classname="board.e2e.ts" time="70.0"></testcase>'
                  '<testcase name="[chromium] a later case" classname="board.e2e.ts"><properties></properties><skipped/></testcase>'
                  '</testsuite></testsuites>')
        for rows, expected in (("", 1), ("//pkg:e2e_test\tboard.e2e.ts > [chromium] the board draws\t300\tslow\n", 0)):
            with self.subTest(rows=rows):
                status, output = self.judge({"logs/pkg/e2e_test/test.xml": report}, rows=rows)
                self.assertEqual(status, expected)
                self.assertIn("//pkg:e2e_test board.e2e.ts > [chromium] the board draws took 70.0 s", output)

    def test_a_timed_case_beside_cases_without_a_time_is_still_judged(self):
        report = ('<testsuites id="" name="" tests="3"><testsuite name="board.e2e.ts" tests="3">'
                  '<testcase name="[chromium] slow" time="104.0"></testcase>'
                  '<testcase name="[chromium] lost one"></testcase><testcase name="[chromium] lost two"></testcase>'
                  '</testsuite></testsuites>')
        status, output = self.judge({"logs/pkg/e2e_test/test.xml": report},
                                    bep=[result("//pkg:e2e_test", status="FAILED"), summary("//pkg:e2e_test", "FAILED")])
        self.assertEqual(status, 1)
        self.assertIn("board.e2e.ts > [chromium] slow took 104.0 s", output)
        self.assertIn("lost two", output)

    def test_each_configuration_of_an_attempt_needs_its_own_report_and_is_judged_by_its_own_time(self):
        for missing, present, expected in (("104000", "3000", 1), ("31000", "104000", 0)):
            with self.subTest(missing=missing, present=present):
                first = result("//pkg:go_test", testAttemptDurationMillis=present)
                second = result("//pkg:go_test", testAttemptDurationMillis=missing)
                first["id"]["testResult"]["configuration"], second["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
                digest = hashlib.sha256(b"a").hexdigest()  # ci names each configuration's report by this
                files = {f"logs/pkg/go_test/run-1-shard-1-attempt-1/{digest}/test.xml": go_report(3, ("TestFast", 3))}
                status, output = self.judge(files, bep=[first, second, summary("//pkg:go_test", "PASSED")])
                self.assertEqual(status, expected)
                self.assertIn("wrote a test.xml that the directories do not hold", output)
                self.assertIn(f"{int(missing) / 1000:.1f} s", output)

    def test_a_failed_configuration_is_named_and_a_passing_one_is_judged(self):
        report = {"logs/pkg/go_test/test.xml": "<testsuites></testsuites>"}
        failed = result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="104000")
        status, output = self.judge(report, bep=[failed, summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 0)
        self.assertIn("holds no case; Bazel failed it", output)
        first = result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="5000")
        second = result("//pkg:go_test", testActionOutput=[], testAttemptDurationMillis="104000")
        first["id"]["testResult"]["configuration"], second["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
        summaries = [summary("//pkg:go_test", "FAILED"), summary("//pkg:go_test", "PASSED")]
        summaries[0]["id"]["testSummary"]["configuration"], summaries[1]["id"]["testSummary"]["configuration"] = {"id": "a"}, {"id": "b"}
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3))}, bep=[first, second, *summaries])
        self.assertEqual(status, 1)
        self.assertIn("took 104.0 s in one attempt", output)

    def test_a_cut_event_file_exits_2_even_after_a_refused_case(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(104, ("TestSlow", 104))},
                                    bep=[result("//pkg:go_test")], last=False)
        self.assertEqual(status, 2)
        self.assertIn("slow test case: //pkg:go_test TestSlow took 104.0 s, over 60 s", output)  # the refusal is named
        self.assertIn("ends before Bazel's last event", output)  # and so is the cut

    def test_only_bazels_own_report_shape_goes_untimed(self):
        bazels = ('<testsuites><testsuite name="pkg/e2e_test" tests="1"><testcase name="pkg/e2e_test" status="run" '
                  'duration="104" time="104"></testcase></testsuite></testsuites>')
        other = ('<testsuites name="runner"><testsuite name="a.test.ts" tests="2"><testcase name="slow" duration="104" '
                 'time="104"></testcase><testcase name="fast" time="1"></testcase></testsuite></testsuites>')
        self.assertEqual(self.judge({"logs/pkg/e2e_test/test.xml": bazels})[0], 0)
        status, output = self.judge({"logs/pkg/e2e_test/test.xml": other})
        self.assertEqual(status, 1)
        self.assertIn("a.test.ts > slow took 104.0 s", output)

    def test_a_go_case_beside_a_child_without_a_time_is_still_judged(self):
        report = ('<testsuites><testsuite name="TestTop" time="104.0" tests="3">'
                  '<testcase name="TestTop" time="103.0"></testcase><testcase name="TestTop/a"></testcase>'
                  '<testcase name="TestTop/b"></testcase></testsuite></testsuites>')
        status, output = self.judge({"logs/pkg/go_test/test.xml": report},
                                    bep=[result("//pkg:go_test", status="FAILED"), summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 1)
        self.assertIn("TestTop took 103.0 s", output)
        self.assertIn("TestTop/b", output)

    def test_a_configuration_without_a_failed_summary_keeps_a_loose_report_judged(self):
        for second_summary in ("aborted", "absent"):
            with self.subTest(second_summary=second_summary):
                first = result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="31000")
                second = result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="104000")
                first["id"]["testResult"]["configuration"], second["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
                failed = summary("//pkg:go_test", "FAILED")
                failed["id"]["testSummary"]["configuration"] = {"id": "a"}
                events = [first, second, failed]
                if second_summary == "aborted":
                    events.append({"id": {"testSummary": {"label": "//pkg:go_test", "configuration": {"id": "b"}}},
                                   "aborted": {"reason": "INCOMPLETE"}})
                files = {f"logs/pkg/go_test/run-1-shard-1-attempt-1/{digit * 64}/test.xml": "<testsuites></testsuites>"
                         for digit in "ef"}  # two reports no result owns by its path
                status, output = self.judge(files, bep=events)
                self.assertEqual(status, 1)
                self.assertIn("took 104.0 s in one attempt", output)

    def test_a_report_no_result_owns_does_not_spare_a_results_time(self):
        first = result("//pkg:go_test", testAttemptDurationMillis="3000")
        second = result("//pkg:go_test", attempt=2, testAttemptDurationMillis="104000")
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": go_report(3, ("TestFast", 3)),
                 f"logs/pkg/go_test/run-1-shard-1-attempt-2/{'f' * 64}/test.xml": go_report(3, ("TestFast", 3))}
        status, output = self.judge(files, bep=[first, second, summary("//pkg:go_test", "FLAKY")])
        self.assertEqual(status, 1)
        self.assertIn("cannot be told from another's by its path", output)
        self.assertIn("took 104.0 s in one attempt", output)

    def test_a_failed_configurations_log_without_a_report_is_named(self):
        for millis in ("104000", None):
            with self.subTest(millis=millis):
                failed = result("//pkg:go_test", status="FAILED", testActionOutput=[],
                                **({"testAttemptDurationMillis": millis} if millis else {}))
                passed = result("//pkg:go_test", attempt=2, testAttemptDurationMillis="3000")
                failed["id"]["testResult"]["configuration"], passed["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
                summaries = [summary("//pkg:go_test", "FAILED"), summary("//pkg:go_test", "PASSED")]
                summaries[0]["id"]["testSummary"]["configuration"], summaries[1]["id"]["testSummary"]["configuration"] = {"id": "a"}, {"id": "b"}
                digest = hashlib.sha256(b"a").hexdigest()
                files = {f"logs/pkg/go_test/run-1-shard-1-attempt-1/{digest}/test.log": "FAIL\n",
                         "logs/pkg/go_test/run-1-shard-1-attempt-2/test.xml": go_report(3, ("TestFast", 3))}
                status, output = self.judge(files, bep=[failed, passed, *summaries])
                self.assertEqual(status, 0)
                self.assertIn("holds test.log and no test.xml; Bazel failed it", output)

    def test_only_the_path_below_the_target_says_the_attempt(self):
        status, output = self.judge({"logs/pkg/producer-run-9-shard-9-attempt-9-verify/test.xml": go_report(3, ("TestFast", 3))},
                                    bep=[result("//pkg:producer-run-9-shard-9-attempt-9-verify", testAttemptDurationMillis="104000"),
                                         summary("//pkg:producer-run-9-shard-9-attempt-9-verify", "PASSED")])
        self.assertEqual(status, 0)
        root = "archive-run-9-shard-9-attempt-9"
        failed = result("//pkg:go_test", status="FAILED", testActionOutput=[], testAttemptDurationMillis="104000")
        passed = result("//pkg:go_test", attempt=2, testAttemptDurationMillis="3000")
        failed["id"]["testResult"]["configuration"], passed["id"]["testResult"]["configuration"] = {"id": "a"}, {"id": "b"}
        summaries = [summary("//pkg:go_test", "FAILED"), summary("//pkg:go_test", "PASSED")]
        summaries[0]["id"]["testSummary"]["configuration"], summaries[1]["id"]["testSummary"]["configuration"] = {"id": "a"}, {"id": "b"}
        files = {f"{root}/pkg/go_test/run-1-shard-1-attempt-1/{hashlib.sha256(b'a').hexdigest()}/test.log": "FAIL\n",
                 f"{root}/pkg/go_test/run-1-shard-1-attempt-2/test.xml": go_report(3, ("TestFast", 3))}
        status, output = self.judge(files, bep=[failed, passed, *summaries], dirs=(root,))
        self.assertEqual(status, 0)
        self.assertIn("holds test.log and no test.xml; Bazel failed it", output)

    def test_a_paused_go_test_with_no_timed_case_is_not_timed_by_its_suite(self):
        report = ('<testsuites><testsuite name="TestWait" time="104.0" tests="2">'
                  '<testcase name="TestWait"></testcase><testcase name="TestWait/a"></testcase></testsuite></testsuites>')
        files = {"logs/pkg/go_test/test.xml": report, "logs/pkg/go_test/test.log": "=== RUN   TestWait\n=== PAUSE TestWait\n"}
        status, output = self.judge(files, bep=[result("//pkg:go_test", status="FAILED"), summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 0)
        self.assertIn("TestWait/a", output)

    def test_a_caseless_shard_without_a_time_is_unreadable(self):
        files = {"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": "<testsuites></testsuites>",
                 "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml": "<testsuites></testsuites>"}
        status, output = self.judge(files, bep=[result("//pkg:go_test", 1, testAttemptDurationMillis="31000"),
                                                result("//pkg:go_test", 2)])
        self.assertEqual(status, 2)
        self.assertIn("gives no time for attempt(s) (1, 2, 1)", output)

    def test_an_attempt_time_that_is_no_whole_number_of_milliseconds_is_unreadable(self):
        for millis in ("-1", True, 60000.9):
            with self.subTest(millis=millis), tempfile.TemporaryDirectory() as top:
                Path(top, "logs/pkg/go_test").mkdir(parents=True)
                Path(top, "logs/pkg/go_test/test.xml").write_text("<testsuites></testsuites>")
                Path(top, "rows.tsv").write_text("")
                events = [result("//pkg:go_test", testAttemptDurationMillis=millis), LAST_EVENT]
                Path(top, "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
                argv = ["slow_tests.py", "cases", "--bep", f"{top}/bep.json", "--exceptions", f"{top}/rows.tsv", f"{top}/logs"]
                output = io.StringIO()
                with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(output):
                    status = slow_tests.main()
                self.assertEqual(status, 2)
                self.assertIn("no whole number of milliseconds", output.getvalue())


def rule(label, size=None, timeout=None, shards=None, tags=()):
    attrs = [{"name": name, "stringValue": value} for name, value in (("size", size), ("timeout", timeout)) if value]
    attrs.append({"name": "tags", "stringListValue": list(tags)})
    if shards is not None:
        attrs.append({"name": "shard_count", "intValue": shards})
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs}})


SHARDED = "//pkg:sharded_test"
TAKER = "//pkg:taker_a_test"
SECOND_TAKER = "//pkg:taker_b_test"


def sharded(shards):
    """The source of a shard move: medium, moderate and a 120 s deadline, in shards parts."""
    return rule(SHARDED, "medium", "moderate", shards=shards, tags=("deadline:120",))


def taker(label=TAKER, size="medium", timeout="moderate", shards=None, tags=("deadline:120",)):
    return rule(label, size, timeout, shards, tags)


def takes(label=TAKER):
    """The row of a test that takes one shard of SHARDED."""
    return f"{label}\t-\t-\tmoved from {SHARDED}\n"


NATIVE_REFILL = "//packages/envoy/scripts:e2e_refill_native"


def native_rule(label=NATIVE_REFILL, tags=("deadline:3600", "manual")):
    attrs = [
        {"name": "args", "type": "STRING_LIST", "stringListValue": [
            "3600", "$(rootpath //bazel/sh:harness.sh)", "packages/envoy/scripts/e2e-refill.sh",
            "--binaries", "$(rootpath :e2e_refill_binaries)",
            "--listener-bin", "$(rootpath //packages/envoy/cmd/listener:listener)",
            "--original-fixtures", "--scenario", "all",
        ]},
        {"name": "data", "type": "LABEL_LIST", "stringListValue": [
            "//bazel/sh:harness.sh",
            "//packages/envoy/scripts:e2e-refill.sh",
            "//packages/envoy/scripts:e2e-refill-live.sh",
            "//packages/envoy/scripts:lib/listener-rig.sh",
            "//packages/envoy/scripts:lib/nats-host.sh",
            "//packages/envoy/scripts:e2e_refill_binaries",
            "//bazel/tools:nats_server_2_14_10",
            "//packages/envoy/cmd/listener:listener",
            "//:bazel_pins",
        ]},
        {"name": "flaky", "type": "BOOLEAN", "booleanValue": False},
        {"name": "local", "type": "BOOLEAN", "booleanValue": False},
        {"name": "env", "type": "STRING_DICT", "stringDictValue": [
            {"key": "REFILL_LEGACY_NATS_RUNFILE", "value": "$(rlocationpath //bazel/tools:nats_server_2_14_10)"},
        ]},
        {"name": "env_inherit", "type": "STRING_LIST"},
        {"name": "shard_count", "type": "INTEGER", "intValue": 0},
        {"name": "size", "type": "STRING", "stringValue": "small"},
        {"name": "srcs", "type": "LABEL_LIST", "stringListValue": ["//bazel/sh:deadline.sh"]},
        {"name": "tags", "type": "STRING_LIST", "stringListValue": list(tags)},
        {"name": "target_compatible_with", "type": "LABEL_LIST", "stringListValue": [
            "@platforms//cpu:aarch64", "@platforms//os:linux",
        ]},
        {"name": "timeout", "type": "STRING", "stringValue": "eternal"},
    ]
    return {"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs}}


class Files:
    def __init__(self, name, files):
        self.name, self.files = name, files

    def read(self, path):
        return self.files.get(path)

    def paths(self):
        return [path for path in self.files if path == ".bazelrc" or path.startswith(".github/workflows/")]


RC = {".bazelrc": "test:ci --test_timeout=70,310,910,4300\n"}  # values of this fixture alone


class Limits(unittest.TestCase):
    def check(self, head_rules, base_rules, head_files=None, base_files=None):
        head = Files("tree", {**RC, ROWS_FILE: LISTED, **(head_files or {})})
        base = Files("base", {**RC, ROWS_FILE: LISTED, **(base_files or {})})
        with contextlib.redirect_stdout(io.StringIO()):
            return slow_tests.check(RuleGraph(head_rules), RuleGraph(base_rules), head, base)

    def check_native(self, head_rules, base_rules, *, exact, **files):
        def query(text, output="label", flags=(), **_):
            self.assertEqual((text, output), (NATIVE_REFILL, "streamed_jsonproto"))
            self.assertIn("--noproto:flatten_selects", flags)
            if exact is None:
                raise QueryFailed(text, "fixture query unavailable")
            for record in exact:
                yield json.dumps(record)

        with mock.patch("bazel_patterns.query_lines", side_effect=query):
            return self.check(head_rules, base_rules, **files)

    def test_a_size_raise_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "medium")], [rule("//pkg:a_test", "small")])
        self.assertIn("//pkg:a_test: size rose from small to medium", problems)

    def test_a_test_timeout_raise_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")],
                              {".bazelrc": "test:ci --test_timeout=70,320,910,4300\n"})
        self.assertEqual(problems, ["the CI limit of moderate tests rose from 310 s to 320 s (--test_timeout)"])

    def test_an_empty_base_graph_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "small")], [])
        self.assertEqual(problems, ["comparison UNKNOWN: the change base's rule graph holds no test"])

    def test_a_shard_count_raise_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "small", shards=3)], [rule("//pkg:a_test", "small", shards=2)])
        self.assertEqual(len(problems), 1)
        self.assertIn("//pkg:a_test: shard_count rose from 2 to 3", problems[0])

    def test_a_new_test_above_60_s_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "small"), rule("//pkg:b_test")], [rule("//pkg:a_test", "small")])
        self.assertEqual(len(problems), 1)
        self.assertIn("//pkg:b_test: a new test above 60 s", problems[0])

    def test_an_added_row_is_refused(self):
        rows = LISTED + "//pkg:go_test\tTestOther\t75\tslow\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")],
                              {ROWS_FILE: rows})
        self.assertEqual(len(problems), 1)
        self.assertIn("TestOther is a row added after the change base", problems[0])

    def test_a_raised_row_limit_is_refused(self):
        rows = "//pkg:go_test\tTestSlow\t76\tINFRA-0 cuts it\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")],
                              {ROWS_FILE: rows})
        self.assertEqual(len(problems), 1)
        self.assertIn("TestSlow: its limit rose from 75 s to 76 s", problems[0])

    def test_a_row_may_move_once_to_a_new_name(self):
        rows = "//pkg:go_test\tTestRenamed\t75\tmoved from //pkg:go_test TestSlow\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")],
                              {ROWS_FILE: rows})
        self.assertEqual(problems, [])

    def test_a_move_may_not_raise_the_seconds(self):
        rows = "//pkg:go_test\tTestRenamed\t90\tmoved from //pkg:go_test TestSlow\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")],
                              {ROWS_FILE: rows})
        self.assertEqual(len(problems), 1)
        self.assertIn("TestRenamed moves with 90 s", problems[0])

    def test_a_row_that_names_a_shard_part_is_refused(self):
        base = "//pkg:go_test\tTestWait\t75\tslow\n//pkg:go_test\tTestOld\t140\tslow\n"
        head = "//pkg:go_test\tTestWait\t75\tslow\n//pkg:go_test_shard_7\tTestWait\t140\tmoved from //pkg:go_test TestOld\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")],
                              {ROWS_FILE: head}, {ROWS_FILE: base})
        self.assertEqual(len(problems), 1)
        self.assertIn("go_test_shard_7 names one part of a split target", problems[0])

    def test_an_existing_family_can_move_a_cut_allowance_to_an_added_shard(self):
        family = "//pkg:go_test\t-\t-\tmoved from //pkg:former_test\n"
        shard = "//pkg:go_test_shard_3\t-\t-\tmoved from //pkg:donor_test\n"
        base = [rule("//pkg:go_test"), rule("//pkg:go_test_shard_2"), rule("//pkg:donor_test")]
        head = [*base[:2], rule("//pkg:go_test_shard_3")]
        self.assertEqual(self.check(head, base, {ROWS_FILE: family + shard}, {ROWS_FILE: family}), [])

    def test_a_new_slow_test_under_a_shard_name_is_refused(self):
        family = "//pkg:new_test\t-\t-\tmoved from //pkg:former_test\n"
        shard = "//pkg:new_test_shard_2\t-\t-\tmoved from //pkg:donor_test\n"
        base = [rule("//pkg:former_test"), rule("//pkg:donor_test")]
        head = [rule("//pkg:new_test"), rule("//pkg:new_test_shard_2")]
        problems = self.check(head, base, {ROWS_FILE: family + shard})
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("//pkg:new_test_shard_2 has no whole-target allowance at the change base", problems[0])

    def test_a_new_shard_cannot_keep_or_exceed_its_donors_allowance(self):
        family = "//pkg:go_test\t-\t-\tmoved from //pkg:former_test\n"
        shard = "//pkg:go_test_shard_2\t-\t-\tmoved from //pkg:donor_test\n"
        whole, donor = rule("//pkg:go_test"), rule("//pkg:donor_test")
        for name, head, reason in (
            ("donor kept", [whole, donor, rule("//pkg:go_test_shard_2")], "removes or cuts"),
            ("larger allowance", [whole, rule("//pkg:go_test_shard_2", "medium", "long")],
             "is above //pkg:donor_test"),
            ("same donor twice", [whole, rule("//pkg:go_test_shard_2"), rule("//pkg:go_test_shard_3")],
             "once per removed row"),
        ):
            with self.subTest(name=name):
                second = shard.replace("_shard_2", "_shard_3") if name == "same donor twice" else ""
                problems = self.check(head, [whole, donor], {ROWS_FILE: family + shard + second},
                                      {ROWS_FILE: family})
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(reason, problems[0])

    def test_a_target_move_counts_its_timeout_not_a_deadline_tag(self):
        rows = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        problems = self.check([rule("//pkg:new_test", "medium", "long", tags=["deadline:70"])],
                              [rule("//pkg:old_test", "medium", "moderate", tags=["deadline:70"])], {ROWS_FILE: rows})
        self.assertEqual(len(problems), 1)
        self.assertIn("//pkg:new_test (medium, 910 s) is above //pkg:old_test (medium, 310 s)", problems[0])

    def test_a_moved_target_row_covers_the_shards_of_its_target(self):
        rows = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        base = [rule("//pkg:old_test"), rule("//pkg:old_test_shard_2"), rule("//pkg:old_test_shard_3")]
        head = [rule("//pkg:new_test"), rule("//pkg:new_test_shard_2"), rule("//pkg:new_test_shard_3")]
        self.assertEqual(self.check(head, base, {ROWS_FILE: rows}), [])

    def test_a_moved_target_keeps_the_shard_count_of_the_target_it_moves_from(self):
        rows = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        base = [rule("//pkg:old_test", shards=4)]
        self.assertEqual(self.check([rule("//pkg:new_test", shards=4)], base, {ROWS_FILE: rows}), [])
        problems = self.check([rule("//pkg:new_test", shards=5)], base, {ROWS_FILE: rows})
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("//pkg:new_test: shard_count rose from 4 to 5", problems[0])
        problems = self.check([rule("//pkg:new_test", shards=4)], base)
        self.assertIn("//pkg:new_test: shard_count rose from 1 to 4; each shard gets the whole limit, so use no "
                      "more shards than the change base", problems)

    def test_a_historical_move_cannot_supply_shards_to_a_returning_target(self):
        old_test = rule("//pkg:old_test", shards=4)
        new_test = rule("//pkg:new_test", "small", shards=4)
        replacement = rule("//pkg:replacement_test", shards=4)
        historical_row = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        old_row = "//pkg:old_test\t-\t-\tmoved from //pkg:replacement_test\n"
        replacement_row = "//pkg:replacement_test\t-\t-\tmoved from //pkg:other_test\n"
        rc = {".bazelrc": "test:ci --test_timeout=60,310,910,4300\n"}

        first_base = {**rc, ROWS_FILE: replacement_row}
        first_move = {**rc, ROWS_FILE: historical_row + replacement_row}
        self.assertEqual(self.check([new_test, replacement], [old_test, replacement], first_move, first_base), [])

        second_move = {**rc, ROWS_FILE: historical_row + old_row}
        self.assertEqual(self.check([old_test], [new_test, replacement], second_move, first_move), [])

        fresh_test = rule("//pkg:fresh_test", shards=4)
        fresh_row = "//pkg:fresh_test\t-\t-\tmoved from //pkg:old_test\n"
        for source, head, files in (
            ("kept", [old_test, new_test], second_move),
            ("moved again", [new_test, fresh_test], {**rc, ROWS_FILE: historical_row + fresh_row}),
        ):
            with self.subTest(source=source):
                problems = self.check(head, [old_test], files, second_move)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("//pkg:new_test: shard_count rose from 1 to 4", problems[0])

    def test_only_one_new_destination_can_keep_the_sources_shards(self):
        rows = ("//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
                "//pkg:second_test\t-\t-\tmoved from //pkg:old_test\n")
        head = [rule("//pkg:new_test", shards=4), rule("//pkg:second_test", shards=4)]
        problems = self.check(head, [rule("//pkg:old_test", shards=4)], {ROWS_FILE: rows})
        self.assertEqual(len(problems), 2, problems)
        self.assertTrue(any("//pkg:second_test: shard_count rose from 1 to 4" in problem for problem in problems))
        self.assertTrue(any("//pkg:second_test - is a row added after the change base" in problem for problem in problems))

    def test_a_new_single_shard_target_takes_one_shard_its_source_gives_up(self):
        self.assertEqual(self.check([sharded(23), taker()], [sharded(24)], {ROWS_FILE: LISTED + takes()}), [])

    def test_a_new_test_above_60_s_that_names_no_source_fails_beside_a_dropped_shard(self):
        for name, rows, expected in (
                ("no row", LISTED, f"{TAKER}: a new test above 60 s (medium, moderate, 310 s)"),
                ("no move", LISTED + f"{TAKER}\t-\t-\tslow\n", f"{TAKER} - is a row added after the change base")):
            with self.subTest(name):
                problems = self.check([sharded(23), taker()], [sharded(24)], {ROWS_FILE: rows})
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(expected, problems[0])

    def test_a_source_whose_shard_count_did_not_drop_gives_no_shard(self):
        problems = self.check([sharded(24), taker()], [sharded(24)], {ROWS_FILE: LISTED + takes()})
        self.assertEqual(problems, [(f"{ROWS_FILE}: {TAKER} moves from {SHARDED}, which this change keeps above 60 s "
                                     "rather than removes or cuts, and its shard_count did not drop (24 at the change "
                                     "base, 24 in this tree)")])

    def test_a_source_gives_no_more_shards_than_its_shard_count_drops(self):
        rows = {ROWS_FILE: LISTED + takes() + takes(SECOND_TAKER)}
        takers = [taker(), taker(SECOND_TAKER)]
        problems = self.check([sharded(23), *takers], [sharded(24)], rows)
        self.assertEqual(problems, [(f"{ROWS_FILE}: {SECOND_TAKER} moves from {SHARDED}, which this change keeps "
                                     f"above 60 s rather than removes or cuts, and it gave up 1 shard, which {TAKER} "
                                     "takes")])
        self.assertEqual(self.check([sharded(22), *takers], [sharded(24)], rows), [])

    def test_a_taker_whose_budget_is_refused_leaves_the_shard_to_the_next(self):
        rows = {ROWS_FILE: LISTED + takes() + takes(SECOND_TAKER)}
        problems = self.check([sharded(23), taker(size="large"), taker(SECOND_TAKER)], [sharded(24)], rows)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{ROWS_FILE}: {TAKER} (large, 310 s) is above {SHARDED} (medium, 310 s), the target it moves "
                      "from", problems[0])

    def test_a_test_that_takes_a_shard_keeps_its_sources_size_timeout_and_deadline(self):
        kept = f"{ROWS_FILE}: {TAKER}"
        for name, head, expected in (
                ("larger size", taker(size="large"),
                 f"{kept} (large, 310 s) is above {SHARDED} (medium, 310 s), the target it moves from"),
                ("longer timeout", taker(timeout="long"),
                 f"{kept} (medium, 910 s) is above {SHARDED} (medium, 310 s), the target it moves from"),
                ("higher deadline", taker(tags=("deadline:180",)),
                 f"{kept}: its limit of 180 s is above the 120 s of {SHARDED}, the target it takes a shard of"),
                ("no deadline", taker(tags=()),
                 f"{kept}: its limit of 310 s is above the 120 s of {SHARDED}, the target it takes a shard of"),
                ("smaller size", taker(size="small"),
                 (f"{kept} (small, moderate) takes a shard of {SHARDED} (medium, moderate): a test that takes a "
                  "shard keeps the size and timeout of its source")),
                ("two shards", taker(shards=2), f"{TAKER}: shard_count rose from 1 to 2")):
            with self.subTest(name):
                problems = self.check([sharded(23), head], [sharded(24)], {ROWS_FILE: LISTED + takes()})
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(expected, problems[0])

    def test_only_a_new_test_takes_a_shard(self):
        problems = self.check([sharded(23), taker()], [sharded(24), taker()], {ROWS_FILE: LISTED + takes()})
        self.assertEqual(problems, [(f"{ROWS_FILE}: {TAKER} moves from {SHARDED}, which this change keeps above 60 s "
                                     f"rather than removes or cuts, and {TAKER} runs at the change base: only a new "
                                     "test takes a shard its source gives up")])

    def test_a_shard_move_uses_none_of_the_removed_tests_that_pay_for_moved_parts(self):
        rows = LISTED + "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n" + takes()
        base = [rule("//pkg:old_test"), rule("//pkg:gone_test"), sharded(24)]
        head = [rule("//pkg:new_test"), rule("//pkg:new_test_shard_2"), sharded(23), taker()]
        self.assertEqual(self.check(head, base, {ROWS_FILE: rows}), [])

    def test_a_test_that_takes_a_shard_keeps_one_where_its_source_drops_to_one(self):
        problems = self.check([sharded(1), taker(shards=2)], [sharded(2)], {ROWS_FILE: LISTED + takes()})
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{TAKER}: shard_count rose from 1 to 2", problems[0])

    def test_a_shortened_source_can_transfer_shards_only_after_dropping_its_own(self):
        rows = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        base = [rule("//pkg:old_test", shards=4)]
        new_test = rule("//pkg:new_test", shards=4)
        files = {**RC, ".bazelrc": "test:ci --test_timeout=60,310,910,4300\n", ROWS_FILE: rows}
        self.assertEqual(self.check([rule("//pkg:old_test", "small"), new_test], base, files, files | {ROWS_FILE: ""}), [])
        problems = self.check([rule("//pkg:old_test", "small", shards=4), new_test], base, files, files | {ROWS_FILE: ""})
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("//pkg:new_test: shard_count rose from 1 to 4", problems[0])

    def test_a_moved_target_row_covers_no_shard_beyond_what_the_change_removes(self):
        rows = "//pkg:new_test\t-\t-\tmoved from //pkg:old_test\n"
        kept, old, second = rule("//pkg:kept_test"), rule("//pkg:old_test"), rule("//pkg:old_test_shard_2")
        head = [kept, rule("//pkg:new_test"), rule("//pkg:new_test_shard_2")]
        for name, base, last in (("one shard more", [kept, old, second], rule("//pkg:new_test_shard_3")),
                                 ("a shard above its target", [kept, old, second, rule("//pkg:old_test_shard_3")],
                                  rule("//pkg:new_test_shard_3", "medium", "long"))):
            with self.subTest(name=name):
                problems = self.check([*head, last], base, {ROWS_FILE: rows})
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("//pkg:new_test_shard_3: a new test above 60 s", problems[0])

    def test_a_test_timeout_raise_under_bazels_own_value_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")],
                              {".bazelrc": "test:ci --test_timeout=45,310,910,4300\n"},
                              {".bazelrc": "test:ci --test_timeout=30,310,910,4300\n"})
        self.assertIn("the CI limit of short tests rose from 30 s to 45 s (--test_timeout)", problems)

    def test_a_new_bazelrc_on_a_workflow_line_is_refused(self):
        workflow = "jobs:\n  t:\n    steps:\n      - run: bazel --bazelrc=slow.bazelrc test //...\n"
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")],
                              {".github/workflows/t.yaml": workflow})
        self.assertEqual(len(problems), 1)
        self.assertIn("--bazelrc=slow.bazelrc", problems[0])

    def test_a_changed_file_behind_an_old_bazelrc_is_refused(self):
        workflow = {".github/workflows/t.yaml": "      - run: bazel --bazelrc=ci.rc test //...\n"}
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")],
                              {**workflow, "ci.rc": "test --test_timeout=900\n"}, {**workflow, "ci.rc": "test --test_timeout=70\n"})
        self.assertEqual(len(problems), 1)
        self.assertIn("--bazelrc=ci.rc is new or on a changed line, or a file it names changed", problems[0])

    def test_a_row_for_a_target_time_is_added_or_moved_only_as_its_own_kind(self):
        added = LISTED + "//pkg:go_test\t*\t75\tslow\n"
        moved = "//pkg:go_test\t*\t75\tmoved from //pkg:go_test TestSlow\n"
        for rows, expected in ((added, "is a row added after the change base"), (moved, "moves only from another such row")):
            with self.subTest(rows=rows):
                problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")], {ROWS_FILE: rows})
                self.assertEqual(len(problems), 1)
                self.assertIn(expected, problems[0])

    def test_a_quoted_bazelrc_whose_name_changes_is_refused(self):
        def workflow(name):
            return {".github/workflows/t.yaml": f'      - run: bazel --bazelrc="config/rc {name}" test //...\n'}
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")], workflow("slow"),
                              workflow("fast"))
        self.assertTrue(any("config/rc slow" in problem for problem in problems), problems)

    def test_a_bazelrc_copied_into_another_workflow_is_refused(self):
        line = "      - run: bazel --bazelrc=config/long.rc test //...\n"
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")],
                              {".github/workflows/a.yaml": line, ".github/workflows/b.yaml": line},
                              {".github/workflows/a.yaml": line})
        self.assertEqual(len(problems), 1)
        self.assertIn(".github/workflows/b.yaml: --bazelrc=config/long.rc is new or on a changed line", problems[0])

    def test_a_deadline_tag_raise_on_an_existing_target_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "medium", tags=["deadline:250"])],
                              [rule("//pkg:a_test", "medium", tags=["deadline:70"])])
        self.assertEqual(problems, ["//pkg:a_test: its limit rose from 70 s to 250 s (deadline: tag)"])

    def test_a_row_respelled_onto_a_base_rows_path_keeps_that_rows_seconds(self):
        base = "//pkg:nested/go_test\tTestWait\t75\tslow\n//pkg:nested/go_test\tTestOld\t140\tslow\n"
        head = "//pkg/nested:go_test\tTestWait\t140\tmoved from //pkg:nested/go_test TestOld\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")], {ROWS_FILE: head},
                              {ROWS_FILE: base})
        self.assertEqual(len(problems), 1)
        self.assertIn("its limit rose from 75 s to 140 s", problems[0])

    def test_a_bazelrc_on_a_continued_line_is_read_with_its_command(self):
        def files(command):
            return {".github/workflows/t.yaml": f"      - run: {command} \\\n          --bazelrc=outer.rc test //...\n",
                    "outer.rc": "test --test_timeout=180\n"}
        problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")], files("bazel"), files("echo"))
        self.assertEqual(len(problems), 1)
        self.assertIn("--bazelrc=outer.rc is new or on a changed line", problems[0])

    def test_a_row_kept_under_another_spelling_does_not_also_move(self):
        base = "//pkg:nested/go_test\tTestOld\t78\tslow\n"
        head = ("//pkg/nested:go_test\tTestOld\t78\tslow\n"
                "//pkg:go_test\tTestNew\t78\tmoved from //pkg:nested/go_test TestOld\n")
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")], {ROWS_FILE: head},
                              {ROWS_FILE: base})
        self.assertEqual(len(problems), 1)
        self.assertIn("which is no row of the change base that this change removes", problems[0])

    def test_two_spellings_of_one_report_path_are_refused(self):
        rows = "//pkg:nested/go_test\tTestWait\t75\tslow\n//pkg/nested:go_test\tTestWait\t140\tmoved from //pkg:go_test TestSlow\n"
        problems = self.check([rule("//pkg:go_test", "small")], [rule("//pkg:go_test", "small")], {ROWS_FILE: rows},
                              {ROWS_FILE: LISTED + "//pkg:nested/go_test\tTestWait\t75\tslow\n"})
        self.assertEqual(len(problems), 1)
        self.assertIn("name one report path", problems[0])

    def test_a_deadline_raise_beside_a_lower_timeout_is_refused(self):
        problems = self.check([rule("//pkg:a_test", "medium", "short", tags=["deadline:55"])],
                              [rule("//pkg:a_test", "medium", "moderate", tags=["deadline:40"])])
        self.assertEqual(problems, ["//pkg:a_test: its limit rose from 40 s to 55 s (deadline: tag)"])

    def test_a_changed_line_or_an_imported_file_behind_a_bazelrc_is_refused(self):
        def files(command, nested):
            return {".github/workflows/t.yaml": f"      - run: {command} --bazelrc=outer.rc test //...\n",
                    "outer.rc": "import %workspace%/inner.rc\n", "inner.rc": f"test --test_timeout={nested}\n"}
        for head, base in ((files("bazel", 35), files("echo bazel", 35)), (files("bazel", 180), files("bazel", 35))):
            with self.subTest(head=head):
                problems = self.check([rule("//pkg:a_test", "small")], [rule("//pkg:a_test", "small")], head, base)
                self.assertEqual(len(problems), 1)
                self.assertIn("--bazelrc=outer.rc is new or on a changed line, or a file it names changed", problems[0])

    def test_retained_native_refill_must_not_borrow_a_timing_row(self):
        approved = native_rule()
        flat = [json.dumps(approved)]
        rows = LISTED + f"{NATIVE_REFILL}\t*\t3600\tlegacy fixture\n"
        problems = self.check_native(flat, flat, exact=[approved], head_files={ROWS_FILE: rows},
                                     base_files={ROWS_FILE: rows})
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("native refill budget has no exception row", problems[0])

    def test_retained_native_refill_is_checked_even_when_short_or_an_alias(self):
        approved = native_rule()
        old = [rule("//pkg:keep_test", "small"), json.dumps(approved)]
        for kind in ("sh_test", "alias"):
            changed = native_rule(tags=("manual",))
            changed["rule"]["ruleClass"] = kind
            timeout = next(attr for attr in changed["rule"]["attribute"] if attr["name"] == "timeout")
            timeout["stringValue"] = "short"
            defaults = {".bazelrc": ""}
            with self.subTest(kind=kind):
                findings = self.check_native([old[0], json.dumps(changed)], old, exact=[approved],
                                             head_files=defaults, base_files=defaults)
                self.assertEqual(len(findings), 1, findings)
                self.assertIn(f"{NATIVE_REFILL}: native refill budget requires", findings[0])

    def test_native_refill_accepts_literal_new_and_retained_rules(self):
        base = [rule("//pkg:keep_test", "small")]
        head = [*base, json.dumps(native_rule())]
        short = [*base, rule(NATIVE_REFILL, "small", "short", tags=("manual",))]
        for history, before in (("new", base), ("previously short", short), ("retained", head)):
            with self.subTest(history=history):
                self.assertEqual(self.check_native(head, before, exact=[native_rule()]), [])

    def test_native_refill_rejects_a_selector_visible_only_in_the_exact_query(self):
        exact = native_rule()
        args = next(attr for attr in exact["rule"]["attribute"] if attr["name"] == "args")
        values = args.pop("stringListValue")
        args.update(type="SELECTOR_LIST", selectorList={"type": "STRING_LIST", "elements": [{"entries": [
            {"label": "//pkg:arm", "stringListValue": values},
            {"label": "//conditions:default", "stringListValue": []},
        ]}]})
        base = [rule("//pkg:keep_test", "small")]
        problems = self.check_native([*base, json.dumps(native_rule())], base, exact=[exact])
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(f"{NATIVE_REFILL}: native refill budget requires"), problems)

    def test_native_refill_requires_its_live_script_in_both_records(self):
        base = [rule("//pkg:keep_test", "small")]
        exact = native_rule()
        data = next(attr for attr in exact["rule"]["attribute"] if attr["name"] == "data")
        data["stringListValue"].remove("//packages/envoy/scripts:e2e-refill-live.sh")
        for flattened in (native_rule(), exact):
            with self.subTest(flattened_is_missing_script=flattened is exact):
                problems = self.check_native([*base, json.dumps(flattened)], base, exact=[exact])
                self.assertEqual(len(problems), 1, problems)
                self.assertTrue(problems[0].startswith(f"{NATIVE_REFILL}: native refill budget requires"), problems)

    def test_native_refill_cannot_hide_a_manual_test_in_its_data(self):
        base = [rule("//pkg:keep_test", "small")]
        borrowed = "//packages/envoy/scripts:e2e_refill_binaries"
        inner = rule(borrowed, "small", "eternal", tags=("manual", "ci-inner"))
        approved = native_rule()
        defaults = {".bazelrc": ""}
        problems = self.check_native([*base, json.dumps(approved), inner], base, exact=[approved],
                                     head_files=defaults, base_files=defaults)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{borrowed}: a new test above 60 s", problems[0])

    def test_native_refill_requires_one_exact_record_for_its_label(self):
        base = [rule("//pkg:keep_test", "small")]
        head = [*base, json.dumps(native_rule())]
        for reason, exact in (
            ("query unavailable", None),
            ("no records", []),
            ("wrong label", [native_rule("//pkg:other_test")]),
            ("duplicate records", [native_rule(), native_rule()]),
        ):
            with self.subTest(reason=reason):
                problems = self.check_native(head, base, exact=exact)
                self.assertEqual(len(problems), 1, problems)
                self.assertTrue(problems[0].startswith(f"{NATIVE_REFILL}:"), problems)

    def test_retained_native_refill_rejects_disagreeing_literals(self):
        flat = [json.dumps(native_rule())]
        exact = native_rule()
        args = next(attr for attr in exact["rule"]["attribute"] if attr["name"] == "args")
        args["stringListValue"][-1] = "resume"
        problems = self.check_native(flat, flat, exact=[exact])
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(f"{NATIVE_REFILL}: native refill budget requires"), problems)

    def test_ordinary_new_tests_keep_the_60_second_limit(self):
        base = [rule("//pkg:keep_test", "small")]
        head = [*base, rule("//pkg:short_test", "small")]
        other = "//packages/envoy/scripts:e2e_refill_other"
        defaults = {".bazelrc": ""}
        with mock.patch("bazel_patterns.query_lines", side_effect=AssertionError("unexpected native query")):
            self.assertEqual(self.check(head, base, defaults, defaults), [])
            problems = self.check([*head, json.dumps(native_rule(other))], base, defaults, defaults)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(f"{other}: a new test above 60 s", problems[0])

    def test_a_service_wrapper_cannot_hide_the_native_refill_rule(self):
        def wrapped(label, wrapper):
            inner = native_rule(label, tags=("deadline:3600", "manual", "ci-service-inner"))
            outer = json.loads(rule(wrapper, "small"))
            outer["rule"]["ruleClass"] = "timed_service_test"
            outer["rule"]["attribute"].append({"name": "service", "stringValue": label})
            return inner, json.dumps(outer)

        base = [rule("//pkg:keep_test", "small")]
        native, native_wrapper = wrapped(NATIVE_REFILL, "//pkg:native_wrapper")
        ordinary, ordinary_wrapper = wrapped("//pkg:ordinary_service", "//pkg:ordinary_wrapper")
        head = [*base, json.dumps(native), native_wrapper, json.dumps(ordinary), ordinary_wrapper]
        defaults = {".bazelrc": ""}
        problems = self.check_native(head, base, exact=[native], head_files=defaults, base_files=defaults)
        self.assertEqual(len(problems), 1, problems)
        self.assertTrue(problems[0].startswith(f"{NATIVE_REFILL}: native refill budget requires"), problems)

    def test_a_matching_slow_ledger_row_cannot_be_added_for_native_refill(self):
        flat = [json.dumps(native_rule())]
        for label in (NATIVE_REFILL, "/" + NATIVE_REFILL, "//packages:envoy:scripts:e2e_refill_native"):
            with self.subTest(label=label):
                rows = LISTED + f"{label}\t*\t3600\tnative refill\n"
                problems = self.check_native(flat, flat, exact=[native_rule()], head_files={ROWS_FILE: rows})
                self.assertEqual(problems, [f"{ROWS_FILE}: {label} *: native refill budget has no exception row"])

    def test_the_slow_ledger_cannot_transfer_the_native_refill_target_limit(self):
        native = json.dumps(native_rule())
        other = "//pkg:other_slow_test"
        ordinary = rule(other, "small", "eternal", tags=("deadline:3600",))
        for source, before, dest, after, exact in (
            (other, ordinary, NATIVE_REFILL, native, [native_rule()]),
            (NATIVE_REFILL, native, other, ordinary, []),
        ):
            with self.subTest(source=source, dest=dest):
                rows = LISTED + f"{dest}\t-\t-\tmoved from {source}\n"
                problems = self.check_native([after], [before], exact=exact, head_files={ROWS_FILE: rows})
                self.assertEqual(len(problems), 1, problems)
                prefix = f"{ROWS_FILE}: {dest} -: native refill budget cannot be transferred"
                self.assertTrue(problems[0].startswith(prefix), problems)

    def test_the_slow_ledger_reserves_the_native_report_path_even_without_a_native_test(self):
        keep = rule("//control:existing_test", "small", "short")
        source = "//pkg:old_slow"
        base = [keep, rule(source, "small", "eternal")]
        for dest in (NATIVE_REFILL, "/" + NATIVE_REFILL, "//packages:envoy/scripts/e2e_refill_native"):
            with self.subTest(dest=dest):
                rows = LISTED + f"{dest}\t-\t-\tmoved from {source}\n"
                problems = self.check([keep], base, head_files={ROWS_FILE: rows})
                self.assertEqual(problems, [f"{ROWS_FILE}: {dest} -: native refill budget cannot be transferred"])
        ordinary = LISTED + f"//pkg:sub/second\t-\t-\tmoved from {source}\n"
        self.assertEqual(self.check([keep], base, head_files={ROWS_FILE: ordinary}), [])

    def test_a_slow_time_row_cannot_transfer_to_or_from_native_refill(self):
        other = "//pkg:ordinary_test"
        flat = [json.dumps(native_rule()), rule(other, "small")]
        for native in (NATIVE_REFILL, "/" + NATIVE_REFILL, "//packages:envoy:scripts:e2e_refill_native"):
            for source, dest in ((other, native), (native, other)):
                for case in ("*", "TestSlow"):
                    with self.subTest(source=source, dest=dest, case=case):
                        base_rows = LISTED
                        if source != NATIVE_REFILL:
                            base_rows += f"{source}\t{case}\t3600\tlong test\n"
                        head_rows = LISTED + f"{dest}\t{case}\t3600\tmoved from {source} {case}\n"
                        problems = self.check_native(
                            flat, flat, exact=[native_rule()],
                            head_files={ROWS_FILE: head_rows}, base_files={ROWS_FILE: base_rows},
                        )
                        expected = f"{ROWS_FILE}: {dest} {case}: native refill budget cannot be transferred"
                        self.assertEqual(problems, [expected])

    def test_a_suffix_label_cannot_use_the_native_refill_budget(self):
        other = NATIVE_REFILL + "_shard_0"
        base = [rule("//pkg:keep_test", "small")]
        defaults = {".bazelrc": ""}
        with mock.patch("bazel_patterns.query_lines", side_effect=AssertionError("unexpected native query")):
            findings = self.check([*base, json.dumps(native_rule(other))], base, defaults, defaults)
        self.assertEqual(len(findings), 1, findings)
        self.assertIn(f"{other}: a new test above 60 s", findings[0])


class TargetlessRows(unittest.TestCase):
    def refusals(self, rows, rules):
        return slow_tests.targetless_rows(RuleGraph(rules), slow_tests.read_rows(rows, "rows"))

    def test_a_row_whose_target_is_gone_is_refused(self):
        rules = [rule("//pkg:go_test", "small")]
        kept = "//pkg:go_test\t-\t-\tmoved from //pkg:old_test\n//pkg:go_test\tTestSlow\t75\tslow\n"
        gone = "//pkg/search:access_plan_test\t-\t-\tmoved from //pkg:api_access_plan_test\n"
        self.assertEqual(self.refusals(kept, rules), [])
        self.assertEqual(self.refusals(kept + gone, rules), [
            f"{ROWS_FILE}: //pkg/search:access_plan_test -: no test target is //pkg/search:access_plan_test "
            "or one of its _shard_<n> parts; remove the row"])

    def test_a_row_covers_the_shard_parts_its_target_splits_into(self):
        parts = [rule("//pkg:split_test_shard_2", "small"), rule("//pkg:split_test_shard_3", "small")]
        self.assertEqual(self.refusals("//pkg:split_test\tTestSlow\t75\tslow\n", parts), [])

    def test_a_row_for_one_part_needs_that_part(self):
        rules = [rule("//pkg:go_test", "small"), rule("//pkg:go_test_shard_2", "small")]
        self.assertEqual(self.refusals("//pkg:go_test_shard_2\t-\t-\tmoved from //pkg:old_test\n", rules), [])
        gone = "//pkg:go_test_shard_3"
        for held, parts in (("go_test and go_test_shard_2", rules),
                            ("go_test_shard_3_shard_2", [rule("//pkg:go_test_shard_3_shard_2", "small")])):
            with self.subTest(held=held):
                refusals = self.refusals(f"{gone}\t-\t-\tmoved from //pkg:old_test\n", parts)
                self.assertEqual(refusals, [f"{ROWS_FILE}: {gone} -: no test target is {gone}; remove the row"])

    def test_a_manual_test_keeps_its_row(self):
        inner = rule("//pkg:inner_test", "small", tags=("manual", "ci-inner"))
        self.assertEqual(self.refusals("//pkg:inner_test\tTestSlow\t75\tslow\n", [inner]), [])


if __name__ == "__main__":
    unittest.main()
