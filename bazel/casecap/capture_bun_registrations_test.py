from hashlib import sha256
import json
import os
from pathlib import Path
from select import select
import subprocess
import sys
from tempfile import TemporaryDirectory
from unittest import TestCase, main

from bazel_patterns import RuleGraph
from casecap import capture_bun_registrations as capture


WORKSPACE = Path(__file__).absolute().parents[2]
RECEIPT_READER = "bazel/casecap/registrations.py"
WORKFLOW_ENV = {
    "GITHUB_REPOSITORY": "example/fixture",
    "GITHUB_RUN_ID": "123456",
    "GITHUB_RUN_ATTEMPT": "1",
}


def bun_rule(label, entry="entry.test.ts"):
    package = label[2:].partition(":")[0]
    return json.dumps({"type": "RULE", "rule": {
        "name": label,
        "ruleClass": "sh_test",
        "ruleInput": ["//bazel/bun:runner.sh", f"//{package}:{entry}"],
        "attribute": [
            {"name": "tags", "stringListValue": ["bun-runner", "bun-case-cap"]},
            {"name": "args", "stringListValue": [
                "$(rlocationpath @bun//:bun)", "-", package, "--junit", "--", "bun", "test", f"./{entry}",
            ]},
            {"name": "env", "stringDictValue": [
                {"key": "LEGION_CASE_CAP_TARGET", "value": label},
            ]},
        ],
    }}) + "\n"


