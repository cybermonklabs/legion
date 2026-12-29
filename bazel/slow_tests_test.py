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
    """A rules_go test.xml of one top-level test, the test of its first case: its suite is named for it."""
    rows = "".join(f'<testcase classname="pkg" name="{name}" time="{took}"></testcase>' for name, took in cases)
    top = cases[0][0].split("/")[0]
    return (f'<testsuites><testsuite tests="{len(cases)}" time="{suite_seconds}" name="example.com/pkg.{top}" '
            f'timestamp="2026-12-28T00:00:00Z">{rows}</testsuite></testsuites>')


def timed_suites(*suites):
    """A rules_go test.xml of top-level tests, each (name, its RUN time in seconds after midnight, its
    suite's seconds, its (case, seconds)), with the millisecond timestamps rules_go writes."""
    return "<testsuites>" + "".join(
        f'<testsuite tests="{len(cases)}" time="{took:.3f}" name="example.com/pkg.{name}" '
        f'timestamp="2026-12-28T00:{int(start // 60):02d}:{start % 60:06.3f}Z">'
        + "".join(f'<testcase classname="pkg" name="{case}" time="{case_took:.3f}"></testcase>' for case, case_took in cases)
        + "</testsuite>" for name, start, took, cases in suites) + "</testsuites>"


BUN_REPORT = ('<testsuites name="bun test"><testsuite name="a.test.ts" time="61"><testsuite name="group" time="61">'
              '<testcase name="slow" classname="group" time="61.5" /></testsuite></testsuite></testsuites>')


ROWS_FILE = "bazel/slow-tests.tsv"  # the path the step must read, written here, not imported
LAST_EVENT = {"id": {"buildMetrics": {}}, "buildMetrics": {}, "lastMessage": True}


