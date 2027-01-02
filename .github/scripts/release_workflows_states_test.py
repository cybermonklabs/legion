import json
import subprocess

from release_workflows_test import (
    CLAUDE_GROUPS,
    CODEX_GROUPS,
    ENVOY_GROUPS,
    FAMILIES,
    LEGION_GROUPS,
    PLUGIN_GROUPS,
    POSTGRES_INDEX,
    STOCK_FIXTURE,
    WORKFLOWS,
    ReleaseWorkflowTestCase,
    WorkflowRun,
    oci_bytes,
)

CIPHER_GROUPS = ("pi_cipher", "claude_code_cipher", "codex_cipher")
DISPATCH_GROUPS = ("claude_code_dispatch", "codex_dispatch")


class _StatesMixin:
    """Shared plan-state assertions for deferred, skipped and superseded cases."""

    def _assert_states(self, name, options, groups):
        run = WorkflowRun(name, self.world(name), **options)
        run.assert_published(*groups, "postgres")
        plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
        for family in FAMILIES:
            state = "superseded" if family in options.get("superseded", ()) else "skipped" if family in options.get("skipped", ()) else "deferred" if family in options.get("deferred", ()) else "reserved"
            self.assertEqual(plan[family]["state"], state)
            self.assertEqual(run.results["plan_and_reserve"]["outputs"][family + "_state"], state)
        return run


