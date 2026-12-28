"""Behaviour of bazel/slow_tests.py on small fixture reports and rule graphs."""

import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import slow_tests
from bazel_patterns import RuleGraph

LISTED = "# label\tcase\tseconds\tnote\n//pkg:go_test\tTestSlow\t75\tINFRA-0 cuts it\n"


def go_report(suite_seconds, *cases):
    rows = "".join(f'<testcase classname="pkg" name="{name}" time="{took}"></testcase>' for name, took in cases)
    return (f'<testsuites><testsuite tests="{len(cases)}" time="{suite_seconds}" name="example.com/pkg.TestSlow" '
            f'timestamp="2026-12-28T00:00:00Z">{rows}</testsuite></testsuites>')


BUN_REPORT = ('<testsuites name="bun test"><testsuite name="a.test.ts" time="61"><testsuite name="group" time="61">'
              '<testcase name="slow" classname="group" time="61.5" /></testsuite></testsuite></testsuites>')


ROWS_FILE = "bazel/slow-tests.tsv"  # the path the step must read, written here, not imported


class CaseTimes(unittest.TestCase):
    def judge(self, files, rows="", bep=None, bep_text=None, dirs=("logs",)):
        with tempfile.TemporaryDirectory() as top:
            for path, text in files.items():
                Path(top, path).parent.mkdir(parents=True, exist_ok=True)
                Path(top, path).write_text(text)
            events = None
            if bep is not None or bep_text is not None:
                events = Path(top, "bep.json")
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

    def test_bep_reports_a_test_that_never_started_and_judges_a_cached_one(self):
        result = {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": 1, "attempt": 1}},
                  "testResult": {"cachedLocally": True, "testActionOutput": [{"name": "test.xml"}]}}
        never = {"id": {"testSummary": {"label": "//pkg:never_test"}}, "testSummary": {"overallStatus": "NO_STATUS"}}
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(61, ("TestSlow", 61))}, bep=[result, never])
        self.assertEqual(status, 1)
        self.assertIn("this job did not run it", output)
        self.assertIn("never started, so none is judged: //pkg:never_test", output)

    def test_a_build_event_file_cut_inside_an_event_is_unreadable(self):
        started = json.dumps({"id": {"started": {}}, "started": {"command": "test"}}) + "\n"
        status, output = self.judge({"logs/README": ""}, bep_text=started + '{"id": {"testResult": {"label"')
        self.assertEqual(status, 2)
        self.assertIn("ends inside an event", output)

    def test_one_report_under_two_directories_counts_once(self):
        def shard(number):
            return {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": number, "attempt": 1}},
                    "testResult": {"testActionOutput": [{"name": "test.xml"}]}}
        report = go_report(5, ("TestFast", 5))
        status, output = self.judge({"passed/pkg/go_test/test.xml": report, "failed/pkg/go_test/test.xml": report},
                                    bep=[shard(1), shard(2)], dirs=("passed", "failed"))
        self.assertEqual(status, 2)
        self.assertIn("Bazel names 2 test.xml, and the directories hold 1", output)

    def test_with_a_build_event_file_an_absent_directory_is_no_error(self):
        result = {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": 1, "attempt": 1}},
                  "testResult": {"testActionOutput": [{"name": "test.xml"}]}}
        status, _ = self.judge({"logs/pkg/go_test/test.xml": go_report(5, ("TestFast", 5))}, bep=[result],
                               dirs=("logs", "absent"))
        self.assertEqual(status, 0)

    def test_a_result_with_no_outputs_is_unreadable_not_an_error(self):
        result = {"id": {"testResult": {"label": "//pkg:go_test", "run": 1, "shard": 1, "attempt": 1}},
                  "testResult": {"testActionOutput": None, "executionInfo": None}}
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(5, ("TestFast", 5))}, bep=[result])
        self.assertEqual(status, 2)
        self.assertIn("1 of 1 attempt(s) ran and left no test.xml", output)


def rule(label, size=None, timeout=None, shards=None):
    attrs = [{"name": name, "stringValue": value} for name, value in (("size", size), ("timeout", timeout)) if value]
    attrs.append({"name": "tags", "stringListValue": []})
    if shards is not None:
        attrs.append({"name": "shard_count", "intValue": shards})
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs}})


class Files:
    def __init__(self, name, files):
        self.name, self.files = name, files

    def read(self, path):
        return self.files.get(path)

    def paths(self):
        return list(self.files)


RC = {".bazelrc": "test:ci --test_timeout=70,310,910,4300\n"}  # values of this fixture alone


class Limits(unittest.TestCase):
    def check(self, head_rules, base_rules, head_files=None, base_files=None):
        head = Files("tree", {**RC, ROWS_FILE: LISTED, **(head_files or {})})
        base = Files("base", {**RC, ROWS_FILE: LISTED, **(base_files or {})})
        with contextlib.redirect_stdout(io.StringIO()):
            return slow_tests.check(RuleGraph(head_rules), RuleGraph(base_rules), head, base)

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


if __name__ == "__main__":
    unittest.main()
