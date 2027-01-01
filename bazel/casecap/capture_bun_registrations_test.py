from hashlib import sha256
import json
import os
from pathlib import Path
from select import select
import subprocess
import sys
from tempfile import TemporaryDirectory
from unittest import TestCase, main
from unittest.mock import patch

from bazel_patterns import RuleGraph
from casecap import capture_bun_registrations as capture
from casecap.git_fixture_test_helper import Repository, working_files
from casecap.registrations import read_bundle, workflow_identity


WORKSPACE = Path(__file__).absolute().parents[2]
RECEIPT_READER = "bazel/casecap/registrations.py"
WORKFLOW_ENV = {
    "GITHUB_REPOSITORY": "example/fixture",
    "GITHUB_RUN_ID": "123456",
    "GITHUB_RUN_ATTEMPT": "1",
}


def bun_rule(label, entry="entry.test.ts", *, env=None):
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
                *({"key": key, "value": value} for key, value in (env or {}).items()),
            ]},
        ],
    }}) + "\n"


def write_json(path, data):
    path.write_text(json.dumps(data) + "\n", encoding="utf-8")


def discovery_data(target):
    return {
        "format": 1, "target": target, "bun": "1.4.4", "directory": "pkg",
        "arguments": ["./entry.test.ts"], "entries": ["pkg/entry.test.ts"],
    }


def receipt_data(discovery, operand):
    entry, = discovery["entries"]
    return {
        **discovery, "format": 2, "scopes": [],
        "defaults": [{"entry": entry, "worker": False, "setters": []}],
        "rows": [{"entry": entry, "kind": "row", "name": "fixture", "suite": [], "occurrence": 1,
                  "site": [entry, 2, 1], "caller": None, "operand": operand,
                  "default": 5000, "timeout": 5000, "preload": False}],
    }


def write_build_events(path, invocation, tree, outputs, *, result_fields=None, metadata=None):
    events = [{"id": {"started": {}}, "started": {
        "uuid": invocation, "command": "test", "workspaceDirectory": str(tree),
    }}]
    if metadata is not None:
        events.append({"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": metadata}})
    for label, output in outputs.items():
        target = {"label": label, "configuration": {"id": "k8"}}
        result = {**target, "run": 1, "shard": 1, "attempt": 1}
        events.extend([
            {"id": {"targetCompleted": target}, "completed": {"success": True},
             "children": [{"testResult": result}, {"testSummary": target}]},
            {"id": {"testResult": result}, "testResult": {
                "status": "PASSED", "testActionOutput": [output], **(result_fields or {}),
            }},
            {"id": {"testSummary": target}, "testSummary": {"overallStatus": "PASSED"}},
        ])
    events.append({
        "id": {"buildFinished": {}}, "finished": {"exitCode": {"name": "SUCCESS"}},
        "lastMessage": True,
    })
    path.write_text("".join(json.dumps(event) + "\n" for event in events), encoding="utf-8")