def write_json(path, data):
    path.write_text(json.dumps(data) + "\n", encoding="utf-8")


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

    def copy_fixture(self, *paths):
        for name in paths:
            self.write(name, (WORKSPACE / name).read_text())

    def snapshots(self, *, protocol_on_base=False):
        self.copy_fixture(capture.GRAPH_READER)
        protocol = (capture.DRIVER, RECEIPT_READER, *capture.RECORDER)
        build = ('load("//bazel/bun:defs.bzl", "bun_test")\n'
                 'bun_test(name = "{}", srcs = ["entry.test.ts"], script = None, install = False)\n')
        for package in ("pkg", "other"):
            self.write(f"{package}/BUILD.bazel", build.format("fixture_test"))
            self.write(f"{package}/entry.test.ts", 'import { test } from "bun:test";\ntest("fixture", () => {});\n')
        if protocol_on_base:
            self.copy_fixture(*protocol)
        base = self.commit()
        self.write("pkg/BUILD.bazel", build.format("renamed_test"))
        self.write("pkg/entry.test.ts", 'import { test } from "bun:test";\ntest("fixture", () => {}, 5000);\n')
        if protocol_on_base:
            self.write(RECEIPT_READER, 'raise RuntimeError("candidate receipt reader ran")\n')
        else:
            self.copy_fixture(*protocol)
        return base, self.commit()

    def attest_graph(self, graph, revision):
        tree = self.git("rev-parse", f"{revision}^{{tree}}")
        digest = sha256(graph.read_bytes()).hexdigest()
        graph.with_suffix(".snapshot").write_text(f"{tree} {digest} //...\n", encoding="utf-8")
        return tree

    def fake_bazel(self, script):
        self.write("fake-bazel", "#!/usr/bin/env bash\n" + script)
        bazel = self.root / "fake-bazel"
        bazel.chmod(0o700)
        return bazel

    def driver_command(self, base, head, *args):
        return [sys.executable, WORKSPACE / capture.DRIVER, "--base", base, "--head", head, *args]

    def driver_env(self, bazel=None):
        bazel = str(bazel or self.root / "unexpected-bazel")
        env = {**os.environ, "BAZEL": bazel, "LEGION_TARGET_BAZEL": bazel,
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}
        env.pop("LEGION_BUN_CAPTURE_OUTPUT_BASE", None)
        env.pop("GITHUB_ACTIONS", None)
        return env

    def run_driver(self, base, head, *args, env=None):
        return subprocess.run(self.driver_command(base, head, *args), cwd=self.root,
                              env=self.driver_env() if env is None else env,
                              capture_output=True, text=True, timeout=20)

    def workflow_artifact(self, *, protocol_on_base=False):
        base, head = self.snapshots(protocol_on_base=protocol_on_base)
        artifact = self.root / "artifact"
        artifact.mkdir()
        entry = "pkg/entry.test.ts"
        recorder = sha256(b"\0".join((self.root / name).read_bytes() for name in capture.RECORDER)).hexdigest()
        manifest = {"format": 1}
        for side, revision, target, invocation, operand in (
            ("base", base, "//pkg:fixture_test", "7ae15c60-af45-453e-a27e-4d9015b34a90", None),
            ("head", head, "//pkg:renamed_test", "ca07399e-14c7-4902-8507-46826562c5c5", 5000),
        ):
            graph = artifact / f"{side}.rules"
            graph.write_text(bun_rule(target) + bun_rule("//other:fixture_test"), encoding="utf-8")
            tree = self.attest_graph(graph, revision)
            relative = f"{side}/{sha256(target.encode()).hexdigest()}.json"
            receipt = artifact / relative
            receipt.parent.mkdir()
            write_json(receipt, {
                "format": 1, "target": target, "bun": "1.4.4", "entries": [entry], "scopes": [],
                "rows": [{"entry": entry, "kind": "row", "name": "fixture", "suite": [], "occurrence": 1,
                          "site": [entry, 2, 1], "caller": None, "operand": operand,
                          "default": 5000, "timeout": 5000, "preload": False}],
            })
            manifest[side] = {
                "snapshot": tree, "side": side, "invocation": invocation, "recorder_digest": recorder,
                "targets": {target: {"file": relative, "digest": sha256(receipt.read_bytes()).hexdigest()}},
            }
        write_json(artifact / "packages.json", ["pkg"])
        write_json(artifact / "manifest.json", manifest)
        write_json(artifact / "workflow.json", {
            "format": 1, "run": {"repository": "example/fixture", "id": "123456", "attempt": "1"},
            "recorder": base if protocol_on_base else head,
            "invocations": {side: manifest[side]["invocation"] for side in ("base", "head")},
            "hashes": {
                name: sha256((artifact / name).read_bytes()).hexdigest()
                for name in ("base.snapshot", "head.snapshot", "manifest.json", "packages.json")
            },
        })
        return base, head, artifact

    def refresh_workflow_hash(self, artifact, name):
        workflow = artifact / "workflow.json"
        binding = json.loads(workflow.read_bytes())
        binding["hashes"][name] = sha256((artifact / name).read_bytes()).hexdigest()
        write_json(workflow, binding)

    def verify_artifact(self, base, head, artifact, *, env=None):
        if env is None:
            env = {**self.driver_env(), **WORKFLOW_ENV}
        return self.run_driver(base, head, "--verify-workflow-artifact", artifact, env=env)

    def assert_artifact_refused(self, message, base, head, artifact, *, env=None):
        result = self.verify_artifact(base, head, artifact, env=env)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(message, result.stderr)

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

    def test_capture_refuses_a_saved_graph_from_the_wrong_tree(self):
        self.write(capture.GRAPH_READER, (WORKSPACE / capture.GRAPH_READER).read_text())
        self.write("provider/BUILD.bazel", 'exports_files(["barrel.ts"])\n')
        self.write("provider/barrel.ts", "export { fast as install } from './timeouts';")
        base = self.commit()
        self.write("provider/barrel.ts", "export { slow as install } from './timeouts';")
        for path in capture.RECORDER:
            self.write(path, "")
        head = self.commit()
        graph = self.root / "stale.rules"
        graph.write_text(bun_rule("//provider:fixture_test", "barrel.ts"), encoding="utf-8")
        self.attest_graph(graph, base)
        for scope in (("--changed-packages-out", self.root / "packages.json"),
                      ("--target", "//provider:fixture_test")):
            with self.subTest(scope=scope[0]):
                result = self.run_driver(base, head, "--base-rules", graph, "--head-rules", graph,
                                         "--out", self.root / "bundle", *scope)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("saved rule graph does not identify the head snapshot", result.stderr)
                self.assertFalse((self.root / "bundle").exists())

    def test_workflow_artifact_verifies_both_nonempty_action_sets_without_bazel(self):
        base, head, artifact = self.workflow_artifact()
        started = self.root / "bazel-started"
        bazel = self.fake_bazel('touch "$FAKE_BAZEL_STARTED"\nexit 2\n')
        env = {**self.driver_env(bazel), **WORKFLOW_ENV, "FAKE_BAZEL_STARTED": str(started)}
        result = self.verify_artifact(base, head, artifact, env=env)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("verified the workflow capture artifact for 1 base and 1 head actions", result.stdout)
        self.assertFalse(started.exists())

    def test_workflow_artifact_loads_the_receipt_reader_from_the_trusted_base(self):
        base, head, artifact = self.workflow_artifact(protocol_on_base=True)
        env = {**self.driver_env(), **WORKFLOW_ENV, "GITHUB_ACTIONS": "true"}
        result = self.verify_artifact(base, head, artifact, env=env)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("verified the workflow capture artifact for 1 base and 1 head actions", result.stdout)

    def test_workflow_artifact_requires_workflow_json(self):
        base, head, artifact = self.workflow_artifact()
        (artifact / "workflow.json").unlink()
        self.assert_artifact_refused("missing a regular workflow.json", base, head, artifact)

    def test_workflow_artifact_rejects_unknown_workflow_fields(self):
        base, head, artifact = self.workflow_artifact()
        workflow = artifact / "workflow.json"
        binding = json.loads(workflow.read_bytes())
        binding["unexpected"] = True
        write_json(workflow, binding)
        self.assert_artifact_refused("invalid format", base, head, artifact)

    def test_workflow_artifact_requires_current_github_run_identity(self):
        base, head, artifact = self.workflow_artifact()
        for name in WORKFLOW_ENV:
            with self.subTest(missing=name):
                env = {**self.driver_env(), **WORKFLOW_ENV}
                del env[name]
                self.assert_artifact_refused("missing or invalid GitHub workflow run identity",
                                             base, head, artifact, env=env)

    def test_workflow_artifact_refuses_a_different_github_run_identity(self):
        base, head, artifact = self.workflow_artifact()
        for name, other in (("GITHUB_REPOSITORY", "example/other"), ("GITHUB_RUN_ID", "654321"),
                            ("GITHUB_RUN_ATTEMPT", "2")):
            with self.subTest(different=name):
                env = {**self.driver_env(), **WORKFLOW_ENV, name: other}
                self.assert_artifact_refused("different workflow run or attempt", base, head, artifact, env=env)

    def test_workflow_artifact_refuses_a_different_recorder_commit(self):
        base, head, artifact = self.workflow_artifact()
        workflow = artifact / "workflow.json"
        binding = json.loads(workflow.read_bytes())
        binding["recorder"] = base
        write_json(workflow, binding)
        self.assert_artifact_refused("does not identify the trusted recorder commit", base, head, artifact)

    def test_workflow_artifact_refuses_a_graph_attested_to_the_wrong_tree(self):
        base, head, artifact = self.workflow_artifact()
        self.attest_graph(artifact / "head.rules", base)
        self.refresh_workflow_hash(artifact, "head.snapshot")
        self.assert_artifact_refused("saved rule graph does not identify the head snapshot", base, head, artifact)

    def test_workflow_artifact_refuses_modified_graph_bytes(self):
        base, head, artifact = self.workflow_artifact()
        with (artifact / "base.rules").open("a", encoding="utf-8") as graph:
            graph.write("\n")
        self.assert_artifact_refused("saved rule graph does not identify the base snapshot", base, head, artifact)

    def test_workflow_artifact_refuses_modified_manifest_bytes(self):
        base, head, artifact = self.workflow_artifact()
        with (artifact / "manifest.json").open("a", encoding="utf-8") as manifest:
            manifest.write("\n")
        self.assert_artifact_refused("manifest.json digest does not match", base, head, artifact)

    def test_workflow_artifact_refuses_modified_receipt_bytes(self):
        base, head, artifact = self.workflow_artifact()
        manifest = json.loads((artifact / "manifest.json").read_bytes())
        receipt = artifact / manifest["head"]["targets"]["//pkg:renamed_test"]["file"]
        with receipt.open("a", encoding="utf-8") as stream:
            stream.write("\n")
        self.assert_artifact_refused("invalid head Bun registration receipt for //pkg:renamed_test",
                                     base, head, artifact)

    def test_workflow_artifact_requires_well_formed_receipts_even_with_matching_digests(self):
        base, head, artifact = self.workflow_artifact()
        manifest_path = artifact / "manifest.json"
        manifest = json.loads(manifest_path.read_bytes())
        record = manifest["head"]["targets"]["//pkg:renamed_test"]
        receipt = artifact / record["file"]
        data = json.loads(receipt.read_bytes())
        data["rows"][0]["timeout"] = 6000
        write_json(receipt, data)
        record["digest"] = sha256(receipt.read_bytes()).hexdigest()
        write_json(manifest_path, manifest)
        self.refresh_workflow_hash(artifact, "manifest.json")
        self.assert_artifact_refused("invalid head Bun registration receipt for //pkg:renamed_test",
                                     base, head, artifact)

    def test_workflow_artifact_refuses_an_invocation_other_than_the_receipt_invocation(self):
        base, head, artifact = self.workflow_artifact()
        workflow = artifact / "workflow.json"
        binding = json.loads(workflow.read_bytes())
        binding["invocations"]["head"] = "1d016d06-055d-4e6d-a731-260dad069327"
        write_json(workflow, binding)
        self.assert_artifact_refused("invocations do not match its receipts", base, head, artifact)

    def test_workflow_artifact_refuses_a_different_package_scope(self):
        base, head, artifact = self.workflow_artifact()
        write_json(artifact / "packages.json", ["other", "pkg"])
        self.refresh_workflow_hash(artifact, "packages.json")
        self.assert_artifact_refused("affected packages do not match", base, head, artifact)

    def test_workflow_artifact_requires_receipts_for_every_selected_action(self):
        base, head, artifact = self.workflow_artifact()
        graph = artifact / "head.rules"
        with graph.open("a", encoding="utf-8") as rules:
            rules.write(bun_rule("//pkg:extra_test"))
        self.attest_graph(graph, head)
        self.refresh_workflow_hash(artifact, "head.snapshot")
        self.assert_artifact_refused("head Bun registration receipt targets differ (missing //pkg:extra_test)",
                                     base, head, artifact)

    def test_check_output_base_requires_the_requested_canonical_path(self):
        actual = self.root / "output-base-other"
        actual.mkdir()
        requested = self.root / "output-base"
        requested.mkdir()
        bazel = self.fake_bazel(
            '[[ $# == 3 && $1 == --output_base=* && $2 == info && $3 == output_base ]] || exit 2\n'
            'printf "%s\\n" "$PWD/output-base-other"\n'
        )
        capture.check_output_base([bazel, f"--output_base={actual}"], self.root, actual)
        with self.assertRaisesRegex(capture.CaptureError, "instead of the capture output base"):
            capture.check_output_base([bazel, f"--output_base={requested}"], self.root, requested)

    def test_sigterm_stops_bazel_and_unregisters_the_disposable_tree(self):
        base, head = self.snapshots()
        self.git("worktree", "add", "--quiet", "--detach", self.root / "other-tree", base)
        before = self.git("worktree", "list", "--porcelain")
        shutdown = self.root / "bazel-shutdown"
        client = self.root / "bazel-client"
        stopped = self.root / "bazel-client-stopped"
        self.write(client.name,
                   'trap \'touch "$FAKE_BAZEL_CLIENT_STOPPED"; exit 0\' TERM\n'
                   'printf "%s\\n" "$PWD" >&2\n'
                   'read -r unused\n')
        bazel = self.fake_bazel(
            '[[ $1 == --max_idle_secs=60 && $2 == --output_base=* ]] || exit 2\n'
            'case "$3" in\n'
            '  info)\n'
            '    [[ $4 == output_base ]] || exit 2\n'
            '    output_base=${2#*=}\n'
            '    mkdir -p "$output_base" || exit 2\n'
            '    printf "%s\\n" "$output_base"\n'
            '    ;;\n'
            '  query)\n'
            '    bash "$FAKE_BAZEL_CLIENT"\n'
            '    exit 2\n'
            '    ;;\n'
            '  shutdown) printf "%s\\n" "$PWD" > "$FAKE_BAZEL_SHUTDOWN";;\n'
            '  *) exit 2;;\n'
            'esac\n'
        )
        env = {**self.driver_env(bazel), "FAKE_BAZEL_SHUTDOWN": str(shutdown),
               "FAKE_BAZEL_CLIENT": str(client), "FAKE_BAZEL_CLIENT_STOPPED": str(stopped)}
        out = self.root / "bundle"
        command = self.driver_command(base, head, "--target", "//pkg:fixture_test", "--out", out)
        with subprocess.Popen(command, cwd=self.root, env=env, text=True, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE) as process:
            try:
                self.assertTrue(select([process.stderr], [], [], 20)[0], "fake Bazel did not report its worktree")
                tree = Path(process.stderr.readline().rstrip("\n"))
                registration = f"worktree {tree}"
                self.assertNotIn(registration, before.splitlines())
                self.assertIn(registration, self.git("worktree", "list", "--porcelain").splitlines())
                self.assertTrue(tree.is_dir(), tree)
                process.terminate()
                # Keep stdin open until capture exits so its query stays blocked until SIGTERM.
                process.wait(timeout=20)
                stdout, stderr = process.communicate(timeout=20)
            finally:
                if process.poll() is None:
                    process.kill()
                    process.communicate(timeout=20)
        self.assertEqual(self.git("worktree", "list", "--porcelain"), before)
        self.assertFalse(tree.exists())
        self.assertEqual(shutdown.read_text().strip(), str(tree))
        self.assertTrue(stopped.is_file(), "the Bazel launcher left its client running")
        self.assertFalse(out.exists())
        self.assertEqual(process.returncode, 1, stdout + stderr)
        self.assertIn("capture interrupted by SIGTERM", stderr)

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
