"""Parser/privacy and ordinary-process controls. The tracer is a source-owned stand-in: these
checks never invoke ptrace, PostgreSQL, native browsers, Docker or a hosted capability probe."""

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

    def browser_context(self):
        return {"GITHUB_SHA": "a" * 40, "GITHUB_RUN_ID": "12345", "GITHUB_RUN_ATTEMPT": "2"}

    def browser_carrier(self, profile="chromium-alone", parent=None):
        engine = {"firefox-alone": "firefox", "webkit-alone": "webkit"}.get(profile, "chromium")
        directory = (parent or self.root / "nondefault/ms-playwright") / f"{engine}-123"
        executable = directory / {"chromium": "chrome-linux/chrome", "firefox": "firefox/firefox",
                                  "webkit": "pw_run.sh"}[engine]
        executable.parent.mkdir(parents=True, exist_ok=True)
        executable.write_bytes(b"source-owned browser fixture")
        executable.chmod(0o755)
        return {"schema": "scratch-browser-selection-1", "profile": profile,
                "head": "a" * 40, "run_id": "12345", "run_attempt": "2",
                "runtime_identity": "v1:sha256:" + "b" * 64,
                "browsers": [{"project": profile, "engine": engine, "directory": str(directory),
                              "executable": str(executable)}]}

    def selection_args(self, profile="chromium-alone", **changes):
        return argparse.Namespace(**dict({"phase": "browser-" + profile,
                                         "browser_profile": profile,
                                         "browser_selection": str(self.root / "selection.json")}, **changes))

    def freeze_carrier(self, carrier, **changes):
        args = self.selection_args(carrier["profile"], **changes)
        capture.write_json(args.browser_selection, carrier)
        with mock.patch.dict(os.environ, self.browser_context()):
            return capture.selection_for_run(args)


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


