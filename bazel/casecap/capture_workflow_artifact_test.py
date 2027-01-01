"""Controls for the workflow capture artifact that the driver verifies before the checks read it: the artifact
of this workflow run, its files as the capture wrote them, and receipts of the compared snapshots. They run in a
target of their own: each runs the driver once or more, and each run reads through a git process of its own."""

from hashlib import sha256
import json
import os
from unittest import main
from unittest.mock import patch

from casecap import capture_bun_registrations as capture
from casecap.capture_bun_registrations_test import WORKFLOW_ENV, CaptureFixture, bun_rule, write_json
from casecap.registrations import read_bundle, workflow_identity


class WorkflowArtifactTest(CaptureFixture):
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
        # The driver compares the ids that the revisions it is given name, so a name verifies as its id does.
        named = self.verify_artifact(base, "HEAD", artifact, env=env)
        self.assertEqual(named.returncode, 0, named.stdout + named.stderr)

    def test_workflow_artifact_loads_the_receipt_reader_from_the_trusted_base(self):
        """The driver runs alone here, as the workflow runs it, where the other controls run its main()."""
        base, head, artifact = self.workflow_artifact(protocol_on_base=True)
        env = {**self.driver_env(), **WORKFLOW_ENV, "GITHUB_ACTIONS": "true"}
        result = self.verify_artifact(base, head, artifact, env=env, run=self.run_driver_process)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("verified the workflow capture artifact for 1 base and 1 head actions", result.stdout)

    def test_workflow_artifact_requires_workflow_json(self):
        base, head, artifact = self.workflow_artifact()
        (artifact / "workflow.json").unlink()
        self.assert_artifact_refused("missing a regular workflow.json", base, head, artifact)
        # A refusal that reads no revision starts no git process.
        self.assertEqual(self.driver_readers, [])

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
                self.assertEqual(self.driver_readers, [])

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


if __name__ == "__main__":
    main()
