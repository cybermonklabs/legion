"""Parser/privacy and ordinary-process controls. The tracer is a source-owned stand-in: these
checks never invoke ptrace, PostgreSQL, Chromium, Docker or a hosted capability probe."""

import argparse
import contextlib
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

import yaml

from workflow_expressions import Evaluator, Skipped, evaluated_env, interpolate, runs, text_of

HERE = Path(__file__).absolute().parent
SPEC = importlib.util.spec_from_file_location("host_inputs", HERE / "host_inputs.py")
capture = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(capture)
TREE = HERE.parent.parent / "scripts/e2e/lib/process-tree.sh"
PG_SERVER = HERE.parent.parent / "bazel/postgres/pg_server.sh"

# Synthetic event-time paths; no synthetic trace is stored. The stand-in owns/reaps its child.
FAKE_TRACE = r'''#!/usr/bin/env python3
import os, signal, subprocess, sys, time
args = sys.argv[1:]
command = args[args.index("--") + 1:]
selected_signals = next((arg[7:] for arg in args[:args.index("--")] if arg.startswith("signal=")), "all")
fd = os.open(args[args.index("-o") + 1], os.O_WRONLY)
process = subprocess.Popen(command, close_fds=False)
pid = process.pid
fixture = os.path.realpath(command[command.index("probe") + 2]) if "probe" in command else "/usr/lib/fixture.so"
os.write(fd, (f'{pid} execve("{command[0]}", [""...], 0x1 /* 1 var */) = 0\n'
              f'{pid} read(3<{fixture}>, ""..., 8) = 8\n').encode())
mode = os.environ.get("FAKE_TRACE_MODE", "")
if mode == "leak":
    os.write(fd, b"HOST_INPUT_PRIVATE_PREFLIGHT\n")
if mode == "flood":
    line = f'{pid} read(3<{fixture}>, ""..., 8) = 8\n'.encode()
    for _ in range(1024):
        os.write(fd, line * 128)
code = process.wait()
ending = f"+++ exited with {code} +++" if code >= 0 else f"+++ killed by {signal.Signals(-code).name} +++"
if code >= 0 or selected_signals == "all" or signal.Signals(-code).name in selected_signals.split(","):
    os.write(fd, f"{pid} {ending}\n".encode())
if mode == "linger":
    time.sleep(30)
if mode == "wrong":
    code = 99
os.close(fd)
if code < 0:
    if -code not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(-code, signal.SIG_DFL)
    os.kill(os.getpid(), -code)
sys.exit(code)
'''


class Scratch(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="host-input-controls-",
                                                      dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"))
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)

    def json(self, path):
        return json.loads(Path(path).read_text())


