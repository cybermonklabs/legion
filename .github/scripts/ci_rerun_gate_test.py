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
import sys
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
# Bazel 8.9.0's client (src/main/cpp/startup_options.cc) prints this with perror, so with no prefix, when it cannot
# write its logging file before a command.
JAVALOG = ("Couldn't write logging file /home/runner/.cache/bazel/_bazel_runner/0123abcd/javalog.properties: "
           "No space left on device")
# Review round 12: a build action's bash error, which Bazel 8.9.0 prints below the action's failure with no prefix.
GENRULE_FAILED = ("ERROR: /home/runner/work/legion/legion/bazel/go/BUILD.bazel:31:8: Executing genrule "
                  "//bazel/go:worker_workspace_drops failed: (Exit 1): bash failed: error executing Genrule command")
GENRULE_WRITE_ERROR = "bazel/go/worker-workspace-drops.sh: line 51: printf: write error: No space left on device"
# Review round 16: Bazel 8.9.0 prints its retry after a remote cache error with no prefix (BlazeCommandDispatcher.java),
# and reports two more remote cache failures (AbstractSpawnStrategy.java, RemoteSpawnRunner.java).
RETRY = "Found transient remote cache error, retrying the build..."
BLOBS_FAILED = ("ERROR: /home/runner/work/legion/legion/BUILD.bazel:12:1: GoCompilePkg x.a failed: Failed to fetch blobs "
                "because of a remote cache error.")
SERVER_LOGS = "WARNING: Failed downloading server logs from the remote cache."
# Review round 16: this step's own lines that report a failure outside Bazel's build (ci.yaml, ci-build-and-test.sh,
# build-service.sh), and the disk-floor watcher's line after it killed Bazel (ci-disk-floor.py).
NO_SELECTION = "##[warning]No complete selection of affected targets for this head; test every target."
NOT_PUBLISHED = "##[error]build-service.sh could not publish every event file. The rest stay private."
NOT_RECORDED = "##[warning]The record of the tests could not be saved before the build."
NOT_WRITTEN = "##[error]ci-failed-targets.json could not be written (exit 1)"
DISK_FLOOR_KILLED = "ci-disk-floor: Bazel test still ran 5 s after SIGTERM, so it and its children were killed."
# Review round 16: the runner's own warning when its disk is low (actions/runner JobExtension.cs), from its own thread,
# and its error when the machine shuts down (JobRunner.cs).
RUNNER_LOW_DISK = ("##[warning]You are running out of disk space. The runner will stop working when the machine runs out "
                   "of disk space. Free space left: 87 MB")
OS_SHUTDOWN = "##[error]Operating system is shutting down for computer 'GitHub-Actions-1003642173'"
# ci-disk-floor.py's annotation when it stops Bazel, as GitHub logs it.
DISK_FLOOR = ("##[error]Bazel test was stopped because / had 1.9 GiB and 2,000,000 of 8,000,000 inodes free, under the "
              "floor of 2.0 GiB or 5% of inodes. A full disk stops the GitHub runner itself, which ends the job with no "
              "failed step and no log.")
# Bazel 8.9.0 warns on each URL that a download failed on (HttpConnector.java). A 5xx is the server's failure.
DOWNLOAD_503 = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.2.21/bun-linux-x64.zip "
                "failed: class java.io.IOException GET returned 503 Service Unavailable")
# Real expiry logs show these on every run: a mirror file that is not there, and a URL that is not there.
DOWNLOAD_MISSES = (
    "WARNING: Download from file:/nonexistent/jq-5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 failed: "
    "class java.io.FileNotFoundException /nonexistent/jq-5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 "
    "(No such file or directory)",
    "WARNING: Download from https://mirror.bazel.build/example/archive.tar.gz failed: class java.io.FileNotFoundException "
    "GET returned 404 Not Found")
# Review round 13: Bazel 8.9.0 retries a 408 or a 429 and warns when it runs out of attempts (HttpConnector.java),
# and warns on a socket timeout or a refused connection the same way. None of them is the build's.
DOWNLOAD_429 = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/bun-linux-x64.zip "
                "failed: class java.io.IOException GET returned 429 Too Many Requests")
DOWNLOAD_408 = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/bun-linux-x64.zip "
                "failed: class java.io.IOException GET returned 408 Request Timeout")
DOWNLOAD_READ_TIMED_OUT = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/"
                           "bun-linux-x64.zip failed: class java.io.IOException Read timed out")
DOWNLOAD_REFUSED = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/"
                    "bun-linux-x64.zip failed: class java.net.ConnectException Connection refused")
# Review round 14: three more of Bazel 8.9.0's download warnings. It retries a 403 (HttpConnector.java), retries a body
# shorter than its length (ContentLengthMismatchException), and gives up when a server ignores its resume request
# (RetryingInputStream.java). So every download warning counts but a missing mirror file and a 404.
DOWNLOAD_403 = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/bun-linux-x64.zip "
                "failed: class java.io.IOException GET returned 403 Forbidden")
DOWNLOAD_TRUNCATED = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/bun-linux-x64.zip "
                      "failed: class com.google.devtools.build.lib.bazel.repository.downloader."
                      "ContentLengthMismatchException Bytes read 102769 but wanted 102770")
DOWNLOAD_NO_RESUME = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/bun-linux-x64.zip "
                      "failed: class java.io.IOException Tried to reconnect at offset 1 but server didn't support it")
# Review round 15: Bazel 8.9.0 opens a file: URL through Java (HttpConnector.java), so a mirror file that the runner had
# no free file descriptor to open fails with the class of one that is not there, in other words. A 503's reason can name
# a 404, and a file: URL can name a host. So only the exact words of the two misses do not count.
DOWNLOAD_NO_DESCRIPTOR = (
    "WARNING: Download from file:/nonexistent/bun-10702245766b225e70bbf6235fd6b47214fd94b4760d00ffaed8ab0df57ac235 failed: "
    "class java.io.FileNotFoundException /nonexistent/bun-10702245766b225e70bbf6235fd6b47214fd94b4760d00ffaed8ab0df57ac235 "
    "(Too many open files)")
DOWNLOAD_503_NAMING_404 = ("WARNING: Download from https://github.com/oven-sh/bun/releases/download/bun-v1.4.4/"
                           "bun-linux-x64.zip failed: class java.io.IOException GET returned 503 upstream returned 404")
DOWNLOAD_FILE_HOST_REFUSED = ("WARNING: Download from file://127.0.0.1/bun-linux-x64.zip failed: "
                              "class java.net.ConnectException Connection refused (connect failed)")
# Review round 13: Go's compiler on a full disk, in the kernel's lowercase words, which rules_go passes on.
GO_NO_SPACE = "can't create bazel-out/bin/daemon.a: open bazel-out/bin/daemon.a: no space left on device"
TIMED_OUT_LINES = ["##[error]The action 'Build and test' has timed out after 60 minutes.",
                   "##[error]The operation was canceled."]


def iso(seconds, digits=0):
    when = START + timedelta(seconds=seconds)
    fraction = f".{when.microsecond:06d}0" if digits else ""
    return f"{when:%Y-%m-%dT%H:%M:%S}{fraction}Z"


