#!/usr/bin/env python3
"""Fixture tests of row950-1011-reader.py, on this control's own output.

Usage: test_row950_1011_reader.py <fixtures dir>

<fixtures dir> holds one captured run of each kind, each a log and its exit status, as the bound
script names them: reverted-forced-capture.{log,exit}, fixed-forced-capture.{log,exit},
original-950-capture.{log,exit} and original-1011-capture.{log,exit}. Each case below copies one
capture, or a variant made from it, into a directory of its own under the id of a manifest row,
and asks the reader for its outcome.
"""

import importlib.util
import pathlib
import re
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("reader", HERE / "row950-1011-reader.py")
reader = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reader)

FIXTURES = None


def capture(kind):
    log = (FIXTURES / f"{kind}-capture.log").read_text()
    code = int((FIXTURES / f"{kind}-capture.exit").read_text().strip())
    return log, code


def outcome(invocation_id, log, code):
    with tempfile.TemporaryDirectory() as art:
        art = pathlib.Path(art)
        (art / f"{invocation_id}.log").write_text(log)
        (art / f"{invocation_id}.exit").write_text(f"{code}\n")
        return reader.read_one(art, invocation_id)


def without(log, pattern):
    """log with every line that matches pattern removed; at least one must match."""
    lines = log.splitlines(keepends=True)
    kept = [line for line in lines if not re.search(pattern, line)]
    assert len(kept) < len(lines), f"no line of the capture matches {pattern!r}"
    return "".join(kept)


def replacing(log, old, new):
    assert old in log, f"the capture holds no {old!r}"
    return log.replace(old, new, 1)


def subtest(sub):
    return reader.T950 + "/" + sub


class Captures(unittest.TestCase):
    def test_reverted_forced_is_the_intended_negative(self):
        log, code = capture("reverted-forced")
        self.assertEqual(code, 1)
        self.assertEqual(outcome("reverted-forced-1", log, code)[0], "negative")

    def test_fixed_forced_is_a_pass(self):
        log, code = capture("fixed-forced")
        self.assertEqual(code, 0)
        self.assertEqual(outcome("fixed-forced-1", log, code)[0], "pass")

    def test_original_950_is_a_pass(self):
        log, code = capture("original-950")
        self.assertEqual(outcome("original-950-1", log, code)[0], "pass")

    def test_original_1011_is_a_pass(self):
        log, code = capture("original-1011")
        self.assertEqual(outcome("original-1011-1", log, code)[0], "pass")


class Variants(unittest.TestCase):
    def test_a_missing_subcase_diagnostic_is_no_negative(self):
        log, code = capture("reverted-forced")
        lines = log.splitlines(keepends=True)
        # The two subtests print the same diagnostic, publish's first, as they run in that order.
        diagnostics = [i for i, line in enumerate(lines) if reader.DIAG950 in line and reader.UNANSWERED in line]
        self.assertEqual(len(diagnostics), 2)
        for sub, index in zip(reader.SUB950, diagnostics):
            with self.subTest(sub=sub):
                varied = "".join(lines[:index] + lines[index + 1:])
                self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "no-outcome")

    def test_a_status_that_disagrees_with_the_log_is_no_outcome(self):
        log, _ = capture("reverted-forced")
        self.assertEqual(outcome("reverted-forced-1", log, 0)[0], "no-outcome")
        log, _ = capture("fixed-forced")
        self.assertEqual(outcome("fixed-forced-1", log, 1)[0], "no-outcome")

    def test_a_missing_subtest_pass_is_no_pass(self):
        log, code = capture("original-950")
        for sub in reader.SUB950:
            with self.subTest(sub=sub):
                varied = without(log, r"^    --- PASS: " + re.escape(subtest(sub)) + r" \(")
                self.assertEqual(outcome("original-950-1", varied, code)[0], "no-outcome")

    def test_skip_cached_and_no_tests_are_no_outcome(self):
        log, code = capture("fixed-forced")
        skipped = replacing(log, f"--- PASS: {reader.T950} (", f"--- SKIP: {reader.T950} (")
        self.assertEqual(outcome("fixed-forced-1", skipped, code)[0], "no-outcome")
        cached = re.sub(r"(?m)^(ok\s+\S+\s+)\S+$", r"\1(cached)", log, count=1)
        self.assertNotEqual(cached, log)
        self.assertEqual(outcome("fixed-forced-1", cached, code)[0], "no-outcome")
        self.assertEqual(outcome("fixed-forced-1", log + "testing: warning: no tests to run\n", code)[0], "no-outcome")

    def test_a_panic_or_a_race_is_no_outcome(self):
        for kind in ("reverted-forced", "fixed-forced"):
            log, code = capture(kind)
            with self.subTest(kind=kind):
                self.assertEqual(outcome(f"{kind}-1", log + "panic: runtime error\n", code)[0], "no-outcome")
                self.assertEqual(outcome(f"{kind}-1", "WARNING: DATA RACE\n" + log, code)[0], "no-outcome")

    def test_the_forcing_must_hold_each_oversized_route_at_the_base(self):
        log, code = capture("reverted-forced")
        first_held = next(line for line in log.splitlines(keepends=True) if reader.HELD.match(line.rstrip("\n")))
        varied = replacing(log, first_held, "")
        self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "no-outcome")

    def test_the_lock_hold_must_keep_a_late_read_in_each_base_subtest(self):
        log, code = capture("reverted-forced")
        answers = [line for line in log.splitlines(keepends=True) if reader.ANSWERED.match(line.rstrip("\n"))]
        self.assertEqual(len(answers), 2)
        for answer in answers:
            with self.subTest(answer=answer.strip()):
                none_kept = re.sub(r"held_reads=\d+", "held_reads=0", answer)
                self.assertEqual(outcome("reverted-forced-1", replacing(log, answer, none_kept), code)[0], "no-outcome")
                self.assertEqual(outcome("reverted-forced-1", replacing(log, answer, ""), code)[0], "no-outcome")

    def test_a_hold_at_the_merge_commit_is_no_pass(self):
        log, code = capture("fixed-forced")
        for line in ("I8446-HELD topic=notifications.team.example-team\n",
                     "I8446-ANSWERED topic=notifications.team.example-team held_reads=1\n"):
            with self.subTest(line=line.strip()):
                varied = replacing(log, reader.ARMED + "\n", reader.ARMED + "\n" + line)
                self.assertEqual(outcome("fixed-forced-1", varied, code)[0], "no-outcome")

    def test_the_forcing_must_be_armed_exactly_where_it_is_applied(self):
        log, code = capture("fixed-forced")
        self.assertEqual(outcome("original-950-1", log, code)[0], "no-outcome")
        log, code = capture("original-950")
        self.assertEqual(outcome("fixed-forced-1", log, code)[0], "no-outcome")

    def test_a_base_run_that_passed_under_both_holds_is_a_fail(self):
        log, code = capture("fixed-forced")
        for sub in reader.SUB950:
            header = f"=== RUN   {subtest(sub)}\n"
            topic = "notifications.team.example-team" if sub.endswith("publish") else "notifications.agent.ses_target"
            log = replacing(log, header, header + f"I8446-HELD topic={topic}\n"
                            f"I8446-RELEASED topic={topic} err=context deadline exceeded\n"
                            f"I8446-ANSWERED topic={topic} held_reads=1\n")
        self.assertEqual(outcome("reverted-forced-1", log, code)[0], "fail")

    def test_a_base_run_that_passed_with_no_hold_is_no_outcome(self):
        log, code = capture("fixed-forced")
        self.assertEqual(outcome("reverted-forced-1", log, code)[0], "no-outcome")

    def test_a_missing_log_is_no_outcome(self):
        with tempfile.TemporaryDirectory() as art:
            self.assertEqual(reader.read_one(pathlib.Path(art), "fixed-forced-1")[0], "no-outcome")


