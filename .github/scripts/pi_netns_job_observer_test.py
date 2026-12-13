"""Owned-process fixtures; no GitHub requests, workflow dispatch or job cancellation.

Display fixtures follow cli/cli v2.98.0 pkg/cmd/run/watch/watch_test.go and
pkg/cmd/run/shared/{presentation.go,presentation_test.go,shared.go}. The exact
prototype job name replaces upstream's example name; these are not hosted logs.
The API fixture follows GitHub's documented Get a job for a workflow run schema.
"""
import copy
import importlib.util
import json
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
HERE = Path(__file__).absolute().parent
REF = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
HEAD = "1111111111111111111111111111111111111111"
WATCH_ARGS = ["run", "watch", "991", "--interval", "15", "--repo", "cybermonklabs/legion"]
API_ARGS = ["api", "--hostname", "github.com", "--method", "GET",
            "repos/cybermonklabs/legion/actions/jobs/725"]
PROGRESS = (
    "Refreshing run status every 15 seconds. Press Ctrl+C to quit.\n\n"
    "* scratch/infra-8856-netns-prototype-85b8b356 CI · 991\n"
    "Triggered via workflow_dispatch about 1 minute ago\n\nJOBS\n"
    "✓ unrelated in 1m0s (ID 726)\n"
    "* pi-envoy / pi-envoy-share (ID 725)\n"
    "  ✓ pi-envoy / pi-envoy-share in 1m0s (ID 725)\n"
)
TERMINAL = "✓ pi-envoy / pi-envoy-share in 1m0s (ID 725)\n"
JOB = {
    "id": 725, "run_id": 991, "run_attempt": 1,
    "run_url": "https://api.github.com/repos/cybermonklabs/legion/actions/runs/991",
    "node_id": "J_fixture", "head_sha": "1111111111111111111111111111111111111111",
    "url": "https://api.github.com/repos/cybermonklabs/legion/actions/jobs/725",
    "html_url": "https://github.com/cybermonklabs/legion/actions/runs/991/job/725",
    "status": "completed", "conclusion": "success",
    "created_at": "2026-12-13T00:00:00Z", "started_at": "2026-12-13T00:00:00Z",
    "completed_at": "2026-12-13T00:01:00Z", "name": "pi-envoy / pi-envoy-share",
    "steps": [{"name": "owned fixture", "status": "completed", "conclusion": "success",
               "number": 1, "started_at": "2026-12-13T00:00:00Z",
               "completed_at": "2026-12-13T00:01:00Z"}],
    "check_run_url": "https://api.github.com/repos/cybermonklabs/legion/check-runs/725",
    "labels": ["ubuntu-24.04"], "runner_id": 1, "runner_name": "owned-fixture",
    "runner_group_id": 1, "runner_group_name": "Default", "workflow_name": "CI",
    "head_branch": "scratch/infra-8856-netns-prototype-85b8b356",
}


def fixture_gh():
    directory = Path(os.environ["OBSERVER_FIXTURE"])
    config = json.loads((directory / "fixture.json").read_text())
    args = sys.argv[2:]
    with (directory / "calls.jsonl").open("a") as output:
        output.write(json.dumps({"argv": args, "pid": os.getpid()}) + "\n")
    if os.environ.get("GH_HOST") != "github.com" or "GH_FORCE_TTY" in os.environ or "GH_DEBUG" in os.environ:
        return 99
    if args == WATCH_ARGS:
        (directory / "watch.pid").write_text(str(os.getpid()))
        if config.get("ignore_term"):
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
        if config.get("ready_fifo"):
            with open(config["ready_fifo"], "wb", buffering=0) as output:
                output.write(b"ready")
        for chunk in config["chunks"]:
            os.write(1, bytes.fromhex(chunk))
        if config.get("watch_signal"):
            os.kill(os.getpid(), config["watch_signal"])
        if config.get("watch_exit") is not None:
            return config["watch_exit"]
        while True:
            signal.pause()
    if args == API_ARGS:
        watch_pid = int((directory / "watch.pid").read_text())
        if Path(f"/proc/{watch_pid}").exists():
            return 97
        if config.get("api_ready_fifo"):
            with open(config["api_ready_fifo"], "wb", buffering=0) as output:
                output.write(b"ready")
        if config.get("api_hang"):
            while True:
                signal.pause()
        os.write(2, b"untrusted-error-token-must-not-be-printed\n")
        os.write(1, config.get("api_raw", json.dumps(config["job"])).encode())
        return config.get("api_exit", 0)
    return 98