class ReleaseWorkflowDeferredStatesTest(_StatesMixin, ReleaseWorkflowTestCase):
    def test_deferred_states_preserve_independent_publications(self):
        cases = (
            ("pi-envoy-deferred", dict(deferred=["pi_envoy"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-deferred", dict(deferred=["pi_legion"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-deferred", dict(deferred=["claude_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("codex-deferred", dict(deferred=["codex_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-dispatch-deferred", dict(deferred=["pi_dispatch"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("legion-deferred", dict(deferred=["legion"]), (*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("mixed-deferred", dict(deferred=["legion_envoy", "envoy_infra"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "nats")),
            ("all-deferred", dict(deferred=list(FAMILIES)), ("nats",)),
        )
        for name, options, groups in cases:
            with self.subTest(name=name):
                run = self._assert_states(name, options, groups)
                summary = (run.root / "plan_and_reserve__reserve_releases.summary").read_text()
                self.assertIn("Its changes remain unreleased for the next eligible main push.", summary)


class ReleaseWorkflowSkippedStatesTest(_StatesMixin, ReleaseWorkflowTestCase):
    def test_skipped_states_preserve_independent_publications(self):
        cases = (
            ("pi-envoy-skipped", dict(skipped=["pi_envoy"], unnoted=["envoy_infra"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-dispatch-skipped", dict(skipped=["pi_dispatch"], unnoted=["envoy_infra"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("all-skipped", dict(skipped=list(FAMILIES)), ("worker", "listener", "nats")),
        )
        for name, options, groups in cases:
            with self.subTest(name=name):
                run = self._assert_states(name, options, groups)
                if name == "pi-envoy-skipped":
                    self.assertIn(("consume", "legion", "linux/amd64", "11.2.3", "32.3.4", "44.5.6"), run.ledger("consume"))
                    [worker] = run.ledger("worker-input")
                    self.assertIn("PI_ENVOY_VERSION=32.3.4", worker)
                    self.assert_infra_notes(run, "")
                if name == "pi-dispatch-skipped":
                    [worker] = run.ledger("worker-input")
                    self.assertIn("PI_DISPATCH_VERSION=76.7.8", worker)


class ReleaseWorkflowSupersededStatesTest(_StatesMixin, ReleaseWorkflowTestCase):
    def test_superseded_states_preserve_independent_publications(self):
        cases = (
            ("pi-envoy-superseded", dict(superseded=["pi_envoy"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-superseded", dict(superseded=["pi_legion"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-superseded", dict(superseded=["claude_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("codex-superseded", dict(superseded=["codex_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-dispatch-superseded", dict(superseded=["pi_dispatch"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("all-superseded", dict(superseded=list(FAMILIES)), ("nats",)),
        )
        for name, options, groups in cases:
            with self.subTest(name=name):
                run = self._assert_states(name, options, groups)
                if name not in ("all-superseded", "codex-superseded"):
                    self.assertEqual(run.job_results["legion_build"]["result"], "skipped")
                    self.assertEqual(run.job_results["worker_image"]["result"], "skipped")

        def first_release(run):
            run.base["FIXTURE_DISPATCH_EXISTS"] = "false"
        run = WorkflowRun("dispatch-first-version", self.world("dispatch-first-version"),
                          on_before_job={"publish/publish_dispatch": first_release})
        self.assertEqual(run.job_results["publish/publish_dispatch"],
                         {"result": "success", "outputs": {"published": "false"}})
        self.assertEqual(run.job_results["publish/publish"]["result"], "success")
        self.assertNotEqual(run.job_results["publish/publish"]["outputs"].get("worker"), "true")
        self.assertEqual(run.job_results["publish/publish_worker"]["result"], "skipped")
        self.assertIn(("dispatch-exists", "false"), run.ledger("dispatch-exists"))
        run.assert_published("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")


class ReleaseWorkflowFailuresTest(ReleaseWorkflowTestCase):
    def test_rollback_refusal_withholds_applyable_daemon_images(self):
        for event in ("push", "workflow_dispatch"):
            with self.subTest(event=event):
                world = self.world(f"rollback-{event}")
                run = WorkflowRun(event, world, event=event,
                                  source_commit=world.base_sha if event == "workflow_dispatch" else None,
                                  rollback_refused=True)
                selected = world.base_sha if event == "workflow_dispatch" else world.source_sha
                reserved = "" if event == "workflow_dispatch" else "legion-v11.2.3"
                self.assertEqual(run.ledger("daemon-rollback"), [("daemon-rollback", "10.1.2", selected, reserved)])
                self.assertNotIn("worker-oci", run.artifacts)
                self.assertTrue({"legion-dist-100-1.tar", "legion-dist-100-1.txt"}.isdisjoint(run.artifacts))
                self.assertEqual(run.job_results["daemon_rollback"]["result"], "failure")

    def test_a_failed_rollback_target_step_gives_no_template_error(self):
        name = "rollback-target-step-failed"
        world = self.world(name)
        run = WorkflowRun(name, world, event="workflow_dispatch", source_commit=world.base_sha,
                          failures=["daemon_rollback:previous"])
        self.assertEqual([row for row in run.ledger("checkout") if row[1] == "daemon_rollback"],
                         [("checkout", "daemon_rollback", "0", "blob:none")] * 2)
        self.assertEqual(run.job_results["daemon_rollback"]["result"], "failure")
        self.assertEqual(run.ledger("template-error"), [])
        self.assertEqual(run.ledger("daemon-rollback"), [])
        self.assertEqual({job: run.job_results[job]["result"] for job in ("worker_image_test", "dist_build")},
                         dict.fromkeys(("worker_image_test", "dist_build"), "skipped"))
        run.assert_published()

    def read_json_workflow(self):
        workflow = self.work / "read-json.yaml"
        workflow.write_text(json.dumps({"on": {"workflow_dispatch": {}}, "permissions": {}, "jobs": {"read": {
            "runs-on": "ubuntu-latest",
            "steps": [{"name": "Read the input", "env": {"VALUE": "${{ fromJSON(inputs.rollback_target) }}"}, "run": "true"}],
        }}}))
        return str(workflow)

    def test_a_cached_success_does_not_hide_a_template_error_in_a_later_run_of_the_same_job(self):
        workflow, world = self.read_json_workflow(), self.world("read-json")
        unreadable = "fromJSON(''): Expecting value: line 1 column 1 (char 0)"
        for index, readable in enumerate(("null", json.dumps({"template error": unreadable}))):
            with self.subTest(readable=readable):
                run = WorkflowRun(f"readable-{index}", world, workflow, event="workflow_dispatch", rollback_target=readable)
                self.assertEqual((run.job_results["read"]["result"], run.ledger("template-error")), ("success", []))
                run = WorkflowRun(f"unreadable-{index}", world, workflow, event="workflow_dispatch", rollback_target="")
                self.assertEqual((run.job_results["read"]["result"], run.ledger("template-error")), (
                    "failure", [("template-error", "read", "Read the input", f"VALUE: {unreadable}")]))

    def test_a_template_error_is_named_before_a_missing_publication(self):
        run = WorkflowRun("unreadable", self.world("read-json"), self.read_json_workflow(), event="workflow_dispatch",
                          rollback_target="")
        with self.assertRaisesRegex(AssertionError, r"\Aunreadable: template error: \[\('template-error', 'read', "):
            run.assert_published("pi_envoy")

    def test_rollback_check_failure_withholds_daemon_release_and_distribution_image(self):
        name = "incompatible-migration"
        run = WorkflowRun(name, self.world(name),
                          rollback_refused=True)
        self.assertEqual(run.job_results["legion_build"]["result"], "skipped")
        run.assert_published(*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")

    def test_failed_build_attestation_or_digest_withholds_only_dependents(self):
        rest = (*ENVOY_GROUPS, "infra", "nats", "postgres")
        for name, job, step, groups in (
            ("pi-legion-package", "publish", "pi_legion_package", ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-dispatch-package", "publish_dispatch", "pi_dispatch_package", ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-dispatch-notes", "publish_dispatch", "download_pi_dispatch_notes", ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-dispatch-publish", "publish_dispatch", "pi_dispatch", ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), failures=[f"{job}:{step}"])
                self.assertEqual(run.job_results[f"publish/{job}"]["result"], "failure")
                run.assert_published(*groups)

    def test_failed_build_scan_attestation_or_digest_withholds_only_dependents(self):
        rest = (*ENVOY_GROUPS, "infra", "nats", "postgres")
        without_infra = (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS)
        without_dist = (*PLUGIN_GROUPS, "worker", "worker_version", "legion_release", *rest)

        def wrong_index(files):
            name = "postgres-fixture.oci.tar"
            archive = files[name]
            index = POSTGRES_INDEX.encode()
            self.assertIn(index, archive)
            return {name: archive.replace(index, index.replace(b"2", b"3"), 1)}

        def wrong_nats_readback(run):
            run.base["FIXTURE_NATS_READBACK_DIGEST"] = "sha256:" + "0" * 64

        def extra_artifact(name, file):
            def plant(run):
                run.artifacts[name] = {file: b"replaced"}
            return plant

        for name, options, groups in (
            ("pi-envoy-build", dict(failures=["pi_envoy_build"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("claude-build", dict(failures=["claude_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *rest)),
            ("codex-build", dict(failures=["codex_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("pi-dispatch-build", dict(failures=["pi_dispatch_build"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("worker-and-archives", dict(failures=["worker_image", "envoy_archive_build"]), (*PLUGIN_GROUPS, "infra", "nats", "postgres")),
            ("legion-and-receiver", dict(failures=["legion_build.1:archive", "intake_receiver_docker"]), (*PLUGIN_GROUPS, "infra", "nats", "postgres")),
            ("infra-build", dict(failures=["infra_build"]), (*without_infra, "nats", "postgres")),
            # One leg of the matrix fails, before or after it uploads its archives, or the unit test fails after
            # infra_check has read the provider pin.
            ("infra-leg-build", dict(failures=["infra_build.3:Build the infrastructure archives"]), (*without_infra, "nats", "postgres")),
            ("infra-leg-after-upload", dict(failures=["infra_build.3:Check this job holds no credential (tripwire)"]), (*without_infra, "nats", "postgres")),
            ("infra-smoke", dict(failures=["infra_build:Smoke test"]), (*without_infra, "nats", "postgres")),
            ("infra-check", dict(failures=["infra_check:Unit test envoy-infra"]), (*without_infra, "nats", "postgres")),
            ("nats-build", dict(failures=["nats_hub_build"]), (*without_infra, "infra", "postgres")),
            ("postgres-build", dict(failures=["postgres_fixture_build"]), (*without_infra, "infra", "nats")),
            ("postgres-only", dict(failures=["infra_build", "nats_hub_build"]), (*without_infra, "postgres")),
            ("claude-npm", dict(failures=["publish_claude:claude"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-legion-notes-origin", dict(failures=["publish:pi_legion_notes_origin"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("worker-attest", dict(failures=["publish_worker:worker_attest"]), (*PLUGIN_GROUPS, *rest)),
            ("worker-digest", dict(plant={"worker-oci-1": lambda _: {"worker.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, *rest)),
            ("legion-archive", {}, (*PLUGIN_GROUPS, *rest)),
            ("legion-extra-artifact", {}, (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("legion-attest", dict(failures=["publish_worker:legion_attest"]), (*PLUGIN_GROUPS, "worker", *rest)),
            ("distribution-build", dict(failures=["dist_build"]), without_dist),
            ("distribution-attest", dict(failures=["publish_worker:dist_attest"]), without_dist),
            ("distribution-digest", dict(plant={"legion-dist-100-1.tar": lambda _: {"legion-dist-100-1.tar": oci_bytes("sha256:" + "0" * 64)}}), without_dist),
            ("nats-readback", dict(on_before_job={"infra_publish/publish": wrong_nats_readback}), (*without_infra, "nats", "postgres")),
            ("postgres-digest", dict(plant={"postgres-fixture-oci": wrong_index}), (*without_infra, "infra", "nats")),
            ("postgres-missing", dict(plant={"postgres-fixture-oci": lambda _: {}}), (*without_infra, "infra", "nats")),
            ("postgres-attest", dict(failures=["publish_postgres:postgres_attest"]), (*without_infra, "infra", "nats", "postgres")),
            ("infra-notes", dict(plant={"envoy-infra-notes": lambda _: {"other.md": b"unplanned"}}), (*without_infra, "nats", "postgres")),
            ("infra-archive", dict(plant={"envoy-infra-assets-0": lambda _: {}}), (*without_infra, "nats", "postgres")),
            ("infra-extra-file", dict(plant={"envoy-infra-assets-0": lambda files: files | {"unplanned.tar.gz": b"unplanned"}}), (*without_infra, "nats", "postgres")),
            ("infra-extra-artifact", dict(on_before_job={"infra_publish/publish": extra_artifact("envoy-infra-assets-extra", "envoy-infra-linux-amd64.tar.gz")}),
             (*without_infra, "nats", "postgres")),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published(*groups)
                subprocess.run([*STOCK_FIXTURE, "worker-fault-contract", name,
                                json.dumps(run.ledger("failure"))], check=True)
                self.assertEqual(("attest", "assets/*.tar.gz") in run.ledger("attest"), "legion_release" in groups)
                self.assertEqual(("attest", "infra-assets/*.tar.gz") in run.ledger("attest"), "infra" in groups or name == "infra-notes")
                if name == "nats-readback":
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "failure")
                if name in ("postgres-digest", "postgres-missing", "postgres-attest"):
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "success")
                    self.assertEqual(run.job_results["infra_publish/publish_postgres"]["result"], "failure")
                    self.assertEqual(run.results["infra_publish"]["result"], "failure")
                if name == "postgres-build":
                    self.assertEqual(run.job_results["infra_publish/publish_postgres"]["result"], "skipped")
                if name == "postgres-only":
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "skipped")
                    self.assertEqual(run.job_results["infra_publish/publish_postgres"]["result"], "success")
                if name in ("infra-leg-build", "infra-leg-after-upload", "infra-smoke", "infra-check"):
                    self.assertEqual(run.results["infra_check" if name == "infra-check" else "infra_build"]["result"], "failure")
                    self.assertEqual(run.job_results["infra_publish/publish_postgres"]["result"], "success")
                if name == "infra-smoke":
                    infra_targets = json.loads((WORKFLOWS.parent / "envoy-infra-targets.json").read_text())["envoy-infra"]
                    self.assertNotIn(f"envoy-infra-assets-{infra_targets.index('linux/amd64')}", run.artifacts)