# The line the builds Job's reverted-forced-1.log holds at 34499, where the hook's send hold line
# landed after a piece of the runtime's checkfinalizers line; the rest of that line came next.
MIXED_HOLD = "checkfinalizers: queue: I8446-HELD topic=notifications.agent.ses_target\n"
MIXED_REST = "0 finalizers + 0 cleanups\n"
SEND_HOLD = "I8446-HELD topic=notifications.agent.ses_target\n"


class MarkerPlacement(unittest.TestCase):
    def test_the_stored_mixed_line_counts_as_one_hold(self):
        log, code = capture("reverted-forced")
        varied = replacing(log, SEND_HOLD, MIXED_HOLD + MIXED_REST)
        self.assertNotIn("\n" + SEND_HOLD, varied)
        self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "negative")

    def test_each_marker_counts_after_any_piece_of_the_runtime_line(self):
        log, code = capture("reverted-forced")
        pieces = ("checkfinalizers: queue:", "checkfinalizers: queue: ", "checkfinalizers: queue: 0",
                  "checkfinalizers: queue: 0 finalizers +", "checkfinalizers: queue: 0 finalizers + ",
                  "checkfinalizers: queue: 0 finalizers + 0", "checkfinalizers: queue: 0 finalizers + 0 cleanups")
        markers = [reader.ARMED + "\n", SEND_HOLD]
        markers += [line for line in log.splitlines(keepends=True)
                    if reader.RELEASED.match(line.rstrip("\n")) or reader.ANSWERED.match(line.rstrip("\n"))][:2]
        self.assertEqual(len(markers), 4)
        for piece in pieces:
            for marker in markers:
                with self.subTest(piece=piece, marker=marker.strip()):
                    varied = replacing(log, marker, piece + marker)
                    self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "negative")

    def test_a_marker_after_any_other_text_does_not_count(self):
        log, code = capture("reverted-forced")
        for before in ("x", " ", "# golang.org/x/sync/semaphore", "checkfinalizers: queue: 0 finalizers + 0 cleanups ",
                       "checkfinalizers: queue: 0 fin", "checkfinalizers queue: ", "listener: "):
            with self.subTest(before=before):
                varied = replacing(log, SEND_HOLD, before + SEND_HOLD)
                self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "no-outcome")
        log, code = capture("fixed-forced")
        varied = replacing(log, reader.ARMED + "\n", "x" + reader.ARMED + "\n")
        self.assertEqual(outcome("fixed-forced-1", varied, code)[0], "no-outcome")

    def test_a_log_missing_the_marker_is_still_no_outcome(self):
        log, code = capture("reverted-forced")
        varied = replacing(log, SEND_HOLD, "checkfinalizers: queue: " + MIXED_REST)
        self.assertEqual(outcome("reverted-forced-1", varied, code)[0], "no-outcome")


if __name__ == "__main__":
    FIXTURES = pathlib.Path(sys.argv.pop(1)).resolve()
    unittest.main(verbosity=2)
