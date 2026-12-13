#!/usr/bin/env bash
# Exercises the real query boundary and its readers using native byte fixtures, never Bazel.
# Usage: bash bazel/bazel-patterns.test.sh [Boundary.test_<name> ...]
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$work" "$@" <<'PY'
from contextlib import contextmanager
import hashlib
import importlib.util
import json
import io
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

BAZEL_DIR, WORK = map(Path, sys.argv[1:3])
CASES = sys.argv[3:]
sys.path[:0] = [str(BAZEL_DIR), str(BAZEL_DIR.parent / ".github/scripts")]
import bazel_patterns as boundary

spec = importlib.util.spec_from_file_location("go_name_lists", BAZEL_DIR.parent / ".github/scripts/go_name_lists.py")
go_names = importlib.util.module_from_spec(spec)
spec.loader.exec_module(go_names)

NATIVE = r'''#!PYTHON
import json
import os
from pathlib import Path
import signal
import sys

root = Path(os.environ["NATIVE_FIXTURE"])
with (root / "calls").open("ab") as calls:
    calls.write(b"x")
(root / "pid").write_text(str(os.getpid()))
status = int((root / "status").read_text())
stdout, stderr = (root / "stdout").read_bytes(), (root / "stderr").read_bytes()
if (root / "mapping").exists():
    query_file = next(a.split("=", 1)[1] for a in sys.argv[1:] if a.startswith("--query_file="))
    expression = Path(query_file).read_text()[:-1]
    answer = json.loads((root / "mapping").read_text())[expression]
    stdout, stderr, status = answer.get("stdout", "").encode(), answer.get("stderr", "").encode(), answer.get("status", 0)
sys.stdout.buffer.write(stdout)
sys.stdout.buffer.flush()
sys.stderr.buffer.write(stderr)
sys.stderr.buffer.flush()
if (root / "hold").exists():
    signal.pause()
if (root / "signal").exists():
    os.kill(os.getpid(), int((root / "signal").read_text()))
sys.exit(status)
'''.replace("#!PYTHON", "#!" + sys.executable)


