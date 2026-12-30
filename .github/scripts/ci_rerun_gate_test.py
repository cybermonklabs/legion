"""A re-run stops before it builds only when the last build of its job ran out of time.

CASES holds each case with the verdict the gate must give. Their logs end as real CI logs end. ControlTest
gives the same cases to the rules that the gate replaces or could drift to, and each of those rules gets
named cases wrong, so each case can fail. InfrastructureTest gives each kind of failure outside the build
beside the same log without it. EvidenceTest runs ci.yaml's "Build and test" step with ci-build-and-test.sh
to a real deadline, and reads its output as GitHub logs it. ActionTest runs the step of
.github/actions/rerun-gate against a local API.
"""

import concurrent.futures
import contextlib
import http.server
import importlib.util
import io
import json
import os
import re
import subprocess
import tempfile
import threading
import time
import unittest
from datetime import timedelta
from unittest import mock
from pathlib import Path

import yaml

import ci_build_and_test_test as harness

SCRIPT = Path(__file__).absolute().with_name("ci-rerun-gate.py")
_spec = importlib.util.spec_from_file_location("ci_rerun_gate", SCRIPT)
gate = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gate)
ACTION = harness.ROOT / ".github/actions/rerun-gate/action.yml"

START = gate.at("2026-12-29T12:23:49Z")
RUNNER = "GitHub Actions 1003642173"
TERM = "timeout: sending signal TERM to command 'bash'"
KILL = "timeout: sending signal KILL to command 'bash'"
CAUGHT = "Bazel caught terminate signal; cancelling pending invocation."
SUMMARY = "INFO: Build Event Protocol files produced successfully."
PROGRESS = "[2,866 / 3,482] 63 / 65 tests; Testing //:gazelle_test; 7s linux-sandbox ... (8 actions, 6 running)"
FAILED_TEST = "//pkg:x_test                FAILED in 12.0s"
ONE_FAILED = "Executed 9 out of 9 tests: 8 tests pass and 1 fails locally."
AFTER_TESTS = "##[error]Bazel build budget expired after the tests had ended (budget: 3590 s, elapsed: 3591 s)."
FRAME_START, FRAME_END = "==================== Test output for //:ci_build_and_test_test:", "=" * 80
CANCELED = "##[error]The operation was canceled."
REMOTE = "WARNING: Remote Cache: UNAVAILABLE: io exception"


def iso(seconds, digits=0):
    when = START + timedelta(seconds=seconds)
    fraction = f".{when.microsecond:06d}0" if digits else ""
    return f"{when:%Y-%m-%dT%H:%M:%S}{fraction}Z"


def step_log(code, *lines, closing=None, budget=3590):
    """A step's own log as GitHub serves it: its header with the step's script, its output, then the closing line."""
    body = ["##[group]Run set -euo pipefail", "\x1b[36;1mset -euo pipefail\x1b[0m",
            f'\x1b[36;1m  PATH="${{BAZEL:+${{BAZEL%/*}}:}}$PATH" ci_bazel_prepare {budget}\x1b[0m', "##[endgroup]", *lines]
    body += [f"##[error]Process completed with exit code {code}."] if closing is None else closing
    return "\ufeff" + "\n".join(f"{iso(index, 7)} {line}" for index, line in enumerate(body))


def job(job_id, attempt, build=None, seconds=0, name="ci", runner="", status="completed"):
    steps = [{"name": "Set up job", "number": 1, "conclusion": "success"}]
    if build:
        steps.append({"name": gate.BUILD, "number": 18, "conclusion": build, "started_at": iso(0),
                      "completed_at": iso(seconds)})
    return {"id": job_id, "run_attempt": attempt, "name": name, "status": status, "runner_name": runner or f"other {job_id}",
            "html_url": f"https://github.com/owner/repository/actions/runs/1/job/{job_id}", "steps": steps}


def this_job(attempt, name="ci"):
    return job(99, attempt, name=name, runner=RUNNER, status="in_progress")


# Job 162467390916: the tests ran out of time with two failures. Bazel's summary, then timeout's line.
TESTS_EXPIRED = step_log(124, "Executed 177 out of 189 tests: 175 tests pass, 2 fail locally, and 12 were skipped.",
                         SUMMARY, TERM)
# Job 161879157748 (pull request #15009): the ci-build-and-test.sh of 28 December printed no line of its own.
OLDER_SCRIPT = step_log(124, "ERROR: build interrupted", "INFO: Elapsed time: 3591.575s, Critical Path: 882.92s",
                        "ERROR: Build did NOT complete successfully", SUMMARY)
# Bazel did not stop on TERM, so timeout sent KILL. ci_bazel_exit ends the step with 124, not timeout's 137.
KILLED_AT_BUDGET = step_log(124, CAUGHT, "", TERM, KILL)
# Job 162446826474: the same before ci_bazel_exit, whose step exited 137 as an out-of-memory kill does.
KILLED_BEFORE_CI_BAZEL_EXIT = step_log(137, CAUGHT, "", TERM, KILL)
# The build ran out of time after the tests failed.
BUILD_EXPIRED_AFTER_FAILED_TESTS = step_log(124, FAILED_TEST, ONE_FAILED, SUMMARY, CAUGHT, TERM, AFTER_TESTS)
# The same before ci_bazel_exit, whose step exited with the tests' 3.
BUILD_EXPIRED_BEFORE_CI_BAZEL_EXIT = step_log(3, FAILED_TEST, ONE_FAILED, SUMMARY, CAUGHT, TERM, AFTER_TESTS)
# The first build failed, then the tests ran out of time, and the recorder could not save their record.
TESTS_EXPIRED_AFTER_FAILED_BUILD = step_log(
    124, "Executed 50 out of 60 tests: 50 tests pass and 10 were skipped.", SUMMARY, TERM,
    "##[error]ci-failed-targets.json could not be written (exit 1)",
    "##[warning]The record of the tests could not be saved before the build.")