class CaptureBunRegistrationsTest(TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        # The fixture commits are written with no git process (git_fixture_test_helper); the driver reads them
        # with git.
        self.repository = Repository(self.root)
        self.head = None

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
        """Commit every file of the working tree, as `git add --all` and `git commit` do, and detach HEAD there."""
        self.head = self.repository.commit(working_files(self.root), self.head, b"test snapshot")
        self.repository.detach_head(self.head)
        return self.head

    def tree_of(self, commit):
        return self.repository.trees[commit]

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
        tree = self.tree_of(revision)
        digest = sha256(graph.read_bytes()).hexdigest()
        graph.with_suffix(".snapshot").write_text(f"{tree} {digest} //...\n", encoding="utf-8")
        return tree

    def fake_bazel(self, script):
        self.write("fake-bazel", "#!/usr/bin/env bash\n" + script)
        bazel = self.root / "fake-bazel"
        bazel.chmod(0o700)
        return bazel

    def driver_command(self, base, head, *args):
        return [sys.executable, "-I", WORKSPACE / capture.DRIVER, "--base", base, "--head", head, *args]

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
        recorder = sha256(b"\0".join((self.root / name).read_bytes() for name in capture.RECORDER)).hexdigest()
        identity = {"repository": "example/fixture", "id": "123456", "attempt": "1"}
        manifest = {"format": 2}
        for side, revision, target, invocation, discovery_invocation, operand in (
            ("base", base, "//pkg:fixture_test", "7ae15c60-af45-453e-a27e-4d9015b34a90",
             "ea05d67d-a324-4a27-9880-d10ce8b3392a", None),
            ("head", head, "//pkg:renamed_test", "ca07399e-14c7-4902-8507-46826562c5c5",
             "bf58d50f-531a-4d67-b715-2799f7944010", 5000),
        ):
            graph = artifact / f"{side}.rules"
            graph.write_text(bun_rule(target) + bun_rule("//other:fixture_test"), encoding="utf-8")
            tree = self.attest_graph(graph, revision)
            stem = f"{side}/{sha256(target.encode()).hexdigest()}"
            receipt = artifact / f"{stem}.json"
            discovery = artifact / f"{stem}.discovery.json"
            receipt.parent.mkdir()
            payload = discovery_data(target)
            write_json(discovery, payload)
            write_json(receipt, receipt_data(payload, operand))
            digest = sha256(discovery.read_bytes()).hexdigest()
            write_build_events(
                artifact / f"{side}.discovery.bep.json", discovery_invocation, self.root,
                {target: {"name": "test.outputs/discovery.json", "digest": digest}},
                metadata={"LEGION_BUN_DISCOVERY": json.dumps([side, tree, invocation, identity],
                                                             sort_keys=True, separators=(",", ":"))},
            )
            manifest[side] = {
                "snapshot": tree, "side": side, "invocation": invocation,
                "discovery_invocation": discovery_invocation, "recorder_digest": recorder,
                "targets": {target: {
                    "file": f"{stem}.json", "digest": sha256(receipt.read_bytes()).hexdigest(),
                    "discovery": {
                        "file": f"{stem}.discovery.json", "digest": digest,
                        "side": side, "snapshot": tree, "invocation": discovery_invocation,
                    },
                }},
            }
        write_json(artifact / "packages.json", ["pkg"])
        write_json(artifact / "manifest.json", manifest)
        write_json(artifact / "workflow.json", {
            "format": 2, "run": identity,
            "recorder": base if protocol_on_base else head,
            "invocations": {side: manifest[side]["invocation"] for side in ("base", "head")},
            "discovery_invocations": {side: manifest[side]["discovery_invocation"] for side in ("base", "head")},
            "hashes": {
                name: sha256((artifact / name).read_bytes()).hexdigest()
                for name in ("base.snapshot", "head.snapshot", "manifest.json", "packages.json",
                             "base.discovery.bep.json", "head.discovery.bep.json")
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

    def test_the_fixture_commit_is_what_git_writes(self):
        """commit() stores the tree that `git add --all` and `git write-tree` store for the same working tree, and
        `git fsck --strict` finds nothing wrong: an executable file, links to a file and to a directory, a
        directory that holds nothing, names that sort differently by name alone and by Git's order, a name that
        is not UTF-8, and a second commit beside the objects of the first."""
        for name, text in {"a.txt": "one\n", "dir/sub/b.ts": "two\n", "dir-x": "three\n", "dir.txt": ""}.items():
            self.write(name, text)
        self.write("tool.sh", "#!/bin/sh\n")
        (self.root / "tool.sh").chmod(0o755)
        (self.root / "link").symlink_to("a.txt")
        (self.root / "dirlink").symlink_to("dir")
        (self.root / "empty").mkdir()
        (self.root / os.fsdecode(b"caf\xe9.txt")).write_bytes(b"four\n")
        self.commit()
        # The second commit is taken when .git holds objects and HEAD, which stay out of it.
        self.write("dir/sub/b.ts", "five\n")
        tree = self.tree_of(self.commit())
        self.git("add", "--all")
        self.assertEqual(self.git("write-tree"), tree)
        self.git("fsck", "--strict", "--no-progress")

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

    def test_a_package_the_change_adds_to_the_unknown_list_is_captured(self):
        """The action check fails on an UNKNOWN in a package that the change adds to its list, so the change
        captures that package's actions and the packages below it. Taking a package off the list captures none."""
        for package in ("listed", "listed/web", "other", "unlisted"):
            self.write(f"{package}/BUILD.bazel", "")
        self.write(capture.UNKNOWN_FAILS_PACKAGES, "# Packages where an UNKNOWN fails.\nother\n")
        base = self.commit()
        self.write(capture.UNKNOWN_FAILS_PACKAGES, "# Packages where an UNKNOWN fails.\nlisted\n")
        head = self.commit()
        graph = RuleGraph(json.dumps({"type": "RULE", "rule": {
            "name": name, "ruleClass": "sh_test", "ruleInput": [],
        }}) for name in ("//listed:test", "//listed/web:test", "//other:test", "//unlisted:test"))
        packages = tuple(capture.packages_at(self.root, rev) for rev in (base, head))
        self.assertEqual(capture.changed_packages(self.root, base, head, packages, (graph, graph)),
                         {"listed", "listed/web"})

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
        workflow = artifact / "workflow.json"
        expected = json.loads(workflow.read_bytes())
        manifest = json.loads((artifact / "manifest.json").read_bytes())
        capture.write_workflow_binding(artifact, expected["run"], expected["recorder"], manifest)
        self.assertEqual(json.loads(workflow.read_bytes()), expected)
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
        for field in ("invocations", "discovery_invocations"):
            with self.subTest(field=field):
                binding = json.loads(workflow.read_bytes())
                old_id = binding[field]["head"]
                binding[field]["head"] = "1d016d06-055d-4e6d-a731-260dad069327"
                write_json(workflow, binding)
                self.assert_artifact_refused("invocations do not match its receipts", base, head, artifact)
                binding[field]["head"] = old_id
                write_json(workflow, binding)

    def test_workflow_artifact_refuses_discovery_bound_to_another_side_tree_or_invocation(self):
        base, head, artifact = self.workflow_artifact()
        manifest_path = artifact / "manifest.json"
        original = manifest_path.read_bytes()
        for field, value in (
            ("side", "base"),
            ("snapshot", self.tree_of(base)),
            ("invocation", "ea05d67d-a324-4a27-9880-d10ce8b3392a"),
        ):
            with self.subTest(field=field):
                manifest = json.loads(original)
                record = manifest["head"]["targets"]["//pkg:renamed_test"]["discovery"]
                record[field] = value
                write_json(manifest_path, manifest)
                self.refresh_workflow_hash(artifact, "manifest.json")
                self.assert_artifact_refused("head Bun discovery", base, head, artifact)

    def test_workflow_artifact_refuses_relabelled_stale_discovery(self):
        base, head, artifact = self.workflow_artifact(protocol_on_base=True)
        clean = self.verify_artifact(base, head, artifact)
        self.assertEqual(clean.returncode, 0, clean.stdout + clean.stderr)

        unexecuted = "1d016d06-055d-4e6d-a731-260dad069327"
        manifest_path = artifact / "manifest.json"
        manifest = json.loads(manifest_path.read_bytes())
        before_tree = self.tree_of(base)
        head_tree = self.tree_of(head)
        args = (artifact, "head", before_tree, head_tree, ["//pkg:fixture_test"], ["//pkg:renamed_test"])
        with patch.dict(os.environ, WORKFLOW_ENV, clear=True):
            identity = workflow_identity()
        options = {"recorder_digest": manifest["base"]["recorder_digest"], "workflow": identity}
        before, after = read_bundle(*args, **options)
        self.assertEqual(set(before), {"//pkg:fixture_test"})
        self.assertEqual(set(after), {"//pkg:renamed_test"})
        with patch.dict(os.environ, {**WORKFLOW_ENV, "GITHUB_RUN_ATTEMPT": "2"}, clear=True):
            with self.assertRaisesRegex(ValueError, "base Bun discovery: .*discovery side, tree, registration or workflow"):
                read_bundle(*args, **{**options, "workflow": workflow_identity()})

        side = manifest["head"]
        record = side["targets"]["//pkg:renamed_test"]["discovery"]
        side["discovery_invocation"] = record["invocation"] = unexecuted
        write_json(manifest_path, manifest)

        workflow_path = artifact / "workflow.json"
        workflow = json.loads(workflow_path.read_bytes())
        workflow["discovery_invocations"]["head"] = unexecuted
        write_json(workflow_path, workflow)
        self.refresh_workflow_hash(artifact, "manifest.json")

        self.assert_artifact_refused("head Bun discovery", base, head, artifact)
        with self.assertRaisesRegex(ValueError, "head Bun discovery: .*completed capture invocation"):
            read_bundle(*args, **options)

    def test_workflow_artifact_refuses_modified_discovery_bytes(self):
        base, head, artifact = self.workflow_artifact()
        manifest = json.loads((artifact / "manifest.json").read_bytes())
        record = manifest["head"]["targets"]["//pkg:renamed_test"]["discovery"]
        with (artifact / record["file"]).open("a", encoding="utf-8") as stream:
            stream.write("\n")
        self.assert_artifact_refused("head Bun discovery", base, head, artifact)

    def test_workflow_artifact_refuses_discovery_bytes_other_than_the_completed_output(self):
        base, head, artifact = self.workflow_artifact()
        manifest_path = artifact / "manifest.json"
        manifest = json.loads(manifest_path.read_bytes())
        record = manifest["head"]["targets"]["//pkg:renamed_test"]["discovery"]
        discovery = artifact / record["file"]
        discovery.write_bytes(discovery.read_bytes() + b"\n")
        record["digest"] = sha256(discovery.read_bytes()).hexdigest()
        write_json(manifest_path, manifest)
        self.refresh_workflow_hash(artifact, "manifest.json")
        self.assert_artifact_refused("bytes disagree with the completed discovery output", base, head, artifact)

    def test_workflow_artifact_refuses_a_different_discovery_command_with_matching_digests(self):
        base, head, artifact = self.workflow_artifact()
        manifest_path = artifact / "manifest.json"
        manifest = json.loads(manifest_path.read_bytes())
        record = manifest["head"]["targets"]["//pkg:renamed_test"]["discovery"]
        path = artifact / record["file"]
        data = json.loads(path.read_bytes())
        data["arguments"].extend(["--timeout", "5000"])
        write_json(path, data)
        record["digest"] = sha256(path.read_bytes()).hexdigest()
        write_json(manifest_path, manifest)
        self.refresh_workflow_hash(artifact, "manifest.json")
        self.assert_artifact_refused("head Bun discovery", base, head, artifact)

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

    def test_public_targets_refuses_an_action_overriding_capture_mode(self):
        label = "//pkg:fixture_test"
        for flag in ("LEGION_BUN_REGISTRATION_DISCOVERY", "LEGION_BUN_REGISTRATIONS"):
            with self.subTest(flag=flag):
                graph = RuleGraph([bun_rule(label, env={flag: "0"})])
                with self.assertRaisesRegex(capture.CaptureError, "overrides the Bun registration capture mode"):
                    capture.public_targets(graph, None, None)

    def test_capture_runs_and_binds_discovery_before_recording_the_same_actions(self):
        self.copy_fixture(*capture.BRIDGE_REGIONS, *capture.RECORDER, capture.TRUSTED_TIMEOUT)
        trusted = self.commit()
        recorder = tuple(capture.read_blob(self.root, trusted, name) for name in capture.RECORDER)
        self.write(capture.RECORDER[0], 'printf "candidate recorder\\n"\n')
        candidate = self.commit()
        snapshot = self.tree_of(candidate)
        bundle = self.root / "bundle"
        bundle.mkdir()
        output_base = self.root / "output-base"
        labels = ["//pkg:fixture_test", "//pkg:second_test"]
        modes = []
        invocations = []

        def fake_run(argv, *, cwd):
            self.assertEqual(cwd, self.root)
            self.assertEqual((cwd / capture.RECORDER[0]).read_bytes(), recorder[0])
            self.assertEqual(argv[-len(labels):], labels)
            self.assertIn("--test_env=LEGION_BUN_REGISTRATIONS=1", argv)
            self.assertIn("--nocache_test_results", argv)
            mode = "--test_env=LEGION_BUN_REGISTRATION_DISCOVERY=1" in argv
            self.assertIn(f"--test_env=LEGION_BUN_REGISTRATION_DISCOVERY={int(mode)}", argv)
            modes.append(mode)
            invocation = next(arg.partition("=")[2] for arg in argv if arg.startswith("--invocation_id="))
            invocations.append(invocation)
            event_file = Path(next(arg.partition("=")[2] for arg in argv if arg.startswith("--build_event_json_file=")))
            self.assertEqual(event_file, cwd / ("head.discovery.bep.json" if mode else "head.bep.json"))
            outputs = {}
            for label in labels:
                name = label.partition(":")[2]
                name_in_bep = "test.outputs/discovery.json" if mode else "test.outputs/registrations.json"
                path = output_base / "execroot/_main/bazel-out/k8/testlogs/pkg" / name / name_in_bep
                path.parent.mkdir(parents=True, exist_ok=True)
                if not mode:
                    write_json(path.with_name("discovery.json"), {"unexpected": "changed by recording"})
                data = discovery_data(label)
                write_json(path, data if mode else receipt_data(data, 5000))
                outputs[label] = {"uri": path.as_uri(), "name": name_in_bep}
            key = "--build_metadata=LEGION_BUN_DISCOVERY="
            metadata = [arg.removeprefix(key) for arg in argv if arg.startswith(key)]
            if mode:
                self.assertEqual(len(metadata), 1)
                self.assertEqual(json.loads(metadata[0])[:2], ["head", snapshot])
            else:
                self.assertEqual(metadata, [])
            write_build_events(event_file, invocation, cwd, outputs,
                               metadata={"LEGION_BUN_DISCOVERY": metadata[0]} if mode else None)

        with patch.object(capture, "run_bazel", side_effect=fake_run):
            side = capture.capture_side(
                self.root, self.root, bundle, "head", candidate, trusted, recorder, labels,
                self.root, output_base, ("bazel",), legacy=False,
            )
        self.assertEqual(modes, [True, False])
        discovery_invocation, invocation = invocations
        self.assertNotEqual(discovery_invocation, invocation)
        self.assertEqual(side["discovery_invocation"], discovery_invocation)
        self.assertEqual(side["invocation"], invocation)
        self.assertEqual(side["snapshot"], snapshot)
        self.assertEqual(set(side["targets"]), set(labels))
        for label in labels:
            stem = f"head/{sha256(label.encode()).hexdigest()}"
            record = side["targets"][label]
            self.assertEqual(record["file"], f"{stem}.json")
            self.assertEqual(record["digest"], sha256((bundle / record["file"]).read_bytes()).hexdigest())
            expected = discovery_data(label)
            self.assertEqual(json.loads((bundle / record["file"]).read_bytes()), receipt_data(expected, 5000))
            path = bundle / f"{stem}.discovery.json"
            self.assertEqual(json.loads(path.read_bytes()), expected)
            self.assertEqual(record["discovery"], {
                "file": f"{stem}.discovery.json", "digest": sha256(path.read_bytes()).hexdigest(),
                "side": "head", "snapshot": snapshot, "invocation": discovery_invocation,
            })

    def test_capture_leaves_both_invocations_null_for_empty_scope(self):
        self.write("pkg/BUILD.bazel", "")
        commit = self.commit()
        bundle = self.root / "bundle"
        bundle.mkdir()
        result = capture.capture_side(
            self.root, self.root, bundle, "head", commit, commit, (), [],
            self.root, self.root / "no-output-base", (), legacy=False,
        )
        self.assertIsNone(result["invocation"])
        self.assertIsNone(result["discovery_invocation"])
        self.assertEqual(result["targets"], {})

    def test_discovery_build_events_require_the_invocation_and_exact_fresh_output(self):
        target = "//pkg:fixture_test"
        invocation = "bf58d50f-531a-4d67-b715-2799f7944010"
        path = self.root / "test.bep"
        registration = {"name": "test.outputs/registrations.json"}
        write_build_events(path, invocation, self.root, {target: registration})
        self.assertEqual(list(capture.events_for(path, invocation, self.root, {target})), [(target, registration)])
        output = {"name": "test.outputs/discovery.json"}
        for event_invocation, event_output, fields, expected in (
            (invocation, output, {}, None),
            ("ea05d67d-a324-4a27-9880-d10ce8b3392a", output, {}, "completed capture invocation"),
            (invocation, {"name": "test.outputs/registrations.json"}, {}, "exactly one test.outputs/discovery.json"),
            (invocation, output, {"cachedLocally": True}, "did not record a fresh test result"),
            (invocation, output, {"executionInfo": {"cachedRemotely": True}}, "did not record a fresh test result"),
        ):
            with self.subTest(invocation=event_invocation, output=event_output, fields=fields):
                write_build_events(path, event_invocation, self.root, {target: event_output}, result_fields=fields)
                read = capture.events_for(path, invocation, self.root, {target}, "test.outputs/discovery.json")
                if expected is None:
                    self.assertEqual(list(read), [(target, output)])
                else:
                    with self.assertRaisesRegex(capture.CaptureError, expected):
                        list(read)

    def test_local_receipt_binds_the_discovery_uri_and_digest(self):
        target = "//pkg:fixture_test"
        tree = self.root / "execroot/_main/bazel-out/k8/testlogs/pkg/fixture_test/test.outputs"
        tree.mkdir(parents=True)
        discovery = tree / "discovery.json"
        receipt = tree / "registrations.json"
        for path in (discovery, receipt):
            path.write_bytes(b"test data")
        declared_digest = sha256(discovery.read_bytes()).hexdigest()
        self.assertEqual(capture.local_receipt({"uri": receipt.as_uri()}, self.root, target), b"test data")
        for uri, digest, expected in (
            (discovery.as_uri(), declared_digest, None),
            (receipt.as_uri(), declared_digest, "outside its own test outputs"),
            (discovery.as_uri(), "0" * 64, "bytes disagree with the Bazel output declaration"),
        ):
            with self.subTest(uri=uri, digest=digest):
                output = {"uri": uri, "digest": digest}
                if expected is None:
                    self.assertEqual(capture.local_receipt(output, self.root, target, "test.outputs/discovery.json"),
                                     b"test data")
                else:
                    with self.assertRaisesRegex(capture.CaptureError, expected):
                        capture.local_receipt(output, self.root, target, "test.outputs/discovery.json")

    def test_discovery_requires_its_own_exact_envelope_and_normalized_selection(self):
        target = "//pkg:fixture_test"
        valid = discovery_data(target)
        self.assertEqual(capture.check_discovery(json.dumps(valid), target), valid)
        root = {**valid, "directory": "", "arguments": []}
        self.assertEqual(capture.check_discovery(json.dumps(root), target), root)
        for changes in (
            {"format": True}, {"target": "//pkg:other_test"}, {"bun": "1.3.0"},
            {"directory": "pkg/../pkg"}, {"arguments": "not a vector"}, {"arguments": [None]},
            {"entries": []}, {"entries": ["z.test.ts", "a.test.ts"]},
            {"entries": ["./entry.test.ts"]}, {"invocation": "untrusted value"},
        ):
            with self.subTest(changes=changes), self.assertRaises(capture.CaptureError):
                capture.check_discovery(json.dumps({**valid, **changes}), target)

    def test_registration_receipt_requires_v2_and_the_discovered_command(self):
        target = "//pkg:fixture_test"
        discovery = discovery_data(target)
        valid = receipt_data(discovery, 5000)
        capture.check_receipt(json.dumps(valid), target, discovery)
        for changes in ({"format": 1}, {"defaults": None}, {"directory": ""}, {"arguments": []}):
            with self.subTest(changes=changes), self.assertRaises(capture.CaptureError):
                capture.check_receipt(json.dumps({**valid, **changes}), target, discovery)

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
