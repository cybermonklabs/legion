from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
from unittest import TestCase, main

from bazel_patterns import RuleGraph
from casecap import capture_bun_registrations as capture


class CaptureBunRegistrationsTest(TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.git("init", "-q")

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-C", self.root, *args],
            env={**os.environ, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"},
            text=True,
        ).strip()

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "-qm", "test snapshot")
        return self.git("rev-parse", "HEAD")

    def test_cross_package_dependency_is_captured_on_both_sides(self):
        for package in ("provider", "consumer", "other"):
            self.write(f"{package}/BUILD.bazel", "")
        self.write("provider/barrel.ts", "export { fast as install } from './timeouts';")
        base = self.commit()
        self.write("provider/barrel.ts", "export { slow as install } from './timeouts';")
        head = self.commit()
        graph = RuleGraph(json.dumps({"type": "RULE", "rule": {
            "name": name, "ruleClass": kind, "ruleInput": deps,
        }}) for name, kind, deps in (
            ("//provider:exports", "filegroup", ["//provider:barrel.ts"]),
            ("//consumer:live_test", "sh_test", ["//provider:exports"]),
            ("//other:independent_test", "sh_test", ["//other:local.ts"]),
        ))
        packages = tuple(capture.packages_at(self.root, rev) for rev in (base, head))
        self.assertEqual(capture.changed_packages(self.root, base, head, packages, (graph, graph)),
                         {"provider", "consumer"})

    def test_full_capture_refuses_a_saved_graph_from_the_wrong_tree(self):
        workspace = Path(__file__).absolute().parents[2]
        self.write(capture.GRAPH_READER, (workspace / capture.GRAPH_READER).read_text())
        self.write("provider/BUILD.bazel", 'exports_files(["barrel.ts"])\n')
        self.write("provider/barrel.ts", "export { fast as install } from './timeouts';")
        base = self.commit()
        self.write("provider/barrel.ts", "export { slow as install } from './timeouts';")
        for path in capture.RECORDER:
            self.write(path, "")
        head = self.commit()
        graph = self.root / "stale.rules"
        graph.write_text(json.dumps({"type": "RULE", "rule": {
            "name": "//other:independent_test", "ruleClass": "sh_test",
        }}) + "\n")
        tree = self.git("rev-parse", f"{base}^{{tree}}")
        graph.with_suffix(".snapshot").write_text(f"{tree} {sha256(graph.read_bytes()).hexdigest()} //...\n")
        result = subprocess.run([
            sys.executable, workspace / capture.DRIVER, "--base", base, "--head", head,
            "--base-rules", graph, "--head-rules", graph, "--out", self.root / "bundle",
            "--changed-packages-out", self.root / "packages.json",
        ], cwd=self.root, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("saved rule graph does not identify the head snapshot", result.stderr)
        self.assertFalse((self.root / "bundle").exists())

    def test_go_case_cap_labels_are_not_bun_actions(self):
        graph = RuleGraph([
            json.dumps({"type": "RULE", "rule": {
                "name": "//checks:go_test",
                "ruleClass": "sh_test",
                "attribute": [
                    {"name": "tags", "stringListValue": ["go-case-cap"]},
                    {"name": "env", "stringDictValue": [
                        {"key": capture.PUBLIC_LABEL, "value": "//checks:go_test"},
                    ]},
                ],
            }}),
        ])
        self.assertEqual(capture.public_targets(graph, None, {"checks"}), set())

    def test_candidate_runner_cannot_rewrite_fixtures_during_capture(self):
        paths = (*capture.BRIDGE_REGIONS, *capture.RECORDER, "bazel/bun/case-timeout.sh")
        workspace = Path(__file__).absolute().parents[2]
        for name in paths:
            self.write(name, (workspace / name).read_text())
        trusted = self.commit()
        recorder = tuple(capture.read_blob(self.root, trusted, name) for name in capture.RECORDER)
        self.write(capture.RECORDER[0], "exit 0\n")
        capture.install_recorder(self.root, self.root, trusted, recorder, "head", legacy=False)
        self.assertEqual((self.root / capture.RECORDER[0]).read_bytes(), recorder[0])
        runner = "bazel/bun/runner.sh"
        source = (self.root / runner).read_text()
        anchor = 'cd "$ws/$directory"\n'
        self.assertEqual(source.count(anchor), 1)
        self.write(runner, source.replace(anchor, anchor + 'test -z "$LEGION_BUN_REGISTRATIONS" || : > entry.test.ts\n'))
        with self.assertRaisesRegex(capture.CaptureError, "runner.sh.*outside.*bridge"):
            capture.install_recorder(self.root, self.root, trusted, recorder, "head", legacy=False)


if __name__ == "__main__":
    main()
