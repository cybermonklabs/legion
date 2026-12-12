"""Checkout tool activation failures, literal argument interpretation, exit and signal behavior."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


HERE = Path(__file__).resolve().parent


class CheckoutTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(
            prefix="checkout runner '", dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        )
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.checkout = self.root / "checkout"
        self.runfiles = self.root / "runfiles"
        self.tmp = self.root / "test-tmp"
        self.started = self.root / "native-started"
        for path in (self.checkout / "scripts", self.checkout / "child", self.runfiles / "_main", self.tmp):
            path.mkdir(parents=True)
        (self.checkout / ".bazelrc").write_text("")
        (self.runfiles / "_main/.bazelrc").symlink_to(self.checkout / ".bazelrc")
        (self.checkout / "words").write_text("--output result.txt\n")
        self.helper = self.runfiles / "_main/bazel/tools/with-tools.sh"
        self.helper.parent.mkdir(parents=True)
        shutil.copyfile(HERE.parent / "tools/with-tools.sh", self.helper)
        checkout_runner = self.runfiles / "_main/bazel/sh/checkout.sh"
        checkout_runner.parent.mkdir(parents=True)
        shutil.copy2(HERE / "checkout.sh", checkout_runner)
        native = self.checkout / "scripts/native.py"
        native.write_text('''#!/usr/bin/env python3
import argparse, os, pathlib, signal, sys
pathlib.Path(os.environ["NATIVE_STARTED"]).write_text("started")
if os.environ.get("NATIVE_SIGNAL"):
    os.kill(os.getpid(), signal.SIGTERM)
if os.environ.get("NATIVE_STATUS"):
    sys.exit(int(os.environ["NATIVE_STATUS"]))
parser = argparse.ArgumentParser()
parser.add_argument("--value", required=True)
parser.add_argument("--output", type=pathlib.Path, required=True)
arguments = parser.parse_args()
arguments.output.write_text(arguments.value)
''')
        native.chmod(0o755)
        self.environment = {
            "PATH": os.environ["PATH"], "HOME": str(self.tmp),
            "TEST_SRCDIR": str(self.runfiles), "TEST_TMPDIR": str(self.tmp),
            "NATIVE_STARTED": str(self.started),
        }

    def run_checkout(self, *arguments, tools=False, **environment):
        command = ["bash", str(HERE / "checkout.sh")]
        if tools:
            command = ["bash", str(self.helper)]
            environment["LEGION_WRAPPED_TEST"] = "_main/bazel/sh/checkout.sh"
        return subprocess.run(
            [*command, "--in", "child", "scripts/native.py", *arguments],
            cwd=self.root, env={**self.environment, **environment},
            text=True, capture_output=True, timeout=10,
        )

    def test_tool_wrapper_refuses_a_missing_declared_executable_before_starting_the_native_command(self):
        (self.runfiles / "_main/bazel/sh/checkout.sh").unlink()
        result = self.run_checkout(tools=True)
        self.assertEqual(result.returncode, 2)
        self.assertIn("no runfile _main/bazel/sh/checkout.sh", result.stderr)
        self.assertFalse(self.started.exists())

    def test_expanded_native_values_remain_literal_instead_of_becoming_shell_syntax(self):
        injected = self.root / "must-not-be-created"
        value = f'$(touch "{injected}"); * \' "'
        for tools in (False, True):
            with self.subTest(tools=tools):
                result = self.run_checkout("--value=${VALUE}", "@words", tools=tools, VALUE=value)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((self.checkout / "child/result.txt").read_text(), value)
                self.assertFalse(injected.exists())

    def test_native_failure_and_signal_survive_both_routes(self):
        for tools in (False, True):
            with self.subTest(tools=tools):
                self.assertEqual(self.run_checkout(tools=tools, NATIVE_STATUS="7").returncode, 7)
                self.assertTrue(self.started.exists())
                self.assertEqual(self.run_checkout(tools=tools, NATIVE_SIGNAL="TERM").returncode, -15)


if __name__ == "__main__":
    unittest.main()
