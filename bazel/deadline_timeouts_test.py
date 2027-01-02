import contextlib
import io
import itertools
import json
import os
import select
import signal
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from xml.etree import ElementTree

from bazel_patterns import RuleGraph
from size_ratchet import (
    CI_WORKFLOW,
    RC,
    check_deadlines,
    limits,
    timeout_caps,
    workflow_timeout_pins,
)

REPO = Path(__file__).resolve().parent.parent
WORKFLOW = (
    "jobs:\n  ci:\n    steps:\n      - run: |\n"
    "          bazel test //a:all \\\n"
    "            --test_timeout=60,300,900,4200\n"
)


def rule(label, deadline=None, timeout=None, size=None, tags=(), kind="sh_test", default_timeout=None, wrapper=None):
    """One rule as the query prints it. default_timeout is a timeout Bazel prints that the rule does not set.
    wrapper is the first arg the test macros give deadline.sh, the seconds it runs the test under: the
    src of an sh_test, and the executable of a timed_service_test, which names it in no srcs."""
    tags = list(tags) + ([f"deadline:{deadline}"] if deadline is not None else [])
    attributes = [{"name": "tags", "stringListValue": tags}]
    if timeout is not None:
        attributes.append({"name": "timeout", "stringValue": timeout, "explicitlySpecified": True})
    elif default_timeout is not None:
        attributes.append({"name": "timeout", "stringValue": default_timeout, "explicitlySpecified": False})
    if size is not None:
        attributes.append({"name": "size", "stringValue": size, "explicitlySpecified": True})
    if wrapper is not None:
        if kind != "timed_service_test":
            attributes.append({"name": "srcs", "stringListValue": ["//bazel/sh:deadline.sh"]})
        attributes.append({"name": "args", "stringListValue": [str(wrapper), "$(rootpath :inner)", "-test.v"]})
    return {"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}


class DeadlineTimeoutsTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.workflow = self.root / ".github/workflows/ci.yaml"
        self.workflow.parent.mkdir(parents=True)
        self.workflow.write_text(WORKFLOW)
        (self.root / ".bazelrc").write_text("test:ci --test_timeout=60,300,900,4200\n")

    def run_check(self, rules, *, workflow=None, root=None):
        if workflow is not None:
            self.workflow.write_text(workflow)
        root = root or self.root
        caps = timeout_caps(limits(root / RC, required=False), workflow_timeout_pins(root / CI_WORKFLOW))
        graph = RuleGraph(json.dumps(item) for item in rules)
        problems = []
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            status = check_deadlines(graph, caps, problems)
        diagnostics = "".join(f"::error::{problem}\n" for problem in problems)
        return status, out.getvalue() + diagnostics, diagnostics

    def test_timeouts_that_hold_their_deadlines_pass(self):
        status, out, _ = self.run_check([
            rule("//a:long_test", deadline=900, timeout="long"),
            rule("//a:eternal_test", deadline=4200, timeout="eternal"),
            rule("//a:plain_test", timeout="short"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 2 tests with a deadline runs under a timeout that holds it", out)

    def test_a_deadline_equal_to_its_timeouts_seconds_passes(self):
        status, out, _ = self.run_check([rule("//a:edge_test", deadline=300, timeout="moderate")])
        self.assertEqual(status, 0, out)

    def test_a_deadline_longer_than_its_timeout_fails_by_name(self):
        # The test macros give a test whose call gives no timeout the one it runs under: short.
        status, out, _ = self.run_check([
            rule("//a:held_test", deadline=900, timeout="long"),
            rule("//a:cut_test", deadline=900, timeout="short"),
            rule("//a:manual_test", deadline=120, timeout="short", tags=["manual"]),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://a:cut_test: its deadline of 900 s is longer than its timeout short (60 s), so '
                      'Bazel ends it before its deadline: give it timeout = "long"', out)
        self.assertIn('::error:://a:manual_test: its deadline of 120 s is longer than its timeout short (60 s)', out)
        self.assertNotIn("//a:held_test", out)
        self.assertIn("2 of the 3 tests with a deadline run under a timeout shorter than it", out)

    def test_a_size_gives_the_timeout_where_no_timeout_is_set(self):
        status, out, _ = self.run_check([
            rule("//a:large_test", deadline=900, size="large"),
            rule("//a:small_test", deadline=120, size="small"),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('//a:small_test: its deadline of 120 s is longer than its timeout short (60 s), so Bazel ends '
                      'it before its deadline: give it timeout = "moderate"', out)
        self.assertNotIn("//a:large_test", out)

    def test_a_rule_that_sets_neither_runs_under_bazels_moderate(self):
        # Bazel prints a timeout the rule does not set; the check reads the one Bazel applies.
        status, out, _ = self.run_check([
            rule("//a:fits_test", deadline=300, default_timeout="short"),
            rule("//a:over_test", deadline=301),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn('//a:over_test: its deadline of 301 s is longer than its timeout moderate (300 s), so Bazel '
                      'ends it before its deadline: give it timeout = "long"', out)
        self.assertNotIn("//a:fits_test", out)

    def test_a_deadline_no_category_holds_fails_naming_the_longest(self):
        status, out, _ = self.run_check([rule("//a:endless_test", deadline=5000, timeout="eternal")])
        self.assertEqual(status, 1, out)
        self.assertIn("//a:endless_test: its deadline of 5000 s is longer than its timeout eternal (4200 s), so Bazel "
                      "ends it before its deadline: no category holds it: give it a deadline of at most 4200 s", out)

    def test_rules_that_are_no_test_or_carry_no_deadline_are_not_read(self):
        status, out, _ = self.run_check([
            rule("//a:files", deadline=900, timeout="short", kind="filegroup"),
            rule("//a:undated_test", timeout="short"),
            rule("//a:dated_test", deadline=60, timeout="short"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 1 tests with a deadline", out)

    def test_only_the_named_cut_fixture_is_not_read(self):
        fixture = "//bazel/go/testdata/wrapped:cut_deadline_test"
        status, out, _ = self.run_check([
            rule(fixture, deadline=120, timeout="short"),
            rule("//a:held_test", deadline=120, timeout="moderate"),
        ])
        self.assertEqual(status, 0, out)
        self.assertIn("each of the 1 tests with a deadline runs under a timeout that holds it; 1 cut fixture(s) "
                      "not read", out)
        # A tag claims nothing: another target with a deadline its timeout cuts still fails.
        status, out, _ = self.run_check([rule("//a:claims_test", deadline=120, timeout="short",
                                              tags=["deadline-cut"])])
        self.assertEqual(status, 1, out)
        self.assertIn("//a:claims_test: its deadline of 120 s is longer than its timeout short (60 s)", out)
        status, _, err = self.run_check([rule(fixture, deadline=120, timeout="short")])
        self.assertEqual(status, 2)
        self.assertIn("UNKNOWN", err)

    def test_inventory_graph_rejects_a_deadline_above_the_workflow_pin_and_accepts_equality(self):
        for seconds, expected in ((901, 1), (900, 0)):
            with self.subTest(seconds=seconds):
                status, out, err = self.run_check(
                    [rule("//a:planted_test", deadline=seconds, timeout="long")]
                )
                self.assertEqual(status, expected, out + err)
                if expected:
                    self.assertIn("//a:planted_test: its deadline of 901 s is longer than its timeout long (900 s)", out)

    def test_inventory_graph_reads_the_workflow_runfile(self):
        status, out, err = self.run_check(
            [rule("//a:planted_test", deadline=1, timeout="short")], root=REPO
        )
        self.assertEqual(status, 0, out + err)

    def test_a_lower_workflow_pin_bounds_the_graph_even_with_the_retired_script_present(self):
        leg = self.root / ".github/scripts/ci-leg.sh"
        leg.parent.mkdir(parents=True)
        leg.write_text("bazel test --test_timeout=$not_a_pin //pkg:all\n")
        workflow = WORKFLOW.replace(",900,", ",600,")
        for seconds, expected in ((601, 1), (600, 0)):
            with self.subTest(seconds=seconds):
                status, out, err = self.run_check(
                    [rule("//a:long_test", deadline=seconds, timeout="long")], workflow=workflow
                )
                self.assertEqual(status, expected, out + err)
                if expected:
                    self.assertIn("//a:long_test: its deadline of 601 s is longer than its timeout long (600 s)", out)

    def test_a_deadline_longer_than_deadline_sh_is_given_fails_by_name(self):
        # Each timeout holds 900 s; deadline.sh, an sh_test's src or a timed_service_test's executable,
        # is given 600 by two of them.
        status, out, _ = self.run_check([
            rule("//a:given_test", deadline=900, timeout="long", wrapper=900),
            rule("//a:cut_run_test", deadline=900, timeout="long", wrapper=600),
            rule("//a:timed_test", deadline=900, timeout="long", wrapper=600, kind="timed_service_test"),
        ])
        self.assertEqual(status, 1, out)
        for name in ("//a:cut_run_test", "//a:timed_test"):
            self.assertIn(f"::error::{name}: its deadline of 900 s is longer than the 600 s deadline.sh runs it "
                          "under (its first arg), so deadline.sh ends it before its deadline: give deadline.sh the "
                          "deadline as its first arg, or a shorter deadline", out)
        self.assertNotIn("//a:given_test", out)
        self.assertIn("2 of the 3 tests with a deadline run under a timeout shorter than it", out)

    def test_reporting_deadline_keeps_the_real_deadline_argument_checked(self):
        for deadline_arg, expected in (("900", 0), ("600", 1), ("invalid", 2)):
            with self.subTest(deadline_arg=deadline_arg):
                record = rule("//a:timed_command", deadline=900, timeout="long", wrapper=deadline_arg)
                record["rule"]["attribute"].append({
                    "name": "env",
                    "stringDictValue": [{"key": "LEGION_COMMAND_CASE", "value": "$(rlocationpath //bazel/sh:command-result.sh)"}],
                })
                status, out, err = self.run_check([record])
                self.assertEqual(status, expected, out + err)
                if expected == 1:
                    self.assertIn("//a:timed_command: its deadline of 900 s is longer than the 600 s", out)
                elif expected == 2:
                    self.assertIn("//a:timed_command runs under //bazel/sh:deadline.sh", err)

    def test_a_deadline_shorter_than_deadline_sh_is_given_fails_by_name(self):
        # The ratchet compares the tag; deadline.sh, given more, lets the run go past it.
        status, out, _ = self.run_check([
            rule("//a:given_test", deadline=600, timeout="long", wrapper=600),
            rule("//a:loose_run_test", deadline=600, timeout="long", wrapper=900),
            rule("//a:loose_timed_test", deadline=600, timeout="long", wrapper=900, kind="timed_service_test"),
        ])
        self.assertEqual(status, 1, out)
        for name in ("//a:loose_run_test", "//a:loose_timed_test"):
            self.assertIn(f"::error::{name}: its deadline of 600 s is shorter than the 900 s deadline.sh runs it under "
                          "(its first arg), so it may run past the deadline its tag gives, the limit the ratchet "
                          "compares: give deadline.sh the deadline as its first arg", out)
        self.assertNotIn("//a:given_test", out)
        self.assertIn("2 of the 3 tests with a deadline carry one shorter than deadline.sh's first arg", out)
        self.assertNotIn("run under a timeout shorter than it", out)

    def test_each_kind_of_deadline_fault_is_counted_apart(self):
        status, out, _ = self.run_check([
            rule("//a:cut_run_test", deadline=900, timeout="long", wrapper=600),
            rule("//a:loose_run_test", deadline=600, timeout="long", wrapper=900),
            rule("//a:given_test", deadline=600, timeout="long", wrapper=600),
        ])
        self.assertEqual(status, 1, out)
        self.assertIn("1 of the 3 tests with a deadline run under a timeout shorter than it; 1 of the 3 tests with a "
                      "deadline carry one shorter than deadline.sh's first arg", out)

    def test_an_unreadable_deadline_sh_argument_fails_as_unreadable(self):
        status, _, err = self.run_check([rule("//a:odd_test", deadline=60, timeout="short", wrapper="$(SECONDS)")])
        self.assertEqual(status, 2)
        self.assertIn("//a:odd_test runs under //bazel/sh:deadline.sh, whose first arg '$(SECONDS)' is no deadline "
                      "of whole seconds above 0", err)

    def test_an_unpinned_workflow_command_uses_the_rc_cap(self):
        workflow = "jobs:\n  ci:\n    steps:\n      - run: bazel test --config=ci //a:all\n"
        for seconds, expected in ((900, 0), (901, 1)):
            with self.subTest(seconds=seconds):
                status, out, err = self.run_check(
                    [rule("//a:held_test", deadline=seconds, timeout="long")], workflow=workflow
                )
                self.assertEqual(status, expected, out + err)
                if expected:
                    self.assertIn("deadline of 901 s is longer than its timeout long (900 s)", out)

    def test_an_unconfigured_workflow_command_uses_bazels_default_cap(self):
        workflow = "jobs:\n  ci:\n    steps:\n      - run: bazel test //a:all\n"
        status, out, err = self.run_check(
            [rule("//a:held_test", deadline=3601, timeout="eternal")], workflow=workflow
        )
        self.assertEqual(status, 1, out + err)
        self.assertIn("deadline of 3601 s is longer than its timeout eternal (3600 s)", out)

    def test_an_unreadable_deadline_fails_as_unreadable(self):
        for tags in (["deadline:900", "deadline:60"], ["deadline:soon"], ["deadline:0"]):
            with self.subTest(tags=tags):
                status, _, err = self.run_check([rule("//a:odd_test", timeout="long", tags=tags)])
                self.assertEqual(status, 2)
                self.assertIn("//a:odd_test carries the deadline tags", err)

    def test_an_answer_with_no_deadline_is_unknown_not_a_pass(self):
        status, out, err = self.run_check([rule("//a:undated_test", timeout="short")])
        self.assertEqual(status, 2, out)
        self.assertIn("UNKNOWN: no test of the 1 rules in the answer carries a deadline:<seconds> tag", err)


class CommandReportTest(unittest.TestCase):
    def test_reported_commands_wait_for_workload_after_external_term(self):
        workload = """
import signal
import sys
import time
from pathlib import Path

def stop(*_):
    time.sleep(0.1)
    Path("stopped").touch()
    sys.exit(7)

signal.signal(signal.SIGTERM, stop)
print("ready", flush=True)
time.sleep(10)
"""
        for launcher, target in itertools.product(("command", "deadline"), ("pid", "group")):
            with self.subTest(launcher=launcher, target=target), tempfile.TemporaryDirectory() as scratch:
                root = Path(scratch)
                report = root / "test.xml"
                env = os.environ | {"XML_OUTPUT_FILE": str(report)}
                if launcher == "deadline":
                    env |= {"TEST_SRCDIR": str(REPO), "LEGION_COMMAND_CASE": "bazel/sh/command-result.sh"}
                    cmd = [REPO / "bazel/sh/deadline.sh", "10", sys.executable, "-c", workload]
                else:
                    script = root / "workload"
                    script.write_text(f"#!{sys.executable}\n{workload}")
                    script.chmod(0o700)
                    env["TEST_SRCDIR"] = str(root)
                    cmd = [REPO / "bazel/sh/command-result.sh", "workload"]
                with subprocess.Popen(cmd, cwd=root, env=env, stdout=subprocess.PIPE,
                                      start_new_session=True) as child:
                    self.assertTrue(select.select([child.stdout], [], [], 5)[0])
                    self.assertEqual(child.stdout.readline(), b"ready\n")
                    if target == "pid":
                        child.terminate()
                    else:
                        os.killpg(child.pid, signal.SIGTERM)
                    self.assertEqual(child.wait(timeout=5), 7)
                    self.assertTrue((root / "stopped").is_file())
                self.assertTrue(report.is_file(), "the supervisor exited without a timing report")
                case, = ElementTree.parse(report).getroot().iter("testcase")
                self.assertGreater(float(case.get("time")), 0)
                self.assertIsNotNone(case.find("failure"))

    def test_a_command_case_records_the_deadline_its_command_ran_under(self):
        for launcher, status in itertools.product(("deadline", "command"), (0, 7)):
            with self.subTest(launcher=launcher, status=status), tempfile.TemporaryDirectory() as scratch:
                root = Path(scratch)
                report = root / "test.xml"
                workload = f"import sys; sys.exit({status})"
                if launcher == "deadline":
                    cmd = [REPO / "bazel/sh/deadline.sh", "800", sys.executable, "-c", workload]
                    env = self._deadline_environment(report)
                else:
                    script = root / "workload"
                    script.write_text(f"#!{sys.executable}\n{workload}\n")
                    script.chmod(0o700)
                    cmd = [REPO / "bazel/sh/command-result.sh", "workload"]
                    env = os.environ | {"XML_OUTPUT_FILE": str(report), "TEST_SRCDIR": str(root)}
                result = subprocess.run(cmd, cwd=root, env=env, capture_output=True, text=True, timeout=10,
                                        start_new_session=True)
                self.assertEqual(result.returncode, status, result.stderr)
                self._assert_exit_report(report, status)
                case, = ElementTree.parse(report).getroot().iter("testcase")
                deadlines = [prop.get("value") for prop in case.findall("properties/property")
                             if prop.get("name") == "legion.command-deadline"]
                self.assertEqual(deadlines, ["800"] if launcher == "deadline" else [])

    def test_a_command_report_refuses_a_deadline_that_is_no_whole_number_of_seconds(self):
        with tempfile.TemporaryDirectory() as scratch:
            report = Path(scratch) / "test.xml"
            script = ('source "$1"; command_result_start; command_result_deadline=8.5; '
                      'command_result_finish 0')
            result = subprocess.run(["bash", "-c", script, "bash", REPO / "bazel/sh/command-result.sh"],
                                    env=os.environ | {"XML_OUTPUT_FILE": str(report)}, capture_output=True,
                                    text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("the deadline '8.5' is not a whole number of seconds above 0", result.stderr)
            self.assertFalse(report.exists())

    @unittest.skipUnless(hasattr(os, "pidfd_open"), "requires Linux process descriptors")
    def test_a_failed_deadline_cleans_up_its_workload_group(self):
        command = [
            REPO / "bazel/sh/deadline.sh", "10", "bash", "-c",
            "sleep 30 </dev/null >/dev/null 2>&1 & printf '%s\\n' \"$!\"; exit 7",
        ]
        result = subprocess.run(command, env=os.environ | {"XML_OUTPUT_FILE": "", "LEGION_COMMAND_CASE": ""},
                                capture_output=True, text=True, timeout=5, start_new_session=True)
        pid = int(result.stdout)

        self.assertEqual(result.returncode, 7)
        try:
            process = os.pidfd_open(pid)
        except ProcessLookupError:
            return
        try:
            if not select.select([process], [], [], 1)[0]:
                signal.pidfd_send_signal(process, signal.SIGKILL)
                self.fail("the failed command left a running child")
        finally:
            os.close(process)

    @unittest.skipUnless(hasattr(os, "pidfd_open"), "requires Linux process descriptors")
    def test_a_canceled_deadline_cleans_up_its_workload_group_on_success(self):
        self._assert_canceled_deadline_status(0)

    @unittest.skipUnless(hasattr(os, "pidfd_open"), "requires Linux process descriptors")
    def test_deadline_preserves_status_when_timeout_exits_during_term_trap(self):
        for status in (0, 7):
            with self.subTest(status=status):
                self._assert_canceled_deadline_status(status, finish_in_trap=True)

    def test_deadline_preserves_completed_posix_wait_status_after_term(self):
        wrapper = r"""
set -o posix
set -T
trap 'if [ "${status:-}" = "$DEADLINE_FIXTURE_STATUS" ]; then
    trap - DEBUG
    printf "TERM after wait collected %s\n" "$status" >&2
    kill -TERM "$$"
fi' DEBUG
source "$0" "$@"
"""
        for status in (127, 143, 200):
            with self.subTest(status=status), tempfile.TemporaryDirectory() as scratch:
                report = Path(scratch) / "test.xml"
                env = self._deadline_environment(report) | {"DEADLINE_FIXTURE_STATUS": str(status)}
                result = subprocess.run(
                    ["bash", "-c", wrapper, REPO / "bazel/sh/deadline.sh", "10", sys.executable,
                     "-c", "import sys; sys.exit(int(sys.argv[1]))", str(status)],
                    env=env, cwd=scratch, capture_output=True, text=True, timeout=5, start_new_session=True,
                )
                self.assertIn(f"TERM after wait collected {status}\n", result.stderr)
                self.assertEqual(result.returncode, status)
                self._assert_exit_report(report, status)

    def test_deadline_retries_each_interrupted_wait(self):
        workload = """
import signal
import sys

signals = (signal.SIGTERM, signal.SIGHUP)
signal.pthread_sigmask(signal.SIG_BLOCK, signals)
print("ready", flush=True)
for sig in signals:
    print(int(signal.sigwait({sig})), flush=True)
sys.exit(7 if sys.stdin.buffer.read(1) == b"x" else 6)
"""
        with tempfile.TemporaryDirectory() as scratch:
            report = Path(scratch) / "test.xml"
            command = ["bash", "-c", 'set -x; source "$0" "$@"', REPO / "bazel/sh/deadline.sh",
                       "10", sys.executable, "-c", workload]
            with subprocess.Popen(command, cwd=scratch, env=self._deadline_environment(report),
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  start_new_session=True) as supervisor:
                self.assertTrue(select.select([supervisor.stdout], [], [], 5)[0])
                self.assertEqual(supervisor.stdout.readline(), b"ready\n")
                waits = (line for line in supervisor.stderr if line.lstrip(b"+ ").startswith(b"wait "))
                self.assertIsNotNone(next(waits, None), "the deadline did not enter wait")
                for sig in (signal.SIGTERM, signal.SIGHUP):
                    supervisor.send_signal(sig)
                    self.assertIsNotNone(next(waits, None), f"the deadline did not wait again after {sig.name}")
                    self.assertTrue(select.select([supervisor.stdout], [], [], 5)[0])
                    self.assertEqual(supervisor.stdout.readline(), f"{sig.value}\n".encode())
                supervisor.stdin.write(b"x")
                supervisor.stdin.flush()
                self.assertEqual(supervisor.wait(timeout=5), 7)
            self._assert_exit_report(report, 7)

    def test_deadline_reports_a_signaled_workload_without_waiting_again(self):
        workload = "import os, signal; os.kill(os.getpid(), signal.SIGKILL)"
        with tempfile.TemporaryDirectory() as scratch:
            report = Path(scratch) / "test.xml"
            command = [REPO / "bazel/sh/deadline.sh", "10", sys.executable, "-c", workload]
            result = subprocess.run(command, cwd=scratch, env=self._deadline_environment(report),
                                    capture_output=True, text=True, timeout=5, start_new_session=True)
            self.assertEqual(result.returncode, 137)
            self.assertNotIn("ran past its deadline", result.stderr)
            self._assert_exit_report(report, 137)

    def _assert_canceled_deadline_status(self, expected_status, finish_in_trap=False):
        workload = """
import signal
import subprocess
import sys

signal.signal(signal.SIGTERM, signal.SIG_IGN)
child = subprocess.Popen(["sleep", "30"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
termination = {signal.SIGTERM}
signal.pthread_sigmask(signal.SIG_BLOCK, termination)
signal.signal(signal.SIGTERM, signal.SIG_DFL)
print(child.pid, flush=True)
signal.sigwait(termination)
sys.exit(int(sys.argv[1]))
"""
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        report = Path(scratch.name) / "test.xml"
        env = self._deadline_environment(report)
        root = Path(scratch.name)
        if finish_in_trap:
            trap_hook = root / "trap-hook.sh"
            trap_hook.write_text(r"""
if [[ $0 == */bazel/sh/deadline.sh ]]; then
    kill() {
        builtin kill "$@" || return
        if [[ $# == 2 && $1 == -TERM ]]; then
            local limit=$((SECONDS + 4))
            while builtin kill -0 "$2" 2>/dev/null; do
                if ((SECONDS >= limit)); then
                    printf '%s\n' 'timeout PID still alive' > wait-witness
                    return 1
                fi
                IFS= read -r -t 0.01 || :
            done
            printf '%s\n' 'timeout PID gone before TERM trap returned' > wait-witness
        fi
    }
fi
""")
            env["BASH_ENV"] = str(trap_hook)
        command = [REPO / "bazel/sh/deadline.sh", "10", sys.executable, "-c", workload, str(expected_status)]
        with subprocess.Popen(command, cwd=root, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                              start_new_session=True) as supervisor:
            self.assertTrue(select.select([supervisor.stdout], [], [], 5)[0])
            pid = int(supervisor.stdout.readline())
            process = os.pidfd_open(pid)
            try:
                supervisor.terminate()
                status = supervisor.wait(timeout=5)
                if finish_in_trap:
                    witness = root / "wait-witness"
                    self.assertTrue(witness.is_file(), "the deadline's TERM trap did not run")
                    self.assertEqual(witness.read_text().strip(), "timeout PID gone before TERM trap returned")
                self.assertEqual(status, expected_status)
                self._assert_exit_report(report, expected_status)
                self.assertTrue(select.select([process], [], [], 1)[0],
                                "the canceled command left a running child")
            finally:
                if not select.select([process], [], [], 0)[0]:
                    signal.pidfd_send_signal(process, signal.SIGKILL)
                os.close(process)

    def _deadline_environment(self, report):
        return os.environ | {
            "XML_OUTPUT_FILE": str(report),
            "TEST_SRCDIR": str(REPO),
            "LEGION_COMMAND_CASE": "bazel/sh/command-result.sh",
        }

    def _assert_exit_report(self, report, status):
        case, = ElementTree.parse(report).getroot().iter("testcase")
        self.assertGreater(float(case.get("time")), 0)
        failure = case.find("failure")
        if status == 0:
            self.assertIsNone(failure)
        else:
            self.assertIsNotNone(failure)
            self.assertEqual(failure.get("message"), f"command exited {status}")


if __name__ == "__main__":
    unittest.main()