class ParserControls(Scratch):
    def reducer(self, **limits):
        self.payload = self.root / "payload"
        self.payload.write_bytes(b"safe native input")
        return capture.Reducer(capture.Paths(str(self.root)), limits)

    @contextlib.contextmanager
    def proc(self, fd=None, ticks="12345"):
        """Synthetic /proc: parser tests never sample this host's descriptors or processes."""
        original_readlink, original_stat = os.readlink, os.stat

        def readlink(path):
            if str(path).startswith("/proc/"):
                if "/fd/" in str(path) and fd is not None:
                    return str(fd)
                raise FileNotFoundError(str(path))
            return original_readlink(path)

        def stat(path, *args, **kwargs):
            if str(path).startswith("/proc/"):
                raise FileNotFoundError(str(path))
            return original_stat(path, *args, **kwargs)

        with mock.patch.object(capture, "start_ticks", return_value=ticks), \
                mock.patch.object(capture.os, "readlink", side_effect=readlink), \
                mock.patch.object(capture.os, "stat", side_effect=stat):
            yield

    def test_open_read_map_and_open_only_stay_distinct(self):
        reducer = self.reducer()
        other = self.root / "only-opened"
        other.write_bytes(b"other")
        trace = (f'101 openat(AT_FDCWD, "{self.payload}", O_RDONLY) = 3<{self.payload}>\n'
                 f'101 read(3<{self.payload}>, ""..., 32) = 17\n'
                 f'101 mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, 3<{self.payload}>, 0) = 0x10000\n'
                 f'101 openat(AT_FDCWD, "{other}", O_RDONLY) = 4<{other}>\n')
        with self.proc(fd=self.payload):
            for offset in range(0, len(trace), 7):
                reducer.feed(trace[offset:offset + 7].encode())
        reducer.finish()
        accesses = {(row["path"], row["operation"]): row for row in reducer.result()["accesses"]}
        self.assertEqual(accesses[(str(self.payload), "read")]["bytes"], 17)
        self.assertEqual(accesses[(str(self.payload), "map")]["bytes"], 4096)
        self.assertIn((str(other), "open"), accesses)
        self.assertNotIn((str(other), "read"), accesses)
        self.assertEqual(reducer.files[str(self.payload)]["identity"], capture.identity(os.stat(self.payload)))

    def test_delayed_reduction_uses_event_path_not_reused_live_fd_or_exe(self):
        reducer = self.reducer()
        other = self.root / "other"
        other.write_bytes(b"other")
        with self.proc(fd=other):
            reducer.line(f'101 execve("{self.payload}", [""...], 0x1) = 0')
            reducer.line(f'101 read(3<{self.payload}>, ""..., 8) = 8')
            reducer.line(f'101 execve("{other}", [""...], 0x1) = 0')
            reducer.line(f'101 read(3<{other}>, ""..., 9) = 9')
        rows = reducer.result()["accesses"]
        self.assertEqual([(row["path"], row["bytes"]) for row in rows if row["operation"] == "read"],
                         [(str(self.payload), 8), (str(other), 9)])
        self.assertEqual([event["path"] for event in reducer.processes[reducer.current[101]]["execs"]],
                         [str(self.payload), str(other)])

    def test_unfinished_resumed_negative_and_unknown_are_honest(self):
        reducer = self.reducer()
        missing = self.root / "missing"
        with self.proc():
            reducer.feed(f'101 read(3<{self.payload}>, ""..., 32 <unfinished ...>\n'.encode())
            reducer.feed(b"101 <... read resumed>) = 8\n")
            reducer.feed(f'101 openat(AT_FDCWD, "{missing}", O_RDONLY) = -1 EACCES (Permission denied)\n'.encode())
            reducer.feed(b"102 <... read resumed>) = 1\n")
            reducer.feed(b"101 read(0x3, 0x7fff, 0x20 <unfinished ...>\n")
            reducer.feed(b"unrecognized body discarded\n")
        reducer.finish()
        for counter in ("negative_lookup", "denied_path", "unmatched_resume", "unfinished_at_eof", "unrecognized_line"):
            self.assertEqual(reducer.count[counter], 1)
        self.assertIsNone(reducer.files[str(missing)]["identity"])
        self.assertNotIn("discarded", json.dumps(reducer.result()))

    def test_retained_record_bound_stops_recording_but_not_pipe_drain(self):
        reducer = self.reducer(record_bytes=64)
        with self.proc():
            reducer.feed(f'101 read(3<{self.payload}>, ""..., 8) = 8\n'.encode())
        self.assertEqual(reducer.count["record_bound"], 1)
        before = reducer.count["drained_bytes"]
        reducer.feed(b"x" * 65536)
        reducer.finish()
        self.assertEqual(reducer.count["drained_bytes"], before + 65536)
        self.assertEqual(reducer.files, {})
        self.assertTrue(reducer.disabled)

    def test_limits_keep_counting_and_draining(self):
        reducer = self.reducer(trace_bytes=256, line_bytes=64, paths=1, processes=2, accesses=1)
        reducer.feed(b"101 " + b"x" * 100 + b"\n")
        reducer.feed(b"101 read(3, 0x4, 8) = 8\n" * 10)
        before = reducer.count["drained_bytes"]
        reducer.feed(b"x" * 65536)
        reducer.finish()
        self.assertEqual(reducer.count["line_bound"], 1)
        self.assertEqual(reducer.count["byte_bound"], 1)
        self.assertEqual(reducer.count["drained_bytes"], before + 65536)
        self.assertTrue(reducer.eof)
        self.assertLessEqual(len(reducer.buffer), 64)

    def test_path_process_access_exec_and_alias_bounds_are_observable(self):
        reducer = self.reducer(paths=1, processes=1, accesses=1, execs_per_process=1, aliases=1)
        with self.proc():
            reducer.line(f'101 open("{self.root}/alias1", O_RDONLY) = 3<{self.payload}>')
            reducer.line(f'101 open("{self.root}/alias2", O_RDONLY) = 3<{self.payload}>')
            reducer.line(f'101 read(3<{self.payload}>, ""..., 8) = 8')
            reducer.line(f'101 open("{self.root}/other", O_RDONLY) = 4<{self.root}/other>')
            reducer.line(f'101 execve("{self.payload}", [], 0x1) = 0')
            reducer.line(f'101 execve("{self.payload}", [], 0x1) = 0')
            reducer.line('102 execve("/bin/sh", [], 0x1) = 0')
        self.assertGreaterEqual(reducer.count["access_bound"], 1)
        for counter in ("path_bound", "process_bound", "alias_bound", "exec_bound"):
            self.assertEqual(reducer.count[counter], 1)

    def test_pid_reuse_and_clone3_lineage_do_not_invent_thread_flags(self):
        reducer = self.reducer()
        with self.proc():
            reducer.line(f'101 execve("{self.payload}", [], 0x1) = 0')
            reducer.line("101 clone3(0x1, 0x58) = 0x66")
            parent, child = reducer.current[101], reducer.current[102]
            self.assertEqual(reducer.processes[child]["parent"], parent)
            self.assertNotIn("thread", reducer.processes[child])
        with mock.patch.object(capture, "start_ticks", return_value="99999"):
            replacement = reducer.process(101)
        self.assertNotEqual(parent, replacement)
        self.assertEqual(reducer.processes[parent]["start_ticks"], "12345")
        self.assertEqual(reducer.processes[replacement]["start_ticks"], "99999")

    def test_privacy_drops_argv_environment_buffers_and_unsafe_paths(self):
        reducer = self.reducer()
        marker = "PASSWORD_COOKIE_URL_PRIVATE"
        with self.proc():
            reducer.feed(f'101 execve("/bin/sh", ["{marker}"], ["TOKEN={marker}"]) = 0\n'.encode())
            reducer.feed(f'101 read(3, "{marker}", 24) = 24\n'.encode())
            reducer.feed(f'101 unrecognized("{marker}") = 0\n'.encode())
            reducer.feed(f'101 open("/home/user/.config/{marker}", O_RDONLY) = 3</home/user/.config/{marker}>\n'.encode())
        self.assertEqual(reducer.count["privacy_option_failure"], 2)
        self.assertNotIn(marker, json.dumps(reducer.result()))
        with mock.patch.dict(os.environ, {"LANG": "en_US.utf8", "LC_ALL": marker, "TZ": marker + "?secret", "LOCPATH": marker}, clear=True):
            facts = capture.environment()
        self.assertNotIn(marker, json.dumps(facts))
        self.assertEqual(facts["LANG"]["sha256"], hashlib.sha256(b"en_US.utf8").hexdigest())
        self.assertNotIn("sha256", facts["LC_ALL"])
        self.assertTrue(facts["TZ"]["present"])
        self.assertIsNone(capture.Paths().classify("/etc/shadow"))
        self.assertIsNone(capture.Paths().classify("/usr/share/fonts/../../etc/shadow"))
        self.assertEqual(capture.Paths().classify("/usr/share/fontconfig/conf.avail/10-hinting.conf"), ("host", "fontconfig"))

    def test_known_event_paths_survive_dead_process_with_unknown_file_identity(self):
        reducer = self.reducer()
        missing = self.root / "gone"
        with mock.patch.object(capture, "start_ticks", return_value=None), \
                mock.patch.object(capture.os, "readlink", side_effect=FileNotFoundError), \
                mock.patch.object(capture.os, "stat", side_effect=FileNotFoundError):
            reducer.feed((f'101 execve("{missing}", [], 0x1) = 0\n'
                          f'101 read(3<{missing}>, ""..., 8) = 8\n'
                          f'101 mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, 3<{missing}>, 0) = 0x1000\n'
                          '101 read(0x3, 0x4, 0x8) = 0x8\n'
                          '101 getdents64(0x3, 0x4, 0x8) = 0x8\n').encode())
        self.assertEqual(reducer.count["missed_process_identity"], 1)
        self.assertEqual(reducer.count["unresolved_read"], 1)
        self.assertEqual(reducer.count["unattributed_directory_reads"], 1)
        self.assertIsNone(reducer.files[str(missing)]["identity"])
        self.assertEqual({row["operation"] for row in reducer.result()["accesses"]}, {"exec", "read", "map"})

    def test_mismatched_descriptor_cannot_supply_other_files_identity(self):
        reducer = self.reducer()
        other = self.root / "other"
        other.write_bytes(b"other file")
        other_info = other.stat()
        with mock.patch.object(capture.os, "readlink", return_value=str(other)), \
                mock.patch.object(capture.os, "stat", side_effect=lambda path: other_info if str(path).startswith("/proc/") else (_ for _ in ()).throw(FileNotFoundError())):
            info, source = reducer.sample_identity(str(self.payload))
        self.assertIsNone(info)
        self.assertIsNone(source)
        self.assertEqual(reducer.count["missed_file_identity"], 1)

    def test_native_preexec_observer_and_browser_epochs_are_separate(self):
        reducer = self.reducer()
        browser = "/home/fixture/.cache/ms-playwright/chromium_headless_shell-123/chrome-headless-shell-linux64/headless_shell"
        reducer.paths.home = "/home/fixture"
        reducer.native = {"pid": 101, "start_ticks": "12345"}
        with self.proc():
            reducer.line('100 execve("/usr/bin/python3", [], 0x1) = 0')
            reducer.line(f'100 read(3<{self.payload}>, ""..., 1) = 1')
            reducer.line('100 clone(0x1, 0x2) = 101')
            reducer.line('101 execve("/bin/bash", [], 0x1) = 0')
            reducer.line(f'101 read(3<{self.payload}>, ""..., 2) = 2')
            reducer.line('101 execve("/usr/bin/bun", [], 0x1) = 0')
            reducer.line(f'101 read(3<{self.payload}>, ""..., 3) = 3')
            reducer.line('101 clone3(0x1, 0x58) = 102')
            reducer.line(f'102 execve("{browser}", [], 0x1) = 0')
            reducer.line(f'102 read(3<{self.payload}>, ""..., 4) = 4')
        rows = {row["bytes"]: row for row in reducer.result()["accesses"] if row["operation"] == "read"}
        self.assertEqual([rows[i]["scope"] for i in (1, 2, 3, 4)], ["observer-or-unresolved", "pre-exec", "native", "native"])
        self.assertFalse(rows[3]["browser_subtree"])
        self.assertTrue(rows[4]["browser_subtree"])


