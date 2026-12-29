"""Which build lines take a test out of a build with testhooks."""

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

PROGRAM = Path(__file__).resolve().with_name("testhooks_off.py")
TEST = "package p\n\nfunc TestX(t *testing.T) {}\n"


class TesthooksOffTest(unittest.TestCase):
    def named(self, files: dict) -> list:
        with tempfile.TemporaryDirectory() as root:
            for path, text in files.items():
                file = Path(root, path)
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_text(text)
            run = subprocess.run([sys.executable, PROGRAM], input="\n".join(files), cwd=root, capture_output=True, text=True,
                                 env=os.environ | {"PYTHONSAFEPATH": "1"})  # as bazel/check-inventory.sh runs it
            self.assertEqual(run.returncode, 0, run.stderr)
            return run.stdout.splitlines()

    def test_each_build_line(self):
        for line, left_out in (
            ("!testhooks", True),
            ("!(testhooks || race)", True),
            ("basebuild && !testhooks", True),
            ("!testhooks || race", True),
            ("race && !testhooks", True),
            ("darwin && !testhooks", True),
            ("testhooks", False),
            ("e2e && testhooks", False),
            ("linux && !race", False),
            ("multiprocess && (testhooks || failover)", False),
            ("testhooks || !testhooks", False),
        ):
            with self.subTest(line=line):
                path = "packages/envoy/p/x_test.go"
                self.assertEqual(self.named({path: f"//go:build {line}\n\n{TEST}"}), [path] if left_out else [])

    def test_only_a_test_of_a_package_that_takes_the_tag(self):
        off = "//go:build !testhooks\n\n"
        self.assertEqual(self.named({
            "packages/envoy/p/x_test.go": off + TEST,
            "packages/envoy/p/helper_test.go": off + "package p\n\nfunc help() {}\n",
            "packages/envoy/infra/x_test.go": off + TEST,
            "packages/daemon/p/x_test.go": off + TEST,
            "packages/envoy/p/plain_test.go": TEST,
        }), ["packages/envoy/p/x_test.go"])


if __name__ == "__main__":
    unittest.main()