def step_log(code, *lines, closing=None, budget=3590, script=()):
    """A step's own log as GitHub serves it: its header with the step's script, its output, then the closing line."""
    body = ["##[group]Run set -euo pipefail", "\x1b[36;1mset -euo pipefail\x1b[0m",
            *(f"\x1b[36;1m{line}\x1b[0m" for line in script),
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


def unfinished(job_id, attempt, started=True):
    """A job that a cancel ended while "Build and test" ran, or before it started, as GitHub keeps it: no conclusion."""
    stopped = job(job_id, attempt, "failure")
    stopped["steps"][1].update(status="in_progress" if started else "pending", conclusion=None, completed_at=None,
                               started_at=iso(0) if started else None)
    return stopped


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
FULL_DISK_LINES = (
    "Executed 50 out of 60 tests: 50 tests pass and 10 were skipped.", SUMMARY, TERM, "Traceback (most recent call last):",
    '  File "/home/runner/work/legion/legion/.github/scripts/ci-failed-targets.py", line 727, in <module>',
    "OSError: [Errno 28] No space left on device", "##[error]ci-failed-targets.json could not be written (exit 1)",
    "##[warning]The record of the tests could not be saved before the build.")
FULL_DISK_AFTER_BUDGET = step_log(124, *FULL_DISK_LINES)
# Review round 8: the same, then GitHub's timeout stopped the step while the recorder ran. After GitHub's timeout every
# line counts, so the recorder's error lets the re-run build (a known limit since review round 12).
FULL_DISK_AFTER_BUDGET_THEN_TIMED_OUT = step_log(None, *FULL_DISK_LINES, closing=[
    "##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
# Bazel stopped before it closed a test's output, then timeout's lines.
UNCLOSED_OUTPUT_THEN_KILLED = step_log(124, PROGRESS, FRAME_START, "--- FAIL: TestLease (0.01s)", CAUGHT, TERM, KILL)
# Bazel's remote warning among a failed test's output lines: GitHub reads Bazel's stdout, where the test's output is,
# apart from its stderr, so the warning can land inside the frame (review round 12). A test's own line counts too.
REMOTE_IN_A_TEST_S_OUTPUT = step_log(124, PROGRESS, FRAME_START, REMOTE, FRAME_END, SUMMARY, TERM)
# A test printed timeout's line into an output that Bazel did not close; then Bazel lost its remote cache.
TEST_TERM_THEN_REMOTE = step_log(124, PROGRESS, FRAME_START, TERM, "--- FAIL: TestBudget (0.01s)", REMOTE, CAUGHT, TERM)
STEP_TIMED_OUT = step_log(None, "[91,043 / 105,543] checking cached actions", closing=[
    "##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
# GitHub's timed-out line names its action. A line that names another one, just before exit 3, is not GitHub's.
OTHER_ACTION_TIMED_OUT = step_log(3, FAILED_TEST, "Executed 5 out of 5 tests: 4 tests pass and 1 fails locally.", SUMMARY,
                                  closing=["##[error]The action 'Unrelated process' has timed out after 60 minutes.",
                                           "##[error]Process completed with exit code 3."])
OTHER_ACTION_TIMED_OUT_WITHOUT_EXIT = step_log(None, "[91,043 / 105,543] checking cached actions", closing=[
    "##[error]The action 'Unrelated process' has timed out after 60 minutes.", CANCELED])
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
# Review round 11: the same with Bazel's client error, which has no prefix, after the test's TERM line.
TIMED_OUT_AFTER_A_PRINTED_TERM_THEN_JAVALOG = step_log(None, PROGRESS, FRAME_START, FRAME_END, TERM, FRAME_END, JAVALOG,
                                                       closing=["##[error]The action 'Build and test' has timed out "
                                                                "after 60 minutes.", CANCELED])
# Bash's write errors on a full disk after timeout's line, then GitHub's timeout: after GitHub's timeout every line
# counts, so the step's own errors let the re-run build.
SHELL_ERRORS_AFTER_BUDGET_THEN_TIMED_OUT = step_log(
    None, PROGRESS, TERM, CAUGHT,
    "/home/runner/work/_temp/0a1b2c3d.sh: line 830: /home/runner/work/_temp/state/test.exit: No space left on device",
    "bash: line 1: printf: write error: No space left on device",
    closing=["##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
# Review round 12: GitHub's timeout after a test's TERM line, then a build action's bash error on a full disk.
TIMED_OUT_AFTER_A_PRINTED_TERM_THEN_GENRULE = step_log(
    None, PROGRESS, FRAME_START, FRAME_END, TERM, FRAME_END, GENRULE_FAILED, GENRULE_WRITE_ERROR,
    closing=["##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
# Review round 12: the disk-floor watcher stopped Bazel, and the budget ended while Bazel was still stopping.
DISK_FLOOR_THEN_EXPIRED = step_log(124, PROGRESS, DISK_FLOOR, TERM, KILL)
DOWNLOAD_503_THEN_EXPIRED = step_log(124, DOWNLOAD_503, PROGRESS, SUMMARY, TERM)
DOWNLOAD_MISSES_THEN_EXPIRED = step_log(124, *DOWNLOAD_MISSES, PROGRESS, SUMMARY, TERM)
DOWNLOAD_429_THEN_EXPIRED = step_log(124, DOWNLOAD_429, PROGRESS, SUMMARY, TERM)
DOWNLOAD_403_THEN_EXPIRED = step_log(124, DOWNLOAD_403, PROGRESS, SUMMARY, TERM)
DOWNLOAD_NO_DESCRIPTOR_THEN_EXPIRED = step_log(124, DOWNLOAD_NO_DESCRIPTOR, PROGRESS, SUMMARY, TERM)
GO_NO_SPACE_THEN_EXPIRED = step_log(124, PROGRESS, GO_NO_SPACE, TERM)
# Review round 13: the runner logs an action's printed exit line as its own, then GitHub's timeout and cancel follow.
# Only the last line of the log is the step's exit, so this is GitHub's timeout, and every line counts.
PRINTED_EXIT_124_THEN_TIMED_OUT = step_log(None, TERM, REMOTE, closing=[
    "##[error]Process completed with exit code 124.", *TIMED_OUT_LINES])
PRINTED_EXIT_3_THEN_TIMED_OUT = step_log(None, PROGRESS, closing=[
    "##[error]Process completed with exit code 3.", *TIMED_OUT_LINES])
# Job 161608194585's lines: every test passed, then the budget ended the build after them. Its re-run passed, as every
# re-run after such an attempt did from 27 to 29 December.
ALL_PASSED = ("INFO: Build completed successfully, 3635 total actions", "Executed 130 out of 3565 tests: 3565 tests pass.")
ALL_PASSED_THEN_BUILD_EXPIRED = step_log(124, *ALL_PASSED, SUMMARY, PROGRESS, CAUGHT, TERM, AFTER_TESTS)
# Review round 16: GitHub logs Bazel's stdout apart from the step's stderr, so the summary can come after the budget line,
# and the disk-floor watcher prints from its own thread, so its annotation can too.
SUMMARY_AFTER_THE_BUDGET_LINE = step_log(124, ALL_PASSED[0], SUMMARY, PROGRESS, CAUGHT, TERM, AFTER_TESTS, ALL_PASSED[1])
DISK_FLOOR_AFTER_THE_BUDGET_LINE = step_log(124, PROGRESS, TERM, DISK_FLOOR)
RETRY_THEN_EXPIRED = step_log(124, PROGRESS, RETRY, SUMMARY, TERM)
ONE_PASSED_THEN_TIMED_OUT = step_log(None, "Executed 1 out of 1 test: 1 test passes.", PROGRESS, closing=TIMED_OUT_LINES)


def once(log, seconds):
    return [job(1, 1, "failure", seconds), this_job(2)], 2, {1: log}


# name: (jobs, this attempt, step logs by job, whether the gate stops this attempt)
CASES = {
    "exit 124 when the tests ran out of time": (*once(TESTS_EXPIRED, 3591), True),
    "exit 124 from an older ci-build-and-test.sh": (*once(OLDER_SCRIPT, 3592), True),
    "exit 124 when the build ran out of time after every test passed": (*once(ALL_PASSED_THEN_BUILD_EXPIRED, 3592), False),
    "GitHub's step timeout after the one test passed": (*once(ONE_PASSED_THEN_TIMED_OUT, 3600), False),
    "exit 124 after timeout sent KILL": (*once(KILLED_AT_BUDGET, 3595), True),
    "exit 124 when the build ran out of time after failed tests": (*once(BUILD_EXPIRED_AFTER_FAILED_TESTS, 3592), True),
    "exit 124 when the tests ran out of time after a failed build": (*once(TESTS_EXPIRED_AFTER_FAILED_BUILD, 3591), True),
    "exit 124 when the budget left the build no time": (*once(NO_TIME_FOR_THE_BUILD, 3590), True),
    "a full disk after the budget ran out": (*once(FULL_DISK_AFTER_BUDGET, 3591), True),
    "timeout's lines after a test's output that Bazel did not close": (*once(UNCLOSED_OUTPUT_THEN_KILLED, 3595), True),
    "a download's missing mirror file and 404, then the budget's 124": (*once(DOWNLOAD_MISSES_THEN_EXPIRED, 3591), True),
    "GitHub's step timeout": (*once(STEP_TIMED_OUT, 3600), True),
    "the runner's exit 124 after a printed exit 3 line": (*once(PRINTED_EXIT_BEFORE_A_REAL_124, 3591), True),
    "a printed exit 3 line before GitHub's step timeout": (*once(PRINTED_EXIT_3_THEN_TIMED_OUT, 3600), True),
    "an expiry before a stopped re-run": ([job(1, 1, "failure", 3591), job(2, 2, "skipped"), this_job(3)], 3,
                                          {1: TESTS_EXPIRED}, True),
    # Review round 13, decided: an attempt that a cancel or a failed setup ended before it built adds no evidence.
    "an expiry before an attempt that a cancel ended before its build": (
        [job(1, 1, "failure", 3591), unfinished(2, 2, started=False), this_job(3)], 3, {1: TESTS_EXPIRED}, True),
    "an expiry before an attempt with no build step": (
        [job(1, 1, "failure", 3591), job(2, 2), this_job(3)], 3, {1: TESTS_EXPIRED}, True),
    "a flake after an expiry": ([job(1, 1, "failure", 3591), job(2, 2, "failure", 1192), this_job(3)], 3,
                                {1: TESTS_EXPIRED, 2: SHORT_FLAKE}, False),
    "a build that a runner shutdown cancelled, after an expiry": (
        [job(1, 1, "failure", 3591), job(2, 2, "cancelled", 100), this_job(3)], 3, {1: TESTS_EXPIRED}, False),
    # Review round 13: job 161794534706 keeps its cancelled build in progress, with no conclusion.
    "a build that a cancel left unfinished, after an expiry": (
        [job(1, 1, "failure", 3591), unfinished(2, 2), this_job(3)], 3, {1: TESTS_EXPIRED}, False),
    "a part that expired": ([job(1, 1, "failure", 3591, name="package-part (layout)"),
                             job(2, 1, "failure", 3581, name="package-part (web)"),
                             this_job(2, name="package-part (layout)")], 2, {1: TESTS_EXPIRED, 2: LONG_TEST_FAILURE}, True),
    "a test's TERM line, then Bazel's remote failure": (*once(TEST_TERM_THEN_REMOTE, 3591), False),
    "GitHub's step timeout after a test's TERM line, then Bazel's remote failure":
        (*once(TIMED_OUT_AFTER_A_PRINTED_TERM, 3600), False),
    "GitHub's step timeout after a test's TERM line, then Bazel's client error with no prefix":
        (*once(TIMED_OUT_AFTER_A_PRINTED_TERM_THEN_JAVALOG, 3600), False),
    "GitHub's step timeout after a test's TERM line, then a build action's bash error":
        (*once(TIMED_OUT_AFTER_A_PRINTED_TERM_THEN_GENRULE, 3600), False),
    "a remote failure among a failed test's output lines": (*once(REMOTE_IN_A_TEST_S_OUTPUT, 3591), False),
    "the disk-floor watcher's stop, then the budget's 124": (*once(DISK_FLOOR_THEN_EXPIRED, 3595), False),
    "a download server's 503, then the budget's 124": (*once(DOWNLOAD_503_THEN_EXPIRED, 3591), False),
    "a download's 429, then the budget's 124": (*once(DOWNLOAD_429_THEN_EXPIRED, 3591), False),
    "a download's 403, then the budget's 124": (*once(DOWNLOAD_403_THEN_EXPIRED, 3591), False),
    "a mirror file with no free file descriptor to open it, then the budget's 124":
        (*once(DOWNLOAD_NO_DESCRIPTOR_THEN_EXPIRED, 3591), False),
    "Bazel's retry after a remote cache error, then the budget's 124": (*once(RETRY_THEN_EXPIRED, 3591), False),
    "the disk-floor watcher's stop after the budget line": (*once(DISK_FLOOR_AFTER_THE_BUDGET_LINE, 3591), False),
    "every test passed, with the summary after the budget line": (*once(SUMMARY_AFTER_THE_BUDGET_LINE, 3592), False),
    "Go's lowercase full-disk error, then the budget's 124": (*once(GO_NO_SPACE_THEN_EXPIRED, 3591), False),
    "a printed exit 124 line, then GitHub's step timeout after Bazel's remote failure":
        (*once(PRINTED_EXIT_124_THEN_TIMED_OUT, 3600), False),
    "a full disk after the budget ran out, then GitHub's step timeout":
        (*once(FULL_DISK_AFTER_BUDGET_THEN_TIMED_OUT, 3600), False),
    "the shell's write errors after the budget ran out, then GitHub's step timeout":
        (*once(SHELL_ERRORS_AFTER_BUDGET_THEN_TIMED_OUT, 3600), False),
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
    "another action's timed-out line with no exit code, at the budget":
        (*once(OTHER_ACTION_TIMED_OUT_WITHOUT_EXIT, 3600), False),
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
    changed = getattr(judge, "changed", None)
    with mock.patch.multiple(gate, **changed) if changed else contextlib.nullcontext():
        return gate.decide(jobs, attempt, RUNNER, read_from(logs), judge, event, workflow)


def exits(log):
    return [int(match.group(1)) for match in map(re.compile(r"Process completed with exit code (\d+)\.").search,
                                                   gate.texts(log)) if match]


def rule(test):
    """A judge from a rule that says only whether the step expired."""
    return lambda log, seconds: gate.Ending(True, "a replaced rule") if test(log, seconds) else gate.Ending(False)


def gate_with(**changed):
    """This gate with some of its names changed, also while it picks the attempt to read."""
    def judge(log, seconds):
        with mock.patch.multiple(gate, **changed):
            return gate.ending(log, seconds)
    judge.changed = changed
    return judge


TEST_OUTPUT_START, TEST_OUTPUT_END = "==================== Test output for ", re.compile(r"={80}")


def without_closed_test_output(lines):
    """The lines outside a failed test's output that Bazel closed, as the gate read them before review round 12."""
    kept, inside = [], None
    for line in lines:
        if inside is not None:
            if TEST_OUTPUT_END.fullmatch(line):
                inside = None
            else:
                inside.append(line)
        elif line.startswith(TEST_OUTPUT_START):
            inside = []
        else:
            kept.append(line)
    return kept + (inside or [])


def reading(lines_of):
    """This gate reading only the step's lines that `lines_of` keeps, and the runner's closing lines. Each kept line
    keeps its number in the log."""
    numbered = gate.numbered

    def kept(log):
        entries, closing = numbered(log), []
        while entries and (gate.CLOSED.fullmatch(entries[-1][1]) or gate.TIMED_OUT.fullmatch(entries[-1][1])
                           or entries[-1][1] == gate.CANCELED):
            closing.insert(0, entries.pop())
        unused, chosen = list(entries), []
        for text in lines_of([text for _, text in entries]):
            chosen.append(unused.pop(next(index for index, (_, line) in enumerate(unused) if line == text)))
        return chosen + closing
    return gate_with(numbered=kept)


def budget_lines_at_the_budget(log, seconds):
    """The earlier version's rule: a step that ran its whole budget and shows timeout's or the budget's line."""
    lines = gate.texts(log)
    return seconds >= 3589 and any(gate.BUDGET_ENDED.fullmatch(line) for line in without_closed_test_output(lines))


EXPIRY = gate.expiry


def any_closing_124(closing, seconds, budget):
    codes = [int(match.group(1)) for match in map(gate.CLOSED.fullmatch, closing) if match]
    return "an exit 124 line" if 124 in codes else EXPIRY(closing, seconds, budget)


def only_one_closing_124(closing, seconds, budget):
    codes = [int(match.group(1)) for match in map(gate.CLOSED.fullmatch, closing) if match]
    return EXPIRY(closing, seconds, budget) if len(codes) < 2 else None


def any_action_timed_out(closing, seconds, budget):
    """GitHub's timed-out line of any action, with no exit code, after the budget."""
    if (not any(map(gate.CLOSED.fullmatch, closing)) and seconds is not None and budget is not None
            and seconds >= budget - 1 and any(map(gate.TIMED_OUT.fullmatch, closing))):
        return "a timed-out line"
    return EXPIRY(closing, seconds, budget)


def last_timed_out(log, seconds):
    """GitHub's timed-out line just before the end, as the second version of this gate read it."""
    if any(gate.TIMED_OUT.fullmatch(line) for line in gate.texts(log)[-2:]):
        return gate.Ending(True, "a timed-out line")
    return gate.ending(log, seconds)


def skip_every_test_output(lines):
    """The lines outside a test's output, closed or not, as the third version of this gate read them."""
    inside = False
    for line in lines:
        if line.startswith(TEST_OUTPUT_START):
            inside = True
        elif inside:
            inside = not TEST_OUTPUT_END.fullmatch(line)
        else:
            yield line


def infrastructure_anywhere(log, seconds):
    """An infrastructure line anywhere, also after the budget ran out, excuses an expiry."""
    ended = gate.ending(log, seconds)
    if ended.expired and any(map(gate.INFRA_LINE.search, gate.texts(log))):
        return gate.Ending(False, "an infrastructure line")
    return ended


def infrastructure_before_the_first_budget_line(log, seconds):
    """An infrastructure line excuses an expiry only before the first line about the budget, a test's or not."""
    ended = gate.ending(log, seconds)
    if ended.expired or " of its log shows a failure outside the build" not in ended.why:
        return ended
    output = gate.texts(log)
    end = next((index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)), len(output))
    if any(gate.INFRA_LINE.search(line) or gate.LOW_DISK.match(line) for line in output[:end]):
        return ended
    return gate.Ending(True, "no infrastructure line before the first budget line")


def up_to_the_last_budget_line(output, closing):
    """Bazel's lines up to the last budget line, also after GitHub's timeout, as review round 7 found them."""
    ends = [index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)]
    return output[:ends[-1]] if ends else output


EVERY_TEST_PASSED = gate.every_test_passed


def summary_before_the_last_budget_line(lines):
    """Bazel's last test summary before the last budget line, as the gate read it before review round 16."""
    return EVERY_TEST_PASSED(up_to_the_last_budget_line(lines, None))


def bazel_s_prefixes_after_github_s_timeout(output, closing):
    """After GitHub's timeout, only lines with Bazel's prefixes after the last budget line, as review round 11 found."""
    ends = [index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)]
    end = ends[-1] if ends else len(output)
    if gate.exit_code(closing) is not None:
        return output[:end]
    return output[:end] + [line for line in output[end:]
                           if re.match(r"(?:WARNING|ERROR|FATAL): |Server terminated abruptly", line)]


def without_own_errors_after_github_s_timeout(output, closing):
    """After GitHub's timeout, the lines after the last budget line but Python's and bash's errors, as review round 12
    found them."""
    ends = [index for index, line in enumerate(output) if gate.BUDGET_ENDED.fullmatch(line)]
    end = ends[-1] if ends else len(output)
    if gate.exit_code(closing) is not None:
        return output[:end]
    return output[:end] + [line for line in output[end:]
                           if not re.match(r"[A-Z]\w*(?:Error|Exception): |\S+: line \d+: ", line)]


def last_closing_exit(closing):
    """The last exit line among the runner's closing lines, as the gate read it before review round 13."""
    codes = [int(match.group(1)) for match in map(gate.CLOSED.fullmatch, closing) if match]
    return codes[-1] if codes else None


TEST_TERM_AT_BUDGET = {"a failed test that printed the evidence, at the budget",
                       "a test's TERM line in an unclosed output, at the budget",
                       "budget lines after a test's own line of 80 \"=\", at the budget"}
OLDER_EXPIRIES = {"exit 137 after timeout sent KILL, before ci_bazel_exit",
                  "exit 3 when the build ran out of time, before ci_bazel_exit"}
PRINTED_TERM_THEN_TIMED_OUT = {
    "GitHub's step timeout after a test's TERM line, then Bazel's remote failure",
    "GitHub's step timeout after a test's TERM line, then Bazel's client error with no prefix",
    "GitHub's step timeout after a test's TERM line, then a build action's bash error",
    "a printed exit 124 line, then GitHub's step timeout after Bazel's remote failure"}
FULL_DISK_THEN_TIMED_OUT = {"a full disk after the budget ran out, then GitHub's step timeout",
                            "the shell's write errors after the budget ran out, then GitHub's step timeout"}
REMOTE_IN_A_FRAME = "a remote failure among a failed test's output lines"
NO_DESCRIPTOR = "a mirror file with no free file descriptor to open it, then the budget's 124"
RETRY_CASE = "Bazel's retry after a remote cache error, then the budget's 124"
DISK_FLOOR_AFTER = "the disk-floor watcher's stop after the budget line"
SUMMARY_AFTER = "every test passed, with the summary after the budget line"
NEW_EXPIRY_FAILURES = {REMOTE_IN_A_FRAME, "the disk-floor watcher's stop, then the budget's 124",
                       "a download server's 503, then the budget's 124", "a download's 429, then the budget's 124",
                       "a download's 403, then the budget's 124", NO_DESCRIPTOR, RETRY_CASE, DISK_FLOOR_AFTER, SUMMARY_AFTER,
                       "Go's lowercase full-disk error, then the budget's 124"}
PRINTED_EXIT_3_THEN_TIMED_OUT_CASE = "a printed exit 3 line before GitHub's step timeout"
ALL_PASSED_THEN_124, ALL_PASSED_THEN_TIMED_OUT = ("exit 124 when the build ran out of time after every test passed",
                                                  "GitHub's step timeout after the one test passed")


def infra_line_with(part, instead=""):
    """INFRA_LINE with one of its parts replaced."""
    assert part in gate.INFRA_LINE.pattern, part
    return re.compile(gate.INFRA_LINE.pattern.replace(part, instead))


# The rules this gate replaces or could drift to, and the cases each gets wrong.
CONTROLS = {
    "re-run every failure (the rule before this gate)": (rule(lambda log, seconds: False), STOPS),
    "stop every failed build": (
        rule(lambda log, seconds: True),
        {name for name, (*_, stop) in CASES.items() if not stop}
        - {"a re-run after a passed build", "no earlier build", "a build that a runner shutdown cancelled, after an expiry",
           "a build that a cancel left unfinished, after an expiry"}),
    "a step of 3,500 s or more expired": (
        rule(lambda log, seconds: seconds >= 3500),
        OLDER_EXPIRIES | TEST_TERM_AT_BUDGET | PRINTED_TERM_THEN_TIMED_OUT | FULL_DISK_THEN_TIMED_OUT | NEW_EXPIRY_FAILURES | {
            "a test's TERM line, then Bazel's remote failure", "a 3,581 s failure with exit 3", "a part beside an expired part",
            "another action's timed-out line before exit 3", "a printed exit 124 line before the runner's exit 3",
            "another action's timed-out line with no exit code, at the budget", ALL_PASSED_THEN_124, ALL_PASSED_THEN_TIMED_OUT}),
    "the step's own exit 124 or 137 is an expiry": (
        rule(lambda log, seconds: exits(log)[-1:] in ([124], [137])),
        NEW_EXPIRY_FAILURES | {
            "a test's TERM line, then Bazel's remote failure", "exit 137 after timeout sent KILL, before ci_bazel_exit",
            "an out-of-memory exit 137", "TERM and KILL from outside, inside the budget",
            "a test that printed the evidence, then a memory kill", "GitHub's step timeout", PRINTED_EXIT_3_THEN_TIMED_OUT_CASE,
            "a printed exit 124 line, then GitHub's step timeout after Bazel's remote failure", ALL_PASSED_THEN_124}),
    "an exit 124 line anywhere in the step's closing lines": (
        gate_with(expiry=any_closing_124), {"a printed exit 124 line before the runner's exit 3"}),
    "exactly one exit line in the step's closing lines": (
        gate_with(expiry=only_one_closing_124), {"the runner's exit 124 after a printed exit 3 line"}),
    "timeout's or the budget's line at the budget (review round 5's version)": (
        rule(budget_lines_at_the_budget),
        OLDER_EXPIRIES | TEST_TERM_AT_BUDGET - {"a failed test that printed the evidence, at the budget"}
        | PRINTED_TERM_THEN_TIMED_OUT | FULL_DISK_THEN_TIMED_OUT | NEW_EXPIRY_FAILURES | {
            "a test's TERM line, then Bazel's remote failure", "exit 124 from an older ci-build-and-test.sh",
            "GitHub's step timeout", "the runner's exit 124 after a printed exit 3 line", PRINTED_EXIT_3_THEN_TIMED_OUT_CASE,
            ALL_PASSED_THEN_124}),
    "GitHub's step timeout whatever the step's duration": (
        lambda log, seconds: gate.ending(log, 10 ** 6), {"GitHub's step timeout before the budget ran out"}),
    "a timed-out line just before the end": (
        last_timed_out, PRINTED_TERM_THEN_TIMED_OUT | FULL_DISK_THEN_TIMED_OUT | {
            "another action's timed-out line before exit 3", "GitHub's step timeout before the budget ran out",
            "another action's timed-out line with no exit code, at the budget", ALL_PASSED_THEN_TIMED_OUT}),
    "GitHub's timed-out line of any action": (
        gate_with(expiry=any_action_timed_out), {"another action's timed-out line with no exit code, at the budget"}),
    "no line of a test's output, closed or not": (
        reading(skip_every_test_output), {"a test's TERM line, then Bazel's remote failure", REMOTE_IN_A_FRAME}),
    "no line of a test's output that Bazel closed (review round 12's finding)": (
        reading(without_closed_test_output), {REMOTE_IN_A_FRAME}),
    # The recorder's own lines after a stopped test command come after the last budget line.
    "an infrastructure line after the budget ran out": (
        infrastructure_anywhere,
        {"a full disk after the budget ran out"}),
    "an infrastructure line only before the first budget line": (
        infrastructure_before_the_first_budget_line,
        PRINTED_TERM_THEN_TIMED_OUT | FULL_DISK_THEN_TIMED_OUT | {"a test's TERM line, then Bazel's remote failure",
                                                                  DISK_FLOOR_AFTER}),
    "the last budget line bounds the lines read after GitHub's timeout too": (
        gate_with(counted=up_to_the_last_budget_line), PRINTED_TERM_THEN_TIMED_OUT | FULL_DISK_THEN_TIMED_OUT),
    "only lines with Bazel's prefixes after GitHub's timeout": (
        gate_with(counted=bazel_s_prefixes_after_github_s_timeout),
        FULL_DISK_THEN_TIMED_OUT | {"GitHub's step timeout after a test's TERM line, then Bazel's client error with no prefix",
                                    "GitHub's step timeout after a test's TERM line, then a build action's bash error"}),
    "no Python or bash error after GitHub's timeout (review round 12's finding)": (
        gate_with(counted=without_own_errors_after_github_s_timeout),
        FULL_DISK_THEN_TIMED_OUT | {"GitHub's step timeout after a test's TERM line, then a build action's bash error"}),
    "a cancelled build is passed over (review round 12's finding)": (
        gate_with(built=lambda step: step is not None and step.get("conclusion") in ("success", "failure")),
        {"a build that a runner shutdown cancelled, after an expiry", "a build that a cancel left unfinished, after an expiry"}),
    "a build with no conclusion is passed over (review round 13's finding)": (
        gate_with(built=lambda step: step is not None and step.get("conclusion") not in (None, "skipped")),
        {"a build that a cancel left unfinished, after an expiry"}),
    "a build that never started counts": (
        gate_with(built=lambda step: step is not None and step.get("conclusion") != "skipped"),
        {"an expiry before an attempt that a cancel ended before its build"}),
    "a mirror file that is not there counts": (
        gate_with(INFRA_LINE=infra_line_with(f"(?!{gate.DOWNLOAD_MISS})", f"(?!{gate.URL_MISS})")),
        {"a download's missing mirror file and 404, then the budget's 124"}),
    "a 404 counts": (
        gate_with(INFRA_LINE=infra_line_with(f"(?!{gate.DOWNLOAD_MISS})", f"(?!{gate.MIRROR_MISS})")),
        {"a download's missing mirror file and 404, then the budget's 124"}),
    "no failed download": (
        gate_with(INFRA_LINE=infra_line_with(rf"|^WARNING: Download from (?!{gate.DOWNLOAD_MISS})\S+ failed: ")),
        {"a download server's 503, then the budget's 124", "a download's 429, then the budget's 124",
         "a download's 403, then the budget's 124", NO_DESCRIPTOR}),
    "a download server's 5xx only (review round 12's version)": (
        gate_with(INFRA_LINE=infra_line_with(f"(?!{gate.DOWNLOAD_MISS})\\S+ failed: ", r"\S+ failed: .*\breturned 5\d\d\b")),
        {"a download's 429, then the budget's 124", "a download's 403, then the budget's 124", NO_DESCRIPTOR}),
    "a list of retried download failures (review round 13's version)": (
        gate_with(INFRA_LINE=infra_line_with(
            f"(?!{gate.DOWNLOAD_MISS})\\S+ failed: ",
            r"\S+ failed: .*(?:\breturned (?:408|429|5\d\d)\b|timed out|Connection (?:refused|reset)|ConnectException"
            r"|SocketException|Unknown host|UnknownHostException)")),
        {"a download's 403, then the budget's 124", NO_DESCRIPTOR}),
    "every file: URL and any line with \"returned 404\" is a miss (review round 14's version)": (
        gate_with(INFRA_LINE=infra_line_with(f"(?!{gate.DOWNLOAD_MISS})", r"(?!file:|\S+ failed: .*\breturned 404\b)")),
        {NO_DESCRIPTOR}),
    "no disk-floor stop": (
        gate_with(LOW_DISK=re.compile(r"(?!)")), {"the disk-floor watcher's stop, then the budget's 124", DISK_FLOOR_AFTER}),
    "the disk-floor lines only before the last budget line (review round 16's finding)": (
        gate_with(LOW_DISK=re.compile(r"(?!)"), INFRA_LINE=re.compile(f"{gate.INFRA_LINE.pattern}|{gate.LOW_DISK.pattern}")),
        {DISK_FLOOR_AFTER}),
    "Bazel's retry line only with a prefix (review round 16's finding)": (
        gate_with(INFRA_LINE=infra_line_with(r"|^Found transient remote cache error, retrying the build")), {RETRY_CASE}),
    "Bazel's capitalised full-disk words only (review round 13's finding)": (
        gate_with(INFRA_LINE=infra_line_with("(?i:no space left on device)", "No space left on device")),
        {"Go's lowercase full-disk error, then the budget's 124"}),
    "the last exit line among the closing lines is the step's (review round 13's finding)": (
        gate_with(exit_code=last_closing_exit),
        {"a printed exit 124 line, then GitHub's step timeout after Bazel's remote failure",
         "a printed exit 3 line before GitHub's step timeout"}),
    "every expiry stops, also after every test passed (review round 13's trade, option A)": (
        gate_with(every_test_passed=lambda lines: False), {ALL_PASSED_THEN_124, ALL_PASSED_THEN_TIMED_OUT, SUMMARY_AFTER}),
    "the summary read only before the last budget line (review round 16's finding)": (
        gate_with(every_test_passed=summary_before_the_last_budget_line), {SUMMARY_AFTER}),
    # The expiries whose last summary says that some test failed or was skipped.
    "a summary with any passing test": (
        gate_with(ALL_PASSED=re.compile(r"Executed [\d,]+ out of [\d,]+ tests?: [\d,]+ tests? pass.*")),
        {"exit 124 when the tests ran out of time", "exit 124 when the build ran out of time after failed tests",
         "exit 124 when the tests ran out of time after a failed build", "exit 124 when the budget left the build no time",
         "a full disk after the budget ran out", "an expiry before a stopped re-run",
         "an expiry before an attempt that a cancel ended before its build", "an expiry before an attempt with no build step",
         "a part that expired"}),
}


class DecisionTest(unittest.TestCase):
    def test_each_case_gets_its_verdict(self):
        for name, (*_, stop) in CASES.items():
            with self.subTest(name):
                given = verdict(name)
                self.assertEqual(given.stop, stop, given.message)
                self.assertEqual(given.message.startswith(gate.REPORTED), stop, given.message)

    def test_only_with_stops_does_an_expiry_stop_the_re_run(self):
        # Review after review found log lines that the gate misread, so it ships reporting, and a day of re-runs decides.
        self.assertFalse(gate.STOPS)
        jobs, attempt, logs, _ = CASES["exit 124 when the tests ran out of time"]
        for stops, start, then in ((False, gate.REPORTED, "This check only reports for now, so this attempt builds."),
                                   (True, gate.STOPPED, "has the same budget, so this attempt does not build.")):
            with self.subTest(stops=stops):
                given = gate.decide(jobs, attempt, RUNNER, read_from(logs), stops=stops)
                self.assertTrue(given.stop, given.message)
                self.assertTrue(given.message.startswith(start), given.message)
                self.assertIn(then, given.message)
        self.assertNotEqual(gate.STOPPED, gate.REPORTED)

    def test_github_reads_the_whole_title_of_each_annotation(self):
        # Review round 18: actions/runner (ActionCommand.cs) splits a command's properties at each comma and drops a part
        # with no "=", so a comma in a title cuts the title short.
        for prefix, title in ((gate.STOPPED, "Expired build not repeated"),
                              (gate.REPORTED, "Expired build not stopped (report only)")):
            with self.subTest(title):
                _, properties = prefix.removeprefix("::").removesuffix("::").split(" ", 1)
                parts = properties.split(",")
                self.assertTrue(all("=" in part for part in parts), parts)
                self.assertEqual(dict(part.split("=", 1) for part in parts), {"title": title})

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

    def test_a_masked_closing_line_lets_the_re_run_build_and_says_so(self):
        # Review rounds 2 to 4 of this pull request: a test's output can register a mask such as "124", "24" or "Build",
        # and the runner then writes "***" for it in its closing lines. The exit is unknown, so the re-run builds, and the
        # verdict says why.
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        exits = [f"##[error]Process completed with exit code {code}." for code in ("***", "1***", "***4", "1***4")]
        for closing in ([line] for line in [*exits, "##[error]The action 'Build and test' has timed out after *** minutes.",
                                             "##[error]The action '*** and test' has timed out after 60 minutes.",
                                             "##[error]The *** was canceled."]):
            with self.subTest(closing[0]):
                given = gate.decide(jobs, attempt, RUNNER, read_from({1: step_log(None, "[1 / 2] Compiling", closing=closing)}))
                self.assertFalse(given.stop)
                self.assertTrue(given.message.startswith("::warning::UNKNOWN: "), given.message)
                self.assertIn("could not be judged: the runner masked part of the step's closing line", given.message)
        # A masked timed-out line before an exit line that is not masked.
        timed_out = ["##[error]The action '*** and test' has timed out after 60 minutes.",
                     "##[error]Process completed with exit code 124."]
        given = gate.decide(jobs, attempt, RUNNER, read_from({1: step_log(None, "[1 / 2] Compiling", closing=timed_out)}))
        self.assertIn("the runner masked part of the step's closing line", given.message)

    def test_an_error_while_judging_names_its_class_and_prints_no_text_of_the_log(self):
        # Review round 19: no text of the log, which a pull request's tests can write, reaches the output.
        jobs, attempt, logs, _ = CASES["exit 124 when the tests ran out of time"]

        def judge(log, seconds):
            raise ValueError(f"cannot read {log.splitlines()[-1]}")
        given = gate.decide(jobs, attempt, RUNNER, read_from(logs), judge)
        self.assertFalse(given.stop)
        self.assertEqual(given.message, '::warning::UNKNOWN: the log of "Build and test" in Attempt 1 of this job could '
                                        "not be judged (ValueError). This step cannot tell whether the last build ran out "
                                        "of time, so this re-run builds as usual.")

    def test_a_step_without_its_times_is_still_judged_by_its_exit(self):
        timeless = [job(1, 1, "failure", 3591), this_job(2)]
        timeless[0]["steps"][1]["completed_at"] = None
        given = gate.decide(timeless, 2, RUNNER, read_from({1: TESTS_EXPIRED}))
        self.assertTrue(given.stop, given.message)
        self.assertIn('"Build and test" ended with exit 124, which', given.message)
        # GitHub's timeout counts only after the whole budget, so without the time the re-run builds.
        given = gate.decide(timeless, 2, RUNNER, read_from({1: STEP_TIMED_OUT}))
        self.assertFalse(given.stop, given.message)

    def test_github_s_timeout_counts_from_one_second_before_the_budget_ended(self):
        # Review of #17148, round 1: with the second of allowance removed, every test passed. GitHub gives the step's
        # times in whole seconds, so a step that its time limit stopped can read one second short of the budget.
        for seconds, stop in ((3589, True), (3588, False)):
            with self.subTest(seconds):
                given = gate.decide([job(1, 1, "failure", seconds), this_job(2)], 2, RUNNER, read_from({1: STEP_TIMED_OUT}))
                self.assertEqual(given.stop, stop, given.message)

    def test_a_comment_that_names_the_budget_s_call_does_not_set_the_budget(self):
        # Review of #17148, round 1: the budget came from the first text that named its call, and the runner echoes the
        # script's comments too. With a 1 s budget in a comment, GitHub's timeout at 60 s read as an expiry.
        log = step_log(None, "[91,043 / 105,543] checking cached actions", script=["  # ci_bazel_prepare 1 starts it, below"],
                       closing=["##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED])
        self.assertFalse(gate.ending(log, 60).expired)
        self.assertTrue(gate.ending(log, 3600).expired)

    def test_a_build_that_did_not_finish_is_the_newest_build_and_is_not_read(self):
        for name, state in (("a build that a runner shutdown cancelled, after an expiry", "cancelled"),
                            ("a build that a cancel left unfinished, after an expiry", "in_progress")):
            with self.subTest(name):
                self.assertEqual(verdict(name), gate.Verdict(False, f'Attempt 2 of this job did not finish "Build and test" '
                                                                    f'({state}). This re-run builds as usual.'))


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
    "Bazel retried after a remote cache error": RETRY,
    "the remote cache lost inputs": "ERROR: x.a: Failed to fetch blobs because they do not exist remotely.",
    "Bazel's server died": "Server terminated abruptly (error code: 14, error message: 'Socket closed')",
    "the disk is full": "ERROR: BUILD.bazel:3:1: Linking x failed: No space left on device",
    # Bazel 8.9.0's client (src/main/cpp/blaze.cc) reports an output base that it cannot make with FATAL:.
    "the disk is full when Bazel makes its output base":
        "FATAL: Output base directory '/home/runner/.cache/bazel' could not be created: (error: 28): No space left on "
        "device",
    "Bazel's client cannot write its logging file": JAVALOG,
    "a build action's bash error on a full disk": GENRULE_WRITE_ERROR,
    "the disk-floor watcher stopped Bazel": DISK_FLOOR,
    "a download server failed": DOWNLOAD_503,
    "a download server refused too many requests": DOWNLOAD_429,
    "a download server timed out the request": DOWNLOAD_408,
    "a download's read timed out": DOWNLOAD_READ_TIMED_OUT,
    "a download's connection was refused": DOWNLOAD_REFUSED,
    "Go's compiler on a full disk": GO_NO_SPACE,
    "a download server forbade the request": DOWNLOAD_403,
    "a download's body was cut short": DOWNLOAD_TRUNCATED,
    "a download server would not resume": DOWNLOAD_NO_RESUME,
    "a mirror file with no free file descriptor to open it": DOWNLOAD_NO_DESCRIPTOR,
    "a download server's 503 whose reason names a 404": DOWNLOAD_503_NAMING_404,
    "a file: URL's host refused the connection": DOWNLOAD_FILE_HOST_REFUSED,
    "Bazel could not fetch blobs from the remote cache": BLOBS_FAILED,
    "Bazel could not download a remote action's server logs": SERVER_LOGS,
    "the selection of affected targets did not complete": NO_SELECTION,
    "the build service could not publish the event files": NOT_PUBLISHED,
    "the disk-floor watcher killed Bazel": DISK_FLOOR_KILLED,
    "the runner warned that its disk was low": RUNNER_LOW_DISK,
}
SHUTDOWN = ("##[error]The runner has received a shutdown signal. This can happen when the runner service is stopped, "
            "or a manually started runner is canceled.")


class InfrastructureTest(unittest.TestCase):
    """An expiry that may have come from a failure outside the build builds again. Each control stops."""

    def assert_builds(self, log, seconds, holding):
        """The re-run builds, and the reason names the line that holds `holding` by its number and quotes no text."""
        ended = gate.ending(log, seconds)
        self.assertEqual(ended, gate.Ending(False, f"line {line_of(log, holding)} of its log shows a failure outside "
                                                   "the build, so the time may have gone to that failure"))

    def test_each_failure_line_before_the_budget_ran_out_lets_the_re_run_build(self):
        control = step_log(124, PROGRESS, SUMMARY, TERM)
        self.assertTrue(gate.ending(control, 3591).expired)
        for kind, line in INFRASTRUCTURE.items():
            with self.subTest(kind):
                plain = re.sub(r"\x1b\[[0-9;]*m", "", line)
                self.assert_builds(step_log(124, PROGRESS, line, SUMMARY, TERM), 3591, plain)
                self.assert_builds(step_log(124, PROGRESS, line, SUMMARY, AFTER_TESTS), 3591, plain)
                # GitHub can put Bazel's stderr among the stdout lines of a failed test's output.
                self.assert_builds(step_log(124, PROGRESS, FRAME_START, line, FRAME_END, SUMMARY, TERM), 3591, plain)
                timed_out = ["##[error]The action 'Build and test' has timed out after 60 minutes.", CANCELED]
                self.assert_builds(step_log(None, PROGRESS, line, closing=timed_out), 3600, plain)
                # After GitHub's timeout the last budget line may be a test's, so every line after it counts.
                self.assert_builds(step_log(None, PROGRESS, FRAME_START, FRAME_END, TERM, FRAME_END, line, closing=timed_out),
                                   3600, plain)

    def test_a_missing_mirror_file_or_a_404_is_not_a_failure_outside_the_build(self):
        # Every real expiry log holds both, so neither lets the re-run build; DOWNLOAD_503 beside each does.
        for line in DOWNLOAD_MISSES:
            with self.subTest(line[:60]):
                self.assertTrue(gate.ending(step_log(124, line, PROGRESS, SUMMARY, TERM), 3591).expired)
                self.assert_builds(step_log(124, line, DOWNLOAD_503, PROGRESS, SUMMARY, TERM), 3591, DOWNLOAD_503)

    def test_the_recorder_s_lines_are_not_a_failure_outside_the_build(self):
        # The recorder runs after the tests ended (ci.yaml), so its failure took none of their time. A download failure
        # in the same place lets the re-run build.
        for line in (NOT_RECORDED, NOT_WRITTEN):
            with self.subTest(line):
                self.assertTrue(gate.ending(step_log(124, PROGRESS, SUMMARY, line, TERM), 3591).expired)
                self.assert_builds(step_log(124, PROGRESS, SUMMARY, line, DOWNLOAD_503, TERM), 3591, DOWNLOAD_503)

    def test_a_mirror_file_or_a_404_in_other_words_is_a_failure_outside_the_build(self):
        # Review round 15: each failure stops when only its words are changed to a miss's.
        misses = {
            DOWNLOAD_NO_DESCRIPTOR: DOWNLOAD_NO_DESCRIPTOR.replace("(Too many open files)", "(No such file or directory)"),
            DOWNLOAD_503_NAMING_404: DOWNLOAD_503_NAMING_404.replace(
                "IOException GET returned 503 upstream returned 404", "FileNotFoundException GET returned 404 Not Found"),
            DOWNLOAD_FILE_HOST_REFUSED: DOWNLOAD_FILE_HOST_REFUSED.replace(
                "//127.0.0.1/bun-linux-x64.zip failed: class java.net.ConnectException Connection refused (connect failed)",
                "/nonexistent/bun-linux-x64.zip failed: class java.io.FileNotFoundException /nonexistent/bun-linux-x64.zip "
                "(No such file or directory)"),
        }
        for failure, miss in misses.items():
            with self.subTest(failure[:80]):
                self.assertNotEqual(miss, failure)
                self.assertTrue(gate.ending(step_log(124, miss, PROGRESS, SUMMARY, TERM), 3591).expired)
                self.assert_builds(step_log(124, failure, PROGRESS, SUMMARY, TERM), 3591, failure)

    def test_a_failure_line_after_the_budget_does_not(self):
        for kind, line in INFRASTRUCTURE.items():
            if line in (DISK_FLOOR, DISK_FLOOR_KILLED, RUNNER_LOW_DISK):
                continue  # The lines about a low disk count wherever they are, as the next test shows.
            for where, log in (("after timeout's line", step_log(124, PROGRESS, SUMMARY, TERM, line)),
                               ("after the budget line", step_log(124, PROGRESS, SUMMARY, TERM, AFTER_TESTS, line))):
                with self.subTest(f"{kind} {where}"):
                    self.assertTrue(gate.ending(log, 3591).expired)

    def test_the_lines_about_a_low_disk_count_also_after_the_budget_line(self):
        # Review round 16: ci-disk-floor.py and the runner print them from their own threads, so GitHub can log them
        # after the budget line.
        self.assertTrue(gate.ending(step_log(124, PROGRESS, SUMMARY, TERM, AFTER_TESTS), 3591).expired)
        for line in (DISK_FLOOR, DISK_FLOOR_KILLED, RUNNER_LOW_DISK):
            with self.subTest(line[:60]):
                self.assert_builds(step_log(124, PROGRESS, SUMMARY, TERM, AFTER_TESTS, line), 3591, line)

    def test_a_local_error_that_names_a_status_word_is_not_a_remote_failure(self):
        local = "ERROR: /home/runner/work/legion/legion/BUILD.bazel:9:1: //:PERMISSION_DENIED: missing input file '//:absent.txt'"
        self.assertTrue(gate.ending(step_log(124, PROGRESS, local, SUMMARY, TERM), 3591).expired)
        remote = "ERROR: /home/runner/work/legion/legion/BUILD.bazel:9:1: GoCompilePkg x.a failed: PERMISSION_DENIED: no access"
        self.assert_builds(step_log(124, PROGRESS, remote, SUMMARY, TERM), 3591, remote)

    def test_a_runner_shutting_down_lets_the_re_run_build(self):
        for line in (SHUTDOWN, OS_SHUTDOWN):
            with self.subTest(line[:60]):
                self.assertEqual(gate.ending(step_log(124, PROGRESS, line, SUMMARY, TERM), 3591), gate.Ending(
                    False, "the runner was shutting down, so the time may have gone to that failure"))
        self.assertTrue(gate.ending(step_log(124, PROGRESS, SUMMARY, TERM), 3591).expired)

    def test_the_re_run_says_why_it_builds(self):
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        log = step_log(124, PROGRESS, REMOTE, SUMMARY, TERM)
        given = gate.decide(jobs, attempt, RUNNER, read_from({1: log}))
        number = line_of(log, REMOTE)
        self.assertEqual(given, gate.Verdict(False, 'Attempt 1 of this job ran out of time in "Build and test" at 3591 s, '
                                                    f'but line {number} of its log shows a failure outside the build, so the '
                                                    'time may have gone to that failure (log: https://github.com/owner/'
                                                    'repository/actions/runs/1/job/1#step:18). This re-run builds as usual.'))

    def test_no_text_of_the_earlier_log_reaches_the_output(self):
        # Review round 19: the runner reads "##[" anywhere in a printed line as a command, so a line quoted from the
        # earlier log, which a pull request's tests can write, could fail this step. Stripping a colour code can join
        # one. The gate names the line by its number and prints none of its text.
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        env = dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT=str(attempt), RUNNER_NAME=RUNNER)
        for line in ("WARNING: Remote Cache: ##[set-env name=RERUN_GATE_REPLAY]probe",
                     "WARNING: Remote Cache: #\x1b[0m#[set-env name=RERUN_GATE_REPLAY]probe"):
            with self.subTest(line=line):
                log = step_log(124, PROGRESS, line, SUMMARY, TERM)
                printed = io.StringIO()
                with contextlib.redirect_stdout(printed):
                    code = gate.main(env, lambda path, log=log: (
                        (json.dumps({"jobs": jobs}) if "/runs/" in path else log).encode(), ""))
                self.assertEqual(code, 0)
                out = printed.getvalue()
                self.assertIn(f"but line {line_of(log, 'RERUN_GATE_REPLAY')} of its log shows a failure outside", out)
                for text in ("##[", "set-env", "RERUN_GATE_REPLAY", "probe", "Remote Cache"):
                    self.assertNotIn(text, out)

    def test_no_text_that_the_workflow_sets_reaches_the_output(self):
        # Review round 20: the workflow file, which a pull request can change, names the job, and the runner reads "##["
        # in a printed line as a command. No verdict prints the name.
        name = "ci ##[set-env name=RERUN_GATE_REPLAY]probe"
        for case in ("exit 124 when the tests ran out of time", "a flake after an expiry", "a re-run after a passed build",
                     "no earlier build", "a build that a cancel left unfinished, after an expiry"):
            with self.subTest(case):
                jobs, attempt, logs, _ = CASES[case]
                named = [dict(job, name=name) for job in jobs]
                env = dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT=str(attempt), RUNNER_NAME=RUNNER,
                           GITHUB_WORKFLOW=name)

                def get(path, named=named, logs=logs):
                    if "/runs/" in path:
                        return json.dumps({"jobs": named}).encode(), ""
                    return logs[int(path.split("/jobs/")[1].split("/")[0])].encode(), ""
                printed = io.StringIO()
                with contextlib.redirect_stdout(printed):
                    code = gate.main(env, get)
                self.assertEqual(code, 0)
                out = printed.getvalue()
                self.assertIn(" of this job ", out)
                for text in ("##[", "set-env", "RERUN_GATE_REPLAY", "probe"):
                    self.assertNotIn(text, out)

    def test_a_line_keeps_its_number_past_a_separator_that_the_runner_does_not_split_at(self):
        # Review round 20: the runner ends a line only at a line feed or a carriage return, and Python's splitlines()
        # also at U+2028 and others, so the gate named a later line.
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        for separator in ("\u2028", "\u2029", "\x0b", "\x0c", "\x1c", "\x85"):
            with self.subTest(separator=hex(ord(separator))):
                log = step_log(124, PROGRESS, f"a test printed a{separator}b", REMOTE, SUMMARY, TERM)
                number = next(number for number, line in enumerate(log.split("\n"), 1) if REMOTE in line)
                given = gate.decide(jobs, attempt, RUNNER, read_from({1: log}))
                self.assertIn(f"but line {number} of its log shows a failure outside the build", given.message)

    def test_a_line_keeps_its_number_past_blank_lines(self):
        # A step's log holds a line for each empty line of output, with only its timestamp, and real step logs hold
        # thousands. The gate skips them when it reads, and still names a line by its number in the log.
        jobs, attempt, _, _ = CASES["exit 124 when the tests ran out of time"]
        log = step_log(124, PROGRESS, "", "  ", REMOTE, SUMMARY, TERM)
        given = gate.decide(jobs, attempt, RUNNER, read_from({1: log}))
        self.assertIn(f"but line {line_of(log, REMOTE)} of its log shows a failure outside the build", given.message)

    def test_a_re_run_after_every_test_passed_says_so(self):
        given = verdict("exit 124 when the build ran out of time after every test passed")
        self.assertEqual(given, gate.Verdict(False, 'Attempt 1 of this job ran out of time in "Build and test" at 3592 s, but '
                                                    'every test had passed before the budget ended the build after them, '
                                                    'and a re-run takes their results from the cache (log: https://github.com/'
                                                    'owner/repository/actions/runs/1/job/1#step:18). This re-run builds as '
                                                    'usual.'))


def line_of(log, holding):
    """The number of the first line of a step log after its header that holds `holding`, as GitHub numbers them."""
    raw = [re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", line) for line in log.lstrip("\ufeff").split("\n")]
    start = next((index for index, line in enumerate(raw) if line.endswith("##[endgroup]")), -1) + 1
    return next(number for number, line in enumerate(raw[start:], start + 1) if holding in line)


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
        # The reason names the line by its number and quotes none of it.
        ended = gate.ending(log, seconds)
        self.assertEqual(ended, gate.Ending(False, f"line {line_of(log, 'No space left on device')} of its log shows a "
                                                   "failure outside the build, so the time may have gone to that failure"))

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

    def test_tests_that_the_budget_gave_no_time_count_every_line(self):
        # The first build lost its remote cache and used the budget, so the tests got no time. ci-build-and-test.sh then
        # prints no budget line, and every line of the log counts.
        printer = self.temp / "remote"
        printer.mkdir()
        (printer / "bazel").write_text(
            "#!/usr/bin/env bash\n"
            f"if [[ ${{ci_bazel_phase:-$1}} == test-build ]]; then printf '%s\\n' {REMOTE!r} >&2; fi\n"
            f'exec {self.temp}/bin/bazel "$@"\n')
        (printer / "bazel").chmod(0o755)
        no_time = '[[ ${ci_bazel_phase:-$1} != test ]] || ci_bazel_deadline=$SECONDS; '
        ran, seconds, log = self.build("no time for the tests", 3590, before=no_time,
                                       PATH=f"{printer}:{self.environment['PATH']}")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertNotIn("timeout: sending signal", ran.stderr)
        self.assertEqual(gate.ending(log, seconds), gate.Ending(
            False, f"line {line_of(log, REMOTE)} of its log shows a failure outside the build, so the time may have gone "
                   "to that failure"))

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

    def test_an_expiry_is_reported_and_every_re_run_builds(self):
        for name, expired in (("exit 124 when the build ran out of time after failed tests", True), ("a short flake", False)):
            with self.subTest(name):
                server, attempt = self.serve(name)
                ran = self.run_step(server.url, attempt)
                self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
                self.assertEqual(ran.stdout.startswith(gate.REPORTED), expired, ran.stdout)
                self.assertEqual([path for path, _ in server.seen],
                                 ["/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100",
                                  "/repos/o/r/actions/jobs/1/steps/18/logs", "/storage/1"])
                self.assertEqual([token for _, token in server.seen], ["Bearer token", "Bearer token", None])

    def test_with_stops_an_expiry_fails_the_step(self):
        for stops, code, start in ((True, 1, gate.STOPPED), (False, 0, gate.REPORTED)):
            with self.subTest(stops=stops):
                server, attempt = self.serve("exit 124 when the build ran out of time after failed tests")
                env = dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", RUNNER_NAME=RUNNER, GH_TOKEN="token",
                           GITHUB_EVENT_NAME="pull_request", GITHUB_WORKFLOW="CI", GITHUB_RUN_ATTEMPT=str(attempt),
                           GITHUB_API_URL=server.url)
                printed = io.StringIO()
                with mock.patch.object(gate, "STOPS", stops), contextlib.redirect_stdout(printed):
                    self.assertEqual(gate.main(env, gate.reader(env)), code)
                self.assertTrue(printed.getvalue().startswith(start), printed.getvalue())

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

    def test_no_signal_ends_the_wait(self):
        # Review round 20: an alarm at the deadline could arrive after the last handler and fail the step. The reads run
        # in a thread that the step waits for, so the step sets no signal.
        def refused(*_):
            raise AssertionError("the gate set a signal")
        jobs, _, _, _ = CASES["a re-run after a passed build"]
        env = dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="2", RUNNER_NAME=RUNNER)
        printed = io.StringIO()
        with mock.patch("signal.signal", refused), mock.patch("signal.alarm", refused), \
                mock.patch("signal.setitimer", refused), contextlib.redirect_stdout(printed):
            answered = gate.main(env, lambda path: (json.dumps({"jobs": jobs}).encode(), ""), deadline=5)
            stalled = gate.main(env, lambda path: time.sleep(30), deadline=1)
        self.assertEqual((answered, stalled), (0, 0))
        self.assertEqual(printed.getvalue().splitlines(), [
            'Attempt 1 of this job passed "Build and test". This re-run builds as usual.',
            "::warning::UNKNOWN: GitHub did not answer within 1 s. This step cannot tell whether the last build ran out "
            "of time, so this re-run builds as usual."])

    def test_a_stalled_read_does_not_hold_the_step_past_its_deadline(self):
        # The read that stalled runs in a daemon thread, so the step's process ends at the deadline without it.
        code = ("import importlib.util, sys, time\n"
                f"spec = importlib.util.spec_from_file_location('gate', {str(SCRIPT)!r})\n"
                "gate = importlib.util.module_from_spec(spec)\n"
                "spec.loader.exec_module(gate)\n"
                "env = dict(GITHUB_REPOSITORY='o/r', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='2', RUNNER_NAME='runner')\n"
                "sys.exit(gate.main(env, lambda path: time.sleep(60), deadline=1))\n")
        began = time.monotonic()
        ran = subprocess.run([sys.executable, "-I", "-c", code], capture_output=True, text=True, timeout=120)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertLess(time.monotonic() - began, 30)
        self.assertTrue(ran.stdout.startswith("::warning::UNKNOWN: GitHub did not answer within 1 s."), ran.stdout)

    def test_a_fault_while_judging_lets_the_re_run_build_and_names_it(self):
        # A fault in the thread that reads and judges becomes UNKNOWN, not a wait for the deadline.
        printed = io.StringIO()
        env = dict(GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="2", RUNNER_NAME=RUNNER)
        with contextlib.redirect_stdout(printed):
            code = gate.main(env, lambda path: self.fail(f"read {path}"), deadline=60)
        self.assertEqual(code, 0)
        self.assertTrue(printed.getvalue().startswith("::warning::UNKNOWN: this step failed (KeyError)."), printed.getvalue())


class ReaderTest(unittest.TestCase):
    def test_the_jobs_of_every_attempt_are_read_page_by_page(self):
        pages = {"/repos/o/r/actions/runs/1/jobs?filter=all&per_page=100":
                 (b'{"jobs": [{"id": 1}]}', '<https://api.github.com/x?page=2>; rel="next", <https://api.github.com/x?page=3>; rel="last"'),
                 "https://api.github.com/x?page=2": (b'{"jobs": [{"id": 2}]}', "")}
        self.assertEqual([1, 2], [found["id"] for found in gate.run_jobs(pages.__getitem__, "o/r", "1")])

    def test_a_log_s_first_line_is_read_past_its_byte_order_mark(self):
        # GitHub serves a step's log with a byte order mark before its first timestamp.
        log = f"\ufeff{iso(0, 7)} first\n{iso(1, 7)} second"
        self.assertEqual(gate.numbered(log), [(1, "first"), (2, "second")])

    def test_a_read_error_prints_only_its_class(self):
        """Review of #17148, round 1: a read error's text can hold the job's settings, such as a proxy that the workflow
        sets, and the runner reads "::" at the start of a line and "##[" anywhere in it as a command."""
        def fails(*_):
            raise OSError("proxy\n::error::marker ##[error]marker")
        jobs, attempt, *_ = CASES["exit 124 when the tests ran out of time"]
        given = gate.decide(jobs, attempt, RUNNER, fails)
        self.assertEqual(given.message, '::warning::UNKNOWN: the log of "Build and test" in Attempt 1 of this job could '
                                        "not be read (OSError). This step cannot tell whether the last build ran out of "
                                        "time, so this re-run builds as usual.")
        given = gate.judged(dict(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID="1"), fails, 2)
        self.assertEqual(given.message, "::warning::UNKNOWN: the jobs of run 1 could not be read (OSError). This step "
                                        "cannot tell whether the last build ran out of time, so this re-run builds as usual.")


if __name__ == "__main__":
    unittest.main()