class LifecycleControls(Scratch):
    def setUp(self):
        super().setUp()
        self.bin = self.root / "tools"
        self.bin.mkdir()
        self.tracer = self.bin / "strace"
        self.tracer.write_text(FAKE_TRACE)
        self.tracer.chmod(0o755)
        self.env = dict(os.environ, PATH=str(self.bin) + os.pathsep + os.environ.get("PATH", ""),
                        GITHUB_ACTIONS="true", LEGION_HOST_INPUTS_CAPTURE="1")
        self.context = {"availability": "ready", "strace": str(self.tracer),
                        "options_sha256": capture.options_digest(),
                        "reason": "installed-options-pid-status-eof-controls-passed"}
        self.context["checks"] = {code: dict.fromkeys(
            ("passed", "eof", "status_matches", "identity_matches", "exit_line_matches", "payload_suppressed"), True)
            for code in ("0", "23", "-15")}
        self.out = self.root / "observation.json"
        capture.write_json(self.root / "host-input-context.json", self.context)

    def command(self, native):
        return [sys.executable, "-B", str(HERE / "host_inputs.py"), "run", "--phase", "docs-media",
                "--tree", str(TREE), "--out", str(self.out), "--context-dir", str(self.root), "--", *native]

    def communicate_fixture(self, process, timeout):
        """Only source-owned stand-ins use this private group; no real host workload runs here.
        Do not poll/reap its leader before cleanup: its unreaped PID reserves the group ID."""
        try:
            return process.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            with contextlib.suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            process.communicate(timeout=3)
            raise

    def run_fixture(self, native, mode="", small_bound=False):
        command = self.command(native)
        if small_bound:
            bootstrap = ("import importlib.util,sys; s=importlib.util.spec_from_file_location('h',sys.argv[1]); "
                         "m=importlib.util.module_from_spec(s); s.loader.exec_module(m); "
                         "m.LIMITS['trace_bytes']=128; sys.argv=sys.argv[1:]; m.main()")
            command = [sys.executable, "-B", "-c", bootstrap, *command[2:]]
        process = subprocess.Popen(command, env=dict(self.env, FAKE_TRACE_MODE=mode),
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, process_group=0)
        stdout, stderr = self.communicate_fixture(process, timeout=8)
        return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)

    def test_native_output_pid_and_nonzero_status_are_preserved(self):
        result = self.run_fixture(["sh", "-c", 'printf "%s\\n" "$$"; printf "native stderr\\n" >&2; exit 17'])
        self.assertEqual(result.returncode, 17)
        self.assertEqual(result.stderr, b"native stderr\n")
        native = self.json(self.out)["native"]
        self.assertEqual(native["pid"], int(result.stdout))
        self.assertTrue(native["start_ticks"].isdigit())
        self.assertEqual((native["kind"], native["code"]), ("exit", 17))

    def test_native_signals_including_sigkill_keep_status_without_traceback(self):
        for name, sig in (("TERM", signal.SIGTERM), ("KILL", signal.SIGKILL), ("HUP", signal.SIGHUP)):
            with self.subTest(signal=name):
                result = self.run_fixture(["sh", "-c", f"kill -{name} $$"])
                self.assertEqual(result.returncode, -sig)
                self.assertEqual(result.stderr, b"")
                native = self.json(self.out)["native"]
                self.assertEqual((native["kind"], native["code"]), ("signal", sig))

    def test_observer_wrong_exit_cannot_replace_native_status(self):
        result = self.run_fixture(["sh", "-c", "exit 23"], mode="wrong")
        self.assertEqual(result.returncode, 23)
        self.assertEqual(self.json(self.out)["counters"]["tracer_status_disagreement"], 1)

    def test_byte_bound_keeps_draining_without_sigpipe(self):
        result = self.run_fixture(["sh", "-c", "exit 19"], mode="flood", small_bound=True)
        self.assertEqual(result.returncode, 19)
        report = self.json(self.out)
        self.assertEqual(report["counters"]["byte_bound"], 1)
        self.assertGreater(report["counters"]["drained_bytes"], 1 << 20)
        self.assertTrue(report["trace_eof"])

    def test_lingering_tracer_is_exactly_reaped_after_native_stop(self):
        began = time.monotonic()
        result = self.run_fixture(["sh", "-c", "exit 29"], mode="linger")
        self.assertEqual(result.returncode, 29)
        self.assertLess(time.monotonic() - began, 6)
        self.assertEqual(self.json(self.out)["counters"]["tracer_drain_bound"], 1)

    def test_pg_identity_pipe_names_actual_exec_child_not_wrapper(self):
        log = self.root / "native.log"
        command = self.command(["sh", "-c", 'printf "%s\\n" "$$"; exit 31'])
        command[command.index("--"):command.index("--")] = ["--identity-stdout", "--log", str(log)]
        process = subprocess.Popen(command, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                   process_group=0)
        stdout, stderr = self.communicate_fixture(process, timeout=8)
        self.assertEqual(process.returncode, 31)
        self.assertEqual(stderr, b"")
        kind, pid, ticks = stdout.decode().split()
        self.assertEqual(kind, "identity")
        self.assertEqual(int(pid), self.json(self.out)["native"]["pid"])
        self.assertNotEqual(int(pid), process.pid)
        self.assertTrue(ticks.isdigit())
        self.assertEqual(log.read_text().strip(), pid)

    def test_missing_or_false_optin_execs_native_without_tracing_or_report(self):
        invoked = self.root / "tracer-called"
        self.tracer.write_text('#!/bin/sh\nprintf x >>"$TRACER_CALLED"\nexit 99\n')
        self.env["TRACER_CALLED"] = str(invoked)
        counter = self.root / "native-called"
        for index, (hosted, optin) in enumerate((("true", None), ("true", ""), ("true", "0"),
                                               ("true", "false"), ("true", "true"), ("false", "1")), 1):
            with self.subTest(hosted=hosted, optin=optin):
                self.env["GITHUB_ACTIONS"] = hosted
                self.env.pop("LEGION_HOST_INPUTS_CAPTURE", None)
                if optin is not None:
                    self.env["LEGION_HOST_INPUTS_CAPTURE"] = optin
                result = self.run_fixture(["sh", "-c", 'printf x >>"$1"; printf "native stdout\\n"; printf "native stderr\\n" >&2; exit 7',
                                           "fixture", str(counter)])
                self.assertEqual(result.returncode, 7)
                self.assertEqual(result.stdout, b"native stdout\n")
                self.assertEqual(result.stderr, b"native stderr\n")
                self.assertEqual(counter.read_text(), "x" * index)
                self.assertFalse(invoked.exists())
                self.assertFalse(self.out.exists())

    def test_absent_tooling_runs_native_once_and_stays_unavailable(self):
        capture.write_json(self.root / "host-input-context.json", {"availability": "absent", "reason": "strace-not-installed"})
        counter = self.root / "counter"
        result = self.run_fixture(["sh", "-c", 'printf x >>"$1"; exit 7', "fixture", str(counter)])
        self.assertEqual(result.returncode, 7)
        self.assertEqual(counter.read_text(), "x")
        self.assertEqual(self.json(self.out)["status"], "unavailable")
        self.assertEqual(capture.preflight(None, self.root)["availability"], "absent")

    def test_failed_tracer_exec_runs_native_once_not_a_fake_pass(self):
        self.tracer.write_text("not an executable image\n")
        counter = self.root / "counter"
        result = self.run_fixture(["sh", "-c", 'printf x >>"$1"; exit 13', "fixture", str(counter)])
        self.assertEqual(result.returncode, 13)
        self.assertEqual(counter.read_text(), "x")
        report = self.json(self.out)
        self.assertEqual(report["status"], "unavailable")
        self.assertEqual(report["counters"]["tracer_spawn_failure"], 1)

    def test_preflight_checks_event_paths_payload_pid_status_and_eof_shape(self):
        with mock.patch.dict(os.environ, self.env, clear=True):
            result = capture.preflight(str(self.tracer), self.root)
        self.assertEqual(result["availability"], "ready")
        self.assertEqual(set(result["checks"]), {"0", "23", "-15"})
        self.assertTrue(all(row["passed"] for row in result["checks"].values()))
        for mode in ("leak", "wrong"):
            with mock.patch.dict(os.environ, dict(self.env, FAKE_TRACE_MODE=mode), clear=True):
                result = capture.preflight(str(self.tracer), self.root)
            self.assertEqual(result["availability"], "unsupported")
            self.assertNotIn("HOST_INPUT_PRIVATE_PREFLIGHT", json.dumps(result))

    def test_preflight_accepts_symlinked_context_descriptor_paths(self):
        context = self.root / "context"
        context.mkdir()
        alias = self.root / "linked-context"
        alias.symlink_to(context, target_is_directory=True)
        with mock.patch.dict(os.environ, self.env, clear=True):
            result = capture.preflight(str(self.tracer), alias)
        self.assertEqual(result["availability"], "ready")
        self.assertEqual(set(result["checks"]), {"0", "23", "-15"})
        self.assertTrue(all(row["passed"] for row in result["checks"].values()))

    def test_preflight_refuses_suppressed_signal_terminal_with_native_status_intact(self):
        flags = ["signal=none" if flag.startswith("signal=") else flag for flag in capture.TRACE_FLAGS]
        with mock.patch.object(capture, "TRACE_FLAGS", flags), mock.patch.dict(os.environ, self.env, clear=True):
            result = capture.preflight(str(self.tracer), self.root)
        self.assertEqual(result["availability"], "unsupported")
        self.assertTrue(result["checks"]["0"]["passed"])
        self.assertTrue(result["checks"]["23"]["passed"])
        terminal = result["checks"]["-15"]
        for field in ("eof", "identity_matches", "payload_suppressed", "status_matches"):
            self.assertTrue(terminal[field], field)
        self.assertFalse(terminal["exit_line_matches"])
        self.assertFalse(terminal["passed"])
        self.assertNotIn("HOST_INPUT_PRIVATE_PREFLIGHT", json.dumps(result))

    def pg_fixture(self):
        self.assertIsNotNone(shutil.which("jq"), "pg_server.sh control requires the declared host jq")
        runfiles = self.root / "runfiles"
        scripts = runfiles / "_main/.github/scripts"
        scripts.mkdir(parents=True)
        for name in ("host_inputs.py", "host-input-exec.sh"):
            (scripts / name).symlink_to(HERE / name)
        tree = runfiles / "_main/scripts/e2e/lib/process-tree.sh"
        tree.parent.mkdir(parents=True)
        tree.symlink_to(TREE)
        archive = self.root / "external/postgres"
        native_bin = archive / "bin"
        native_bin.mkdir(parents=True)
        initdb = native_bin / "initdb"
        initdb.write_text("#!/usr/bin/env bash\nexit 0\n")
        postgres = native_bin / "postgres"
        postgres.write_text('''#!/usr/bin/env bash
for ((i=1; i<=$#; i++)); do
  if [ "${!i}" = -C ]; then
    j=$((i+1))
    case ${!j} in
      max_connections) echo 1030 ;;
      shared_preload_libraries) echo pg_textsearch ;;
      pg_textsearch.compress_segments | full_page_writes) echo off ;;
      *) exit 2 ;;
    esac
    exit 0
  fi
done
printf '%s\\n' "$$" >"$FAKE_PG_PID"
trap 'exit 0' TERM
while :; do sleep 0.05 & wait $!; done
''')
        spelling = runfiles / "pgrepo/bin"
        spelling.mkdir(parents=True)
        for program in (postgres, initdb):
            program.chmod(0o755)
            (spelling / program.name).symlink_to(program)
        temporary = self.root / "test-tmp"
        outputs = self.root / "outputs"
        temporary.mkdir()
        outputs.mkdir()
        capture.write_json(temporary / "host-input-context.json", self.context)
        self.env.update(PORT="41419", POSTGRES="pgrepo/bin/postgres", RUNFILES_DIR=str(runfiles),
                        TEST_TMPDIR=str(temporary), TEST_UNDECLARED_OUTPUTS_DIR=str(outputs),
                        TEST_TARGET="//fixture:pg", FAKE_PG_PID=str(self.root / "pg.pid"))
        return archive, outputs, temporary, scripts

    def drive_pg(self, unavailable=False, kill_native=False, group_signal=False, captured=True, disabled_optin=None):
        archive, outputs, temporary, scripts = self.pg_fixture()
        if unavailable:
            capture.write_json(temporary / "host-input-context.json",
                               {"availability": "absent", "reason": "strace-not-installed"})
        self.env["GITHUB_ACTIONS"] = "true"
        self.env.pop("LEGION_HOST_INPUTS_CAPTURE", None)
        if captured:
            self.env["LEGION_HOST_INPUTS_CAPTURE"] = "1"
        elif disabled_optin is not None:
            self.env["LEGION_HOST_INPUTS_CAPTURE"] = disabled_optin
        if not captured:
            # Off means the original native shell path, not even an unavailable collector run.
            helper = scripts / "host_inputs.py"
            helper.unlink()
            helper.write_text("raise SystemExit(98)\n")
        self.env["BAZEL_TEST"] = "0" if group_signal else "1"
        # Use a separate owned group in unittest's session, not a new orphaned session group.
        # The live same-session unittest parent stays outside it during STOP/TERM/CONT.
        # PG18's postmaster root inherits its group; InitPostmasterChild's backends use setsid().
        # rules_itest signals just the wrapper under BAZEL_TEST=1, its group otherwise.
        # This boundary belongs to the fixture Popen only, never to pg_server.sh or run_native:
        # changing the real service's group/session would change Bazel's cancellation scope.
        process = subprocess.Popen(["bash", str(PG_SERVER)], env=self.env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, process_group=0)
        try:
            until = time.monotonic() + 8
            while not (temporary / "pg-41419.started").exists() and time.monotonic() < until:
                time.sleep(0.02)
            self.assertTrue((temporary / "pg-41419.started").exists(), "stand-in server never reached identity handoff")
            receipt = self.json(temporary / "pg-41419.receipt.json")
            native_pid = int(Path(self.env["FAKE_PG_PID"]).read_text())
            self.assertEqual(receipt["pid"], native_pid)
            self.assertNotEqual(native_pid, process.pid)
            self.assertEqual(receipt["start_ticks"], capture.start_ticks(native_pid))
            self.assertNotEqual(os.getpgrp(), process.pid)
            self.assertEqual(os.getsid(process.pid), os.getsid(0))
            self.assertEqual(os.getpgid(process.pid), process.pid)
            self.assertEqual(os.getpgid(native_pid), process.pid)
            self.assertEqual(os.getsid(native_pid), os.getsid(0))
            if kill_native:
                os.kill(native_pid, signal.SIGKILL)
            elif group_signal:
                os.killpg(process.pid, signal.SIGTERM)
            else:
                process.send_signal(signal.SIGTERM)
            _, stderr = self.communicate_fixture(process, timeout=5)
            expected_wrapper = 137 if kill_native else 143
            self.assertEqual(process.returncode, expected_wrapper, stderr.decode())
            rows = [json.loads(line) for line in (outputs / "services-lifecycle.jsonl").read_text().splitlines()]
            self.assertEqual([row["part"] for row in rows], ["launch", "stop"])
            self.assertEqual(rows[-1]["pid"], native_pid)
            self.assertEqual(rows[-1]["exit_code"], 137 if kill_native else 0)
            self.assertEqual(rows[-1]["wrapper_exit_code"], expected_wrapper)
            reports = [self.json(path) for path in (outputs / "host-inputs").glob("*.json")]
            self.assertEqual({row["phase"] for row in reports}, set(capture.POSTGRES_PHASES) if captured else set())
            if captured:
                self.assertEqual({row["archive_root"] for row in reports}, {str(archive)})
                report = next(row for row in reports if row["phase"] == "postgres-server")
                self.assertEqual(report["native"]["pid"], native_pid)
                self.assertEqual(report["status"], "unavailable" if unavailable else "partial")
                self.assertEqual(report["native"]["kind"], "signal" if kill_native else "exit")
                self.assertEqual(report["native"]["code"], signal.SIGKILL if kill_native else 0)
            self.assertIsNone(capture.start_ticks(native_pid))
            paths = capture.Paths(str(archive), archive_spelling=str(self.root / "runfiles/pgrepo"))
            self.assertEqual(paths.classify(str(archive / "bin/postgres")), ("archive", "postgres-payload"))
            self.assertEqual(paths.classify(str(self.root / "runfiles/pgrepo/bin/initdb")), ("archive", "postgres-payload"))
        finally:
            if process.returncode is None:
                # The private group contains only this fixture; the leader is not reaped yet.
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(process.pid, signal.SIGTERM)
                self.communicate_fixture(process, timeout=15)

    def test_pg_shell_lifecycle_uses_resolved_archive_and_actual_native_receipt(self):
        self.drive_pg()

    def test_pg_shell_unavailable_trace_still_has_actual_identity_and_status(self):
        self.drive_pg(unavailable=True)

    def test_pg_shell_native_sigkill_survives_both_waits_and_stop_receipt(self):
        self.drive_pg(kill_native=True)

    def test_pg_shell_group_signal_keeps_native_status_and_stop_receipt(self):
        self.drive_pg(group_signal=True)

    def test_pg_shell_uninstrumented_group_and_stop_receipt_are_unchanged(self):
        self.drive_pg(captured=False)

    def test_pg_shell_uninstrumented_group_signal_keeps_stop_receipt(self):
        self.drive_pg(captured=False, group_signal=True, disabled_optin="0")

    def test_pg_shell_rejects_status_or_nonnumeric_identity_before_receipt(self):
        _, outputs, temporary, scripts = self.pg_fixture()
        helper = scripts / "host_inputs.py"
        helper.unlink()
        helper.write_text('''import os, sys
args = sys.argv[1:]
if "--identity-stdout" in args:
    print(os.environ["BAD_IDENTITY"], flush=True)
else:
    command = args[args.index("--") + 1:]
    os.execv(command[0], command)
''')
        for line in ("status 2", "identity status 123", "identity 1 123", "identity 123 nope", "identity 123 456 extra"):
            with self.subTest(line=line):
                process = subprocess.Popen(["bash", str(PG_SERVER)], env=dict(self.env, BAD_IDENTITY=line),
                                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, process_group=0)
                stdout, stderr = self.communicate_fixture(process, timeout=5)
                result = subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)
                self.assertEqual(result.returncode, 1)
                self.assertIn(b"reported no process identity", result.stderr)
                self.assertFalse((temporary / "pg-41419.receipt.json").exists())
                self.assertFalse((outputs / "services-lifecycle.jsonl").exists())