def identity(tool, args, text):
    request = json.dumps({"tool": tool, "args": args, "input": text}, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode("ascii")
    return request, hashlib.sha256(request).hexdigest()


class Boundary(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(dir=WORK)
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        self.previous = Path.cwd()
        os.chdir(self.root)
        self.addCleanup(os.chdir, self.previous)
        self.native = self.root / "native"
        self.native.write_text(NATIVE)
        self.native.chmod(0o755)
        self.fixture = self.root / "native-files"
        self.fixture.mkdir()
        self.answer()
        self.env = {
            "PATH": os.defpath,
            "HOME": str(self.root / "home"),
            "TMPDIR": str(self.root),
            "LANG": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_ALLOW_PROTOCOL": "file",
            "BAZEL": str(self.native),
            "NATIVE_FIXTURE": str(self.fixture),
        }
        Path(self.env["HOME"]).mkdir()

    def answer(self, stdout=b"//:answer\n", stderr=b"", status=0):
        (self.fixture / "stdout").write_bytes(stdout)
        (self.fixture / "stderr").write_bytes(stderr)
        (self.fixture / "status").write_text(str(status))

    def environment(self, mode="live", record="records"):
        env = dict(self.env, BAZEL_PATTERNS_BACKEND=mode)
        if mode == "record":
            env["BAZEL_PATTERNS_STAGING"] = str(self.root / record)
        elif mode == "replay":
            env["BAZEL_PATTERNS_RECORD"] = record
        return env

    @contextmanager
    def backend(self, mode="live", record="records"):
        # tempfile caches its directory on first use; scope it to this fixture for in-process calls.
        with patch.dict(os.environ, self.environment(mode, record), clear=True), \
                patch.object(tempfile, "tempdir", str(self.root)):
            yield

    def run_command(self, args, mode="live", record="records", env=None):
        return subprocess.run(args, cwd=self.root, env=env or self.environment(mode, record), capture_output=True, timeout=15)

    def cli(self, *args, mode="live", record="records", env=None):
        return self.run_command([sys.executable, str(BAZEL_DIR / "bazel_patterns.py"), *args], mode, record, env)

    def entry(self, text="//...", output="label", options=(), tool="bazel", record="records"):
        args = ["query", "--output=" + output, *options] if tool == "bazel" else ["ls-files"]
        request, key = identity(tool, args, text)
        return self.root / record / key, request

    def assert_incomplete(self, record="records"):
        root = self.root / record
        self.assertEqual({path.name for path in root.iterdir()}, {".recording-failed"})
        self.assertTrue((root / ".recording-failed").read_text().strip())
        with self.backend("replay", record), self.assertRaises(boundary.RecordMissing):
            boundary.query("//...")

    def test_rule_attribute_helpers(self):
        names = ("srcs", "data", "args")
        self.assertEqual(boundary.rule_attr_options(names),
                         ("--noproto:locations", "--proto:output_rule_attrs=srcs,data,args"))
        attributes = [{"name": name} for name in names]
        rule = {"name": "//p:p_test", "attribute": attributes}
        self.assertEqual(boundary.require_rule_attrs(rule, names), dict(zip(names, attributes)))
        for missing in names:
            rule["attribute"] = [attribute for attribute in attributes if attribute["name"] != missing]
            with self.subTest(missing=missing), self.assertRaises(ValueError) as refused:
                boundary.require_rule_attrs(rule, names)
            self.assertIn("//p:p_test", str(refused.exception))
            self.assertIn(missing, str(refused.exception))

    def test_raw_round_trip(self):
        raw = b"\n  //:a \r\n\t\r//:a\n\n//:tail\xff"
        errors = b"INFO: success\xff\r\n\n"
        self.answer(raw, errors)
        text = '//:a\n + "//:\u00fc"\n'
        command = ("query", "--output=package", "--nograph:factored", "--", text)
        live = self.cli(*command)
        recorded = self.cli(*command, mode="record")
        self.assertEqual((live.returncode, live.stdout, live.stderr), (0, raw, errors))
        self.assertEqual((recorded.returncode, recorded.stdout, recorded.stderr), (0, raw, errors))
        self.native.unlink()
        replay = self.cli(*command, mode="replay")
        self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (0, raw, b""))
        entry, _ = self.entry(text, output="package", options=("--nograph:factored",))
        self.assertEqual({path.name for path in entry.iterdir()}, {"request", "status", "stdout"})
        self.assertEqual((entry / "stdout").read_bytes(), raw)

    def test_text_and_line_compatibility(self):
        self.answer(b"\n //:a \r\n\t\r//:a\n\n//:tail")
        for mode in ("live", "record", "replay"):
            with self.subTest(mode=mode), self.backend(mode):
                self.assertEqual(boundary.query("//..."), ["//:a", "//:a", "//:tail"])
                self.assertEqual("".join(boundary.query_output("//...")), "\n //:a \n\t\n//:a\n\n//:tail")
        self.answer(b"")
        with self.backend("record", "empty"):
            self.assertEqual(boundary.query("//..."), [])
        with self.backend("replay", "empty"):
            self.assertEqual("".join(boundary.query_output("//...")), "")

    def test_native_refusals_and_raw_stderr(self):
        errors = b"\nINFO: setup\r\nERROR: first  \n  ERROR: indented\nERROR: last reason  \r\nnoise\n\n"
        for status in (3, 7):
            record = "refusal-" + str(status)
            self.answer(b"//:partial\n", errors, status)
            for mode in ("live", "record", "replay"):
                with self.subTest(status=status, mode=mode):
                    result = self.cli("query", "--", "//...", mode=mode, record=record)
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (status, b"//:partial\n", errors))
                    with self.backend(mode, record):
                        lines = boundary.query_lines("//...")
                        self.assertEqual(next(lines), "//:partial")
                        with self.assertRaises(boundary.QueryFailed) as failed:
                            next(lines)
                    self.assertEqual(failed.exception.reason, "ERROR: last reason  ")
                    self.assertEqual(failed.exception.stderr, errors)
            entry, _ = self.entry(record=record)
            self.assertEqual((entry / "stderr").read_bytes(), errors)
        self.answer(b"partial\xff", b"native\xff\r\n\n", 7)
        recorded = self.cli("query", "--", "binary", mode="record")
        replay = self.cli("query", "--", "binary", mode="replay")
        self.assertEqual((recorded.returncode, recorded.stdout, recorded.stderr), (7, b"partial\xff", b"native\xff\r\n\n"))
        self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (recorded.returncode, recorded.stdout, recorded.stderr))

    def test_live_reason_fallbacks(self):
        for stderr, reason in ((b"last line  \n\n", "last line  "), (b" \n\t", "exit 7"), (b"  ERROR: indented\nlast\n", "last")):
            self.answer(b"", stderr, 7)
            with self.subTest(stderr=stderr), self.backend():
                with self.assertRaises(boundary.QueryFailed) as failed:
                    boundary.query("//...")
                self.assertEqual(failed.exception.reason, reason)

    def test_repeated_requests_run_live_and_refuse_changed_bytes(self):
        with self.backend("record"):
            self.assertEqual(boundary.query("//..."), ["//:answer"])
            alternate = self.root / "other-native"
            alternate.write_text(NATIVE)
            alternate.chmod(0o755)
            os.environ["BAZEL"] = str(alternate)
            self.answer(stderr=b"INFO: successful invocation progress may differ\n")
            self.assertEqual(boundary.query("//..."), ["//:answer"])
        self.assertEqual((self.fixture / "calls").read_bytes(), b"xx")
        self.assertEqual(len(list((self.root / "records").iterdir())), 1)
        self.answer(b"//:changed\n")
        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")
        self.assertEqual((self.fixture / "calls").read_bytes(), b"xxx")
        entry, _ = self.entry()
        self.assertEqual((entry / "stdout").read_bytes(), b"//:answer\n")
        with self.backend("replay"), self.assertRaises(boundary.RecordInvalid):
            boundary.query("//...")
        self.answer(b"//:answer\n", b"ERROR: refusal\n", 7)
        with self.backend("record", "refusal"), self.assertRaises(boundary.QueryFailed):
            boundary.query("//...")
        self.answer(b"//:answer\n", b"ERROR: changed\n", 7)
        with self.backend("record", "refusal"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")
        self.answer(b"//:answer\n", b"ERROR: refusal\n", 3)
        with self.backend("record", "refusal"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")

    def test_missing_request_names_exact_identity(self):
        options = boundary.rule_attr_options(("args",))
        with self.backend("record"):
            boundary.query("//...", output="streamed_jsonproto", options=options)
        for text, output, opts in (("//...\n", "streamed_jsonproto", options), ("//...", "label", options), ("//...", "streamed_jsonproto", options[::-1]), ("//...", "streamed_jsonproto", ())):
            with self.subTest(text=text, output=output, options=opts), self.backend("replay"):
                with self.assertRaises(boundary.RecordMissing) as failed:
                    boundary.query(text, output=output, options=opts)
                entry, request = self.entry(text, output, opts)
                self.assertIn(entry.name, str(failed.exception))
                self.assertIn(request.decode(), str(failed.exception))
                self.assertNotIsInstance(failed.exception, (OSError, boundary.QueryFailed))
        with self.backend("replay"), self.assertRaises(boundary.RecordMissing):
            boundary.git_ls_files()
        result = self.cli("query", "--", "missing", mode="replay")
        self.assertEqual(result.returncode, 70)
        self.assertIn(b"missing native request", result.stderr)
        self.assertEqual(result.stdout, b"")

    def test_invalid_records_are_not_refusals(self):
        with self.backend("record"):
            boundary.query("//...")
        entry, _ = self.entry()
        originals = {p.name: p.read_bytes() for p in entry.iterdir()}
        for name, replacement in (("request", b"{}"), ("status", b"33\n"), ("status", b"-9\n"), ("status", b"nonsense"), ("status", b"00\n"), ("stdout", None), ("status", b"7\n"), ("stderr", b"successful diagnostics"), ("unexpected", b"")):
            with self.subTest(name=name, replacement=replacement):
                for path in entry.iterdir():
                    path.unlink()
                for filename, content in originals.items():
                    (entry / filename).write_bytes(content)
                if replacement is None:
                    (entry / name).unlink()
                else:
                    (entry / name).write_bytes(replacement)
                with self.backend("replay"), self.assertRaises(boundary.RecordInvalid) as failed:
                    boundary.query("//...")
                self.assertNotIsInstance(failed.exception, (OSError, boundary.QueryFailed))

    def test_transport_checks_unused_records_before_copying(self):
        parent = self.root / "transport"
        parent.mkdir()
        with self.backend("record", "transport/checker"):
            boundary.query("//...")
        checker = parent / "checker"
        entry = next(checker.iterdir())
        original = {p.name: p.read_bytes() for p in entry.iterdir()}
        self.assertEqual(self.cli("validate-records", str(parent)).returncode, 0)
        for fault in ("symlink-payload", "symlink-request", "symlink-entry", "symlink-checker",
                      "symlink-root", "missing-status", "unknown-tool", "wrong-key", "noncanonical",
                      "dot-entry", "empty-checker"):
            with self.subTest(fault=fault):
                broken = self.root / ("broken-" + fault)
                shutil.copytree(parent, broken)
                source = broken / "checker"
                row = source / entry.name
                if fault.startswith("symlink-"):
                    target = {"symlink-payload": row / "stdout", "symlink-request": row / "request",
                              "symlink-entry": row, "symlink-checker": source, "symlink-root": broken}[fault]
                    outside = self.root / ("outside-" + fault)
                    target.rename(outside)
                    target.symlink_to(outside, target_is_directory=outside.is_dir())
                elif fault == "missing-status":
                    (row / "status").unlink()
                elif fault == "unknown-tool":
                    request = json.loads(original["request"])
                    request["tool"] = "other"
                    (row / "request").write_text(json.dumps(request))
                elif fault == "wrong-key":
                    row.rename(source / ("0" * 64))
                elif fault == "noncanonical":
                    (row / "request").write_bytes(original["request"] + b"\n")
                elif fault == "dot-entry":
                    (source / ".partial").mkdir()
                else:
                    shutil.rmtree(row)
                done = self.cli("validate-records", str(broken))
                self.assertEqual(done.returncode, 70, done.stderr)
                self.assertTrue(done.stderr)
        self.assertEqual({p.name: p.read_bytes() for p in entry.iterdir()}, original)

    def test_recording_rejects_run_failures_but_live_keeps_queryfailed(self):
        for status in (1, 2, 8, 9, 32, 33, 34, 35, 36, 37, 38, 39, 41, 42, 43, 44, 45, 47, 49, 99):
            self.answer(b"//:partial\n", b"ERROR: native run failed\n", status)
            with self.subTest(status=status):
                with self.backend(), self.assertRaises(boundary.QueryFailed):
                    boundary.query("//...")
                with self.backend("record"), self.assertRaises(boundary.RecordingFailed) as failed:
                    boundary.query("//...")
                self.assertIn(str(status), str(failed.exception))
                self.assertNotIsInstance(failed.exception, (OSError, boundary.QueryFailed))
                self.assert_incomplete()
        result = self.cli("query", "--", "//...", mode="record")
        self.assertEqual(result.returncode, 70)
        self.assertIn(b"unusable native exit 99", result.stderr)
        self.assert_incomplete()

    def test_spawn_signal_and_write_failure_never_publish(self):
        self.env["BAZEL"] = str(self.root / "no-native")
        with self.backend(), self.assertRaises(boundary.QueryFailed) as failed:
            boundary.query("//...")
        self.assertIsInstance(failed.exception.__cause__, OSError)
        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")
        self.assert_incomplete()
        self.env["BAZEL"] = str(self.native)
        (self.fixture / "signal").write_text(str(signal.SIGTERM))
        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")
        self.assert_incomplete()
        blocked = self.root / "not-a-directory"
        blocked.write_text("blocked")
        with self.backend("record", "not-a-directory/records"), self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")

    def test_early_close_reaps_and_discards_partial_answer(self):
        (self.fixture / "hold").touch()
        with self.backend("record"):
            lines = boundary.query_lines("//...")
            self.assertEqual(next(lines), "//:answer")
            pid = int((self.fixture / "pid").read_text())
            entry, _ = self.entry()
            self.assertFalse(entry.exists())
            with self.backend("replay"), self.assertRaises(boundary.RecordMissing):
                boundary.query("//...")
            lines.close()
        with self.assertRaises(ChildProcessError):
            os.waitpid(pid, os.WNOHANG)
        self.assert_incomplete()
        self.assertIn("stdout closed before EOF", (self.root / "records/.recording-failed").read_text())

    def test_backend_configuration(self):
        for values in ({"BAZEL_PATTERNS_BACKEND": "unknown"}, {"BAZEL_PATTERNS_BACKEND": "record"}, {"BAZEL_PATTERNS_BACKEND": "record", "BAZEL_PATTERNS_STAGING": "relative"}, {"BAZEL_PATTERNS_BACKEND": "replay"}, {"BAZEL_PATTERNS_BACKEND": "replay", "BAZEL_PATTERNS_RECORD": str(self.root)}, {"BAZEL_PATTERNS_BACKEND": "replay", "BAZEL_PATTERNS_RECORD": "a/../b"}, {"BAZEL_PATTERNS_BACKEND": "live", "BAZEL_PATTERNS_STAGING": str(self.root)}, {"BAZEL_PATTERNS_BACKEND": "live", "BAZEL_PATTERNS_RECORD": "records"}):
            env = dict(self.env, **values)
            with self.subTest(values=values):
                result = self.cli("query", "--", "//...", env=env)
                self.assertEqual(result.returncode, 70)
                self.assertEqual(result.stdout, b"")
        self.assertFalse((self.fixture / "calls").exists())

    def git(self, *args):
        result = self.run_command(["git", *args])
        self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def test_native_git_quoting_round_trip(self):
        self.git("init", "--quiet")
        self.git("config", "core.quotePath", "true")
        for name in ("plain", "space name", "line\nbreak", "\u00e9"):
            (self.root / name).touch()
            self.git("add", "--", name)
        expected = self.git("ls-files").stdout
        self.assertIn(b'"line\\nbreak"', expected)
        with self.backend("record"):
            self.assertEqual(boundary.git_ls_files().encode(), expected)
        self.git("rm", "--cached", "--", "plain")
        env = self.environment("replay")
        env["PATH"] = str(self.root / "no-tools")
        replay = self.cli("ls-files", env=env)
        self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (0, expected, b""))

    def test_git_run_failure_is_not_a_replayed_refusal(self):
        with self.backend(), self.assertRaises(subprocess.CalledProcessError):
            boundary.git_ls_files()
        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            boundary.git_ls_files()
        result = self.cli("ls-files", mode="record")
        self.assertEqual(result.returncode, 70)
        self.assert_incomplete()

    def test_verified_head_round_trip(self):
        self.git("init", "--quiet")
        self.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                 "commit", "--quiet", "--allow-empty", "-m", "fixture")
        expected = self.git("rev-parse", "--verify", "HEAD").stdout
        with self.backend():
            self.assertEqual(boundary.git_head().encode(), expected)
        with self.backend("record"):
            self.assertEqual(boundary.git_head().encode(), expected)
        request, key = identity("git", ["rev-parse", "--verify", "HEAD"], "")
        entry = self.root / "records" / key
        self.assertEqual((entry / "request").read_bytes(), request)
        self.assertEqual((entry / "stdout").read_bytes(), expected)
        env = self.environment("replay")
        env["PATH"] = str(self.root / "no-tools")
        done = self.cli("head", env=env)
        self.assertEqual((done.returncode, done.stdout, done.stderr), (0, expected, b""))
        with self.backend("replay"):
            self.assertEqual(boundary.git_head().encode(), expected)

    def test_head_failure_marks_recording_incomplete(self):
        with self.backend(), self.assertRaises(subprocess.CalledProcessError):
            boundary.git_head()
        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            boundary.git_head()
        self.assert_incomplete()
        done = self.cli("head", mode="record")
        self.assertEqual(done.returncode, 70)
        self.assertIn(b"unusable native exit", done.stderr)
        self.assert_incomplete()

    def test_failure_markers_for_repeat_validation_and_bytes(self):
        for failure in ("invalid", "names", "bytes"):
            record = "repeat-" + failure
            with self.backend("record", record):
                boundary.query("//...")
            entry, _ = self.entry(record=record)
            if failure == "invalid":
                (entry / "status").write_bytes(b"99\n")
            elif failure == "names":
                self.answer(b"//:answer\n", b"ERROR: refusal\n", 7)
            else:
                self.answer(b"//:different\n")
            with self.backend("record", record), self.assertRaises(boundary.RecordingFailed) as failed:
                boundary.query("//...")
            self.assertIn(str(failed.exception), (self.root / record / ".recording-failed").read_text())
            self.assertEqual({path.name for path in (self.root / record).iterdir()},
                             {entry.name, ".recording-failed"})
            self.answer()

    def test_short_write_and_publish_oserror_mark_incomplete(self):
        class ShortSink:
            def write(self, data):
                return len(data) - 1

        with self.backend("record"), self.assertRaises(boundary.RecordingFailed):
            reader = boundary._RecordingReader(io.BufferedReader(io.BytesIO(b"native")), ShortSink())
            reader.readinto(bytearray(32))
        self.assert_incomplete()
        with self.backend("record"), patch.object(boundary.os, "rename", side_effect=OSError("publish failed")), \
                self.assertRaises(boundary.RecordingFailed):
            boundary.query("//...")
        self.assertIn("publish failed", (self.root / "records/.recording-failed").read_text())
        self.assert_incomplete()

    def test_live_early_close_reaps_without_recording(self):
        (self.fixture / "hold").touch()
        with self.backend():
            lines = boundary.query_lines("//...")
            self.assertEqual(next(lines), "//:answer")
            pid = int((self.fixture / "pid").read_text())
            lines.close()
        with self.assertRaises(ChildProcessError):
            os.waitpid(pid, os.WNOHANG)
        self.assertFalse((self.root / "records").exists())

    def checker_fixture(self, script):
        (self.root / "bazel").mkdir(exist_ok=True)
        for name in (script, "bazel_patterns.py"):
            (self.root / "bazel" / name).symlink_to(BAZEL_DIR / name)
        return ["bash", str(self.root / "bazel" / script)]

    def test_inventory_diagnostic_refusal_and_missing_record(self):
        command = self.checker_fixture("test-inventory.sh")
        package = self.root / "pkg"
        package.mkdir()
        for name in ("p_test.go", "peer.test.ts", "lost.test.ts", "BUILD.bazel"):
            (package / name).touch()
        self.git("init", "--quiet")
        self.git("add", "--", "pkg")
        diagnostic = "tests(rdeps(//..., //pkg:peer.test.ts, 1))"
        refusal = "INFO: native context\nERROR: diagnostic refused\nextra detail\n\n"
        mapping = {
            'labels(srcs, kind("^go_test rule$", //...))': {"stdout": "//pkg:p_test.go\n"},
            'labels(srcs, tests(//...)) + labels(data, kind("^sh_test rule$", //...))': {"stdout": "//pkg:peer.test.ts\n"},
            diagnostic: {"status": 7, "stderr": refusal},
        }
        (self.fixture / "mapping").write_text(json.dumps(mapping))
        recorded = self.run_command(command, "record")
        self.assertEqual(recorded.returncode, 1, recorded.stderr)
        self.assertIn(b"pkg/lost.test.ts is in no Bazel test target", recorded.stdout)
        self.assertIn(b"add it to a test target in pkg/BUILD.bazel", recorded.stdout)
        self.assertEqual(recorded.stderr, refusal.encode())
        self.native.unlink()
        replay = self.run_command(command, "replay")
        self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (1, recorded.stdout, recorded.stderr))
        entry, _ = self.entry(diagnostic)
        shutil.rmtree(entry)
        missing = self.run_command(command, "replay")
        self.assertEqual(missing.returncode, 70, missing.stderr)
        self.assertIn(b"missing native request", missing.stderr)
        self.assertIn(diagnostic.encode(), missing.stderr)
        self.assertNotIn(b"add it to a test target", missing.stdout)

    def test_tree_queries_keep_full_native_refusals(self):
        command = self.checker_fixture("tree-aggregates.sh") + ["--check"]
        refusal = "INFO: native context\nERROR: tree refused\nfull detail\n\n"
        for failed in ("packages", "go-targets"):
            mapping = {
                "//...": {"stdout": "\npackages/envoy\n"},
                'kind("go_library|go_binary", set(//packages/envoy/...))': {"stdout": ""},
            }
            expression = "//..." if failed == "packages" else 'kind("go_library|go_binary", set(//packages/envoy/...))'
            mapping[expression] = {"status": 7, "stderr": refusal}
            (self.fixture / "mapping").write_text(json.dumps(mapping))
            recorded = self.run_command(command, "record", failed)
            self.assertEqual(recorded.returncode, 1, recorded.stderr)
            self.assertTrue(recorded.stderr.endswith(refusal.encode()), recorded.stderr)
            replay = self.run_command(command, "replay", failed)
            self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (1, recorded.stdout, recorded.stderr))
        missing = self.run_command(command, "replay", "absent")
        self.assertEqual(missing.returncode, 70)
        self.assertIn(b"missing native request", missing.stderr)

    def test_go_reader_requires_object_not_nonempty_args(self):
        for index, attributes in enumerate(([{"name": "args"}], [{"name": "args", "stringListValue": []}], [{"name": "args", "stringListValue": ["-test.run=TestOne"]}], [])):
            label = "//packages/p:p_test"
            row = {"type": "RULE", "rule": {"name": label, "ruleClass": "go_test", "attribute": attributes}}
            self.answer((json.dumps(row) + "\n").encode())
            for mode in ("live", "record", "replay"):
                with self.subTest(attributes=attributes, mode=mode), self.backend(mode, f"go-{index}"):
                    if attributes:
                        self.assertEqual(go_names.go_tests(), {label: ("packages/p", "p_test", attributes[0].get("stringListValue", []))})
                    else:
                        with self.assertRaises(SystemExit) as refused:
                            go_names.go_tests()
                        self.assertIn(label, str(refused.exception))
                        self.assertIn("args", str(refused.exception))
        with self.backend("replay", "no-go-record"), self.assertRaises(boundary.RecordMissing):
            go_names.go_tests()

    def go_fixture(self, module="module", declaration="module example.invalid/fixture\n"):
        directory = self.root / module / "part"
        directory.mkdir(parents=True)
        (self.root / module / "go.mod").write_text(declaration)
        (directory / "part_test.go").write_text("package part\n")
        tools = self.root / "tools"
        tools.mkdir(exist_ok=True)
        if not (tools / "go").exists():
            (tools / "go").symlink_to(self.native)
        self.env["PATH"] = str(tools) + os.pathsep + os.defpath
        return directory

    def test_go_facts_replay_in_declared_sources_without_native_tools(self):
        import go_build_tags

        directory = self.go_fixture()
        raw = b'{"ImportPath":"example.invalid/fixture/part","TestGoFiles":["part_test.go"]}\n'
        self.answer(raw)
        with self.backend("record"):
            self.assertEqual(go_build_tags.compiled(Path("module"), "linux", "amd64", [],
                                                    [Path("module/part")]),
                             {str(directory / "part_test.go")})
        calls = (self.fixture / "calls").read_bytes()
        entries = list((self.root / "records").iterdir())
        self.assertEqual(len(entries), 1)
        native = json.loads((entries[0] / "request").read_bytes())
        self.assertEqual(native["tool"], "go")
        self.assertEqual(native["directory"], "module")
        self.assertEqual(native["args"], ["list", "-e", "-find",
                                        "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles",
                                        "-tags", "", "./part"])
        self.assertEqual(native["environment"],
                         {"GOENV": "off", "GOOS": "linux", "GOARCH": "amd64", "GOPROXY": "off"})
        self.assertEqual((entries[0] / "stdout").read_bytes(), raw)
        for payload in entries[0].iterdir():
            self.assertNotIn(str(self.root).encode(), payload.read_bytes())
        copied = self.root / "declared-copy"
        shutil.copytree(self.root / "module", copied / "module")
        shutil.copytree(self.root / "records", copied / "records")
        with self.backend("replay"):
            os.chdir(copied)
            os.environ["PATH"] = str(self.root / "no-tools")
            try:
                self.assertEqual(go_build_tags.compiled(Path("module"), "linux", "amd64", [],
                                                        [Path("module/part")]),
                                 {str(copied / "module/part/part_test.go")})
                with self.assertRaises(boundary.RecordMissing):
                    go_build_tags.compiled(Path("module"), "linux", "arm64", [], [Path("module/part")])
            finally:
                os.chdir(self.root)
        self.assertEqual((self.fixture / "calls").read_bytes(), calls)

    def test_go_membership_keeps_flags_and_scopes_equal_module_names_per_invocation(self):
        import go_build_tags

        first = self.go_fixture("first", 'module "example.invalid/fixture" // current module\n')
        second = self.go_fixture("second")
        raw = b'{"ImportPath":"example.invalid/fixture/part","TestGoFiles":["part_test.go"]}\n'
        self.answer(raw)
        for mode in ("live", "record", "replay"):
            with self.subTest(mode=mode), self.backend(mode):
                for module, directory in (("first", first), ("second", second)):
                    self.assertEqual(go_build_tags.compiled(Path(module), "linux", "amd64",
                                                            ["probe", "other"], [directory], race=True,
                                                            CGO_ENABLED="1"),
                                     {str(directory / "part_test.go")})
        requests = [json.loads((entry / "request").read_bytes())
                    for entry in (self.root / "records").iterdir()]
        self.assertEqual({request["directory"] for request in requests}, {"first", "second"})
        self.assertEqual(len(requests), 2)
        for request in requests:
            self.assertEqual(request["args"], ["list", "-e", "-find", "-race",
                                              "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles",
                                              "-tags", "probe,other", "./part"])
            self.assertEqual(request["environment"]["CGO_ENABLED"], "1")

    def test_go_membership_accepts_known_empty_packages_without_dropping_requests(self):
        import go_build_tags

        self.go_fixture()
        self.answer(b'{"ImportPath":"example.invalid/fixture"}\n'
                    b'{"ImportPath":"example.invalid/fixture/part","GoFiles":[],"TestGoFiles":[]}\n')
        for mode in ("live", "record", "replay"):
            with self.subTest(mode=mode), self.backend(mode):
                self.assertEqual(go_build_tags.compiled(Path("module"), "linux", "amd64", [],
                                                        [Path("module"), Path("module/part")]), set())
        request = json.loads(next((self.root / "records").iterdir()).joinpath("request").read_bytes())
        self.assertEqual(request["args"][-2:], [".", "./part"])

    def test_go_membership_refuses_unknown_conflicting_missing_and_undeclared_rows(self):
        import go_build_tags

        directory = self.go_fixture()
        good = {"ImportPath": "example.invalid/fixture/part", "TestGoFiles": ["part_test.go"]}
        (self.root / "outside.go").write_text("package part\n")
        (directory / "escape.go").symlink_to(self.root / "outside.go")
        outputs = [
            [],
            [{"ImportPath": "example.invalid/elsewhere", "TestGoFiles": []}],
            [good, {"ImportPath": "example.invalid/fixture/part"}],
            [{**good, "Dir": str(directory)}],
            [{**good, "TestGoFiles": ["absent_test.go"]}],
            [{**good, "TestGoFiles": [str(directory / "part_test.go")]}],
            [{**good, "TestGoFiles": ["../go.mod"]}],
            [{**good, "TestGoFiles": ["escape.go"]}],
            [{**good, "TestGoFiles": None}],
        ]
        for index, rows in enumerate(outputs):
            raw = b"".join((json.dumps(row) + "\n").encode() for row in rows)
            self.answer(raw)
            with self.subTest(rows=rows), self.backend(), self.assertRaises(ValueError):
                go_build_tags.compiled(Path("module"), "linux", "amd64", [], [Path("module/part")])
            record = f"invalid-membership-{index}"
            with self.backend("record", record), self.assertRaises(boundary.BackendUnusable):
                go_build_tags.compiled(Path("module"), "linux", "amd64", [], [Path("module/part")])
            self.assertTrue((self.root / record / ".recording-failed").is_file())
            with self.backend("replay", record), self.assertRaises(boundary.BackendUnusable):
                go_build_tags.compiled(Path("module"), "linux", "amd64", [], [Path("module/part")])

    def test_go_membership_refuses_unavailable_declarations_and_out_of_scope_directories(self):
        import go_build_tags

        directory = self.go_fixture()
        declaration = self.root / "module/go.mod"
        for index, text in enumerate((None, "", "module one\nmodule two\n", 'module "unterminated\n')):
            if text is None:
                declaration.unlink()
            else:
                declaration.write_text(text)
            for mode, failure in (("live", ValueError), ("record", boundary.BackendUnusable)):
                with self.subTest(text=text, mode=mode), self.backend(mode, f"declaration-{index}"):
                    with self.assertRaises(failure):
                        go_build_tags.compiled(Path("module"), "linux", "amd64", [], [directory])
        declaration.write_text("module example.invalid/fixture\n")
        outside = self.root / "outside"
        outside.mkdir()
        (directory / "go.mod").write_text("module example.invalid/nested\n")
        for requested in ([outside], [directory], [self.root / "module/absent"]):
            with self.subTest(requested=requested), self.backend(), self.assertRaises(ValueError):
                go_build_tags.compiled(Path("module"), "linux", "amd64", [], requested)
        self.assertFalse((self.fixture / "calls").exists())

    def test_go_platforms_remain_separate_raw_facts(self):
        import go_build_tags

        self.go_fixture()
        raw = b"linux/amd64\nlinux/arm64\n"
        self.answer(raw)
        for mode in ("live", "record", "replay"):
            with self.subTest(mode=mode), self.backend(mode):
                operating_systems, architectures = go_build_tags.platforms(Path("module"))
                self.assertIn("linux", operating_systems)
                self.assertTrue({"amd64", "arm64"} <= architectures)
        entry = next((self.root / "records").iterdir())
        self.assertEqual(json.loads((entry / "request").read_bytes())["args"], ["tool", "dist", "list"])
        self.assertEqual((entry / "stdout").read_bytes(), raw)

    def test_go_fact_boundary_refuses_old_projections_and_out_of_scope_requests(self):
        self.go_fixture()
        projection = "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles"
        approved = ["list", "-e", "-find", projection, "-tags", "probe,other", "./part"]
        old = ["list", "-e", "-find", "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles",
               "-tags", "probe,other", "./part"]
        cases = [
            (old, "module"),
            ([*old[:3], "-race", *old[3:]], "module"),
            ([*approved[:3], projection + ",Dir", *approved[4:]], "module"),
            (approved, str(self.root / "module")),
            (approved, "../module"),
            (approved, "module/../module"),
            (["tool", "dist", "list"], "../module"),
            ([*approved[:-1], "./..."], "module"),
            ([*approved[:-1], "./../part"], "module"),
            ([*approved[:-1], str(self.root / "module/part")], "module"),
            ([*approved[:-1], "example.invalid/fixture/part"], "module"),
        ]
        for index, (args, directory) in enumerate(cases):
            record = f"unsupported-go-{index}"
            for mode in ("live", "record", "replay"):
                with self.subTest(args=args, directory=directory, mode=mode), self.backend(mode, record):
                    with self.assertRaises(boundary.BackendUnusable):
                        context = {"GOENV": "off"} if args[:3] == ["tool", "dist", "list"] else {
                            "GOENV": "off", "GOOS": "linux", "GOARCH": "amd64", "GOPROXY": "off"}
                        with boundary._answer("go", args, "", directory, context):
                            self.fail("an unsupported Go request reached a native reader")
            self.assertEqual({path.name for path in (self.root / record).iterdir()},
                             {".recording-failed"})
        self.assertFalse((self.fixture / "calls").exists())

    def test_transport_refuses_unused_canonical_go_projections_and_directories(self):
        approved = ["list", "-e", "-find",
                    "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles",
                    "-tags", "", "./part"]
        cases = [
            ([*approved[:3], "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles", *approved[4:]], "module"),
            (approved, str(self.root / "module")),
            (approved, "../module"),
            (approved, "module/../module"),
            (["tool", "dist", "list"], "../module"),
        ]
        for index, (args, directory) in enumerate(cases):
            with self.subTest(args=args, directory=directory):
                parent = self.root / f"unused-go-{index}"
                record = f"unused-go-{index}/checker"
                with self.backend("record", record):
                    self.assertEqual(boundary.query("//..."), ["//:answer"])
                calls = (self.fixture / "calls").read_bytes()
                fields = {"tool": "go", "args": args, "input": "", "directory": directory,
                          "environment": ({"GOENV": "off"} if args[:3] == ["tool", "dist", "list"] else
                                          {"GOENV": "off", "GOOS": "linux", "GOARCH": "amd64", "GOPROXY": "off"})}
                request = json.dumps(fields, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode("ascii")
                row = parent / "checker" / hashlib.sha256(request).hexdigest()
                row.mkdir()
                payload = {"request": request, "status": b"0\n", "stdout": b'{"Dir":"/physical/module"}\n'}
                for name, content in payload.items():
                    (row / name).write_bytes(content)
                with self.backend("replay", record):
                    self.assertEqual(boundary.query("//..."), ["//:answer"])
                done = self.cli("validate-records", str(parent))
                self.assertEqual(done.returncode, 70, done.stderr)
                self.assertEqual((self.fixture / "calls").read_bytes(), calls)
                self.assertEqual({path.name: path.read_bytes() for path in row.iterdir()}, payload)

    def test_fact_variants_refuse_unsupported_commands_and_unused_context(self):
        query = {"tool": "bazel", "args": ["query", "--output=label"], "input": "//..."}
        go = {"tool": "go", "args": ["list", "-e", "-find",
                                    "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles",
                                    "-tags", "", "./part"], "input": "", "directory": "module",
              "environment": {"GOENV": "off", "GOOS": "linux", "GOARCH": "amd64", "GOPROXY": "off"}}
        cases = [
            {**query, "args": ["build", "//:target"]},
            {**query, "args": ["run", "//:target"]},
            {**query, "args": ["query"]},
            {**query, "args": ["query", "//:target"]},
            {**query, "directory": "."},
            {**query, "environment": {}},
            {**query, "tool": "other"},
        ]
        for args in (["ls-files"], ["rev-parse", "--verify", "HEAD"]):
            git = {"tool": "git", "args": args, "input": ""}
            cases.extend(({**git, "directory": "."}, {**git, "environment": {}},
                          {**git, "input": "unused stdin\n"}))
        cases.extend((
            {"tool": "git", "args": ["status", "--porcelain"], "input": ""},
            {**go, "input": "unused stdin\n"},
            {key: value for key, value in go.items() if key != "environment"},
            {**go, "environment": {}},
            {**go, "environment": {**go["environment"], "GOENV": "on"}},
            {**go, "environment": {key: value for key, value in go["environment"].items() if key != "GOOS"}},
            {**go, "environment": {**go["environment"], "GOCACHE": "/physical/cache"}},
            {**go, "args": ["tool", "dist", "list"]},
        ))
        for index, fields in enumerate(cases):
            with self.subTest(fields=fields):
                before = (self.fixture / "calls").read_bytes() if (self.fixture / "calls").exists() else b""
                for mode in ("live", "record", "replay"):
                    with self.backend(mode, f"variant-refusal-{index}"), self.assertRaises(boundary.BackendUnusable):
                        with boundary._answer(fields["tool"], fields["args"], fields["input"],
                                              fields.get("directory"), fields.get("environment")):
                            self.fail("an unsupported fact variant reached a native reader")
                self.assertEqual((self.fixture / "calls").read_bytes() if (self.fixture / "calls").exists() else b"",
                                 before)
                parent = self.root / f"unused-variant-{index}"
                record = f"unused-variant-{index}/checker"
                with self.backend("record", record):
                    self.assertEqual(boundary.query("//..."), ["//:answer"])
                calls = (self.fixture / "calls").read_bytes()
                request = json.dumps(fields, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode("ascii")
                row = parent / "checker" / hashlib.sha256(request).hexdigest()
                row.mkdir()
                payload = {"request": request, "status": b"0\n", "stdout": b"unused answer\n"}
                for name, content in payload.items():
                    (row / name).write_bytes(content)
                with self.backend("replay", record):
                    self.assertEqual(boundary.query("//..."), ["//:answer"])
                done = self.cli("validate-records", str(parent))
                self.assertEqual(done.returncode, 70, done.stderr)
                self.assertEqual((self.fixture / "calls").read_bytes(), calls)
                self.assertEqual({path.name: path.read_bytes() for path in row.iterdir()}, payload)

    def test_query_variants_keep_native_formats_options_and_text(self):
        text = 'let targets = "//..." in $targets\n'
        for index, (output, options) in enumerate((
            ("label", ()),
            ("label_kind", ()),
            ("package", ()),
            ("graph", ("--nograph:factored", "--order_output=full", "--graph:node_limit=-1")),
            ("streamed_jsonproto", ("--noproto:locations", "--proto:output_rule_attrs=srcs,data,args")),
            ("xml", ("--order_output", "full")),
        )):
            record = f"query-variant-{index}/checker"
            for mode in ("live", "record", "replay"):
                with self.subTest(output=output, mode=mode), self.backend(mode, record):
                    self.assertEqual(boundary.query(text, output=output, options=options), ["//:answer"])
            row, = (self.root / record).iterdir()
            expected = {"tool": "bazel", "args": ["query", "--output=" + output, *options], "input": text}
            self.assertEqual((row / "request").read_bytes(),
                             json.dumps(expected, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode("ascii"))
            self.assertEqual(self.cli("validate-records", str(self.root / f"query-variant-{index}")).returncode, 0)

    def test_physical_directory_facts_cannot_be_recorded(self):
        self.go_fixture()
        for tool, args in (("git", ("rev-parse", "--show-toplevel")), ("go", ("env", "GOROOT"))):
            for mode in ("live", "record", "replay"):
                with self.subTest(tool=tool, mode=mode), self.backend(mode, f"physical-{tool}"):
                    with self.assertRaises(boundary.BackendUnusable):
                        with boundary._answer(tool, args, ""):
                            self.fail("a physical-directory fact reached a native reader")
            self.assertEqual({path.name for path in (self.root / f"physical-{tool}").iterdir()},
                             {".recording-failed"})
        self.assertFalse((self.fixture / "calls").exists())



unittest.main(argv=[sys.argv[0], *CASES], verbosity=2)
PY