# The tests used the whole budget, so the build had no time to start; timeout sent nothing.
NO_TIME_FOR_THE_BUILD = step_log(124, FAILED_TEST, ONE_FAILED, SUMMARY, AFTER_TESTS)
# A full disk after the budget ran out: the recorder's traceback comes after timeout's line.
FULL_DISK_AFTER_BUDGET = step_log(
    124, "Executed 50 out of 60 tests: 50 tests pass and 10 were skipped.", SUMMARY, TERM, "Traceback (most recent call last):",
    '  File "/home/runner/work/legion/legion/.github/scripts/ci-failed-targets.py", line 727, in <module>',
    "OSError: [Errno 28] No space left on device", "##[error]ci-failed-targets.json could not be written (exit 1)",
    "##[warning]The record of the tests could not be saved before the build.")
# Bazel stopped before it closed a test's output, then timeout's lines.
UNCLOSED_OUTPUT_THEN_KILLED = step_log(124, PROGRESS, FRAME_START, "--- FAIL: TestLease (0.01s)", CAUGHT, TERM, KILL)
# A remote failure in a test's own output, which Bazel closed, is the test's text.
REMOTE_IN_A_TEST_S_OUTPUT = step_log(124, PROGRESS, FRAME_START, REMOTE, FRAME_END, SUMMARY, TERM)
# A test printed timeout's line into an output that Bazel did not close; then Bazel lost its remote cache.
TEST_TERM_THEN_REMOTE = step_log(124, PROGRESS, FRAME_START, TERM, "--- FAIL: TestBudget (0.01s)", REMOTE, CAUGHT, TERM)
STEP_TIMED_OUT = step_log(None, "[91,043 / 105,543] checking cached actions", closing=[
    "##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
# GitHub's timed-out line names its action. A line that names another one, just before exit 3, is not GitHub's.
OTHER_ACTION_TIMED_OUT = step_log(3, FAILED_TEST, "Executed 5 out of 5 tests: 4 tests pass and 1 fails locally.", SUMMARY,
                                  closing=["##[error]The action 'Unrelated process' has timed out after 60 minutes.",
                                           "##[error]Process completed with exit code 3."])
# A test's line that reads as the runner's exit line comes just before the runner's own, which is the last.
PRINTED_EXIT_BEFORE_THE_REAL_ONE = step_log(3, FAILED_TEST, "Executed 5 out of 5 tests: 4 tests pass and 1 fails locally.",
                                            SUMMARY, "##[error]Process completed with exit code 124.")
PRINTED_EXIT_BEFORE_A_REAL_124 = step_log(124, PROGRESS, "##[error]Process completed with exit code 3.")
# Job 162498820732: 3,581 s in the step, then exit 3 after all 231 tests ran and one failed.
LONG_TEST_FAILURE = step_log(3, "//:ci_required_test                FAILED in 6.2s",
                             "Executed 231 out of 231 tests: 230 tests pass and 1 fails locally.", SUMMARY)
# An out-of-memory kill of the Bazel client: exit 137, and timeout sent nothing.
OUT_OF_MEMORY = step_log(137, "[12,345 / 40,000] GoCompilePkg packages/x/x.a; 30s linux-sandbox")
# timeout passes on a TERM from outside the budget with the same lines as at its end, then sends KILL after the
# grace. Inside the budget and the grace, ci_bazel_exit keeps timeout's 137.
SIGNAL_FROM_OUTSIDE = step_log(137, CAUGHT, TERM, KILL)
SHORT_FLAKE = step_log(3, FAILED_TEST, "Executed 5 out of 5 tests: 4 tests pass and 1 fails locally.", SUMMARY)
# A failed test whose output holds every line that an earlier version of this gate read.
TEST_OUTPUT = (FRAME_START, "##[error]Process completed with exit code 124.",
               TERM, KILL, "##[error]Bazel build budget expired with no tests judged (budget: 3 s, elapsed: 8 s).",
               "##[error]The action 'Build and test' has timed out after 60 minutes.", FRAME_END)
PRINTED_EVIDENCE = step_log(3, *TEST_OUTPUT, "Executed 1 out of 1 test: 1 fails locally.", SUMMARY)
PRINTED_EVIDENCE_THEN_KILLED = step_log(137, *TEST_OUTPUT, "[12,345 / 40,000] GoLink packages/x/x_test")
# Review round 5 of the earlier version: a test's TERM line in an output that Bazel did not close, in a step as long
# as its budget. That version stopped its re-run.
UNCLOSED_TEST_TERM_AT_BUDGET = step_log(3, PROGRESS, FRAME_START, TERM, "--- FAIL: TestBudget (0.01s)")
# A test's own line of 80 "=" ends the output early, so its next lines read as Bazel's.
FULL_SEPARATOR_THEN_BUDGET_LINES = step_log(3, FRAME_START, FRAME_END, TERM, AFTER_TESTS, FRAME_END, ONE_FAILED, SUMMARY)
# Review round 7: GitHub's timeout after a test's own line of 80 "=" and its TERM line, then Bazel's remote failure.
# GitHub's timeout comes with no budget line of the step's script, so the test's line cannot hide the failure.
TIMED_OUT_AFTER_A_PRINTED_TERM = step_log(None, PROGRESS, FRAME_START, FRAME_END, TERM, FRAME_END, REMOTE, closing=[
    "##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])


def once(log, seconds):
    return [job(1, 1, "failure", seconds), this_job(2)], 2, {1: log}


# name: (jobs, this attempt, step logs by job, whether the gate stops this attempt)
CASES = {
    "exit 124 when the tests ran out of time": (*once(TESTS_EXPIRED, 3591), True),
    "exit 124 from an older ci-build-and-test.sh": (*once(OLDER_SCRIPT, 3592), True),
    "exit 124 after timeout sent KILL": (*once(KILLED_AT_BUDGET, 3595), True),
    "exit 124 when the build ran out of time after failed tests": (*once(BUILD_EXPIRED_AFTER_FAILED_TESTS, 3592), True),
    "exit 124 when the tests ran out of time after a failed build": (*once(TESTS_EXPIRED_AFTER_FAILED_BUILD, 3591), True),
    "exit 124 when the budget left the build no time": (*once(NO_TIME_FOR_THE_BUILD, 3590), True),
    "a full disk after the budget ran out": (*once(FULL_DISK_AFTER_BUDGET, 3591), True),
    "timeout's lines after a test's output that Bazel did not close": (*once(UNCLOSED_OUTPUT_THEN_KILLED, 3595), True),
    "a remote failure in a test's own output": (*once(REMOTE_IN_A_TEST_S_OUTPUT, 3591), True),
    "GitHub's step timeout": (*once(STEP_TIMED_OUT, 3600), True),
    "the runner's exit 124 after a printed exit 3 line": (*once(PRINTED_EXIT_BEFORE_A_REAL_124, 3591), True),
    "an expiry before a stopped re-run": ([job(1, 1, "failure", 3591), job(2, 2, "skipped"), this_job(3)], 3,
                                          {1: TESTS_EXPIRED}, True),
    "a flake after an expiry": ([job(1, 1, "failure", 3591), job(2, 2, "failure", 1192), this_job(3)], 3,
                                {1: TESTS_EXPIRED, 2: SHORT_FLAKE}, False),
    "a part that expired": ([job(1, 1, "failure", 3591, name="package-part (layout)"),
                             job(2, 1, "failure", 3581, name="package-part (web)"),
                             this_job(2, name="package-part (layout)")], 2, {1: TESTS_EXPIRED, 2: LONG_TEST_FAILURE}, True),
    "a test's TERM line, then Bazel's remote failure": (*once(TEST_TERM_THEN_REMOTE, 3591), False),
    "GitHub's step timeout after a test's TERM line, then Bazel's remote failure":
        (*once(TIMED_OUT_AFTER_A_PRINTED_TERM, 3600), False),
    "exit 137 after timeout sent KILL, before ci_bazel_exit": (*once(KILLED_BEFORE_CI_BAZEL_EXIT, 3595), False),
    "exit 3 when the build ran out of time, before ci_bazel_exit": (*once(BUILD_EXPIRED_BEFORE_CI_BAZEL_EXIT, 3592), False),
    "GitHub's step timeout before the budget ran out": (*once(STEP_TIMED_OUT, 3000), False),
    "a 3,581 s failure with exit 3": (*once(LONG_TEST_FAILURE, 3581), False),
    "an out-of-memory exit 137": (*once(OUT_OF_MEMORY, 1900), False),
    "a short flake": (*once(SHORT_FLAKE, 1192), False),
    "TERM and KILL from outside, inside the budget": (*once(SIGNAL_FROM_OUTSIDE, 1200), False),
    "a failed test that printed the evidence": (*once(PRINTED_EVIDENCE, 1200), False),
    "a failed test that printed the evidence, at the budget": (*once(PRINTED_EVIDENCE, 3591), False),
    "a test that printed the evidence, then a memory kill": (*once(PRINTED_EVIDENCE_THEN_KILLED, 1200), False),
    "a test's TERM line in an unclosed output, at the budget": (*once(UNCLOSED_TEST_TERM_AT_BUDGET, 3590), False),
    "budget lines after a test's own line of 80 \"=\", at the budget": (*once(FULL_SEPARATOR_THEN_BUDGET_LINES, 3591), False),
    "another action's timed-out line before exit 3": (*once(OTHER_ACTION_TIMED_OUT, 3595), False),
    "a printed exit 124 line before the runner's exit 3": (*once(PRINTED_EXIT_BEFORE_THE_REAL_ONE, 3591), False),
    "a part beside an expired part": ([job(1, 1, "failure", 3591, name="package-part (layout)"),
                                       job(2, 1, "failure", 3581, name="package-part (web)"),
                                       this_job(2, name="package-part (web)")], 2, {1: TESTS_EXPIRED, 2: LONG_TEST_FAILURE}, False),
    "a re-run after a passed build": ([job(1, 1, "success", 900), this_job(2)], 2, {}, False),
    "no earlier build": ([job(1, 1, "skipped"), this_job(2)], 2, {}, False),
}
STOPS = {name for name, (*_, stop) in CASES.items() if stop}


def read_from(logs):
    def read(job_id, step):
        if step != 18:
            raise AssertionError(f"step {step} is not Build and test")
        return logs[job_id]
    return read


def verdict(name, judge=gate.ending, event="pull_request", workflow="CI"):
    jobs, attempt, logs, _ = CASES[name]
    return gate.decide(jobs, attempt, RUNNER, read_from(logs), judge, event, workflow)


def exits(log):
    return [int(match.group(1)) for match in map(re.compile(r"Process completed with exit code (\d+)\.").search,
                                                   gate.texts(log)) if match]


def rule(test):
    """A judge from a rule that says only whether the step expired."""
    return lambda log, seconds: gate.Ending(True, "a replaced rule") if test(log, seconds) else gate.Ending(False)


def gate_with(**changed):
    """This gate with some of its names changed."""
    def judge(log, seconds):
        with mock.patch.multiple(gate, **changed):
            return gate.ending(log, seconds)
    return judge


def budget_lines_at_the_budget(log, seconds):
    """The earlier version's rule: a step that ran its whole budget and shows timeout's or the budget's line."""
    lines = gate.texts(log)
    return seconds >= 3589 and any(gate.BUDGET_ENDED.fullmatch(line) for line in gate.bazels(lines))


EXPIRY = gate.expiry


def any_closing_124(closing, seconds, budget):
    codes = [int(match.group(1)) for match in map(gate.CLOSED.fullmatch, closing) if match]
    return "an exit 124 line" if 124 in codes else EXPIRY(closing, seconds, budget)


def only_one_closing_124(closing, seconds, budget):
    codes = [int(match.group(1)) for match in map(gate.CLOSED.fullmatch, closing) if match]
    return EXPIRY(closing, seconds, budget) if len(codes) < 2 else None


def last_timed_out(log, seconds):
    """GitHub's timed-out line just before the end, as the second version of this gate read it."""
    if any(gate.TIMED_OUT.fullmatch(line) for line in gate.texts(log)[-2:]):
        return gate.Ending(True, "a timed-out line")
    return gate.ending(log, seconds)


def skip_every_test_output(lines):
    """The lines outside a test's output, closed or not, as the third version of this gate read them."""
    inside = False
    for line in lines:
        if line.startswith(gate.TEST_OUTPUT):
            inside = True
        elif inside:
            inside = not gate.TEST_OUTPUT_END.fullmatch(line)
        else:
            yield line


def infrastructure_anywhere(log, seconds):
    """An infrastructure line anywhere outside a test's output, also after the budget ran out, excuses an expiry."""
    ended = gate.ending(log, seconds)
    if ended.expired and any(map(gate.INFRA_LINE.search, gate.bazels(gate.texts(log)))):
        return gate.Ending(False, "an infrastructure line")
    return ended


def infrastructure_before_the_first_budget_line(log, seconds):
    """An infrastructure line excuses an expiry only before the first line about the budget, a test's or not."""
    ended = gate.ending(log, seconds)
    if ended.expired or not ended.why.startswith("its log shows"):
        return ended
    output = gate.bazels(gate.texts(log))
    end = next((index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)), len(output))
    if any(map(gate.INFRA_LINE.search, output[:end])):
        return ended
    return gate.Ending(True, "no infrastructure line before the first budget line")


def up_to_the_last_budget_line(output, closing):
    """Bazel's lines up to the last budget line, also after GitHub's timeout, as review round 7 found them."""
    ends = [index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)]
    return output[:ends[-1]] if ends else output


TEST_TERM_AT_BUDGET = {"a failed test that printed the evidence, at the budget",
                       "a test's TERM line in an unclosed output, at the budget",
                       "budget lines after a test's own line of 80 \"=\", at the budget"}
OLDER_EXPIRIES = {"exit 137 after timeout sent KILL, before ci_bazel_exit",
                  "exit 3 when the build ran out of time, before ci_bazel_exit"}
PRINTED_TERM_THEN_TIMED_OUT = "GitHub's step timeout after a test's TERM line, then Bazel's remote failure"
# The rules this gate replaces or could drift to, and the cases each gets wrong.
CONTROLS = {
    "re-run every failure (the rule before this gate)": (rule(lambda log, seconds: False), STOPS),
    "stop every failed build": (
        rule(lambda log, seconds: True),
        {name for name, (*_, stop) in CASES.items() if not stop} - {"a re-run after a passed build", "no earlier build"}),
    "a step of 3,500 s or more expired": (
        rule(lambda log, seconds: seconds >= 3500),
        OLDER_EXPIRIES | TEST_TERM_AT_BUDGET | {
            "a test's TERM line, then Bazel's remote failure", "a 3,581 s failure with exit 3", "a part beside an expired part",
            "another action's timed-out line before exit 3", "a printed exit 124 line before the runner's exit 3",
            PRINTED_TERM_THEN_TIMED_OUT}),
    "the step's own exit 124 or 137 is an expiry": (
        rule(lambda log, seconds: exits(log)[-1:] in ([124], [137])),
        {"a test's TERM line, then Bazel's remote failure", "exit 137 after timeout sent KILL, before ci_bazel_exit",
         "an out-of-memory exit 137", "TERM and KILL from outside, inside the budget",
         "a test that printed the evidence, then a memory kill", "GitHub's step timeout"}),
    "an exit 124 line anywhere in the step's closing lines": (
        gate_with(expiry=any_closing_124), {"a printed exit 124 line before the runner's exit 3"}),
    "exactly one exit line in the step's closing lines": (
        gate_with(expiry=only_one_closing_124), {"the runner's exit 124 after a printed exit 3 line"}),
    "timeout's or the budget's line at the budget (review round 5's version)": (
        rule(budget_lines_at_the_budget),
        OLDER_EXPIRIES | TEST_TERM_AT_BUDGET - {"a failed test that printed the evidence, at the budget"} | {
            "a test's TERM line, then Bazel's remote failure", "exit 124 from an older ci-build-and-test.sh",
            "GitHub's step timeout", "the runner's exit 124 after a printed exit 3 line", PRINTED_TERM_THEN_TIMED_OUT}),
    "GitHub's step timeout whatever the step's duration": (
        lambda log, seconds: gate.ending(log, 10 ** 6), {"GitHub's step timeout before the budget ran out"}),
    "a timed-out line just before the end": (
        last_timed_out, {"another action's timed-out line before exit 3", "GitHub's step timeout before the budget ran out",
                         PRINTED_TERM_THEN_TIMED_OUT}),
    "a test's output read as Bazel's": (gate_with(bazels=list), {"a remote failure in a test's own output"}),
    "no line of a test's output, closed or not": (
        gate_with(bazels=lambda lines: list(skip_every_test_output(lines))),
        {"a test's TERM line, then Bazel's remote failure"}),
    "an infrastructure line after the budget ran out": (infrastructure_anywhere, {"a full disk after the budget ran out"}),
    "an infrastructure line only before the first budget line": (
        infrastructure_before_the_first_budget_line,
        {"a test's TERM line, then Bazel's remote failure", PRINTED_TERM_THEN_TIMED_OUT}),
    "the last budget line bounds the lines read after GitHub's timeout too": (
        gate_with(before_the_stop=up_to_the_last_budget_line), {PRINTED_TERM_THEN_TIMED_OUT}),
}


class DecisionTest(unittest.TestCase):
    def test_each_case_gets_its_verdict(self):
        for name, (*_, stop) in CASES.items():
            with self.subTest(name):
                given = verdict(name)
                self.assertEqual(given.stop, stop, given.message)
                self.assertEqual(given.message.startswith("::error title=Expired build not repeated::"), stop, given.message)

    def test_the_stop_names_the_expired_job_how_it_ended_and_what_to_do_for_its_event(self):
        for event, workflow, then in (
                ("pull_request", "CI", "Then push, or close and reopen the pull request, for a new run."),
                ("pull_request", "Full CI", "Then start a new Full CI run for it."),
                ("push", "Main cache", "The next push starts a new run.")):
            with self.subTest(workflow):
                message = verdict("exit 124 after timeout sent KILL", event=event, workflow=workflow).message
                self.assertIn('"Build and test" ended at 3595 s with exit 124, which the step\'s script gives only after '
                              "its build budget ran out (https://github.com/owner/repository/actions/runs/1/job/1).", message)
                self.assertIn(then, message)
        message = verdict("GitHub's step timeout").message
        self.assertIn("ended at 3600 s with GitHub's timeout for the step, at the end of its 3590 s budget (", message)

    def test_what_cannot_be_read_or_judged_lets_the_re_run_build_and_says_unknown(self):
        jobs, attempt, logs, _ = CASES["exit 124 when the tests ran out of time"]
        numberless = [job(1, 1, "failure", 3591), this_job(2)]
        del numberless[0]["steps"][1]["number"]
        for name, given_jobs, runner, read in (
                ("this job is not on the list", jobs, "another runner", read_from(logs)),
                ("the log cannot be read", jobs, RUNNER, read_from({})),
                ("the log has no closing line", jobs, RUNNER, read_from({1: step_log(None, "[1 / 2] Compiling", closing=[])})),
                ("the log is empty", jobs, RUNNER, read_from({1: ""})),
                ("the step has no number", numberless, RUNNER, read_from(logs))):
            with self.subTest(name):
                given = gate.decide(given_jobs, attempt, runner, read)
                self.assertFalse(given.stop)
                self.assertTrue(given.message.startswith("::warning::UNKNOWN: "), given.message)

    def test_a_step_without_its_times_is_still_judged_by_its_exit(self):
        timeless = [job(1, 1, "failure", 3591), this_job(2)]
        timeless[0]["steps"][1]["completed_at"] = None
        given = gate.decide(timeless, 2, RUNNER, read_from({1: TESTS_EXPIRED}))
        self.assertTrue(given.stop, given.message)
        self.assertIn('"Build and test" ended with exit 124, which', given.message)
        # GitHub's timeout counts only after the whole budget, so without the time the re-run builds.
        given = gate.decide(timeless, 2, RUNNER, read_from({1: STEP_TIMED_OUT}))
        self.assertFalse(given.stop, given.message)


class ControlTest(unittest.TestCase):
    def test_each_replaced_rule_gets_its_cases_wrong(self):
        for rule_name, (judge, cases) in CONTROLS.items():
            with self.subTest(rule_name):
                wrong = {name for name, (*_, stop) in CASES.items() if verdict(name, judge).stop != stop}
                self.assertEqual(wrong, cases)

    def test_every_case_is_one_that_some_replaced_rule_gets_wrong_or_that_ends_with_no_build(self):
        caught = set().union(*(cases for _, cases in CONTROLS.values()))
        self.assertEqual(set(CASES) - caught, {"a re-run after a passed build", "no earlier build"})


# Each kind of failure outside the build, as Bazel's own lines show it.
INFRASTRUCTURE = {
    "the remote cache is unavailable": REMOTE,
    "the remote cache is unavailable, with --color=yes": "\x1b[35mWARNING: \x1b[0mRemote Cache: UNAVAILABLE: io exception",
    "remote execution cannot be reached":
        "ERROR: Failed to query remote execution capabilities: UNAVAILABLE: Connection refused",
    "the service's token ran out": "ERROR: /home/runner/work/legion/legion/BUILD.bazel:12:1: GoCompilePkg x.a failed: "
                                   "UNAUTHENTICATED: the token expired",
    "Bazel retried after a remote cache error": "WARNING: Found transient remote cache error, retrying the build...",
    "the remote cache lost inputs": "ERROR: x.a: Failed to fetch blobs because they do not exist remotely.",
    "Bazel's server died": "Server terminated abruptly (error code: 14, error message: 'Socket closed')",
    "the disk is full": "ERROR: BUILD.bazel:3:1: Linking x failed: No space left on device",
}
SHUTDOWN = ("##[error]The runner has received a shutdown signal. This can happen when the runner service is stopped, "
            "or a manually started runner is canceled.")


class InfrastructureTest(unittest.TestCase):
    """An expiry that may have come from a failure outside the build builds again. Each control stops."""

    def assert_builds(self, log, seconds, why):
        ended = gate.ending(log, seconds)
        self.assertEqual(ended, gate.Ending(False, ended.why))
        self.assertIn(why, ended.why)

    def test_each_failure_line_before_the_budget_ran_out_lets_the_re_run_build(self):
        control = step_log(124, PROGRESS, SUMMARY, TERM)
        self.assertTrue(gate.ending(control, 3591).expired)
        for kind, line in INFRASTRUCTURE.items():
            with self.subTest(kind):
                self.assert_builds(step_log(124, PROGRESS, line, SUMMARY, TERM), 3591, re.sub(r"\x1b\[[0-9;]*m", "", line))
                self.assert_builds(step_log(124, PROGRESS, line, SUMMARY, AFTER_TESTS), 3591, "outside the build")
                self.assert_builds(step_log(None, PROGRESS, line, closing=[
                    "##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED]), 3600, "outside")

    def test_a_failure_line_in_a_test_s_output_or_after_the_budget_does_not(self):
        for kind, line in INFRASTRUCTURE.items():
            for where, log in (("in a test's output", step_log(124, FRAME_START, line, FRAME_END, SUMMARY, TERM)),
                               ("after a test's own line of 70 \"=\"",
                                step_log(124, FRAME_START, "=" * 70, line, FRAME_END, SUMMARY, TERM)),
                               ("after timeout's line", step_log(124, PROGRESS, SUMMARY, TERM, line)),
                               ("after the budget line", step_log(124, PROGRESS, SUMMARY, TERM, AFTER_TESTS, line))):
                with self.subTest(f"{kind} {where}"):
                    self.assertTrue(gate.ending(log, 3591).expired)

    def test_a_local_error_that_names_a_status_word_is_not_a_remote_failure(self):
        local = "ERROR: /home/runner/work/legion/legion/BUILD.bazel:9:1: //:PERMISSION_DENIED: missing input file '//:absent.txt'"
        self.assertTrue(gate.ending(step_log(124, PROGRESS, local, SUMMARY, TERM), 3591).expired)
        remote = "ERROR: /home/runner/work/legion/legion/BUILD.bazel:9:1: GoCompilePkg x.a failed: PERMISSION_DENIED: no access"
        self.assert_builds(step_log(124, PROGRESS, remote, SUMMARY, TERM), 3591, remote)

    def test_a_runner_shutting_down_lets_the_re_run_build(self):
        self.assert_builds(step_log(124, PROGRESS, SHUTDOWN, SUMMARY, TERM), 3591, "shutting down")
        self.assertTrue(gate.ending(step_log(124, PROGRESS, SUMMARY, TERM), 3591).expired)

    def test_the_re_run_says_why_it_builds(self):
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        log = step_log(124, PROGRESS, REMOTE, SUMMARY, TERM)
        given = gate.decide(jobs, attempt, RUNNER, read_from({1: log}))
        self.assertEqual(given, gate.Verdict(False, 'Attempt 1 of ci ran out of time in "Build and test" at 3591 s, but its '
                                                    f'log shows a failure outside the build: "{REMOTE}", so the time may '
                                                    'have gone to that failure. This re-run builds as usual.'))


def as_github_logs(line):
    """GitHub shows a workflow command's message, not the command."""
    for level in ("error", "warning"):
        if line.startswith(f"::{level}"):
            return f"##[{level}]" + line.split("::", 2)[2]
    return line


class EvidenceTest(harness.LocalBuildStep):
    """ci.yaml's own "Build and test" and ci-build-and-test.sh, with a stand-in Bazel, read back as GitHub logs it.

    A short deadline runs out for real, and timeout prints its own lines. A stand-in exit of 124 is what
    ci-build-and-test.sh reads as an expiry without the wait. The TERM-ignoring client gets 6 s, so that a
    loaded machine still sets its trap before timeout sends TERM.
    """

    def build(self, name, deadline, **given):
        began = time.monotonic()
        runner, ran = self.build_and_test(name, deadline=deadline, **given)
        seconds = round(time.monotonic() - began)
        lines = [as_github_logs(line) for line in (*ran.stdout.splitlines(), *ran.stderr.splitlines())]
        log = step_log(ran.returncode, *lines, budget=deadline)
        return ran, seconds, log

    def builds(self, cases):
        with concurrent.futures.ThreadPoolExecutor(4) as pool:
            done = {name: pool.submit(self.build, name, deadline, **given) for name, deadline, given in cases}
            return {name: future.result() for name, future in done.items()}

    def test_every_expiry_ends_the_step_with_124_and_stops_the_re_run(self):
        no_time = '[[ ${ci_bazel_phase:-$1} != build ]] || ci_bazel_deadline=$SECONDS; '
        ran = self.builds((
            ("the first build stops on TERM", 3, dict(BAZEL_EXIT_test_build="stops-on-term")),
            ("the first build ignores TERM", 6, dict(BAZEL_EXIT_test_build="ignores-term")),
            ("the tests stop on the stand-in's 124", 3590, dict(BAZEL_EXIT_test="124")),
            ("the build after failed tests", 3, dict(BAZEL_EXIT_test="3", BAZEL_EXIT_build="stops-on-term")),
            ("the tests after a failed first build", 3, dict(BAZEL_EXIT_test_build="1", BAZEL_EXIT_test="stops-on-term")),
            ("no time left for the build after failed tests", 3590, dict(before=no_time, BAZEL_EXIT_test="3")),
        ))
        for name, (step, seconds, log) in ran.items():
            with self.subTest(name):
                self.assertEqual(step.returncode, 124, step.stderr)
                self.assertTrue(gate.ending(log, seconds).expired, step.stderr)
        self.assertNotIn("timeout: sending signal", ran["no time left for the build after failed tests"][0].stderr)

    def test_a_full_disk_before_the_budget_ran_out_ends_with_124_and_lets_the_re_run_build(self):
        ran, seconds, log = self.build("the build after failed tests, on a full disk", 3590, BAZEL_EXIT_test="3",
                                       BAZEL_EXIT_build="124", BAZEL_FULL_DISK="test build")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertIn("No space left on device", ran.stderr)
        # The reason quotes the first 200 characters of the line, which a long path can fill.
        ended = gate.ending(log, seconds)
        self.assertEqual(ended, gate.Ending(False, ended.why))
        self.assertTrue(ended.why.startswith("its log shows a failure outside the build: "), ended.why)

    def test_a_full_disk_for_the_recorder_after_the_tests_ran_out_of_time_is_still_an_expiry(self):
        # The recorder runs after the tests and before the build, which does not start after an expiry.
        full = 'mkdir -p "$BEP_DIR" && ln -sfn /dev/full "$BEP_DIR/ci-failed-targets.part"; '
        ran, seconds, log = self.build("a full disk", 6, before=full, BAZEL_EXIT_test_build="1",
                                       BAZEL_EXIT_test="stops-on-term")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertIn("No space left on device", ran.stderr)
        self.assertTrue(gate.ending(log, seconds).expired, ran.stderr)

    def test_an_earlier_failure_outside_the_build_keeps_its_exit_and_lets_the_re_run_build(self):
        # Bazel's codes for a failure outside the build, and three that are not. The tests then end on the stand-in's
        # 124, so no case waits for the budget.
        codes = {32: True, 33: True, 34: True, 36: True, 37: True, 38: True, 39: True, 45: True,
                 1: False, 35: False, 44: False}
        ran = self.builds((f"the first build exits {code}", 3590, dict(BAZEL_EXIT_test_build=str(code), BAZEL_EXIT_test="124"))
                          for code in codes)
        for code, outside in codes.items():
            with self.subTest(code=code):
                step, seconds, log = ran[f"the first build exits {code}"]
                self.assertEqual(step.returncode, code if outside else 124, step.stderr)
                self.assertEqual(gate.ending(log, seconds).expired, not outside)

    def test_tests_that_the_budget_gave_no_time_print_the_budget_line_after_bazel_s(self):
        # The first build printed timeout's line as an action's output, then lost its remote cache, and used the budget.
        printer = self.temp / "remote"
        printer.mkdir()
        (printer / "bazel").write_text(
            "#!/usr/bin/env bash\n"
            f"if [[ ${{ci_bazel_phase:-$1}} == test-build ]]; then printf '%s\\n' {TERM!r} {REMOTE!r} >&2; fi\n"
            f'exec {self.temp}/bin/bazel "$@"\n')
        (printer / "bazel").chmod(0o755)
        no_time = '[[ ${ci_bazel_phase:-$1} != test ]] || ci_bazel_deadline=$SECONDS; '
        ran, seconds, log = self.build("no time for the tests", 3590, before=no_time,
                                       PATH=f"{printer}:{self.environment['PATH']}")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertIn("::error::Bazel build budget expired with no tests judged", ran.stderr)
        self.assertEqual(gate.ending(log, seconds), gate.Ending(False, f'its log shows a failure outside the build: "{REMOTE}"'))

    def test_a_kill_or_a_test_failure_inside_the_budget_is_not_an_expiry(self):
        ran = self.builds((("a killed client", 3590, dict(BAZEL_EXIT_test_build="137")),
                           ("failed tests", 3590, dict(BAZEL_EXIT_test="3"))))
        for name, code in (("a killed client", 137), ("failed tests", 3)):
            with self.subTest(name):
                step, seconds, log = ran[name]
                self.assertEqual(step.returncode, code, step.stderr)
                self.assertFalse(gate.ending(log, seconds).expired)

    def test_a_test_that_prints_the_budget_s_lines_fails_as_itself(self):
        printer = self.temp / "printer"
        printer.mkdir()
        lines = [TERM, KILL, "::error::Bazel build budget expired with no tests judged (budget: 3 s, elapsed: 8 s).",
                 "##[error]The action 'Build and test' has timed out after 60 minutes.",
                 "##[error]Process completed with exit code 124."]
        (printer / "bazel").write_text(
            "#!/usr/bin/env bash\n"
            f"if [[ ${{ci_bazel_phase:-$1}} == test ]]; then printf '%s\\n' {' '.join(map(repr, lines))} >&2; fi\n"
            f'exec {self.temp}/bin/bazel "$@"\n')
        (printer / "bazel").chmod(0o755)
        ran, _, log = self.build("printed budget lines", 3590, BAZEL_EXIT_test="3", PATH=f"{printer}:{self.environment['PATH']}")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertIn(lines[-1], gate.texts(log))
        for seconds in (30, 3590, 3600):
            with self.subTest(seconds=seconds):
                self.assertFalse(gate.ending(log, seconds).expired)

    def test_a_signal_from_outside_keeps_137_until_the_budget_and_grace_have_passed(self):
        # The client ignores TERM and at TERM_AT sends it to its parent, timeout, which passes it on and sends KILL
        # after the grace. Just before the budget, that KILL comes after the budget, as at a real expiry's TERM.
        outside = self.temp / "outside"
        outside.mkdir()
        (outside / "bazel").write_text(
            "#!/usr/bin/env bash\n"
            "if [[ ${ci_bazel_phase:-$1} == test-build ]]; then\n"
            "  trap '' TERM\n"
            "  sleep \"$(python3 -c 'import os, time; print(max(0, float(os.environ[\"TERM_AT\"]) - time.time()))')\"\n"
            "  kill -TERM \"$PPID\"\n"
            "  exec sleep 30\n"
            "fi\n"
            f'exec {self.temp}/bin/bazel "$@"\n')
        (outside / "bazel").chmod(0o755)
        for name, budget, before in (("at once", 60, 60), ("3 s before the budget", 10, 3)):
            with self.subTest(name):
                term_at = time.time() + budget - before
                ran, seconds, log = self.build(f"outside {budget}", budget, TERM_AT=str(term_at),
                                               PATH=f"{outside}:{self.environment['PATH']}")
                self.assertEqual(ran.returncode, 137, ran.stderr)
                self.assertIn(TERM, ran.stderr)
                self.assertIn(KILL, ran.stderr)
                self.assertNotIn("budget expired", ran.stderr)
                for judged in (seconds, budget + 10):
                    self.assertFalse(gate.ending(log, judged).expired, ran.stderr)


class LocalGitHub(http.server.ThreadingHTTPServer):
    """The jobs route and the step log route, which redirects to storage as GitHub's does."""

    def __init__(self, jobs, logs, link=""):
        self.jobs, self.logs, self.link, self.seen = jobs, logs, link, []
        super().__init__(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server_address[1]}"
        threading.Thread(target=self.serve_forever, daemon=True).start()


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):  # noqa: N802 - the name http.server calls
        self.server.seen.append((self.path, self.headers.get("Authorization")))
        parts = self.path.split("/")
        if self.path == "/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100":
            self.answer(200, json.dumps({"jobs": self.server.jobs}).encode(), Link=self.server.link)
        elif self.path.endswith("/steps/18/logs"):
            self.answer(302, b"", Location=f"{self.server.url}/storage/{parts[-4]}")
        elif parts[1] == "storage" and int(parts[2]) in self.server.logs:
            self.answer(200, self.server.logs[int(parts[2])].encode())
        else:
            self.answer(404, b"{}")

    def answer(self, status, body, **headers):
        self.send_response(status)
        for key, value in headers.items():
            self.send_header(key, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


class ActionTest(unittest.TestCase):
    """The action's step, run as GitHub runs a composite action's bash step, against a local API."""

    @classmethod
    def setUpClass(cls):
        action = yaml.safe_load(ACTION.read_text())
        cls.using = action["runs"]["using"]
        cls.step, = action["runs"]["steps"]
        cls.elsewhere = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))

    def serve(self, name, link=""):
        jobs, attempt, logs, _ = CASES[name]
        server = LocalGitHub(jobs, logs, link)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return server, attempt

    def run_step(self, url, attempt):
        environment = dict(os.environ, GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", RUNNER_NAME=RUNNER, GH_TOKEN="token",
                           GITHUB_EVENT_NAME="pull_request", GITHUB_WORKFLOW="CI", GITHUB_RUN_ATTEMPT=str(attempt),
                           GITHUB_API_URL=url, GITHUB_ACTION_PATH=str(ACTION.parent))
        # The step does not depend on its working directory, which is the job's workspace.
        return subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", self.step["run"]], cwd=self.elsewhere,
                              env=environment, capture_output=True, text=True, timeout=120)

    def test_the_action_runs_one_bash_step_with_the_job_s_token(self):
        self.assertEqual(self.using, "composite")
        self.assertEqual(self.step["shell"], "bash")
        self.assertEqual(self.step["env"], {"GH_TOKEN": "${{ github.token }}"})

    def test_an_expiry_stops_the_re_run_and_a_flake_builds(self):
        for name, code in (("exit 124 when the build ran out of time after failed tests", 1), ("a short flake", 0)):
            with self.subTest(name):
                server, attempt = self.serve(name)
                ran = self.run_step(server.url, attempt)
                self.assertEqual(ran.returncode, code, ran.stdout + ran.stderr)
                self.assertEqual(ran.stdout.startswith("::error title=Expired build not repeated::"), code == 1, ran.stdout)
                self.assertEqual([path for path, _ in server.seen],
                                 ["/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100",
                                  "/repos/o/r/actions/jobs/1/steps/18/logs", "/storage/1"])
                self.assertEqual([token for _, token in server.seen], ["Bearer token", "Bearer token", None])

    def test_a_first_attempt_passes_without_a_read(self):
        server, _ = self.serve("exit 124 when the tests ran out of time")
        ran = self.run_step(server.url, 1)
        self.assertEqual((ran.returncode, ran.stderr, server.seen), (0, "", []))
        self.assertIn("first attempt", ran.stdout)

    def test_a_re_run_that_cannot_read_github_builds_and_says_unknown(self):
        ran = self.run_step("http://127.0.0.1:9", 2)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertTrue(ran.stdout.startswith("::warning::UNKNOWN: the jobs of run 1 could not be read"), ran.stdout)

    def test_a_next_page_on_another_host_gets_no_request_and_no_token(self):
        server, attempt = self.serve("exit 124 when the tests ran out of time")
        server.link = f'<http://localhost:{server.server_address[1]}/foreign>; rel="next"'
        ran = self.run_step(server.url, attempt)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertTrue(ran.stdout.startswith("::warning::UNKNOWN: the jobs of run 1 could not be read"), ran.stdout)
        self.assertEqual([path for path, _ in server.seen], ["/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100"])

    def test_a_slow_github_lets_the_re_run_build_by_the_deadline(self):
        printed, began = io.StringIO(), time.monotonic()
        env = dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="2", RUNNER_NAME=RUNNER)
        with contextlib.redirect_stdout(printed):
            code = gate.main(env, lambda path: time.sleep(30), deadline=1)
        self.assertEqual(code, 0)
        self.assertLess(time.monotonic() - began, 10)
        self.assertTrue(printed.getvalue().startswith("::warning::UNKNOWN: "), printed.getvalue())


class ReaderTest(unittest.TestCase):
    def test_the_jobs_of_every_attempt_are_read_page_by_page(self):
        pages = {"/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100":
                 (b'{"jobs": [{"id": 1}]}', '<https://api.github.com/x?page=2>; rel="next", <https://api.github.com/x?page=3>; rel="last"'),
                 "https://api.github.com/x?page=2": (b'{"jobs": [{"id": 2}]}', "")}
        self.assertEqual([1, 2], [found["id"] for found in gate.run_jobs(pages.__getitem__, "o/r", "1")])


if __name__ == "__main__":
    unittest.main()