class BrowserSelectionControls(Scratch):
    def test_selected_nondefault_and_ms_playwright_payloads_exclude_siblings_and_home_guesses(self):
        for parent in (self.root / "custom-cache", self.root / "ms-playwright"):
            with self.subTest(parent=parent):
                carrier = self.browser_carrier(parent=parent)
                selected = self.freeze_carrier(carrier)
                self.assertEqual(selected["status"], "selected")
                paths = capture.Paths(browser_home="/home/fixture", selection=selected)
                payload = carrier["browsers"][0]
                self.assertEqual(paths.classify(payload["executable"]), ("host", "browser-payload"))
                self.assertEqual(paths.classify(payload["directory"] + "/resources/data"), ("host", "browser-payload"))
                for excluded in (str(parent / "chromium-999/chrome-linux/chrome"),
                                 "/home/fixture/.cache/ms-playwright/chromium-777/chrome-linux/chrome",
                                 str(parent / "private"), payload["directory"] + "-other/private",
                                 "/etc/shadow", "/usr/share/gstreamer-1.0/registry"):
                    self.assertIsNone(paths.classify(excluded))
                self.assertEqual(paths.classify("/etc/fonts/fonts.conf"), ("host", "fontconfig"))

    def test_missing_stale_cross_profile_and_malformed_carriers_are_unavailable_without_raw_values(self):
        carrier = self.browser_carrier()
        cases = [
            ("head", "c" * 40), ("run_id", "999"), ("run_attempt", "1"),
            ("profile", "firefox-alone"), ("schema", "wrong"),
            ("runtime_identity", "PRIVATE_TOKEN"), ("browsers", []),
            ("browsers", carrier["browsers"] * 100),
        ]
        args = self.selection_args()
        with mock.patch.dict(os.environ, self.browser_context()):
            self.assertEqual(capture.selection_for_run(args)["status"], "unavailable")
            for field, value in cases:
                with self.subTest(field=field, value=value):
                    changed = copy.deepcopy(carrier)
                    changed[field] = value
                    capture.write_json(args.browser_selection, changed)
                    selected = capture.selection_for_run(args)
                    self.assertEqual(selected["status"], "unavailable")
                    self.assertNotIn("PRIVATE_TOKEN", json.dumps(selected))
            capture.write_json(args.browser_selection, carrier)
            for changes in ({"browser_profile": ""}, {"browser_profile": "firefox-alone"},
                            {"phase": "docs-media"}, {"browser_selection": ""}):
                self.assertEqual(capture.selection_for_run(self.selection_args(**changes))["status"], "unavailable")
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertEqual(capture.selection_for_run(args)["status"], "unavailable")

    def test_broad_escaping_unsafe_duplicate_and_nonregular_selections_are_refused(self):
        carrier = self.browser_carrier()
        args = self.selection_args()
        for changes in ({"directory": "/"}, {"directory": "/usr/lib"},
                        {"directory": str(self.root)},
                        {"executable": "/usr/bin/sh"},
                        {"executable": carrier["browsers"][0]["directory"] + "/../private"},
                        {"project": "PRIVATE\nVALUE"}, {"engine": "other"}):
            with self.subTest(changes=changes):
                changed = copy.deepcopy(carrier)
                changed["browsers"][0].update(changes)
                self.assertEqual(self.freeze_carrier(changed)["status"], "unavailable")
        duplicate = copy.deepcopy(carrier)
        duplicate["browsers"] *= 2
        self.assertEqual(self.freeze_carrier(duplicate)["status"], "unavailable")
        capture.write_json(args.browser_selection, carrier)
        Path(args.browser_selection).chmod(0o644)
        with mock.patch.dict(os.environ, self.browser_context()):
            self.assertEqual(capture.selection_for_run(args)["status"], "unavailable")
            Path(args.browser_selection).unlink()
            os.mkfifo(args.browser_selection, 0o600)
            self.assertEqual(capture.selection_for_run(args)["status"], "unavailable")

    def test_carrier_byte_bound_and_symlink_escape_are_unavailable(self):
        carrier = self.browser_carrier()
        args = self.selection_args()
        Path(args.browser_selection).write_bytes(b" " * (65536 + 1))
        Path(args.browser_selection).chmod(0o600)
        with mock.patch.dict(os.environ, self.browser_context()):
            self.assertEqual(capture.selection_for_run(args)["status"], "unavailable")
        alias = self.root / "alias/firefox-123"
        alias.parent.mkdir()
        alias.symlink_to("/usr", target_is_directory=True)
        carrier["profile"] = "firefox-alone"
        carrier["browsers"][0].update(engine="firefox", directory=str(alias), executable=str(alias / "bin/sh"))
        self.assertEqual(self.freeze_carrier(carrier)["status"], "unavailable")

    def test_selection_is_frozen_before_carrier_or_environment_changes(self):
        carrier = self.browser_carrier()
        selected = self.freeze_carrier(carrier)
        paths = capture.Paths(browser_home="/home/original", selection=selected)
        original = carrier["browsers"][0]["executable"]
        carrier["browsers"][0]["directory"] = "/usr"
        capture.write_json(self.root / "selection.json", carrier)
        with mock.patch.dict(os.environ, HOME="/home/later", PLAYWRIGHT_BROWSERS_PATH="/usr"):
            self.assertEqual(paths.classify(original), ("host", "browser-payload"))
            self.assertIsNone(paths.classify("/usr/bin/sh"))
        self.assertEqual(paths.selection["carrier"]["browsers"][0]["executable"], original)

    def test_chromium_firefox_webkit_and_payload_helpers_establish_epoch_bound_ancestry(self):
        for profile in ("chromium-alone", "firefox-alone", "webkit-alone"):
            with self.subTest(profile=profile):
                carrier = self.browser_carrier(profile)
                selected = self.freeze_carrier(carrier)
                payload = carrier["browsers"][0]
                helper = payload["directory"] + "/helpers/native-child"
                reducer = capture.Reducer(capture.Paths(selection=selected))
                reducer.native = {"pid": 101, "start_ticks": "12345"}
                with mock.patch.object(capture, "start_ticks", return_value="12345"):
                    for line in (
                            '101 execve("/bin/bash", [], 0x1) = 0',
                            '101 execve("/usr/bin/bun", [], 0x1) = 0',
                            '101 clone(0x1, 0x2) = 102',
                            '102 read(3</etc/fonts/fonts.conf>, ""..., 1) = 1',
                            f'102 execve("{payload["executable"]}", [], 0x1) = 0',
                            '102 read(3</etc/fonts/fonts.conf>, ""..., 2) = 2',
                            '102 clone3(0x1, 0x2) = 103',
                            '103 execve("/usr/bin/ordinary-child", [], 0x1) = 0',
                            '103 read(3</etc/fonts/fonts.conf>, ""..., 3) = 3',
                            '101 clone(0x1, 0x2) = 104',
                            f'104 execve("{helper}", [], 0x1) = 0',
                            '104 read(3</etc/fonts/fonts.conf>, ""..., 4) = 4',
                            '101 clone(0x1, 0x2) = 105',
                            '105 execve("/elsewhere/firefox-123/firefox/firefox", [], 0x1) = 0',
                            '105 read(3</etc/fonts/fonts.conf>, ""..., 5) = 5',
                            f'102 openat(AT_FDCWD, "{helper}", O_RDONLY) = 4<{helper}>',
                            f'102 mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, 4<{helper}>, 0) = 0x1000'):
                        reducer.line(line)
                result = reducer.result()
                reads = {row["bytes"]: row for row in result["accesses"] if row["operation"] == "read"}
                self.assertEqual([reads[i]["browser_subtree"] for i in range(1, 6)],
                                 [False, True, True, True, False])
                self.assertTrue(all(reads[i]["scope"] == "native" for i in range(1, 6)))
                helper_operations = {row["operation"] for row in result["accesses"] if row["path"] == helper}
                self.assertEqual(helper_operations, {"exec", "open", "map"})

    def test_docs_no_carrier_keeps_legacy_chromium_and_environment_cannot_select_firefox(self):
        args = self.selection_args(phase="docs-media", browser_profile="", browser_selection="")
        self.assertIsNone(capture.selection_for_run(args))
        paths = capture.Paths(browser_home="/home/fixture")
        self.assertTrue(paths.browser_executable(
            "/home/fixture/.cache/ms-playwright/chromium-123/chrome-linux/chrome"))
        with mock.patch.dict(os.environ, PLAYWRIGHT_BROWSERS_PATH="/ms-playwright"):
            self.assertIsNone(paths.classify("/ms-playwright/firefox-123/firefox/firefox"))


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

    def run_fixture(self, native, mode="", small_bound=False, capture_args=()):
        command = self.command(native)
        command[command.index("--"):command.index("--")] = capture_args
        if small_bound:
            bootstrap = ("import importlib.util,sys; s=importlib.util.spec_from_file_location('h',sys.argv[1]); "
                         "m=importlib.util.module_from_spec(s); s.loader.exec_module(m); "
                         "m.LIMITS['trace_bytes']=128; sys.argv=sys.argv[1:]; m.main()")
            command = [sys.executable, "-B", "-c", bootstrap, *command[2:]]
        process = subprocess.Popen(command, env=dict(self.env, FAKE_TRACE_MODE=mode),
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, process_group=0)
        stdout, stderr = self.communicate_fixture(process, timeout=8)
        return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)

    def test_browser_missing_stale_cross_profile_carriers_preserve_native_exit_and_signal(self):
        self.env.update(self.browser_context())
        carrier = self.browser_carrier()
        selection = self.root / "selection.json"
        options = ["--phase", "browser-chromium-alone", "--browser-profile", "chromium-alone",
                   "--browser-selection", str(selection)]
        counter = self.root / "native-count"
        calls = 0
        for case in ("missing", "stale", "cross-profile"):
            if case != "missing":
                invalid = copy.deepcopy(carrier)
                invalid["head" if case == "stale" else "profile"] = "c" * 40 if case == "stale" else "firefox-alone"
                capture.write_json(selection, invalid)
            for ending, expected in (("exit 17", 17), ("kill -TERM $$", -signal.SIGTERM)):
                with self.subTest(case=case, ending=ending):
                    result = self.run_fixture(
                        ["sh", "-c", 'printf x >>"$1"; printf "native stdout\\n"; printf "native stderr\\n" >&2; ' + ending,
                         "fixture", str(counter)], capture_args=options)
                    calls += 1
                    self.assertEqual(counter.read_text(), "x" * calls)
                    self.assertEqual(result.returncode, expected)
                    self.assertEqual((result.stdout, result.stderr), (b"native stdout\n", b"native stderr\n"))
                    report = self.json(self.out)
                    self.assertEqual(report["status"], "unavailable")
                    self.assertEqual(report["browser_selection"]["status"], "unavailable")
                    self.assertEqual(report["files"], [])
                    self.assertEqual(report["native"]["kind"], "signal" if expected < 0 else "exit")
                    self.assertEqual(report["native"]["code"], abs(expected))

    def test_all_nine_browser_invocations_bind_their_profile_and_keep_native_output(self):
        self.env.update(self.browser_context())
        self.env["HOME"] = str(self.root / "native-home")
        phases = [
            ("browser-chromium-alone", "chromium-alone"), ("browser-chromium-bus", "chromium-bus"),
            ("browser-firefox-alone", "firefox-alone"), ("browser-webkit-alone", "webkit-alone"),
            ("browser-multiprocess-two-builds", "multiprocess"), ("browser-multiprocess", "multiprocess"),
            ("browser-multiprocess-oidc", "multiprocess"), ("browser-embedder", "embedder"),
            ("browser-ask-card", "ask-card"),
        ]
        for phase, profile in phases:
            with self.subTest(phase=phase):
                carrier = self.browser_carrier(profile)
                if profile == "ask-card":
                    carrier["browsers"][0]["project"] = "chromium"
                    carrier["browsers"].append(dict(carrier["browsers"][0], project="iphone"))
                selection = self.root / "selection.json"
                capture.write_json(selection, carrier)
                result = self.run_fixture(["sh", "-c", 'printf "native stdout\\n"; exit 19'],
                                          capture_args=["--phase", phase, "--browser-profile", profile,
                                                        "--browser-selection", str(selection)])
                self.assertEqual(result.returncode, 19)
                self.assertEqual((result.stdout, result.stderr), (b"native stdout\n", b""))
                report = self.json(self.out)
                self.assertEqual(report["phase"], phase)
                self.assertEqual(report["status"], "partial")
                self.assertEqual(report["browser_selection"]["carrier"], carrier)
                self.assertEqual(report["path_context"]["browser_home"], str(self.root / "native-home"))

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

    def test_finalizer_reuses_frozen_selection_and_home_without_reopening_carrier(self):
        carrier = self.browser_carrier("firefox-alone")
        selected = self.freeze_carrier(carrier)
        executable = carrier["browsers"][0]["executable"]
        helper = str(Path(executable).parent / "native-helper")
        Path(helper).write_bytes(b"source-owned native helper fixture")
        home = self.root.resolve() / "original-home"
        fontcache = home / ".cache/fontconfig/cache"
        fontcache.parent.mkdir(parents=True)
        fontcache.write_bytes(b"source-owned font cache fixture")
        paths = capture.Paths(browser_home=str(home), selection=selected)
        files = [{"path": path, "owner": "host", "class": kind, "aliases": [],
                  "identity": capture.identity(os.stat(path)), "identity_changed": False}
                 for path, kind in ((executable, "browser-payload"), (str(fontcache), "fontconfig"))]
        source = self.root / "source"
        directory = source / "testlogs/p/t/test.outputs/host-inputs"
        self.report(directory, "browser-firefox-alone", browser_selection=selected, path_context=paths.context(),
                    files=files, processes={"fixture": {"execs": [{"path": executable}, {"path": helper}]}})
        (self.root / "selection.json").unlink()
        with mock.patch.dict(os.environ, dict(self.browser_context(), HOME=str(self.root / "different-home"))):
            capture.finalize(self.args(source, expect=["browser-firefox-alone"]))
        summary = self.json(self.root / "out/host-inputs.json")
        self.assertEqual(summary["status"], "partial")
        self.assertEqual({row["path"] for row in summary["files"]}, {executable, str(fontcache)})
        self.assertTrue(all(row["digest_status"] == "hashed-after-native-stop" for row in summary["files"]))
        self.assertEqual(summary["reports"][0]["browser_selection"]["carrier"], carrier)
        self.assertEqual({row["executable"] for row in summary["static_closures"]}, {executable, helper})
        self.assertTrue(all(row["status"] == "not-elf" for row in summary["static_closures"]))
        self.assertTrue(all(row["kind"] == "static-ldd-not-dynamic-read-proof" for row in summary["static_closures"]))

    def test_finalizer_context_mismatch_and_missing_selection_cannot_hash_or_resolve(self):
        carrier = self.browser_carrier("webkit-alone")
        selected = self.freeze_carrier(carrier)
        paths = capture.Paths(selection=selected)
        executable = carrier["browsers"][0]["executable"]
        source = self.root / "source"
        directory = source / "testlogs/p/t/test.outputs/host-inputs"
        for field in ("GITHUB_SHA", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "selection", "profile",
                      "frozen-payloads", "path-context"):
            with self.subTest(field=field):
                extra = {"browser_selection": copy.deepcopy(selected), "path_context": paths.context(),
                         "files": [{"path": executable, "identity": capture.identity(os.stat(executable))}],
                         "processes": {"fixture": {"execs": [{"path": executable}]}}}
                context = self.browser_context()
                if field.startswith("GITHUB_"):
                    context[field] = "c" * 40 if field == "GITHUB_SHA" else "999"
                elif field == "selection":
                    extra.pop("browser_selection")
                elif field == "profile":
                    extra["browser_selection"]["carrier"]["profile"] = "firefox-alone"
                elif field == "frozen-payloads":
                    extra["browser_selection"]["payloads"] = None
                else:
                    extra.pop("path_context")
                self.report(directory, "browser-webkit-alone", **extra)
                with mock.patch.dict(os.environ, context):
                    capture.finalize(self.args(source, expect=["browser-webkit-alone"]))
                summary = self.json(self.root / "out/host-inputs.json")
                self.assertEqual(summary["status"], "unavailable")
                self.assertEqual(summary["files"], [])
                self.assertEqual(summary["static_closures"], [])
                self.assertEqual(summary["reports"][0]["browser_selection"]["status"], "unavailable")

    def test_browser_phases_never_satisfy_or_create_owned_postgres_instances(self):
        reports = [{"phase": phase, "status": "partial", "capture_context": "browser",
                    "instance": "browser", "native": {"pid": 12345, "start_ticks": "99"}}
                   for phase in ("browser-chromium-alone", "browser-chromium-bus", "browser-firefox-alone",
                                 "browser-webkit-alone", "browser-multiprocess-two-builds", "browser-multiprocess",
                                 "browser-multiprocess-oidc", "browser-embedder", "browser-ask-card")]
        source = self.root / "source"
        summary = {"reports": reports, "reasons": []}
        capture.phase_coverage(self.args(source, expect=[row["phase"] for row in reports]), summary)
        self.assertEqual(summary["status"], "partial")
        self.assertEqual(summary["instances"], [])
        self.assertEqual(summary["missing_phases"], [])
        capture.phase_coverage(self.args(source, expect_owned_postgres=True), summary)
        self.assertEqual(summary["status"], "missing")
        self.assertEqual(set(summary["missing_phases"]),
                         {"initdb", "inspect-connections", "inspect-preloads", "inspect-compression",
                          "inspect-boolean", "postgres-server"})
        self.assertEqual(summary["instances"], [])


if __name__ == "__main__":
    unittest.main()