if __name__ == "__main__" and sys.argv[1:2] == ["--fixture-gh"]:
    sys.exit(fixture_gh())

SPEC = importlib.util.spec_from_file_location("pi_netns_job_observer", HERE / "pi_netns_job_observer.py")
observer = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(observer)


class ObserverControls(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(
            dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"))
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name)
        gh = self.directory / "gh"
        gh.write_text("#!" + sys.executable + "\nimport runpy, sys\n"
                      "sys.argv = [" + repr(str(Path(__file__).absolute())) +
                      ", '--fixture-gh', *sys.argv[1:]]\n"
                      "runpy.run_path(sys.argv[0], run_name='__main__')\n")
        gh.chmod(0o700)
        self.environment = dict(os.environ, PATH=str(self.directory) + os.pathsep + os.environ["PATH"],
                                OBSERVER_FIXTURE=str(self.directory), PYTHONDONTWRITEBYTECODE="1")
        self.config = {"chunks": [(PROGRESS + TERMINAL + "* still running (ID 727)\n").encode().hex()],
                       "job": copy.deepcopy(JOB)}
        self.children = []
        self.popen = subprocess.Popen

    def save(self):
        (self.directory / "fixture.json").write_text(json.dumps(self.config))

    def calls(self):
        path = self.directory / "calls.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def observe(self, timeout=5, source=None, leg=1):
        self.save()

        def spawn(*args, **kwargs):
            child = self.popen(*args, **kwargs)
            self.children.append(child)
            return child

        with mock.patch.dict(os.environ, self.environment, clear=True), \
                mock.patch.object(observer.subprocess, "Popen", side_effect=spawn):
            receipt = observer.observe(991, HEAD, 1, timeout, source, leg)
        for child in self.children:
            self.assertIsNotNone(child.returncode, "owned child not reaped")
            with self.assertRaises(ChildProcessError):
                os.waitpid(child.pid, os.WNOHANG)
        return receipt

    def unavailable(self, receipt, code):
        self.assertEqual(receipt["observation"], "unavailable")
        self.assertEqual(receipt["error"], code)
        self.assertFalse(receipt["stage_pass"])
        self.assertEqual(receipt["artifact"]["state"], "not-downloaded")

    def test_wakes_on_pi_job_without_waiting_for_unrelated_workflow(self):
        receipt = self.observe()
        self.assertEqual(receipt["observation"], "completed")
        self.assertIsNone(receipt["error"])
        self.assertEqual(receipt["job"], {
            "run_id": 991, "job_id": 725, "run_attempt": 1,
            "name": "pi-envoy / pi-envoy-share", "status": "completed", "conclusion": "success",
            "head_sha": HEAD, "ref": REF,
            "reference": "https://github.com/cybermonklabs/legion/actions/runs/991/job/725",
        })
        self.assertFalse(receipt["stage_pass"])
        self.assertEqual([row["argv"] for row in self.calls()], [WATCH_ARGS, API_ARGS])
        self.assertEqual(self.children[0].returncode, -signal.SIGTERM)

    def test_terminal_failure_cancelled_skipped_and_neutral_never_pass_a_stage(self):
        for marker, conclusion in (("X", "failure"), ("X", "cancelled"), ("X", "timed_out"),
                                   ("-", "skipped"), ("-", "neutral")):
            with self.subTest(conclusion=conclusion):
                self.config["chunks"] = [("JOBS\n" + marker +
                                          " pi-envoy / pi-envoy-share (ID 725)\n").encode().hex()]
                self.config["job"]["conclusion"] = conclusion
                receipt = self.observe()
                self.assertEqual(receipt["observation"], "completed")
                self.assertEqual(receipt["job"]["conclusion"], conclusion)
                self.assertFalse(receipt["stage_pass"])

    def test_unicode_and_sgr_split_across_reads_preserve_exact_job_identity(self):
        display = ("JOBS\r\n\x1b[32m✓\x1b[0m \x1b[1mpi-envoy / pi-envoy-share\x1b[0m"
                   " in 1m0s (ID \x1b[36m725\x1b[0m)\r\n").encode()
        self.config["chunks"] = [display[:8].hex(), display[8:10].hex(), display[10:24].hex(),
                                 display[24:].hex()]
        self.assertEqual(self.observe()["observation"], "completed")

    def test_progress_unrelated_steps_and_annotation_impostors_cannot_wake(self):
        self.config["chunks"] = [(PROGRESS +
            "✓ pi-envoy / pi-envoy-share-extra in 1m0s (ID 725)\n"
            "✓ pi-envoy-share in 1m0s (ID 725)\n"
            "✓ pi-envoy / pi-envoy-share in 1m0s (ID 725) trailing\n"
            "\nANNOTATIONS\n" + TERMINAL).encode().hex()]
        self.config["watch_exit"] = 0
        self.unavailable(self.observe(), "watch-ended-without-terminal-hint")
        self.assertEqual([row["argv"] for row in self.calls()], [WATCH_ARGS])

    def test_terminal_line_outside_jobs_section_is_not_a_hint(self):
        self.config.update(chunks=[TERMINAL.encode().hex()], watch_exit=0)
        self.unavailable(self.observe(), "watch-ended-without-terminal-hint")

    def test_cursor_nul_backspace_and_non_utf8_output_refuse_instead_of_splicing(self):
        for raw in (b"\x1b[2K", b"\x00", b"\x08", b"\xff", b"\r", "\u202e".encode()):
            with self.subTest(raw=raw):
                self.config["chunks"] = [(b"JOBS\n" + raw + TERMINAL.encode()).hex()]
                receipt = self.observe()
                self.assertEqual(receipt["observation"], "unavailable")
                self.assertIn(receipt["error"], ("watch-control-output", "watch-invalid-utf8"))
                self.assertIsNone(receipt["job"])

    def test_unterminated_terminal_line_is_not_a_hint(self):
        self.config.update(chunks=[("JOBS\n" + TERMINAL.rstrip("\n")).encode().hex()], watch_exit=0)
        self.unavailable(self.observe(), "watch-ended-without-terminal-hint")

    def test_overlong_stream_line_is_unavailable(self):
        self.config["chunks"] = [(b"JOBS\n" + b"x" * 65537).hex()]
        self.unavailable(self.observe(), "watch-line-too-long")

    def test_job_run_head_ref_attempt_status_and_marker_mismatch_refuse(self):
        cases = (("id", 724, "job-id-mismatch"), ("run_id", 992, "run-id-mismatch"),
                 ("name", "pi-envoy-share", "job-name-mismatch"),
                 ("head_sha", "2222222222222222222222222222222222222222", "head-mismatch"),
                 ("head_branch", "main", "ref-mismatch"),
                 ("run_attempt", 2, "run-attempt-mismatch"),
                 ("status", "in_progress", "job-not-terminal"),
                 ("conclusion", None, "job-not-terminal"),
                 ("conclusion", "failure", "terminal-marker-mismatch"),
                 ("html_url", "https://example.invalid/job/725", "job-reference-mismatch"),
                 ("run_url", "https://example.invalid/run/991", "run-reference-mismatch"),
                 ("run_id", True, "run-id-mismatch"))
        for field, value, error in cases:
            with self.subTest(field=field, value=value):
                self.config["job"] = copy.deepcopy(JOB)
                self.config["job"][field] = value
                self.unavailable(self.observe(), error)

    def test_inherited_host_tty_and_debug_cannot_change_the_observer(self):
        self.environment.update(GH_HOST="example.invalid", GH_FORCE_TTY="120", GH_DEBUG="api")
        self.assertEqual(self.observe()["observation"], "completed")

    def test_malformed_and_failed_structured_read_do_not_expose_output(self):
        for changes, error in (({"api_raw": "not-json-token"}, "job-read-invalid-json"),
                               ({"api_raw": "[]"}, "job-read-invalid-json"),
                               ({"api_raw": "[" * 1100 + "0" + "]" * 1100}, "job-read-invalid-json"),
                               ({"api_exit": 1}, "job-read-failed")):
            with self.subTest(error=error):
                self.config.pop("api_raw", None)
                self.config.pop("api_exit", None)
                self.config.update(changes)
                receipt = self.observe()
                self.unavailable(receipt, error)
                self.assertNotIn("token", json.dumps(receipt))

    def test_timeout_stops_and_reaps_only_owned_watch_child(self):
        sentinel = self.popen([sys.executable, "-c", "import signal; signal.pause()"])
        try:
            self.config["chunks"] = [PROGRESS.encode().hex()]
            self.unavailable(self.observe(timeout=2), "observer-timeout")
            self.assertIsNone(sentinel.poll())
            self.assertEqual([row["argv"] for row in self.calls()], [WATCH_ARGS])
        finally:
            sentinel.terminate()
            sentinel.wait(timeout=5)

    def test_cleanup_kills_a_watch_child_that_ignores_termination(self):
        self.config["ignore_term"] = True
        self.assertEqual(self.observe()["observation"], "completed")
        self.assertEqual(self.children[0].returncode, -signal.SIGKILL)

    def test_structured_read_hang_obeys_the_same_overall_deadline(self):
        self.config["api_hang"] = True
        self.unavailable(self.observe(timeout=2), "observer-timeout")
        self.assertEqual(len(self.children), 2)

    def test_structured_read_output_is_bounded(self):
        self.config["api_raw"] = "x" * 262145
        self.unavailable(self.observe(), "job-read-too-large")

    def test_watch_error_and_already_completed_run_cannot_confirm_from_ui(self):
        for changes in ({"watch_exit": 1}, {"watch_signal": signal.SIGKILL},
                        {"watch_exit": 0, "chunks": [
                            b"Run CI (991) has already completed with 'success'\n".hex()]}):
            with self.subTest(changes=changes):
                self.config["chunks"] = [PROGRESS.encode().hex()]
                self.config.pop("watch_exit", None)
                self.config.pop("watch_signal", None)
                self.config.update(changes)
                self.unavailable(self.observe(), "watch-ended-without-terminal-hint")
                self.assertNotEqual(self.calls()[-1]["argv"], API_ARGS)

    def test_missing_gh_and_invalid_identity_are_unavailable_without_api_reads(self):
        with mock.patch.dict(os.environ, dict(self.environment, PATH=str(self.directory / "missing")), clear=True):
            self.unavailable(observer.observe(991, HEAD, 1, 5), "gh-unavailable")
        for args in ((0, HEAD, 1, 5), (991, "not-a-head", 1, 5), (991, HEAD, 0, 5),
                     (991, HEAD, 1, 1801)):
            self.unavailable(observer.observe(*args), "invalid-expected-identity-or-timeout")
        self.assertEqual(self.calls(), [])

    def launch_cli(self, *args):
        self.save()
        return self.popen([sys.executable, "-B", str(HERE / "pi_netns_job_observer.py"), *args],
                          env=self.environment, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)

    def test_cli_receipt_and_wrong_input_do_not_print_untrusted_data(self):
        child = self.launch_cli("991", "--expected-head", HEAD, "--expected-attempt", "1")
        stdout, stderr = child.communicate(timeout=10)
        self.assertEqual(child.returncode, 0)
        self.assertEqual(json.loads(stdout)["observation"], "completed")
        self.assertEqual(stderr, b"")
        child = self.launch_cli("not-a-run", "--expected-head", HEAD, "--expected-attempt", "1")
        stdout, stderr = child.communicate(timeout=5)
        self.assertEqual(child.returncode, 2)
        self.assertEqual(json.loads(stdout)["error"], "invalid-arguments")
        self.assertEqual(stderr, b"")

    def test_cli_signals_preserve_signal_exit_and_reap_owned_children(self):
        for target in ("watch", "api"):
            for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                with self.subTest(target=target, signum=signum):
                    fifo = self.directory / f"{target}-{signum}.fifo"
                    os.mkfifo(fifo)
                    descriptor = os.open(fifo, os.O_RDONLY | os.O_NONBLOCK)
                    self.config.pop("ready_fifo", None)
                    self.config.pop("api_ready_fifo", None)
                    self.config["chunks"] = [(PROGRESS + (TERMINAL if target == "api" else "")).encode().hex()]
                    self.config["api_hang"] = target == "api"
                    self.config["api_ready_fifo" if target == "api" else "ready_fifo"] = str(fifo)
                    child = self.launch_cli("991", "--expected-head", HEAD, "--expected-attempt", "1")
                    try:
                        with selectors.DefaultSelector() as selector:
                            selector.register(descriptor, selectors.EVENT_READ)
                            self.assertTrue(selector.select(5), "fixture did not start")
                            self.assertEqual(os.read(descriptor, 5), b"ready")
                        child.send_signal(signum)
                        stdout, stderr = child.communicate(timeout=5)
                        self.assertEqual(child.returncode, -signum)
                        receipt = json.loads(stdout)
                        self.unavailable(receipt, "observer-interrupted")
                        self.assertEqual(receipt["signal"], signum)
                        self.assertEqual(stderr, b"")
                        for row in self.calls():
                            self.assertFalse(Path(f"/proc/{row['pid']}").exists())
                    finally:
                        os.close(descriptor)
                        if child.poll() is None:
                            child.kill()
                            child.wait(timeout=5)


    def test_host_job_wakes_only_for_its_bound_source_and_artifact(self):
        self.config["chunks"] = [("JOBS\n✓ pi-envoy / pi-envoy-share (ID 726)\n"
                                  "✓ sessions-script / sessions-script (ID 725)\n").encode().hex()]
        self.config["job"].update(name="sessions-script / sessions-script",
                                   head_branch="scratch/infra-8856-own-servers-sessions-script")
        result = self.observe(source="sessions-script")
        self.assertEqual(result["observation"], "completed")
        self.assertEqual(result["expected"]["ref"], "refs/heads/scratch/infra-8856-own-servers-sessions-script")
        self.assertEqual(result["artifact"]["name"], "namespace-prototype-sessions-script-sessions-script-1")
        self.assertFalse(result["stage_pass"])
        self.config["job"]["head_branch"] = "scratch/infra-8856-own-servers-pi-envoy"
        self.unavailable(self.observe(source="sessions-script"), "ref-mismatch")

    def test_unknown_source_and_wrong_matrix_leg_start_no_child(self):
        for source, leg in (("dispatch-browser-alone", 1), ("sessions-script", 2), ("daemon-go-legs", 4)):
            with self.subTest(source=source, leg=leg):
                result = observer.observe(991, HEAD, 1, source=source, leg=leg)
                self.assertEqual(result["error"], "invalid-host-source-or-leg")
                self.assertIsNone(result["hint"])


if __name__ == "__main__":
    unittest.main()