class FinalizationControls(Scratch):
    def args(self, source, **changes):
        return argparse.Namespace(source=str(source), out=str(self.root / "out"),
                                  **dict({"expect": [], "expect_owned_postgres": False,
                                          "expect_if_stage1_selected": False}, **changes))

    def report(self, directory, phase, instance="docs-media", status="partial", **extra):
        capture.write_json(directory / f"{instance}-{phase}.json", dict(
            {"schema": capture.SCHEMA, "phase": phase, "instance": instance, "status": status,
             "files": [], "processes": {}, "native": None}, **extra))

    def test_hashing_is_post_stop_identity_bound_and_bounded(self):
        payload = self.root / "input"
        payload.write_bytes(b"known file bytes")
        row = {"path": str(payload), "identity": capture.identity(payload.stat()), "identity_changed": False}
        budget = [1024]
        capture.hash_file(row, budget, time.monotonic() + 5)
        self.assertEqual(row["sha256"], hashlib.sha256(payload.read_bytes()).hexdigest())
        self.assertEqual(row["digest_status"], "hashed-after-native-stop")
        payload.write_bytes(b"changed file bytes")
        capture.hash_file(row, budget, time.monotonic() + 5)
        self.assertEqual(row["digest_status"], "changed-since-observation")
        row["identity"] = capture.identity(payload.stat())
        capture.hash_file(row, [0], time.monotonic() + 5)
        self.assertEqual(row["digest_status"], "hash-bound")

    def test_exact_identity_hash_memo_does_not_cross_change_or_race(self):
        payload = self.root / "input"
        payload.write_bytes(b"known file bytes")
        row = {"path": str(payload), "identity": capture.identity(payload.stat()), "identity_changed": False}
        memo, budget = {}, [1024]
        with mock.patch.object(capture, "hash_file", wraps=capture.hash_file) as hashing:
            capture.memoized_hash(row, budget, time.monotonic() + 5, memo)
            repeated = copy.deepcopy(row)
            capture.memoized_hash(repeated, budget, time.monotonic() + 5, memo)
            self.assertEqual(hashing.call_count, 1)
            self.assertEqual(budget[0], 1024 - len(b"known file bytes"))
            raced = dict(row, identity_changed=True)
            capture.memoized_hash(raced, budget, time.monotonic() + 5, memo)
            self.assertNotIn("sha256", raced)
            payload.write_bytes(b"new bytes")
            capture.memoized_hash(row, budget, time.monotonic() + 5, memo)
            self.assertEqual(row["digest_status"], "changed-since-observation")

    def test_bad_alias_chain_does_not_erase_good_aliases(self):
        payload = self.root / "input"
        payload.write_bytes(b"input")
        alias = self.root / "good"
        alias.symlink_to(payload)
        row = {"path": str(payload), "aliases": [str(self.root / "gone"), str(alias)]}
        reasons = []
        capture.finalize_links(row, capture.Paths(str(self.root)), reasons)
        self.assertEqual([entry["path"] for entry in row["aliases"]], [str(alias)])
        self.assertIn("alias-chain-unavailable", reasons)
        self.assertTrue(row["aliases"][0]["links"])

    def test_missing_and_unavailable_captures_never_become_complete(self):
        source = self.root / "source"
        args = self.args(source, expect=["docs-media"])
        capture.finalize(args)
        summary = self.json(Path(args.out) / "host-inputs.json")
        self.assertEqual(summary["status"], "missing")
        self.assertEqual(summary["missing_phases"], ["docs-media"])
        self.assertEqual(summary["input_completeness"], "unproven")
        directory = source / "testlogs/p/t/test.outputs/host-inputs"
        self.report(directory, "docs-media", status="unavailable")
        capture.finalize(args)
        self.assertEqual(self.json(Path(args.out) / "host-inputs.json")["status"], "unavailable")

    def test_pg_phases_are_expected_per_instance_and_mixed_unavailable_is_explicit(self):
        source = self.root / "source"
        directory = source / "testlogs/p/t/test.outputs/host-inputs"
        for phase in capture.POSTGRES_PHASES:
            self.report(directory, phase, instance="pg-1")
        self.report(directory, "initdb", instance="pg-2", status="unavailable")
        args = self.args(source, expect_owned_postgres=True)
        capture.finalize(args)
        summary = self.json(Path(args.out) / "host-inputs.json")
        self.assertEqual(summary["status"], "missing")
        second = next(row for row in summary["instances"] if row["instance"] == "pg-2")
        self.assertEqual(set(second["missing_phases"]), set(capture.POSTGRES_PHASES) - {"initdb"})
        for phase in capture.POSTGRES_PHASES:
            self.report(directory, phase, instance="pg-2", status="unavailable")
        capture.finalize(args)
        summary = self.json(Path(args.out) / "host-inputs.json")
        self.assertEqual(summary["status"], "mixed")
        self.assertEqual(len(summary["unavailable_reports"]), len(capture.POSTGRES_PHASES))
        receipt = {"service": "postgres", "part": "launch", "pid": 12345, "start_ticks": "99"}
        (directory.parent / "services-lifecycle.jsonl").write_text(json.dumps(receipt) + "\n")
        capture.finalize(args)
        summary = self.json(Path(args.out) / "host-inputs.json")
        self.assertEqual(summary["status"], "missing")
        self.assertTrue(any(row.get("pid") == 12345 and not row["reports"] for row in summary["instances"]))

    def test_stage1_expectation_reads_native_selection_not_a_hidden_filter(self):
        source = self.root / "source"
        source.mkdir()
        (source / "targets.txt").write_text("//other:target\n")
        args = self.args(source, expect_if_stage1_selected=True)
        capture.finalize(args)
        self.assertEqual(self.json(Path(args.out) / "host-inputs.json")["missing_phases"], [])
        (source / "targets.txt").write_text("//scripts:stage1_skeleton_test\n//other:target\n")
        capture.finalize(args)
        self.assertEqual(set(self.json(Path(args.out) / "host-inputs.json")["missing_phases"]), set(capture.POSTGRES_PHASES))