def summary(label, status):
    return {"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}}


def result(label, shard=1, attempt=1, **fields):
    return {"id": {"testResult": {"label": label, "run": 1, "shard": shard, "attempt": attempt}},
            "testResult": {"testActionOutput": [{"name": "test.xml"}], **fields}}


def configured(event, config):
    """The event, for one configuration of its target."""
    event["id"]["testResult" if "testResult" in event["id"] else "testSummary"]["configuration"] = {"id": config}
    return event


def own_report(seconds):
    """The test.xml Bazel writes for a runner that writes none: no case of the runner."""
    return (f'<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" status="run" '
            f'duration="{seconds}" time="{seconds}"></testcase></testsuite></testsuites>')


def ci_index(*reports):
    """The test-xml-index.json ci's collector writes beside its directories: each copied report's
    cache address, and its path below the collector's directory."""
    return json.dumps({f"bytestream://cache/blobs/{number}": report for number, report in enumerate(reports)})


class CaseTimes(unittest.TestCase):
    def judge(self, files, rows="", bep=None, bep_text=None, dirs=("logs",), last=True):
        with tempfile.TemporaryDirectory() as top:
            for path, text in files.items():
                Path(top, path).parent.mkdir(parents=True, exist_ok=True)
                Path(top, path).write_bytes(text) if isinstance(text, bytes) else Path(top, path).write_text(text)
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

    def test_only_a_framed_pause_line_counts_in_a_framed_log(self):
        # rules_go runs a test with -test.v=test2json, so Go frames its own lines with ^V. A test that prints
        # `=== PAUSE TestSlow` itself did not pause: test2json reads that line as the test's output. Until a
        # framing line comes framed, the log is read by its plain lines, as test2json reads it. A line ends
        # at \n alone, as for test2json, so text after a carriage return is no line of its own.
        report = go_report(70, ("TestSlow", 1), ("TestSlow/a", 40))
        for name, log, expected in (
                ("an unframed line in a framed log", "\x16=== RUN   TestSlow\n=== PAUSE TestSlow\n\x16--- PASS: TestSlow (70.00s)\n", 1),
                ("a framed line", "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", 0),
                ("a plain log", "=== RUN   TestSlow\n=== PAUSE TestSlow\n=== CONT  TestSlow\n", 0),
                # an output line that starts with ^V but is no framing line leaves the log plain, as in test2json
                ("a plain log with a ^V output line", "=== RUN   TestSlow\n\x16progress\n=== PAUSE TestSlow\n", 0),
                ("a plain line after a carriage return", "=== RUN   TestSlow\nprogress\r=== PAUSE TestSlow\n", 1),
                # test2json also ends a line before a ^V inside it, unless ^[ escapes the ^V
                ("a framed RUN after output with no line end", "output\x16=== RUN   TestSlow\n=== PAUSE TestSlow\n", 1),
                ("a framed pause after a carriage return",
                 "\x16=== RUN   TestSlow\nprogress\r\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", 0),
                ("an escaped ^V", "\x16=== RUN   TestSlow\nlog \x1b\x16=== PAUSE TestSlow\n", 1),
                # Go writes a test's PAUSE after its RUN
                ("a plain pause before the test's RUN", "=== PAUSE TestSlow\n\x16=== RUN   TestSlow\n", 1),
                ("a framed pause of a test that never ran", "\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", 1),
                # and before the report that ends its test
                ("a plain pause after its test passed", "=== RUN   TestSlow\n--- PASS: TestSlow (70.00s)\n=== PAUSE TestSlow\n", 1),
                ("a framed pause after its test failed",
                 "\x16=== RUN   TestSlow\n\x16--- FAIL: TestSlow (70.00s)\n\x16=== PAUSE TestSlow\n", 1),
                ("a framed pause before its test passed", "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow\n"
                 "\x16=== CONT  TestSlow\n\x16--- PASS: TestSlow (70.00s)\n", 0),
                # an indented report deeper than any test test2json has open is output, which ends no test
                ("a plain pause after indented output like its report",
                 "=== RUN   TestSlow\n    --- PASS: TestSlow (0.01s)\n=== PAUSE TestSlow\n=== CONT  TestSlow\n", 0),
                # test2json reads a line longer than its 4096-byte buffer as output
                ("a framed pause in a line over 4096 bytes",
                 "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow" + " " * 4096 + "\n", 1),
                # output that fills the buffer is a part of a long line, which a ^V at the buffer's start continues
                *((f"a framed pause after {size} bytes of output", "\x16=== RUN   TestSlow\n" + "x" * size
                   + "\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", expected)
                  for size, expected in ((4095, 0), (4096, 1), (4097, 0), (8192, 1))),
                # a buffer that ends inside a UTF-8 sequence is cut before it; a benchmark's line is cut at its tab
                ("a framed pause after a buffer cut before a UTF-8 sequence", b"\x16=== RUN   TestSlow\n" + b"x" * 4095
                 + b"\xc3\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", 0),
                *((f"a framed pause 4096 bytes into a line that starts {start!r}", "\x16=== RUN   TestSlow\n" + start
                   + "y" * (4096 - len(start)) + "\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", expected)
                  for start, expected in (("BenchmarkX\t", 0), ("Benchmarkx\t", 1))),
                # under -test.count a test runs again: rules_go's report times its last run
                ("a pause in an earlier run of the test", "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow\n"
                 "\x16=== CONT  TestSlow\n\x16--- PASS: TestSlow (1.00s)\n\x16=== RUN   TestSlow\n"
                 "\x16--- PASS: TestSlow (70.00s)\n", 1),
                ("a pause in the last run of the test", "\x16=== RUN   TestSlow\n\x16--- PASS: TestSlow (1.00s)\n"
                 "\x16=== RUN   TestSlow\n\x16=== PAUSE TestSlow\n\x16=== CONT  TestSlow\n", 0)):
            with self.subTest(name):
                status, output = self.judge({"logs/pkg/go_test/test.xml": report, "logs/pkg/go_test/test.log": log})
                self.assertEqual(status, expected, output)
                if expected:
                    self.assertIn("TestSlow took 70.0 s, over 60 s", output)

    def test_a_suite_of_several_tests_is_read_case_by_case(self):
        # pytest writes a bare <testsuites> root as rules_go does, with one suite of all its tests. Read as
        # rules_go's, the suite's time went to its first case: an unlisted 61 s case passed under the row of
        # the first case (named as that reading named it), and two 31 s cases were refused as one 62 s test.
        def pytest(first, second, names=("test_first", "test_second"), suite="pytest", classname="t"):
            return (f'<testsuites><testsuite name="{suite}" tests="2" time="62.000">'
                    f'<testcase classname="{classname}" name="{names[0]}" time="{first}"/>'
                    f'<testcase classname="{classname}" name="{names[1]}" time="{second}"/></testsuite></testsuites>')
        def go_beside_pytest(go_suite, go_case, other):  # no runner writes both: each suite is read by its kind
            return go_report(go_suite, ("TestSlow", go_case)).replace(
                "</testsuites>", f'<testsuite name="pytest" tests="1" time="{other}"><testcase classname="t" '
                f'name="test_other" time="{other}"/></testsuite></testsuites>')
        listed = LISTED + "//pkg:py_test\ttest_first\t75\tslow\n"
        ids = ("test_lookup[zone/us]", "test_lookup[zone/eu]")  # one name before the first /, but two tests
        for name, report, rows, expected, line in (
                ("an unlisted slow case beside a listed one", pytest(1, 61), listed, 1,
                 "//pkg:py_test pytest > test_second took 61.0 s"),
                ("two cases under 60 s", pytest(31, 31), LISTED, 0, None),
                ("two parameters with a / in their ids, one slow", pytest(1, 61, ids),
                 LISTED + "//pkg:py_test\ttest_lookup[zone\t75\tslow\n", 1, "pytest > test_lookup[zone/eu] took 61.0 s"),
                ("two parameters with a / in their ids under 60 s", pytest(31, 31, ids), LISTED, 0, None),
                # names that look like a Go test's subtests, but no case of the test itself, as Go always writes
                ("Go-looking ids, one slow", pytest(1, 61, ("TestLookup/zone/us", "TestLookup/zone/eu")),
                 LISTED + "//pkg:py_test\tTestLookup\t75\tslow\n", 1, "pytest > TestLookup/zone/eu took 61.0 s"),
                ("Go-looking ids under 60 s", pytest(31, 31, ("TestLookup/zone/us", "TestLookup/zone/eu")), LISTED, 0, None),
                ("Go-looking ids in a suite named for their test, one slow",
                 pytest(1, 61, ("TestLookup/zone/us", "TestLookup/zone/eu"), "tests.TestLookup", "tests"),
                 LISTED + "//pkg:py_test\tTestLookup\t75\tslow\n", 1, "TestLookup/zone/eu took 61.0 s"),
                ("a suite named for a test whose name Go does not give, one slow",
                 pytest(1, 61, ("test_lookup", "test_lookup/eu"), "tests.test_lookup", "tests"),
                 LISTED + "//pkg:py_test\ttest_lookup\t75\tslow\n", 1, "test_lookup/eu took 61.0 s"),
                ("a Go-looking suite inside another suite, one slow",
                 '<testsuites><testsuite name="tests">' + go_report(62, ("TestLookup", 1), ("TestLookup/zone/eu", 61))
                 .removeprefix("<testsuites>").removesuffix("</testsuites>") + '</testsuite></testsuites>',
                 LISTED + "//pkg:py_test\tTestLookup\t75\tslow\n", 1, "TestLookup/zone/eu took 61.0 s"),
                ("a test and its subtests of a class that rules_go does not give, one slow",
                 pytest(1, 61, ("TestLookup", "TestLookup/zone/eu"), "com.acme.TestLookup", "com.acme.TestLookup"),
                 LISTED + "//pkg:py_test\tTestLookup\t75\tslow\n", 1, "TestLookup/zone/eu took 61.0 s"),
                ("a serial Go test beside another runner's suite", go_beside_pytest(82.902, 59.07, 1), LISTED, 1,
                 "//pkg:py_test TestSlow took 82.9 s"),
                ("another runner's slow case beside a Go test", go_beside_pytest(1, 1, 61), LISTED, 1,
                 "//pkg:py_test pytest > test_other took 61.0 s"),
                ("a Go test beside another runner's suite, all under 60 s", go_beside_pytest(1, 1, 1), LISTED, 0, None),
                ("a Go test with its row beside another runner's suite", go_report(62, ("TestSlow", 1), ("TestSlow/a", 61))
                 .replace("</testsuites>", '<testsuite name="pytest" tests="1" time="1"><testcase classname="t" '
                          'name="test_other" time="1"/></testsuite></testsuites>'),
                 LISTED + "//pkg:py_test\tTestSlow\t75\tslow\n", 0, None),
                # a test and its subtests in a suite that rules_go would name example.com/pkg.TestX
                ("a test and its subtests in a suite named for no test",
                 pytest(31, 31, ("TestX", "TestX/a"), classname="pytest"), LISTED, 0, None),
                ("one test and its subtests stay rules_go's", go_report(62, ("TestX", 0.01), ("TestX/a", 31), ("TestX/b", 31)),
                 LISTED, 1, "TestX took 62.0 s")):
            with self.subTest(name):
                status, output = self.judge({"logs/pkg/py_test/test.xml": report}, rows)
                self.assertEqual(status, expected, output)
                if line:
                    self.assertIn(line, output)

    def test_without_a_log_a_test_keeps_its_suite_time(self):
        # ci keeps no test.log of a passing attempt, so no `=== PAUSE` line says a test paused. Go's own
        # case times leave out a pause, but also time a serial test did not spend in its timer: a test whose
        # output stalled after its 59.07 s case ended took 82.9 s from its RUN to its PASS.
        serial = go_report(70, ("TestSlow", 1), ("TestSlow/a", 40), ("TestSlow/b", 40))
        short_cases = go_report(70, ("TestSlow", 1), ("TestSlow/a", 40))  # paused, or time Go did not count
        stalled = go_report(82.902, ("TestSlow", 59.07))
        attempt = [result("//pkg:go_test", testAttemptDurationMillis="76000")]
        for name, report, rows, bep, expected, line in (
                ("subtests one after another", serial, "", None, 1, "TestSlow took 70.0 s, over 60 s"),
                ("subtests one after another, no timestamp", serial.replace(' timestamp="2026-12-28T00:00:00Z"', ""),
                 "", None, 1, "TestSlow took 70.0 s, over 60 s"),
                ("listed", serial, LISTED, None, 0, "TestSlow took 70.0 s and is listed in bazel/slow-tests.tsv for 75 s"),
                ("its own time stands, not its attempt's", serial, LISTED, attempt, 0,
                 "TestSlow took 70.0 s and is listed in bazel/slow-tests.tsv for 75 s"),
                ("cases that sum to less than the suite", short_cases, "", None, 1, "TestSlow took 70.0 s, over 60 s"),
                ("output that stalled after its timer stopped", stalled, "", None, 1, "TestSlow took 82.9 s, over 60 s")):
            with self.subTest(name):
                status, output = self.judge({"logs/pkg/go_test/test.xml": report}, rows, bep=bep)
                self.assertEqual(status, expected, output)
                self.assertIn(line, output)
                self.assertIn("test.log is missing", output)

    def test_without_a_log_no_timestamp_lowers_a_time(self):
        # rules_go writes each suite's RUN time, and its time as the larger of its event span and Go's own
        # time, so a suite whose events came late can seem to end after the next one starts. A test that
        # started in another go process, whose output passed through this one, can seem to run beside it.
        # Neither lowers TestSerial, whose parallel subtests ran one after another for 61 s.
        serial = ("TestSerial", 0.010, 61.003, (("TestSerial", 0.001), ("TestSerial/a", 35), ("TestSerial/b", 26)))
        for name, before, expected, line in (
                ("an earlier suite that seems to end inside it", ("TestEarlier", 0, 1, (("TestEarlier", 1),)), 1,
                 "TestSerial took 61.0 s, over 60 s"),
                ("a suite inside it", ("TestChild", 5, 20, (("TestChild", 20),)), 1, "TestSerial took 61.0 s, over 60 s"),
                ("a suite after it", ("TestAfter", 62, 1, (("TestAfter", 1),)), 1, "TestSerial took 61.0 s, over 60 s")):
            with self.subTest(name):
                status, output = self.judge({"logs/pkg/go_test/test.xml": timed_suites(before, serial)})
                self.assertEqual(status, expected, output)
                self.assertIn(line, output)
        # Nor does the lack of another suite beside it show that a test never paused: its suite time stands.
        report = timed_suites(("TestWait", 0, 70, (("TestWait", 0.001), ("TestWait/a", 40))),
                              ("TestSerial", 71, 20, (("TestSerial", 20),)))
        status, output = self.judge({"logs/pkg/go_test/test.xml": report})
        self.assertEqual(status, 1, output)
        self.assertIn("TestWait took 70.0 s, over 60 s", output)
        self.assertIn("(test.log is missing, so a pause cannot be read: its suite time)", output)

    def test_a_paused_test_whose_parallel_subtests_ran_one_by_one_needs_its_log(self):
        # A go test run at -parallel=1: TestAParallel called t.Parallel() and so did its two 31.03 s subtests.
        # Its log says it paused, so its longest case times it. Without the log nothing shows the pause: rules_go
        # writes the same test.xml with or without the PAUSE event, so its suite time stands, and it is refused.
        report = timed_suites(("TestAParallel", 0, 62.062, (("TestAParallel", 0), ("TestAParallel/one", 31.03),
                                                             ("TestAParallel/two", 31.03))),
                              ("TestBFast", 0.003, 0, (("TestBFast", 0),)))
        log = "=== RUN   TestAParallel\n=== PAUSE TestAParallel\n=== RUN   TestBFast\n--- PASS: TestBFast (0.00s)\n"
        status, output = self.judge({"logs/pkg/go_test/test.xml": report, "logs/pkg/go_test/test.log": log})
        self.assertEqual(status, 0, output)
        status, output = self.judge({"logs/pkg/go_test/test.xml": report})
        self.assertEqual(status, 1, output)
        self.assertIn("TestAParallel took 62.1 s, over 60 s", output)
        self.assertIn("(test.log is missing", output)

    def test_a_lost_log_of_a_flaky_targets_first_attempt_is_not_read_as_a_pause(self):
        # ci's collector copied attempt 1's test.xml but lost its test.log. TestSerial ran its parallel
        # subtests partly one after the other, so without the log its suite time stands.
        for seconds, expected in ((61, 1), (59, 0)):
            with self.subTest(seconds=seconds):
                report = (f'<testsuites><testsuite name="example.com/pkg.TestSerial" tests="3" time="{seconds}">'
                          '<testcase classname="pkg" name="TestSerial" time="0.01"/>'
                          '<testcase classname="pkg" name="TestSerial/a" time="35"/>'
                          '<testcase classname="pkg" name="TestSerial/b" time="35"/></testsuite>'
                          '<testsuite name="example.com/pkg.TestBroken" tests="1" time="0.1"><testcase classname="pkg" '
                          'name="TestBroken" time="0.1"><failure>unrelated</failure></testcase></testsuite></testsuites>')
                first = result("//pkg:go_test", status="FAILED", testAttemptDurationMillis=f"{seconds}200")
                retry = result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="3000",
                               testActionOutput=[{"name": "test.log"}])
                status, output = self.judge(
                    {"failed-tests/pkg/go_test/test.xml": report,
                     "failed-tests/pkg/go_test/run-1-shard-1-attempt-2/test.log": "PASS\n",
                     "test-xml-index.json": ci_index("failed-tests/pkg/go_test/test.xml")},
                    bep=[first, retry, summary("//pkg:go_test", "FLAKY")], dirs=("test-reports", "failed-tests"))
                self.assertEqual(status, expected, output)
                self.assertIn("attempt (1, 1, 1) FAILED, failing TestBroken", output)
                if expected:
                    self.assertIn(f"TestSerial took {seconds}.0 s, over 60 s", output)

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

    def test_a_timed_out_target_with_no_report_is_named_not_unreadable(self):
        timed_out = result("//pkg:go_test", status="TIMEOUT", testActionOutput=[], testAttemptDurationMillis="300000")
        status, output = self.judge({"logs/README": ""}, bep=[timed_out, summary("//pkg:go_test", "TIMEOUT")])
        self.assertEqual(status, 0)
        self.assertIn("//pkg:go_test (TIMEOUT)", output)

    def test_a_passing_shard_of_a_failed_target_is_judged_and_the_failure_stays_named(self):
        broken = ('<testsuites><testsuite tests="1" time="4.2" name="example.com/pkg.TestBroken">'  # a suite for each test
                  '<testcase classname="pkg" name="TestBroken" time="4.2"><failure message="Failed">the fixture is broken'
                  '</failure></testcase></testsuite><testsuite tests="1" time="0.1" name="example.com/pkg.TestFine">'
                  '<testcase classname="pkg" name="TestFine" time="0.1"></testcase></testsuite></testsuites>')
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

    def test_an_attempt_whose_configurations_disagree_is_judged_by_each_result_of_it(self):
        events = []
        for config, status in (("a", "FAILED"), ("b", "PASSED")):
            attempt = result("//pkg:go_test", status=status, testActionOutput=[], testAttemptDurationMillis="61000")
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            final = summary("//pkg:go_test", "FAILED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events += [attempt, final]
        status, output = self.judge({"logs/README": ""}, bep=events)
        self.assertEqual(status, 1)
        self.assertNotIn("has the statuses", output)
        self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_each_identified_result_of_a_failed_target_is_judged_by_its_own_status(self):
        broken = ('<testsuites><testsuite tests="1" time="2" name="example.com/pkg.TestBroken">'
                  '<testcase classname="pkg" name="TestBroken" time="2"><failure>broken</failure></testcase>'
                  '</testsuite></testsuites>')
        events, files = [], {}
        for config, shards in (("a", ((1, "FAILED", "2000", broken), (2, "PASSED", "3000", go_report(3, ("TestFast", 3))))),
                               ("b", ((1, "PASSED", "61000", None), (2, "FAILED", "2000", broken)))):
            for shard, status, millis, report in shards:
                attempt = result("//pkg:go_test", shard, status=status, testAttemptDurationMillis=millis,
                                 **({} if report else {"testActionOutput": []}))
                attempt["id"]["testResult"]["configuration"] = {"id": config}
                events.append(attempt)
                if report:  # ci's path names the configuration by this digest
                    digest = hashlib.sha256(config.encode()).hexdigest()
                    files[f"logs/pkg/go_test/run-1-shard-{shard}-attempt-1/{digest}/test.xml"] = report
            final = summary("//pkg:go_test", "FAILED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events.append(final)
        status, output = self.judge(files, bep=events)
        self.assertEqual(status, 1)
        self.assertNotIn("has the statuses", output)
        self.assertIn("//pkg:go_test took 61.0 s in one attempt (attempt (1, 1, 1) ran and left no test.xml)", output)
        self.assertIn("attempt (1, 1, 1) in configuration a FAILED, failing TestBroken", output)
        self.assertIn("attempt (1, 2, 1) in configuration b FAILED, failing TestBroken", output)

    def test_a_report_that_names_no_configuration_keeps_its_attempt_ambiguous_and_names_its_failing_cases(self):
        errored = ('<testsuites><testsuite tests="1" time="2" name="example.com/pkg.TestErrored">'
                   '<testcase classname="pkg" name="TestErrored" time="2"><error>panic</error></testcase>'
                   '</testsuite></testsuites>')
        events = []
        for config, status in (("a", "FAILED"), ("b", "PASSED")):
            attempt = result("//pkg:go_test", status=status, testAttemptDurationMillis="3000")
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            final = summary("//pkg:go_test", "FAILED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events += [attempt, final]
        status, output = self.judge({"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": errored}, bep=events)
        self.assertEqual(status, 0)
        self.assertIn("has the statuses FAILED, PASSED in its configurations, and a report of it names no one "
                      "configuration", output)
        self.assertIn("Bazel failed it, so it is named, not judged", output)
        self.assertIn("run-1-shard-1-attempt-1/test.xml (no one attempt owns it, so its status is unknown), "
                      "failing TestErrored", output)

    def test_a_passing_attempt_with_only_bazels_own_report_is_judged_by_its_attempt_time(self):
        def placeholder(seconds):
            return (f'<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" '
                    f'status="run" duration="{seconds}" time="{seconds}"></testcase></testsuite></testsuites>')
        for other_status in ({}, {"status": "NO_STATUS"}):
            for millis, expected in (("61000", 1), ("59000", 0)):
                with self.subTest(other=other_status, millis=millis):
                    fast = result("//pkg:go_test", testAttemptDurationMillis="3000", **other_status)
                    slow = result("//pkg:go_test", status="PASSED", testAttemptDurationMillis=millis)
                    events, files = [], {}
                    for attempt, config, report in ((fast, "a", go_report(3, ("TestFast", 3))),
                                                    (slow, "b", placeholder(int(millis) // 1000))):
                        attempt["id"]["testResult"]["configuration"] = {"id": config}
                        final = summary("//pkg:go_test", "PASSED")
                        final["id"]["testSummary"]["configuration"] = {"id": config}
                        events += [attempt, final]
                        files[f"logs/pkg/go_test/run-1-shard-1-attempt-1/{hashlib.sha256(config.encode()).hexdigest()}"
                              "/test.xml"] = report
                    status, output = self.judge(files, bep=events)
                    self.assertEqual(status, expected)
                    if expected:
                        self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)
                        self.assertIn("is Bazel's own report", output)
                    else:
                        self.assertNotIn("judged by its attempt time", output)

    def test_a_report_of_deeply_nested_suites_of_another_runner_is_timed_and_named(self):
        depth = 1200
        for took, expected in ((61, 1), (1, 0)):
            with self.subTest(seconds=took):
                report = ('<testsuites name="runner">' + '<testsuite name="s">' * depth +
                          f'<testcase name="deep case" time="{took}"><failure>broken</failure></testcase>' +
                          '</testsuite>' * depth + '</testsuites>')
                status, output = self.judge({"logs/pkg/e2e_test/test.xml": report},
                                            bep=[result("//pkg:e2e_test", status="FAILED"), summary("//pkg:e2e_test", "FAILED")])
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 1) FAILED, failing " + "s > " * depth + "deep case", output)
                if expected:
                    self.assertIn("s > deep case took 61.0 s", output)

    def test_a_failed_target_is_named_even_when_its_attempt_is_judged_by_time(self):
        status, output = self.judge({"logs/README": ""}, bep=[
            result("//pkg:go_test", testActionOutput=[], testAttemptDurationMillis="4000"),
            summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 0)
        self.assertIn("//pkg:go_test (FAILED): Bazel failed it; its attempts: (1, 1, 1) status unknown", output)
        self.assertIn("judged by its attempt time: 4.0 s", output)

    def test_a_copy_with_the_runners_cases_clears_a_placeholder_copy_of_the_same_report(self):
        placeholder = ('<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" '
                       'status="run" duration="61" time="61"></testcase></testsuite></testsuites>')
        for fields in ({"testAttemptDurationMillis": "61000"}, {}):
            for copies, expected in (({"logs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3)),
                                       "copies/pkg/go_test/test.xml": placeholder}, 0),
                                     ({"copies/pkg/go_test/test.xml": placeholder}, 1 if fields else 2)):
                with self.subTest(fields=fields, copies=len(copies)):
                    status, _ = self.judge({"logs/README": "", **copies}, dirs=("logs", "copies"), bep=[
                        result("//pkg:go_test", status="PASSED", **fields), summary("//pkg:go_test", "PASSED")])
                    self.assertEqual(status, expected)

    def test_a_report_no_single_attempt_owns_is_charged_only_to_the_attempts_it_may_belong_to(self):
        placeholder = ('<testsuites><testsuite name="pkg/go_test" tests="1"><testcase name="pkg/go_test" '
                       'status="run" duration="3" time="3"></testcase></testsuite></testsuites>')
        for fields, expected in (({"testAttemptDurationMillis": "61000"}, 0), ({}, 0), (None, 1)):
            with self.subTest(other_shard=fields):
                events = []
                for config in "ab":  # shard 1 ran in two configurations, and its report names neither
                    attempt = result("//pkg:go_test", 1, status="PASSED",
                                     testAttemptDurationMillis="61000" if fields is None else "3000")
                    attempt["id"]["testResult"]["configuration"] = {"id": config}
                    events.append(attempt)
                events += [result("//pkg:go_test", 2, status="PASSED", **(fields or {})), summary("//pkg:go_test", "PASSED")]
                status, output = self.judge({"logs/pkg/go_test/run-1-shard-1-attempt-1/test.xml": placeholder,
                                             "logs/pkg/go_test/run-1-shard-2-attempt-1/test.xml":
                                             go_report(3, ("TestFast", 3))}, bep=events)
                self.assertEqual(status, expected)

    def test_a_no_status_summary_is_not_a_failed_target(self):
        for attempt, files, expected in (
                (result("//pkg:go_test", status="FAILED", testActionOutput=[], testAttemptDurationMillis="61000"), {}, 1),
                (result("//pkg:go_test", status="PASSED"), {"logs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3))}, 0)):
            with self.subTest(status=attempt["testResult"]["status"]):
                status, output = self.judge({"logs/README": "", **files}, bep=[attempt, summary("//pkg:go_test", "NO_STATUS")])
                self.assertEqual(status, expected)
                self.assertNotIn("Bazel failed it", output)

    def test_a_target_that_failed_to_build_is_listed_with_its_status(self):
        status, output = self.judge({"logs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3))}, bep=[
            result("//pkg:go_test", status="PASSED"), summary("//pkg:go_test", "PASSED"),
            summary("//pkg:broken_test", "FAILED_TO_BUILD")])
        self.assertEqual(status, 0)
        self.assertIn("never started, so none is judged: //pkg:broken_test (FAILED_TO_BUILD)", output)

    def broken_report(self):
        return ('<testsuites><testsuite tests="1" time="5" name="example.com/pkg.TestBroken">'
                '<testcase classname="pkg" name="TestBroken" time="5"><failure>broken</failure></testcase>'
                '</testsuite></testsuites>')

    def test_ci_writes_the_first_attempt_at_the_bare_path_not_the_last(self):
        # ci's collector puts attempt 1 of a flaky target at failed-tests/<pkg>/<target>/test.xml and the
        # retry under run-1-shard-1-attempt-2/; here the retry's report is missing.
        elsewhere = {"failed-tests/pkg/other_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestOther", 3)),
                     "failed-tests/pkg/other_test/run-1-shard-1-attempt-1/test.xml": go_report(3, ("TestOther", 3))}
        other = [result("//pkg:other_test", 1, status="PASSED"), result("//pkg:other_test", 2, status="PASSED"),
                 summary("//pkg:other_test", "PASSED")]
        for evidence, extra, events in (("none", {}, []), ("ci paths elsewhere", elsewhere, other)):
            for fields, expected in (({}, 2), ({"testAttemptDurationMillis": "70000"}, 1)):
                with self.subTest(evidence=evidence, retry=fields):
                    status, output = self.judge(
                        {"failed-tests/pkg/go_test/test.xml": self.broken_report(), **extra},
                        dirs=("test-reports", "failed-tests"),
                        bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="5000"),
                             result("//pkg:go_test", attempt=2, status="PASSED", **fields),
                             summary("//pkg:go_test", "FLAKY"), *events])
                    self.assertEqual(status, expected)
                    self.assertIn("failing TestBroken", output)
                    if evidence != "none":
                        self.assertIn("attempt (1, 1, 1) FAILED, failing TestBroken", output)

    def test_raw_bazel_testlogs_hold_the_last_attempt_at_the_bare_path(self):
        for took, expected in ((3, 0), (70, 1)):
            with self.subTest(retry_case_seconds=took):
                status, output = self.judge(
                    {"logs/pkg/go_test/test_attempts/attempt_1.xml": self.broken_report(),
                     "logs/pkg/go_test/test.xml": go_report(took, ("TestBroken", took))},
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="5000"),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis=f"{took * 1000 + 500}"),
                         summary("//pkg:go_test", "FLAKY")])
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 1) FAILED, failing TestBroken", output)
                if expected:
                    self.assertIn(f"//pkg:go_test TestBroken took {took}.0 s", output)

    def test_a_first_attempt_named_by_its_configuration_and_a_missing_retry(self):
        digest = {config: hashlib.sha256(config.encode()).hexdigest() for config in "ab"}
        events = []
        for config, status in (("a", "FAILED"), ("b", "PASSED")):
            attempt = result("//pkg:go_test", status=status, testAttemptDurationMillis="5000")
            attempt["id"]["testResult"]["configuration"] = {"id": config}
            final = summary("//pkg:go_test", "FLAKY" if config == "a" else "PASSED")
            final["id"]["testSummary"]["configuration"] = {"id": config}
            events += [attempt, final]
        retry = result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="70000")
        retry["id"]["testResult"]["configuration"] = {"id": "a"}
        status, output = self.judge({f"failed-tests/pkg/go_test/{digest['a']}/test.xml": self.broken_report(),
                                     f"failed-tests/pkg/go_test/{digest['b']}/test.xml": go_report(3, ("TestBroken", 3))},
                                    dirs=("test-reports", "failed-tests"), bep=[*events, retry])
        self.assertEqual(status, 1)
        self.assertIn("attempt (1, 1, 1) in configuration a FAILED, failing TestBroken", output)
        self.assertIn("//pkg:go_test took 70.0 s in one attempt", output)

    def test_mixed_layouts_leave_a_bare_path_to_every_attempt_it_may_be(self):
        status, output = self.judge(
            {"logs/pkg/go_test/test.xml": self.broken_report(),
             "logs/pkg/ci_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestCi", 3)),
             "logs/pkg/raw_test/shard_2_of_2/test.xml": go_report(3, ("TestRaw", 3))},
            bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="5000"),
                 result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="70000"),
                 summary("//pkg:go_test", "FLAKY"),
                 result("//pkg:ci_test", 2, status="PASSED"), summary("//pkg:ci_test", "PASSED"),
                 result("//pkg:raw_test", 2, status="PASSED"), summary("//pkg:raw_test", "PASSED")])
        self.assertEqual(status, 1)
        self.assertIn("test.xml (no one attempt owns it, so its status is unknown), failing TestBroken", output)
        self.assertIn("//pkg:go_test took 70.0 s in one attempt", output)

    def test_a_deep_bun_report_still_lets_its_slow_sibling_be_refused(self):
        depth = 1200
        report = ('<testsuites name="bun test"><testsuite name="top.test.ts"><testcase name="slow" time="61"></testcase>'
                  '</testsuite>' + '<testsuite name="s">' * depth + '<testcase name="deep" time="1"></testcase>' +
                  '</testsuite>' * depth + '</testsuites>')
        status, output = self.judge({"logs/pkg/bun_test/test.xml": report},
                                    bep=[result("//pkg:bun_test", status="PASSED"), summary("//pkg:bun_test", "PASSED")])
        self.assertEqual(status, 1)
        self.assertIn("//pkg:bun_test top.test.ts > slow took 61.0 s", output)

    def test_a_build_event_file_that_names_no_test_is_unknown_unless_bazel_found_none(self):
        status, output = self.judge({}, bep=[])  # Bazel's last event alone
        self.assertEqual(status, 2)
        self.assertIn("names no test target", output)
        finished = {"id": {"buildFinished": {}}, "finished": {"exitCode": {"name": "NO_TESTS_FOUND", "code": 4}}}
        status, output = self.judge({}, bep=[finished])
        self.assertEqual(status, 0)
        self.assertIn("exit 4: no test in what the caller selected", output)

    def test_a_directorys_layout_comes_from_its_own_paths_not_from_another_directory(self):
        # Raw bazel-testlogs hold the 3 s retry at the bare path; the 61 s first attempt's test.xml is
        # missing. ci's layout in another directory says nothing of this one.
        ci_dir = {"test-reports/pkg/other_test/test.xml": go_report(3, ("TestOther", 3)),
                  "test-reports/pkg/other_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestOther", 3))}
        log = {"bazel-testlogs/pkg/go_test/test_attempts/attempt_1.log": "FAIL\n"}
        for evidence, files in (("raw log", log), ("none", {})):
            with self.subTest(evidence=evidence):
                status, output = self.judge(
                    {"bazel-testlogs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3)), **files, **ci_dir},
                    dirs=("bazel-testlogs", "test-reports"),
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="61000"),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="3000"),
                         summary("//pkg:go_test", "FLAKY"), result("//pkg:other_test", 1, status="PASSED"),
                         result("//pkg:other_test", 2, status="PASSED"), summary("//pkg:other_test", "PASSED")])
                self.assertEqual(status, 1)
                self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_a_retry_log_in_cis_layout_says_the_bare_report_is_the_first_attempt(self):
        # ci keeps the passing retry's test.log under run-1-shard-1-attempt-2/; its test.xml is missing.
        for retry_millis, expected in (("3000", 0), ("61000", 1)):
            with self.subTest(retry_millis=retry_millis):
                status, output = self.judge(
                    {"failed-tests/pkg/go_test/test.xml": self.broken_report(),
                     "failed-tests/pkg/go_test/run-1-shard-1-attempt-2/test.log": "PASS\n"},
                    dirs=("failed-tests", "test-reports"),
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="61000"),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis=retry_millis,
                                testActionOutput=[]),
                         summary("//pkg:go_test", "FLAKY")])
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 1) FAILED, failing TestBroken", output)
                if expected:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)
                    self.assertIn("attempt (1, 1, 2) ran and left no test.xml", output)

    def test_raw_bazel_testlogs_hold_each_configurations_own_last_attempt(self):
        # Configuration a passed at once; b failed shard 1, and its 61 s retry's test.xml is missing.
        # The bare report of shard 1 may be a's first attempt or b's retry, not b's retry alone.
        for retry_millis, expected in (("61000", 1), ("3000", 0)):
            with self.subTest(retry_millis=retry_millis):
                status, output = self.judge(
                    {"raw-fastbuild/pkg/go_test/shard_1_of_2/test.xml": go_report(3, ("TestFast", 3)),
                     "raw-fastbuild/pkg/go_test/shard_2_of_2/test.xml": go_report(3, ("TestFast", 3)),
                     "raw-opt/pkg/go_test/shard_1_of_2/test_attempts/attempt_1.log": "FAIL\n",
                     "raw-opt/pkg/go_test/shard_2_of_2/test.xml": go_report(3, ("TestFast", 3))},
                    dirs=("raw-fastbuild", "raw-opt"),
                    bep=[configured(result("//pkg:go_test", 1, status="PASSED", testAttemptDurationMillis="3000"), "a"),
                         configured(result("//pkg:go_test", 2, status="PASSED", testAttemptDurationMillis="3000"), "a"),
                         configured(summary("//pkg:go_test", "PASSED"), "a"),
                         configured(result("//pkg:go_test", 1, status="FAILED", testAttemptDurationMillis="3000",
                                           testActionOutput=[]), "b"),
                         configured(result("//pkg:go_test", 1, attempt=2, status="PASSED",
                                           testAttemptDurationMillis=retry_millis), "b"),
                         configured(result("//pkg:go_test", 2, status="PASSED", testAttemptDurationMillis="3000"), "b"),
                         configured(summary("//pkg:go_test", "FLAKY"), "b")])
                self.assertEqual(status, expected)
                if expected:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_reports_of_one_attempt_in_two_layouts_share_the_runners_cases(self):
        # Raw bazel-testlogs and ci's collector both hold shard 2: the raw report has the runner's
        # cases, ci's copy is Bazel's own. Without the raw report, the attempt time judges shard 2.
        raw = {"bazel-testlogs/pkg/go_test/shard_1_of_2/test.xml": go_report(3, ("TestFast", 3)),
               "bazel-testlogs/pkg/go_test/shard_2_of_2/test.xml": go_report(3, ("TestOther", 3))}
        for millis in ("61000", None):
            for with_raw, expected in ((True, 0), (False, 1 if millis else 2)):
                with self.subTest(millis=millis, with_raw=with_raw):
                    files = {"test-reports/pkg/go_test/run-1-shard-2-attempt-1/test.xml": own_report(61),
                             **(raw if with_raw else {"bazel-testlogs/pkg/go_test/shard_1_of_2/test.xml":
                                                     go_report(3, ("TestFast", 3))})}
                    timing = {} if millis is None else {"testAttemptDurationMillis": millis}
                    status, output = self.judge(files, dirs=("bazel-testlogs", "test-reports"),
                                                bep=[result("//pkg:go_test", 1, status="PASSED"),
                                                     result("//pkg:go_test", 2, status="PASSED", **timing),
                                                     summary("//pkg:go_test", "PASSED")])
                    self.assertEqual(status, expected)
                    if expected:
                        self.assertIn(slow_tests.OWN_REPORT, output)

    def test_a_loose_reports_conflict_is_judged_by_the_results_it_may_belong_to(self):
        # ci names configurations by digest only where two share an attempt; the retry of shard 1 ran
        # in a and b, so its path names neither. c passed at once and has no retry.
        def ci(shard=1, attempt=1, config=None):
            path = Path("failed-tests/pkg/go_test")
            path /= f"run-1-shard-{shard}-attempt-{attempt}" if (shard, attempt) != (1, 1) else ""
            return str(path / (hashlib.sha256(config.encode()).hexdigest() if config else "") / "test.xml")
        fast = go_report(3, ("TestFast", 3))
        files = {ci(config="a"): self.broken_report(), ci(config="b"): self.broken_report(), ci(config="c"): fast,
                 ci(2, config="a"): fast, ci(2, config="b"): fast, ci(2, config="c"): fast, ci(attempt=2): fast}
        def ran(shard, config, status, attempt=1):
            return configured(result("//pkg:go_test", shard, attempt=attempt, status=status,
                                     testAttemptDurationMillis="3000"), config)
        for b_shard_2, expected in (("FAILED", 0), ("PASSED", 2)):  # PASSED: b is FLAKY, so b may own the report
            with self.subTest(b_shard_2=b_shard_2):
                events = [ran(1, "a", "FAILED"), ran(1, "a", "FAILED", attempt=2), ran(2, "a", "PASSED"),
                          ran(1, "b", "FAILED"), ran(1, "b", "PASSED", attempt=2), ran(2, "b", b_shard_2),
                          ran(1, "c", "PASSED"), ran(2, "c", "PASSED"),
                          configured(summary("//pkg:go_test", "FAILED"), "a"),
                          configured(summary("//pkg:go_test", "FAILED" if b_shard_2 == "FAILED" else "FLAKY"), "b"),
                          configured(summary("//pkg:go_test", "PASSED"), "c")]
                status, output = self.judge(files, dirs=("failed-tests", "test-reports"), bep=events)
                self.assertEqual(status, expected)
                self.assertIn("attempt (1, 1, 2) has the statuses FAILED, PASSED", output)
                if not expected:
                    self.assertIn("Bazel failed it, so it is named, not judged", output)

    def test_cis_index_beside_its_directories_shows_its_layout(self):
        # ci's collector writes test-xml-index.json beside test-reports and failed-tests. The flaky
        # target's retry left neither test.xml nor test.log, so only the index says the bare report
        # is the first attempt. Without it, the bare report may be either attempt's. The index here
        # names the test-reports copy alone: identical reports share a cache address, one entry.
        other = {"test-reports/pkg/other_test/test.xml": go_report(3, ("TestOther", 3)),
                 "test-reports/pkg/other_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestOther", 3))}
        for index, first, retry, expected in ((True, "61000", "3000", 0), (True, "3000", "61000", 1),
                                              (False, "61000", "3000", 1)):
            with self.subTest(index=index, first=first, retry=retry):
                status, output = self.judge(
                    {"failed-tests/pkg/go_test/test.xml": self.broken_report(), **other,
                     **({"test-xml-index.json": ci_index("test-reports/pkg/other_test/test.xml")} if index else {})},
                    dirs=("failed-tests", "test-reports"),
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis=first),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis=retry),
                         summary("//pkg:go_test", "FLAKY"), result("//pkg:other_test", 1, status="PASSED"),
                         result("//pkg:other_test", 2, status="PASSED"), summary("//pkg:other_test", "PASSED")])
                self.assertEqual(status, expected)
                if expected:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_cis_index_marks_only_the_collectors_own_directories(self):
        # Raw bazel-testlogs beside the index hold another tree, whatever the index's entries name: the
        # bare report is the last attempt (the 3 s retry; the 61 s first attempt's test.xml is missing),
        # or, with test_attempts/, a layout of its own.
        other = {"test-reports/pkg/other_test/test.xml": go_report(3, ("TestOther", 3))}
        first = {"bazel-testlogs/pkg/go_test/test_attempts/attempt_1.xml": self.broken_report()}
        for entry, first_report, expected in (("test-reports/pkg/other_test/test.xml", False, 1),
                                              ("bazel-testlogs/pkg/go_test/test.xml", False, 1),
                                              ("bazel-testlogs", False, 1),
                                              ("bazel-testlogs/../test-reports/pkg/other_test/test.xml", False, 1),
                                              ("test-reports/pkg/other_test/test.xml", True, 0)):
            with self.subTest(entry=entry, first_report=first_report):
                index = {"test-xml-index.json": ci_index(entry)}
                status, output = self.judge(
                    {"bazel-testlogs/pkg/go_test/test.xml": go_report(3, ("TestFast", 3)), **other, **index,
                     **(first if first_report else {})},
                    dirs=("bazel-testlogs", "test-reports"),
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="61000"),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="3000"),
                         summary("//pkg:go_test", "FLAKY"), result("//pkg:other_test", status="PASSED"),
                         summary("//pkg:other_test", "PASSED")])
                self.assertEqual(status, expected)
                if expected:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_a_stale_report_of_a_target_outside_the_build_event_file_shows_no_layout(self):
        # A raw-shaped report of a target the build event file does not name is not judged, and it
        # does not make ci's failed-tests read as raw Bazel's, where the bare report is the last attempt.
        for index in (False, True):
            with self.subTest(index=index):
                status, output = self.judge(
                    {"failed-tests/pkg/go_test/test.xml": self.broken_report(),
                     "failed-tests/pkg/stale_test/shard_2_of_2/test.xml": go_report(3, ("TestStale", 3)),
                     "test-reports/pkg/other_test/test.xml": go_report(3, ("TestOther", 3)),
                     "test-reports/pkg/other_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestOther", 3)),
                     **({"test-xml-index.json": ci_index("failed-tests/pkg/go_test/test.xml")} if index else {})},
                    dirs=("failed-tests", "test-reports"),
                    bep=[result("//pkg:go_test", status="FAILED", testAttemptDurationMillis="3000"),
                         result("//pkg:go_test", attempt=2, status="PASSED", testAttemptDurationMillis="61000"),
                         summary("//pkg:go_test", "FLAKY"), result("//pkg:other_test", 1, status="PASSED"),
                         result("//pkg:other_test", 2, status="PASSED"), summary("//pkg:other_test", "PASSED")])
                self.assertEqual(status, 1)
                self.assertIn("not judged: pkg/stale_test", output)
                self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_a_loose_placeholder_charges_only_the_candidates_without_cases_of_their_own(self):
        # Raw bazel-testlogs hold Bazel's own report at the bare path, which may be configuration a's
        # or b's; ci's directory holds a's, and maybe b's, with the runner's cases, named by digest.
        def digested(config):
            return f"test-reports/pkg/go_test/{hashlib.sha256(config.encode()).hexdigest()}/test.xml"

        def timing(millis):
            return {} if millis is None else {"testAttemptDurationMillis": millis}
        for a_millis, b_millis, both, expected in (("61000", "3000", True, 0), (None, "3000", True, 0),
                                                   ("61000", "3000", False, 0), ("3000", "61000", False, 1)):
            with self.subTest(a_millis=a_millis, b_millis=b_millis, both=both):
                status, output = self.judge(
                    {"bazel-testlogs/pkg/go_test/test.xml": own_report(3), digested("a"): go_report(3, ("TestFast", 3)),
                     **({digested("b"): go_report(3, ("TestFast", 3))} if both else {})},
                    dirs=("bazel-testlogs", "test-reports"),
                    bep=[configured(result("//pkg:go_test", status="PASSED", **timing(a_millis)), "a"),
                         configured(result("//pkg:go_test", status="PASSED", **timing(b_millis)), "b"),
                         configured(summary("//pkg:go_test", "PASSED"), "a"),
                         configured(summary("//pkg:go_test", "PASSED"), "b")])
                self.assertEqual(status, expected)
                if expected:
                    self.assertIn("//pkg:go_test took 61.0 s in one attempt", output)

    def test_a_log_only_copy_does_not_charge_a_result_whose_report_has_its_cases(self):
        # Raw bazel-testlogs hold shard 2's test.log and no test.xml; ci's directory holds shard 2's
        # test.xml with the runner's cases. Without that report, shard 2's attempt time judges it.
        for millis in ("61000", None):
            for with_report, expected in ((True, 0), (False, 1 if millis else 2)):
                with self.subTest(millis=millis, with_report=with_report):
                    timing = {} if millis is None else {"testAttemptDurationMillis": millis}
                    report = {"test-reports/pkg/go_test/run-1-shard-2-attempt-1/test.xml": go_report(3, ("TestOther", 3))}
                    status, output = self.judge(
                        {"bazel-testlogs/pkg/go_test/shard_1_of_2/test.xml": go_report(3, ("TestFast", 3)),
                         "bazel-testlogs/pkg/go_test/shard_2_of_2/test.log": "PASS\n", **(report if with_report else {})},
                        dirs=("bazel-testlogs", "test-reports"),
                        bep=[result("//pkg:go_test", 1, status="PASSED", testAttemptDurationMillis="3000"),
                             result("//pkg:go_test", 2, status="PASSED", **timing), summary("//pkg:go_test", "PASSED")])
                    self.assertEqual(status, expected)
                    if expected:
                        self.assertIn("holds test.log and no test.xml", output)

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
        self.assertRegex(output, r"failing (?:s > ){1200}TestNestedFailure")  # rules_go nests no suite: another runner's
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
        # ci names each configuration's report of a shared attempt by its configuration's digest, so each
        # report has one owner, and only a configuration whose own report holds no case needs its attempt's
        # time. (Changed for item 4: fake digests left each report with no one owner, so the test passed
        # whether or not reports found their owners.)
        digest = {config: hashlib.sha256(config.encode()).hexdigest() for config in "ab"}
        for a_report, a_millis, b_millis, expected, line in (
                ("<testsuites></testsuites>", "31000", None, 2, "gives no time for attempt(s) (1, 1, 1)"),
                (go_report(3, ("TestFast", 3)), None, "31000", 0, "holds no case; judged by its attempt time: 31.0 s"),
                (go_report(3, ("TestFast", 3)), None, "61000", 1, "holds no case): over 60 s")):
            with self.subTest(a_millis=a_millis, b_millis=b_millis):
                first, second = (configured(result("//pkg:go_test", **({"testAttemptDurationMillis": millis} if millis else {})),
                                            config) for config, millis in (("a", a_millis), ("b", b_millis)))
                files = {f"logs/pkg/go_test/{digest['a']}/test.xml": a_report,
                         f"logs/pkg/go_test/{digest['b']}/test.xml": "<testsuites></testsuites>"}
                status, output = self.judge(files, bep=[first, second, summary("//pkg:go_test", "PASSED")])
                self.assertEqual(status, expected, output)
                self.assertIn(line, output)

    def test_raw_reports_of_two_configurations_are_told_apart_by_their_file_uris(self):
        # Raw bazel-testlogs of two configurations hold reports at the same paths below their directories,
        # and each result's file:// URI names its own. opt's shard 1 failed, then passed on its retry.
        fast = ('<testsuites><testsuite name="example/p.TestFast" tests="1" time="3">'
                '<testcase classname="p" name="TestFast" time="3"/></testsuite></testsuites>')
        failed = fast.replace('time="3"/>', 'time="3"><failure>first failed</failure></testcase>')
        runs = (("fastbuild", 1, 1, "PASSED", "shard_1_of_2/test.xml"), ("fastbuild", 2, 1, "PASSED", "shard_2_of_2/test.xml"),
                ("opt", 1, 1, "FAILED", "shard_1_of_2/test_attempts/attempt_1.xml"),
                ("opt", 1, 2, "PASSED", "shard_1_of_2/test.xml"), ("opt", 2, 1, "PASSED", "shard_2_of_2/test.xml"))
        for missing, expected in ((None, 0), (("opt", 2, 1), 1)):  # a missing report is still charged its attempt's time
            with self.subTest(missing=missing), tempfile.TemporaryDirectory() as top:
                events = []
                for config, shard, attempt, status, path in runs:
                    xml = Path(top, f"raw-{config}/pkg/case_test/{path}")
                    if (config, shard, attempt) != missing:
                        xml.parent.mkdir(parents=True, exist_ok=True)
                        xml.write_text(failed if status == "FAILED" else fast)
                    events.append(configured(result("//pkg:case_test", shard, attempt, status=status,
                                                    testAttemptDurationMillis="61000",
                                                    testActionOutput=[{"name": "test.xml", "uri": xml.as_uri()}]), config))
                events += [configured(summary("//pkg:case_test", final), config) for config, final in
                           (("fastbuild", "PASSED"), ("opt", "FLAKY"))]
                bep = Path(top, "bep.json")
                bep.write_text("".join(json.dumps(event) + "\n" for event in [*events, LAST_EVENT]))
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    status = slow_tests.judge([Path(top, "raw-fastbuild"), Path(top, "raw-opt")], {}, bep)
                self.assertEqual(status, expected, output.getvalue())
                self.assertIn("attempt (1, 1, 1) in configuration opt FAILED, failing TestFast", output.getvalue())
                self.assertNotIn("cannot be told", output.getvalue())
                if missing:
                    self.assertIn("attempt (1, 2, 1) wrote a test.xml that the directories do not hold", output.getvalue())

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
        report = ('<testsuites><testsuite name="example.com/pkg.TestTop" time="104.0" tests="3">'
                  '<testcase classname="pkg" name="TestTop" time="103.0"></testcase>'
                  '<testcase classname="pkg" name="TestTop/a"></testcase>'
                  '<testcase classname="pkg" name="TestTop/b"></testcase></testsuite></testsuites>')
        status, output = self.judge({"logs/pkg/go_test/test.xml": report},
                                    bep=[result("//pkg:go_test", status="FAILED"), summary("//pkg:go_test", "FAILED")])
        self.assertEqual(status, 1)
        self.assertIn("TestTop took 104.0 s", output)  # no log: its suite time stands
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
SHORT_60 = {".bazelrc": "test:ci --test_timeout=60,310,910,4300\n"}  # a small, short test is no test above 60 s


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

    def test_a_shard_takes_a_test_that_the_change_frees_and_that_ci_ran_when_ci_runs_it(self):
        # INFRA-9347: a part is covered by a test the change frees by report path, after each row it adds takes
        # one; a part that ci runs only by a test that ci ran.
        def slow(label, manual=False):
            return rule(label, "small", "long", tags=("manual",) if manual else ())

        def move(dest, source):
            return f"{dest}\t-\t-\tmoved from {source}\n"

        keep, whole, part = rule("//control:kept_test", "small", "short"), "//pkg:new_test", "//pkg:new_test_shard_2"
        rows, refused = move(whole, "//pkg:old_test"), f"{part}: a new test above 60 s"
        old, reserve = slow("//pkg:old_test"), slow("//pkg:old_test_shard_2")
        for name, head_rules, base_rules, head_rows, base_rows, expected in (
                ("tests that ci ran", [keep, slow(whole), slow(part)], [keep, old, reserve], rows, "", None),
                ("a manual target and tests ci did not run", [keep, slow(whole, True), slow(part)],
                 [keep, slow("//pkg:old_test", True), slow("//pkg:old_test_shard_2", True)], rows, "", refused),
                ("the one test ci ran taken by the target", [keep, slow(whole), slow(part)],
                 [keep, old, slow("//pkg:old_test_shard_2", True)], rows, "", refused),
                ("a package move at one report path, which frees nothing",
                 [keep, slow(whole), slow("//pkg/sub:source"), slow(part)], [keep, old, slow("//pkg:sub/source")],
                 rows + move("//pkg:sub/source", "//pkg:previous_cut"), move("//pkg:sub/source", "//pkg:previous_cut"),
                 refused),
                ("a kept row respelled by its report path, which adds no row",
                 [keep, slow(whole), slow(part), slow("//pkg/sub:kept")], [keep, old, reserve, slow("//pkg/sub:kept")],
                 rows + move("//pkg/sub:kept", "//pkg:previous_cut"), move("//pkg:sub/kept", "//pkg:previous_cut"), None),
                ("a part of a target that is not there", [keep, slow(part)], [keep, old, reserve], rows, "", refused),
                # a row takes the test it names: a test ci ran that a row moves to a manual test pays for no part
                *((name, [keep, rule("//pkg:manual_test", "small", "moderate", tags=("manual",)),
                          rule(whole, "small", "eternal", tags=("manual",)), rule(part, "small", "eternal")],
                   [keep, rule("//pkg:old_ci_test", "small", "moderate"),
                    rule("//pkg:old_test", "small", "eternal", tags=("manual",)),
                    rule("//pkg:old_test_shard_2", "small", "eternal", tags=tags)],
                   move("//pkg:manual_test", "//pkg:old_ci_test") + rows, "", expected)
                  for name, tags, expected in (("a test ci ran, moved to a manual test", ("manual",), refused),
                                               ("a further test ci ran", (), None))),
                # a test moved at one report path that names another test frees its own budget for its row
                ("a package move at one report path that a removed test pays for",
                 [keep, slow("//pkg/sub:source"), slow(whole), slow(part)],
                 [keep, slow("//pkg:sub/source"), slow("//pkg:other_test"), reserve],
                 move("//pkg/sub:source", "//pkg:other_test") + move(whole, "//pkg:sub/source"), "", None),
                # a part moved to another package at its report path keeps that path's budget, as a kept row does
                *((name, [keep, slow("//pkg/sub:source"), moved_part],
                   [keep, slow("//pkg:sub/source"), rule("//pkg:sub/source_shard_2", "small", "long", tags=tags)],
                   move("//pkg/sub:source", "//pkg:sub/source"), "", expected)
                  for name, moved_part, tags, expected in (
                      ("a target and its part moved to another package at one report path",
                       slow("//pkg/sub:source_shard_2"), (), None),
                      ("a part moved to another package at one report path, and made larger",
                       rule("//pkg/sub:source_shard_2", "medium", "long"), (),
                       "//pkg/sub:source_shard_2: a new test above 60 s"),
                      ("a part moved to another package at one report path, that ci starts to run",
                       slow("//pkg/sub:source_shard_2"), ("manual",), "//pkg/sub:source_shard_2: a new test above 60 s"),
                      ("a part moved to another package at one report path, with a raised deadline tag",
                       rule("//pkg/sub:source_shard_2", "small", "long", tags=("deadline:600",)), ("deadline:75",),
                       "//pkg/sub:source_shard_2: a new test above 60 s"))),
                # a test named like a part, whose split neither the change base nor the tree holds, is a new test
                ("a test named like a part, moved to another package at one report path",
                 [keep, slow("//pkg/sub:lonely_shard_2")], [keep, slow("//pkg:sub/lonely_shard_2")], "", "",
                 "//pkg/sub:lonely_shard_2: a new test above 60 s"),
                # a row kept by report path keeps the limit a runner enforces, not only Bazel's
                ("a package move at one report path, with a raised deadline tag",
                 [keep, rule("//pkg/sub:kept", "small", "long", tags=("deadline:600",))],
                 [keep, rule("//pkg:sub/kept", "small", "long", tags=("deadline:75",))],
                 move("//pkg/sub:kept", "//pkg:previous_cut"), move("//pkg:sub/kept", "//pkg:previous_cut"),
                 "//pkg/sub:kept (deadline: 600 s) is above //pkg:sub/kept (deadline: 75 s)")):
            with self.subTest(name):
                problems = self.check(head_rules, base_rules, {ROWS_FILE: LISTED + head_rows},
                                      {ROWS_FILE: LISTED + base_rows})
                self.assertEqual(problems, [] if expected is None else [problems[0]] if problems else [None])
                if expected:
                    self.assertIn(expected, problems[0])

    def test_a_test_moved_at_one_report_path_keeps_its_timeout_where_a_profile_hides_a_rise(self):
        # INFRA-9347: under one profile moderate and long share a limit, under ci's they do not, so a timeout
        # raised in a move to another package at one report path is refused as it is in place.
        rc = "test:ci --test_timeout=60,300,900,3600\ntest:extended --test_timeout=60,900,900,3600\n"
        keep, cut = rule("//control:kept_test", "small", "short"), "//pkg/sub:kept\t-\t-\tmoved from //pkg:previous_cut\n"
        for name, head_rules, base_rules, head_rows, base_rows, expected in (
                ("a part of a moved target", [keep, rule("//pkg/sub:source", "small", "long"),
                                              rule("//pkg/sub:source_shard_2", "small", "long")],
                 [keep, rule("//pkg:sub/source", "small", "long"), rule("//pkg:sub/source_shard_2", "small", "moderate")],
                 "//pkg/sub:source\t-\t-\tmoved from //pkg:sub/source\n", "",
                 "//pkg/sub:source_shard_2: a new test above 60 s"),
                ("a part of a moved target, its timeout kept", [keep, rule("//pkg/sub:source", "small", "long"),
                                                                rule("//pkg/sub:source_shard_2", "small", "moderate")],
                 [keep, rule("//pkg:sub/source", "small", "long"), rule("//pkg:sub/source_shard_2", "small", "moderate")],
                 "//pkg/sub:source\t-\t-\tmoved from //pkg:sub/source\n", "", None),
                ("a test that keeps its row", [keep, rule("//pkg/sub:kept", "small", "long")],
                 [keep, rule("//pkg:sub/kept", "small", "moderate")], cut, cut.replace("//pkg/sub:kept", "//pkg:sub/kept"),
                 "//pkg/sub:kept (timeout long) is above //pkg:sub/kept (timeout moderate)"),
                ("a test that keeps its row, its timeout kept", [keep, rule("//pkg/sub:kept", "small", "moderate")],
                 [keep, rule("//pkg:sub/kept", "small", "moderate")], cut, cut.replace("//pkg/sub:kept", "//pkg:sub/kept"),
                 None)):
            with self.subTest(name):
                problems = self.check(head_rules, base_rules, {ROWS_FILE: LISTED + head_rows, ".bazelrc": rc},
                                      {ROWS_FILE: LISTED + base_rows, ".bazelrc": rc})
                self.assertEqual(problems, [] if expected is None else [problems[0]] if problems else [None])
                if expected:
                    self.assertIn(expected, problems[0])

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

    def test_a_target_move_is_known_by_its_report_path_in_every_spelling(self):
        # //pkg:sub/second and //pkg/sub:second name one report path, so one row and one test.
        keep, old = rule("//control:existing_test", "small", "short"), rule("//pkg:old_slow", "small", "eternal")
        parked = "//pkg:sub/second\t-\t-\tmoved from //pkg:old_slow\n"
        respelled = "//pkg/sub:second\t-\t-\tmoved from //pkg:old_slow\n"
        for name, head_rules, base_rules, head_rows, base_rows, expected in (
                # A limit parked on a name with no test, then claimed by a new test under the other spelling.
                ("claimed later, respelled", [keep, rule("//pkg/sub:second", "small", "eternal")], [keep],
                 respelled, parked, "//pkg/sub:second: a new test above 60 s"),
                ("claimed later, same spelling", [keep, rule("//pkg/sub:second", "small", "eternal")], [keep],
                 parked, parked, "//pkg/sub:second: a new test above 60 s"),
                ("moved in one change", [keep, rule("//pkg/sub:second", "small", "eternal")], [keep, old],
                 respelled, "", None),
                ("moved in one change, row in the other spelling", [keep, rule("//pkg/sub:second", "small", "eternal")],
                 [keep, old], parked, "", None),
                ("source in the other spelling", [keep, rule("//pkg:second", "small", "eternal")],
                 [keep, rule("//pkg/old:slow", "small", "eternal")], "//pkg:second\t-\t-\tmoved from //pkg:old/slow\n",
                 "", None),
                ("row in the other spelling, above its source", [keep, rule("//pkg/sub:second", "medium", "eternal")],
                 [keep, old], parked, "", "//pkg:sub/second (medium, 4300 s) is above //pkg:old_slow (small, 4300 s)"),
                ("source kept above, in the other spelling", [keep, rule("//pkg/old:slow", "small", "eternal"),
                                                              rule("//pkg:second", "small", "eternal")],
                 [keep, rule("//pkg/old:slow", "small", "eternal")], "//pkg:second\t-\t-\tmoved from //pkg:old/slow\n",
                 "", "which is no test above 60 s at the change base that this change removes or cuts"),
                # A package move keeps the report path: the base's test is gone, and the head's is the destination.
                ("package move at one path", [keep, rule("//pkg/sub:second", "small", "eternal")],
                 [keep, rule("//pkg:sub/second", "small", "eternal")], "//pkg/sub:second\t-\t-\tmoved from //pkg:sub/second\n",
                 "", None),
                ("package move at one path, back", [keep, rule("//pkg:sub/second", "small", "eternal")],
                 [keep, rule("//pkg/sub:second", "small", "eternal")], "//pkg:sub/second\t-\t-\tmoved from //pkg/sub:second\n",
                 "", None),
                ("package move at one path, above its source", [keep, rule("//pkg/sub:second", "medium", "eternal")],
                 [keep, rule("//pkg:sub/second", "small", "eternal")], "//pkg/sub:second\t-\t-\tmoved from //pkg:sub/second\n",
                 "", "//pkg/sub:second (medium, 4300 s) is above //pkg:sub/second (small, 4300 s)"),
                ("an unchanged test moves its limit to itself", [keep, old], [keep, old],
                 "//pkg:old_slow\t-\t-\tmoved from //pkg:old_slow\n", "",
                 "which is no test above 60 s at the change base that this change removes or cuts")):
            with self.subTest(name):
                problems = self.check(head_rules, base_rules, {ROWS_FILE: LISTED + head_rows},
                                      {ROWS_FILE: LISTED + base_rows})
                if expected is None:
                    self.assertEqual(problems, [])
                else:
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn(expected, problems[0])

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

    def assert_problem(self, problems, expected):
        if expected is None:
            self.assertEqual(problems, [])
        else:
            self.assertEqual(len(problems), 1, problems)
            self.assertIn(expected, problems[0])

    def test_a_package_move_at_one_path_keeps_the_row_its_test_had(self):
        # //pkg:sub/second took its limit by an earlier move, so the change base holds its `-` row. This
        # change moves the test to package //pkg/sub, at the same report path: the same test. (Item 3a.)
        keep = rule("//control:existing_test", "small", "short")
        base_rows = LISTED + "//pkg:sub/second\t-\t-\tmoved from //pkg:old_slow\n"
        respelled = LISTED + "//pkg/sub:second\t-\t-\tmoved from //pkg:old_slow\n"
        moved, old = rule("//pkg/sub:second", "small", "eternal"), rule("//pkg:sub/second", "small", "eternal")
        for name, head_rules, base_rules, head_rows, expected in (
                ("row respelled", [keep, moved], [keep, old], respelled, None),
                ("row kept", [keep, moved], [keep, old], base_rows, None),
                ("moved above its old self", [keep, rule("//pkg/sub:second", "medium", "eternal")], [keep, old], respelled,
                 "//pkg/sub:second (medium, 4300 s) is above //pkg:sub/second (small, 4300 s)"),
                ("moved into ci's tests", [keep, moved], [keep, rule("//pkg:sub/second", "small", "eternal", tags=["manual"])],
                 respelled, "//pkg/sub:second: ci's test step now runs it (it is no longer tagged manual)"),
                ("old label kept beside it", [keep, old, moved], [keep, old], base_rows, "//pkg/sub:second: a new test above 60 s"),
                ("row removed", [keep, moved], [keep, old], LISTED, "//pkg/sub:second: a new test above 60 s"),
                ("no test at the path before", [keep, moved], [keep], respelled, "//pkg/sub:second: a new test above 60 s")):
            with self.subTest(name):
                self.assert_problem(self.check(head_rules, base_rules, {ROWS_FILE: head_rows}, {ROWS_FILE: base_rows}),
                                    expected)

    def test_one_tests_limit_goes_to_one_test_after_a_package_move(self):
        # //pkg:sub/source moves to //pkg/sub:source at the same report path and keeps the change base's `-`
        # row there, so it keeps its limit. A row that also moves that limit to //pkg:extra_test would give
        # one test's limit to two.
        keep = rule("//control:existing_test", "small", "short")
        old, moved = rule("//pkg:sub/source", "small", "eternal"), rule("//pkg/sub:source", "small", "eternal")
        extra, gone = rule("//pkg:extra_test", "small", "eternal"), rule("//pkg:gone_test", "small", "eternal")
        base_rows = LISTED + "//pkg:sub/source\t-\t-\tmoved from //pkg:previous_test\n"
        to_extra = "//pkg:extra_test\t-\t-\tmoved from //pkg:sub/source\n"
        for name, head_rules, head_rows, base, expected in (
                ("moved, and its limit moved too", [keep, moved, extra], base_rows + to_extra, ([keep, old], base_rows),
                 "//pkg:extra_test moves from //pkg:sub/source, whose limit //pkg/sub:source keeps"),
                ("moved alone", [keep, moved], base_rows, ([keep, old], base_rows), None),
                ("removed, and its limit moved", [keep, extra], LISTED + to_extra, ([keep, old], base_rows), None),
                ("moved and cut, and its limit moved", [keep, rule("//pkg/sub:source", "small", "short"), extra],
                 base_rows + to_extra, ([keep, old], base_rows), None),
                ("moved without its row, and its limit moved", [keep, moved, extra], LISTED + to_extra,
                 ([keep, old], base_rows), "//pkg/sub:source: a new test above 60 s"),
                # no row at its path at the change base: the moved test takes the limit of another removed test,
                # so its own old limit is free for //pkg:extra_test
                ("moved with a limit of its own, and its old limit moved", [keep, moved, extra],
                 LISTED + "//pkg/sub:source\t-\t-\tmoved from //pkg:gone_test\n" + to_extra, ([keep, old, gone], LISTED),
                 None)):
            with self.subTest(name):
                base_rules, rows = base
                self.assert_problem(self.check(head_rules, base_rules, {**SHORT_60, ROWS_FILE: head_rows},
                                               {**SHORT_60, ROWS_FILE: rows}), expected)

    def test_a_kept_case_row_gives_no_limit_to_a_test_it_did_not_cover(self):
        # cases finds a case's row by its test's label: a row spelled //pkg:sub/second covers no test
        # //pkg/sub:second, though both name one report path. Respelled, it would raise that test's case
        # from 60 s to 75 s with no row moved. (Item 3b.)
        existing, keep = rule("//pkg/sub:second", "small", "short"), rule("//control:existing_test", "small", "short")
        old_spelling = rule("//pkg:sub/second", "small", "short")
        no_bep = "cases without --bep rebuilds the label //pkg/sub:second from the report path of //pkg:sub/second"
        parked = LISTED + "//pkg:sub/second\tTestX\t75\tmoved from //other:gone_test TestY\n"
        respelled = LISTED + "//pkg/sub:second\tTestX\t75\tmoved from //other:gone_test TestY\n"
        raised = LISTED + "//pkg/sub:second\tTestX\t76\tmoved from //other:gone_test TestY\n"
        for name, head_rules, base_rules, head_rows, base_rows, expected in (
                ("respelled onto an existing test", [existing], [existing], respelled, parked,
                 ("//pkg/sub:second TestX: at the change base this row gave //pkg/sub:second no limit (it named "
                  "//pkg:sub/second there")),
                ("kept, and claimed by a new test", [keep, rule("//pkg:new_test", "small", "short")], [keep],
                 LISTED + "//pkg:new_test\tTestX\t75\tslow\n", LISTED + "//pkg:new_test\tTestX\t75\tslow\n",
                 "//pkg:new_test TestX: at the change base this row gave //pkg:new_test no limit (no test //pkg:new_test"),
                ("kept, and claimed by a new split part", [keep, rule("//pkg:new_test_shard_1", "small", "short")], [keep],
                 LISTED + "//pkg:new_test\tTestX\t75\tslow\n", LISTED + "//pkg:new_test\tTestX\t75\tslow\n",
                 "at the change base this row gave //pkg:new_test no limit"),
                ("the test moved package with its row", [existing], [rule("//pkg:sub/second", "small", "short")],
                 respelled, parked, None),
                ("respelled where no test is", [keep], [keep], respelled, parked, None),
                ("unchanged", [existing], [existing], respelled, respelled, None),
                # without --bep, cases rebuilds //pkg/sub:second from the report path pkg/sub/second
                ("respelled while its test keeps the old spelling", [old_spelling], [old_spelling], respelled, parked,
                 no_bep),
                ("kept, and a test spelled the other way is new at its path", [keep, old_spelling], [keep],
                 respelled, respelled, no_bep),
                # both spellings write pkg/sub/nested/test/test.xml, so cases without --bep finds the row there before
                # and after
                ("a package move at one path, its row kept in the spelling cases rebuilds",
                 [rule("//pkg/sub:nested/test", "small", "short")], [rule("//pkg:sub/nested/test", "small", "short")],
                 LISTED + "//pkg/sub/nested:test\tTestX\t75\tslow\n", LISTED + "//pkg/sub/nested:test\tTestX\t75\tslow\n",
                 None),
                ("a raise is still refused", [existing], [existing], raised, respelled, "its limit rose from 75 s to 76 s")):
            with self.subTest(name):  # a short test's limit is 60 s here, so no test of these is above it
                self.assert_problem(self.check(head_rules, base_rules, {**SHORT_60, ROWS_FILE: head_rows},
                                               {**SHORT_60, ROWS_FILE: base_rows}), expected)

    def test_a_test_above_60_s_that_ci_starts_to_run_is_refused(self):
        # ci's test step runs `bazel test --test_tag_filters=-manual --test_size_filters=small` on the
        # targets a change affects (.github/workflows/ci.yaml), so a test that passes those filters only
        # now is new to it. (Item 6.)
        def native(size="small", timeout="eternal", tags=("manual", "deadline:3600")):
            return rule("//pkg:native_test", size, timeout, tags=tags)
        keep, old_slow = rule("//control:existing_test", "small", "short"), rule("//pkg:old_slow", "small", "eternal")
        old_manual = rule("//pkg:old_manual", "small", "eternal", tags=("manual",))  # ci ran neither of these
        old_medium = rule("//pkg:old_medium", "medium", "eternal")
        fresh = rule("//pkg:fresh_test", "small", "eternal")
        fresh_manual = rule("//pkg:fresh_test", "small", "eternal", tags=("manual",))
        unfunded = "which ci's test step did not run at the change base, so the move frees no ci time"
        for name, head_rules, base_rules, rows, expected in (
                ("manual removed", [keep, native(tags=("deadline:3600",))], [keep, native()], "",
                 ("//pkg:native_test: ci's test step now runs it (it is no longer tagged manual), and it is a test "
                  "above 60 s (small, eternal, 4300 s)")),
                ("size lowered to small", [keep, native(timeout="long", tags=())], [keep, native("medium", "long", tags=())],
                 "", "//pkg:native_test: ci's test step now runs it (its size is small now)"),
                ("manual kept", [keep, native()], [keep, native()], "", None),
                ("manual removed from a small, short test", [keep, native(timeout="short", tags=())],
                 [keep, native(timeout="short")], "", None),
                ("manual removed from a medium test, which ci does not select", [keep, native("medium", "long", tags=())],
                 [keep, native("medium", "long")], "", None),
                ("manual removed, with a limit this change moves to it", [keep, native(tags=("deadline:3600",))],
                 [keep, native(), old_slow], "//pkg:native_test\t-\t-\tmoved from //pkg:old_slow\n", None),
                ("manual removed, with a limit moved from a manual test", [keep, native(tags=("deadline:3600",))],
                 [keep, native(), old_manual], "//pkg:native_test\t-\t-\tmoved from //pkg:old_manual\n",
                 f"comes from //pkg:old_manual, {unfunded}"),
                ("manual removed, with a limit moved from a medium test", [keep, native(tags=("deadline:3600",))],
                 [keep, native(), old_medium], "//pkg:native_test\t-\t-\tmoved from //pkg:old_medium\n",
                 f"comes from //pkg:old_medium, {unfunded}"),
                ("a new test that ci runs, with a limit moved from a manual test", [keep, fresh], [keep, old_manual],
                 "//pkg:fresh_test\t-\t-\tmoved from //pkg:old_manual\n",
                 "//pkg:fresh_test: a new test above 60 s (small, eternal, 4300 s)"),
                ("a new manual test, with a limit moved from a manual test", [keep, fresh_manual], [keep, old_manual],
                 "//pkg:fresh_test\t-\t-\tmoved from //pkg:old_manual\n", None),
                ("a new test that ci runs, with a limit moved from a test ci ran", [keep, fresh], [keep, old_slow],
                 "//pkg:fresh_test\t-\t-\tmoved from //pkg:old_slow\n", None)):
            with self.subTest(name):  # a short test's limit is 60 s here
                self.assert_problem(self.check(head_rules, base_rules, {**SHORT_60, ROWS_FILE: LISTED + rows}, SHORT_60),
                                    expected)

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


if __name__ == "__main__":
    unittest.main()
