#!/usr/bin/env python3
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


# Not resolve(): the runfiles tree holds only the target's data, the source tree holds everything.
SCRIPTS = Path(os.path.abspath(__file__)).parent
WRITER = SCRIPTS / "ci-log-command"
TOKEN = b"0123456789abcdef0123456789abcdef"
STEP_VARIABLES = ("CI_LOG_STEP_TOKEN_FILE", "CI_LOG_STEP_SINK", "CI_LOG_STEP_WRITER")
CALL = """
import sys
sys.path.insert(0, sys.argv[1])
from ci_log_command import emit
emit("warning", sys.stdin.buffer.read(), file="p%:,\\r\\n", title="t%:,\\r\\n")
"""
COMMAND = b"::warning file=p%25%3A%2C%0D%0A,title=t%25%3A%2C%0D%0A::body%25%0D%0A::error::planted%0A"
MESSAGE = b"body%\r\n::error::planted\n"


class PythonCommandTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-log-python-")
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.token = self.work / "token"
        self.token.write_bytes(TOKEN)
        self.sink = self.work / "sink"
        self.sink.write_bytes(b"")
        self.env = {key: value for key, value in os.environ.items() if key not in STEP_VARIABLES}
        self.env["PYTHONDONTWRITEBYTECODE"] = "1"

    def invoke(self, env, code=CALL):
        return subprocess.run([sys.executable, "-c", code, str(SCRIPTS)], input=MESSAGE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env,
                              cwd=self.work, timeout=15)

    def test_plain_command_escapes_without_using_orphaned_guard_settings(self):
        env = dict(self.env, CI_LOG_STEP_SINK=str(self.sink), CI_LOG_STEP_WRITER="/missing/writer")
        for empty in (False, True):
            with self.subTest(empty_token=empty):
                if empty:
                    env["CI_LOG_STEP_TOKEN_FILE"] = ""
                result = self.invoke(env, CALL.replace("sys.stdin.buffer.read()", "sys.stdin.read()"))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, b"")
                self.assertEqual(result.stderr, COMMAND + b"\n")
                self.assertEqual(self.sink.read_bytes(), b"")
        bare = self.invoke(env, 'import sys; sys.stderr.buffer.write(b"::warning::" + sys.stdin.buffer.read() + b"\\n")')
        self.assertEqual(bare.returncode, 0, bare.stderr)
        self.assertIn(b"\n::error::planted\n", bare.stderr)
        self.assertNotEqual(bare.stderr, COMMAND + b"\n")

    def test_guarded_command_reaches_exact_sink_not_captured_stderr(self):
        env = dict(self.env, CI_LOG_STEP_TOKEN_FILE=str(self.token), CI_LOG_STEP_SINK=str(self.sink),
                   CI_LOG_STEP_WRITER=str(WRITER))
        result = self.invoke(env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(result.stderr, b"")
        self.assertEqual(self.sink.read_bytes(), b"\n::" + TOKEN + b"::\n" + COMMAND +
                         b"\n::stop-commands::" + TOKEN + b"\n")
        self.sink.write_bytes(b"")
        bare = self.invoke(env, 'import sys; sys.stderr.buffer.write(b"::warning::" + sys.stdin.buffer.read() + b"\\n")')
        self.assertEqual(bare.returncode, 0, bare.stderr)
        self.assertEqual(self.sink.read_bytes(), b"")
        self.assertNotEqual(bare.stderr, b"")

    def test_missing_or_failed_writer_fails_without_annotation(self):
        nonexec = self.work / "not-executable"
        nonexec.write_text("#!/bin/sh\nexit 0\n")
        for writer in (None, "", "ci-log-command", str(self.work / "missing"), str(nonexec), str(self.work)):
            with self.subTest(writer=writer):
                env = dict(self.env, CI_LOG_STEP_TOKEN_FILE=str(self.token), CI_LOG_STEP_SINK=str(self.sink))
                if writer is not None:
                    env["CI_LOG_STEP_WRITER"] = writer
                result = self.invoke(env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(b"CI_LOG_STEP_WRITER", result.stderr)
                self.assertNotIn(b"::warning", result.stderr)
                self.assertEqual(result.stdout, b"")
                self.assertEqual(self.sink.read_bytes(), b"")
        failed = self.work / "failed-writer"
        failed.write_text("#!/bin/sh\nexit 23\n")
        failed.chmod(0o700)
        env["CI_LOG_STEP_WRITER"] = str(failed)
        result = self.invoke(env)
        self.assertEqual(result.returncode, 23, result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(result.stderr, b"")
        self.assertEqual(self.sink.read_bytes(), b"")
        env["CI_LOG_STEP_WRITER"] = str(WRITER)
        self.token.write_bytes(b"invalid")
        result = self.invoke(env)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"CI_LOG_STEP_TOKEN_FILE", result.stderr)
        self.assertNotIn(b"::warning", result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(self.sink.read_bytes(), b"")


if __name__ == "__main__":
    unittest.main(verbosity=2)