class AdmissionControls(Scratch):
    REF = "refs/heads/scratch/infra-8856-host-inputs-corrected-61cd7f76"
    FALLBACKS = {
        "typecheck": "typecheck", "test": "test", "tooling-checks": "tooling_checks",
        "daemon-go": "daemon_go_tests", "plugin-pack": "plugin_pack",
        "step-models-chain": "step_models_chain", "private-names-port": "private_names_port",
        "sessions-script": "sessions_script", "envoy-go": "envoy_go", "text-checks": "text_checks",
        "envoy-go-race-docs": "envoy_go_race_docs", "browser-image": "browser_image",
        "pgvector-textsearch-image": "pgvector_textsearch_image",
    }

    @classmethod
    def setUpClass(cls):
        cls.workflow = yaml.safe_load((HERE.parent / "workflows/ci.yaml").read_text())
        triggers = cls.workflow.get("on", cls.workflow.get(True))
        cls.declared_inputs = triggers["workflow_dispatch"]["inputs"]

    def context(self, event="workflow_dispatch", ref=None, result="failure", selected=(),
                failure_at=None, mode=None, admitted=False):
        defaults = {"boolean": False, "number": 0, "string": "", "choice": ""}
        inputs = {name: spec.get("default", defaults[spec.get("type", "string")])
                  for name, spec in self.declared_inputs.items()}
        if event != "workflow_dispatch":
            inputs = dict.fromkeys(inputs)
        elif mode is not None:
            inputs["host-inputs-capture"] = mode
        steps = {step["id"]: Skipped() for step in self.workflow["jobs"]["changes"]["steps"] if step.get("id")}
        context = {"github": {"event_name": event, "ref": ref or self.REF, "run_attempt": "1",
                              "event": {"pull_request": {"draft": False}}}, "steps": steps, "inputs": inputs}
        if failure_at != "before-ref":
            steps["ref"] = {"outputs": {"is_main": "true" if context["github"]["ref"] == "refs/heads/main" else "false"}}
        if failure_at not in ("before-ref", "scope"):
            steps["scope"] = {"outputs": {"two_builds_alone": "", "formal_models_deep": ""}}
        if failure_at is None:
            selection = dict.fromkeys(self.FALLBACKS.values(), "false")
            selection["docs"] = "false"
            selection.update(dict.fromkeys(selected, "true"))
            if admitted:
                self.assertTrue(inputs["host-inputs-capture"])
                self.assertEqual((event, context["github"]["ref"]), ("workflow_dispatch", self.REF))
                selection["host_inputs_capture"] = "true"
            steps["select"] = {"outputs": selection, "outcome": "success" if result == "success" else "failure"}
        self.update_changes_outputs(context, result)
        return context

    def update_changes_outputs(self, context, result):
        outputs = {name: text_of(interpolate(expression, Evaluator(context)))
                   for name, expression in self.workflow["jobs"]["changes"]["outputs"].items()}
        context["needs"] = {"changes": {"result": result, "outputs": outputs}}

    def running(self, context):
        return {job for job in (*self.FALLBACKS, "docs")
                if runs(self.workflow["jobs"][job], Evaluator(context), job)}

    def test_mode_closes_fail_open_before_any_producer_output(self):
        for ref in (self.REF, self.REF + "-other", self.REF.upper()):
            for failure_at in ("before-ref", "scope", "checkout"):
                with self.subTest(ref=ref, failure_at=failure_at):
                    context = self.context(ref=ref, mode=True, failure_at=failure_at)
                    outputs = context["needs"]["changes"]["outputs"]
                    self.assertEqual(outputs["host_inputs_capture"], "false")
                    self.assertEqual(outputs["planner_failed"], "true")
                    for name in ("test", "envoy_go", "envoy_go_race_docs"):
                        self.assertEqual(outputs[name], "false")
                    self.assertEqual(self.running(context), set())

    def test_mode_without_selected_plan_never_authorizes_native_families(self):
        for result in ("failure", "cancelled", "skipped", "success"):
            with self.subTest(result=result):
                context = self.context(mode=True, result=result)
                self.assertEqual(context["needs"]["changes"]["outputs"]["host_inputs_capture"], "false")
                self.assertEqual(self.running(context), set())

    def test_absent_or_false_mode_preserves_main_routing_including_exact_ref(self):
        for event, ref in (("workflow_dispatch", self.REF), ("workflow_dispatch", self.REF + "-other"),
                           ("workflow_dispatch", "refs/heads/main"), ("workflow_dispatch", self.REF.upper()),
                           ("push", self.REF), ("merge_group", "refs/heads/gh-readonly-queue/main/x"),
                           ("pull_request", "refs/pull/1/merge")):
            for mode in (None, False):
                for result in ("success", "failure"):
                    for selected in ((), tuple(self.FALLBACKS.values())):
                        context = self.context(event, ref, result, selected, mode=mode)
                        outputs = context["needs"]["changes"]["outputs"]
                        self.assertEqual(outputs["host_inputs_capture"], "false")
                        for job, output in self.FALLBACKS.items():
                            with self.subTest(event=event, ref=ref, mode=mode, result=result, selected=selected, job=job):
                                ordinary_guard = not (event == "pull_request" and job in ("step-models-chain", "text-checks"))
                                expected = ordinary_guard and (result != "success" or outputs[output] == "true")
                                self.assertEqual(runs(self.workflow["jobs"][job], Evaluator(context), job), expected)
        for mode in (None, False):
            context = self.context(mode=mode, failure_at="before-ref")
            outputs = context["needs"]["changes"]["outputs"]
            for name in ("test", "envoy_go", "envoy_go_race_docs"):
                self.assertEqual(outputs[name], "true")

    def test_valid_capture_keeps_all_three_actual_selected_families(self):
        for result in ("success", "failure"):
            context = self.context(mode=True, admitted=True, result=result,
                                   selected=("daemon_go_tests", "sessions_script", "docs"))
            self.assertEqual(context["needs"]["changes"]["outputs"]["host_inputs_capture"], "true")
            self.assertEqual(self.running(context), {"daemon-go", "sessions-script", "docs"})
        # A validated capture producer cannot publish true image selectors on failure.
        # Other unrelated selected flags still cannot bypass their input-mode guards.
        selected = set(self.FALLBACKS.values()) - {"browser_image", "pgvector_textsearch_image"}
        context = self.context(mode=True, admitted=True, selected=(*selected, "docs"))
        self.assertEqual(self.running(context), {"daemon-go", "sessions-script", "docs"})

    def test_only_valid_admission_enables_each_owning_workflow_optin(self):
        for workflow, job in (("docs-site.yaml", "build"),
                              ("ci-job-sessions-script.yaml", "sessions-script"),
                              ("ci-job-daemon-go.yaml", "daemon-go-legs")):
            document = yaml.safe_load((HERE.parent / "workflows" / workflow).read_text())
            expression = document["jobs"][job]["env"]["LEGION_HOST_INPUTS_CAPTURE"]
            for scope in ("true", "false", "invalid", None):
                with self.subTest(workflow=workflow, scope=scope):
                    changes = json.dumps({"outputs": {} if scope is None else {"host_inputs_capture": scope}})
                    context = {"inputs": {"ci-ok-changes": changes}}
                    self.assertEqual(text_of(interpolate(expression, Evaluator(context))), "1" if scope == "true" else "0")
            self.assertEqual(text_of(interpolate(expression, Evaluator({"inputs": {"ci-ok-changes": ""}}))), "0")

    def test_actual_scope_cli_validates_mode_exact_ref_and_conflicting_inputs(self):
        scope = next(step for step in self.workflow["jobs"]["changes"]["steps"] if step.get("id") == "scope")
        planner = next(step for step in self.workflow["jobs"]["changes"]["steps"] if step.get("id") == "select")
        for ref, overrides, refused in (
                (self.REF, {}, False),
                (self.REF, {"host-inputs-capture": False}, False),
                (self.REF, {"host-inputs-capture": True}, False),
                (self.REF + "-other", {"host-inputs-capture": True}, True),
                (self.REF.upper(), {"host-inputs-capture": True}, True),
                (self.REF, {"host-inputs-capture": True, "every-job": True}, True),
                (self.REF, {"host-inputs-capture": True, "two-builds-previous": "head"}, True),
                (self.REF, {"host-inputs-capture": True, "formal-models-deep": True}, True),
                (self.REF, {"host-inputs-capture": True, "migration-base": "head"}, True),
                (self.REF, {"host-inputs-capture": True, "formal-models-models": "model"}, True),
                (self.REF, {"host-inputs-capture": True, "round-trips": "plain"}, True),
                (self.REF, {"host-inputs-capture": False, "round-trips": "plain"}, False)):
            with self.subTest(ref=ref, inputs=overrides):
                context = self.context(ref=ref, failure_at="scope")
                context["inputs"].update(overrides)
                output = self.root / "scope.out"
                output.write_text("")
                env = dict(os.environ, **evaluated_env(scope, Evaluator(context)),
                           GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF=ref, GITHUB_OUTPUT=str(output))
                result = subprocess.run(["bash", "-c", scope["run"]], env=env,
                                        stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=5)
                self.assertEqual(result.returncode, 1 if refused else 0, result.stderr.decode())
                written = dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
                context["steps"]["scope"] = {"outputs": written}
                self.update_changes_outputs(context, "failure")
                self.assertEqual(context["needs"]["changes"]["outputs"]["host_inputs_capture"], "false")
                if context["inputs"]["host-inputs-capture"]:
                    self.assertEqual(self.running(context), set())
                planner_env = evaluated_env(planner, Evaluator(context))
                self.assertEqual(planner_env["LEGION_HOST_INPUTS_CAPTURE_MODE"],
                                 "true" if context["inputs"]["host-inputs-capture"] else "false")


if __name__ == "__main__":
    unittest.main()
