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
            self.assertEqual(str(refused.exception),
                             f"//p:p_test: query rule is missing required attribute object {missing!r}")

    def test_raw_round_trip(self):
        raw = b"\n  //:a \r\n\t\r//:a\n\n//:tail\xff"
        self.answer(raw)
        text = '//:a\n + "//:\u00fc"\n'
        command = ("query", "--output=package", "--nograph:factored", "--", text)
        live = self.cli(*command)
        recorded = self.cli(*command, mode="record")
        self.assertEqual((live.returncode, live.stdout, live.stderr), (0, raw, b""))
        self.assertEqual((recorded.returncode, recorded.stdout, recorded.stderr), (0, raw, b""))
        self.native.unlink()
        replay = self.cli(*command, mode="replay")
        self.assertEqual((replay.returncode, replay.stdout, replay.stderr), (0, raw, b""))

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
        with self.backend("replay"):
            self.assertEqual(boundary.query("//..."), ["//:answer"])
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
        for name, replacement in (("request", b"{}"), ("status", b"33\n"), ("status", b"-9\n"), ("status", b"nonsense"), ("status", b"00\n"), ("stdout", None), ("status", b"7\n"), ("unexpected", b"")):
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
                        self.assertIn(label + ": query rule is missing required attribute object 'args'", str(refused.exception))
        with self.backend("replay", "no-go-record"), self.assertRaises(boundary.RecordMissing):
            go_names.go_tests()


unittest.main(argv=[sys.argv[0], *CASES], verbosity=2)
PY
