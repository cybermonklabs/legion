import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
TRANSLATOR = SCRIPTS / "actionlint-annotations.py"
TOKEN = "0123456789abcdef0123456789abcdef"


class AnnotationSafety(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="actionlint-annotations-", dir=os.environ.get("TEST_TMPDIR"))
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.token = self.work / "token"
        self.token.write_text(TOKEN)
        self.sink = self.work / "sink"
        self.sink.write_bytes(b"")
        self.env = dict(os.environ, CI_LOG_STEP_TOKEN_FILE=str(self.token),
                        CI_LOG_STEP_SINK=str(self.sink), CI_LOG_STEP_WRITER=str(SCRIPTS / "ci-log-command"))
        self.row = {"filepath": "workflow,:%.yaml\r\n::warning::path-injection",
                    "line": 7, "column": 11, "kind": "syntax-check",
                    "message": "wrong%\r\n::error::message-injection"}

    def invoke(self, data):
        return subprocess.run([sys.executable, str(TRANSLATOR)], input=data,
                              env=self.env, capture_output=True, timeout=10)

    def test_untrusted_path_and_message_stay_inside_one_own_command(self):
        result = self.invoke(json.dumps([self.row]).encode())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(self.sink.read_bytes().decode(),
                         f"\n::{TOKEN}::\n"
                         "::error file=workflow%2C%3A%25.yaml%0D%0A%3A%3Awarning%3A%3Apath-injection,"
                         "line=7,col=11,title=actionlint (syntax-check)::"
                         "workflow,:%25.yaml%0D%0A::warning::path-injection:7:11: "
                         "wrong%25%0D%0A::error::message-injection [syntax-check]\n"
                         f"::stop-commands::{TOKEN}\n")

    def test_missing_malformed_or_invalid_later_row_fails(self):
        for data in (b"", b"[", b"null", b"{}", b"[] []",
                     json.dumps([self.row, {"message": "incomplete"}]).encode()):
            with self.subTest(data=data):
                self.assertNotEqual(self.invoke(data).returncode, 0)

    def test_missing_writer_fails_instead_of_printing_plain_command(self):
        self.env["CI_LOG_STEP_WRITER"] = str(self.work / "missing\n::error::writer-injection")
        result = self.invoke(json.dumps([self.row]).encode())
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.sink.read_bytes(), b"")
        self.assertNotIn(b"\n::error::writer-injection", result.stdout + result.stderr)

    def test_failure_after_one_annotation_is_not_swallowed(self):
        writer = self.work / "writer"
        writer.write_text('#!/bin/sh\nif [ -f "$ACTIONLINT_COUNT" ]; then exit 19; fi\n'
                          ': >"$ACTIONLINT_COUNT"\nexec "$ACTIONLINT_WRITER" "$@"\n')
        writer.chmod(0o700)
        self.env.update(CI_LOG_STEP_WRITER=str(writer), ACTIONLINT_COUNT=str(self.work / "count"),
                        ACTIONLINT_WRITER=str(SCRIPTS / "ci-log-command"))
        result = self.invoke(json.dumps([self.row, self.row]).encode())
        self.assertEqual(result.returncode, 19, result.stderr)
        self.assertEqual(self.sink.read_bytes().count(b"::stop-commands::"), 1)


if __name__ == "__main__":
    unittest.main()
