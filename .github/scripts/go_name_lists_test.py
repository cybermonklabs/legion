"""Tests of go_name_lists.py over a fixture tree whose Go test targets are go_test targets with
services (bazel/go/defs.bzl): each the service_test <name>, which a unit names, and the go_test
<name>_inner that holds the Go binary and its args.

The tree is one Go module, packages/daemon, with the package internal/daemon: the plugin-pack file
(go_name_lists.PLUGIN_PACK_FILE), a test file and a `//go:build !race` file. Its targets are
three go_test targets with services: daemon_test (skips the alone and plugin-pack tests),
daemon_alone_test and daemon_plugin_pack_test (each a part, by -test.run). Bazel is a stand-in
that answers the program's two queries, the service_test labels and the go_test rules as
streamed_jsonproto, with the targets' labels and args in the form `bazel query` writes them, and
refuses any other. bazel/bazel-select.sh units reads the units from the tree's workflows: a race
unit and a plain unit. go list (the host go) reads the module's test files.

Run: python3 -B -m unittest -v go_name_lists_test (in .github/scripts).
"""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "go_name_lists.py"
PACKAGE = "//packages/daemon/internal/daemon"

STAND_IN = """\
#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
text = Path(next(a for a in sys.argv if a.startswith("--query_file="))[len("--query_file="):]).read_text().strip()
answers = json.loads(Path(os.environ["STUB_ANSWERS"]).read_text())
if text not in answers:
    sys.exit(f"stand-in bazel: no answer for {text!r}")
print(answers[text])
"""

ROUTER = """\
name: CI
on: [pull_request]
jobs:
  changes:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  daemon-go:
    needs: changes
    uses: ./.github/workflows/ci-job-daemon-go.yaml
"""


def called(plain_targets: str) -> str:
    """The workflow of the two units: the race one runs daemon_test, the plain one plain_targets."""
    return textwrap.dedent(f"""\
        on: workflow_call
        jobs:
          daemon-go-race:
            runs-on: ubuntu-24.04
            env:
              BAZEL_UNIT: daemon-go/race
              BAZEL_TARGETS: {PACKAGE}:daemon_test
            steps:
              - uses: ./.github/actions/bazel-test
                with:
                  job: daemon-go
                  unit: race
                  flags: --config=race
          daemon-go-plain:
            runs-on: ubuntu-24.04
            env:
              BAZEL_UNIT: daemon-go/plain
              BAZEL_TARGETS: {plain_targets}
            steps:
              - uses: ./.github/actions/bazel-test
                with:
                  job: daemon-go
                  unit: plain
        """)


def rule(label: str, args: list) -> str:
    """A go_test rule as `bazel query --output=streamed_jsonproto` writes it, its args among its
    attributes."""
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "go_test", "attribute": [
        {"name": "args", "type": "STRING_LIST", "stringListValue": args, "explicitlySpecified": True},
        {"name": "tags", "type": "STRING_LIST", "stringListValue": ["manual"], "explicitlySpecified": True},
    ]}})


class GoNameListsOverServiceTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        package = self.root / "packages/daemon/internal/daemon"
        package.mkdir(parents=True)
        (self.root / "packages/daemon/go.mod").write_text("module example.com/daemon\n\ngo 1.21\n")
        (package / "agentmodels_omp_test.go").write_text(
            "package daemon\n\nimport \"testing\"\n\nfunc TestPluginPackA(t *testing.T) {}\n")
        (package / "daemon_test.go").write_text(
            "package daemon\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n\nfunc TestAlone(t *testing.T) {}\n")
        (package / "norace_test.go").write_text(
            "//go:build !race\n\npackage daemon\n\nimport \"testing\"\n\nfunc TestNoRace(t *testing.T) {}\n")
        (self.root / ".github/workflows").mkdir(parents=True)
        (self.root / ".github/workflows/ci.yaml").write_text(ROUTER)
        bazel = self.root / "bazel-stand-in"
        bazel.write_text(STAND_IN)
        bazel.chmod(0o755)
        self.bazel = bazel
        self.alone_args = ["-test.run", "^(TestAlone)$$"]

    def run_lists(self, plain_targets: str) -> subprocess.CompletedProcess:
        """go_name_lists.py in the tree, with the plain unit running plain_targets."""
        (self.root / ".github/workflows/ci-job-daemon-go.yaml").write_text(called(plain_targets))
        services = [f"{PACKAGE}:{name}" for name in ("daemon_alone_test", "daemon_plugin_pack_test", "daemon_test")]
        rules = [
            rule(f"{PACKAGE}:daemon_alone_test_inner", self.alone_args),
            rule(f"{PACKAGE}:daemon_plugin_pack_test_inner", ["-test.run", "^(TestPluginPackA)$$"]),
            rule(f"{PACKAGE}:daemon_test_inner", ["-test.skip", "^(TestAlone|TestPluginPackA)$$"]),
        ]
        answers = self.root / "answers.json"
        answers.write_text(json.dumps({
            'kind("service_test rule", //packages/... + //tools/...)': "\n".join(services),
            'kind("go_test rule", //packages/... + //tools/...)': "\n".join(rules),
        }))
        env = dict(os.environ, BAZEL=str(self.bazel), STUB_ANSWERS=str(answers), PYTHONDONTWRITEBYTECODE="1",
                   GOWORK="off", GOFLAGS="", GOTOOLCHAIN="local")
        return subprocess.run([sys.executable, str(SCRIPT)], cwd=self.root, env=env, capture_output=True, text=True)

    def test_a_plain_unit_that_runs_the_service_tests_leaves_no_problem(self):
        done = self.run_lists(f"{PACKAGE}:daemon_test {PACKAGE}:daemon_alone_test {PACKAGE}:daemon_plugin_pack_test")
        self.assertEqual((done.returncode, done.stdout), (0, ""), done.stderr)

    def test_a_race_unit_that_runs_a_service_test_is_held_to_the_plain_run_rule(self):
        # The race unit names the service_test daemon_test, and no plain unit runs it: its !race
        # test runs nowhere, which reads only through the service_test's label.
        done = self.run_lists(f"{PACKAGE}:daemon_alone_test {PACKAGE}:daemon_plugin_pack_test")
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertEqual(done.stdout.splitlines(), [
            f"{PACKAGE}: TestNoRace runs only in a plain build (`//go:build !race`, or its body reads raceEnabled), "
            f"a race unit runs {PACKAGE}:daemon_test, and no plain unit runs it: name it in a plain part of the "
            "package (its _norace_test) that a plain unit runs",
        ])

    def test_a_part_that_names_no_test_is_named_by_its_service_test(self):
        self.alone_args = ["-test.run", "^(TestAlone|TestGone)$$"]
        done = self.run_lists(f"{PACKAGE}:daemon_test {PACKAGE}:daemon_alone_test {PACKAGE}:daemon_plugin_pack_test")
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertEqual(done.stdout.splitlines(), [
            f"{PACKAGE}:daemon_alone_test: its -test.run names TestGone, which no _test.go file of "
            "packages/daemon/internal/daemon that a linux/amd64 build compiles declares as a test: follow the "
            "rename, or take the name out of the list",
        ])


if __name__ == "__main__":
    unittest.main()
