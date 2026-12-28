import json

from release_workflows_test import (
    CLAUDE_GROUPS,
    CODEX_GROUPS,
    ENVOY_GROUPS,
    FAMILIES,
    LEGION_GROUPS,
    PLUGIN_GROUPS,
    ReleaseWorkflowTestCase,
    WorkflowRun,
    oci_bytes,
)

CIPHER_GROUPS = ("pi_cipher", "claude_code_cipher", "codex_cipher")
DISPATCH_GROUPS = ("claude_code_dispatch", "codex_dispatch")


class ReleaseWorkflowStatesTest(ReleaseWorkflowTestCase):
    def test_family_states_preserve_independent_publications(self):
        cases = (
            ("pi-envoy-deferred", dict(deferred=["pi_envoy"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-deferred", dict(deferred=["pi_legion"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-deferred", dict(deferred=["claude_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("codex-deferred", dict(deferred=["codex_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-dispatch-deferred", dict(deferred=["pi_dispatch"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("legion-deferred", dict(deferred=["legion"]), (*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("mixed-deferred", dict(deferred=["legion_envoy", "envoy_infra"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "nats")),
            ("all-deferred", dict(deferred=list(FAMILIES)), ("nats",)),
            ("pi-envoy-skipped", dict(skipped=["pi_envoy"], unnoted=["envoy_infra"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("all-skipped", dict(skipped=list(FAMILIES)), ("worker", "listener", "nats")),
            ("pi-envoy-superseded", dict(superseded=["pi_envoy"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("pi-legion-superseded", dict(superseded=["pi_legion"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("claude-superseded", dict(superseded=["claude_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("codex-superseded", dict(superseded=["codex_envoy"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats")),
            ("all-superseded", dict(superseded=list(FAMILIES)), ("nats",)),
        )
        for name, options, groups in cases:
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published(*groups)
                plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
                for family in FAMILIES:
                    state = "superseded" if family in options.get("superseded", ()) else "skipped" if family in options.get("skipped", ()) else "deferred" if family in options.get("deferred", ()) else "reserved"
                    self.assertEqual(plan[family]["state"], state)
                    self.assertEqual(run.results["plan_and_reserve"]["outputs"][family + "_state"], state)
                if name == "pi-envoy-skipped":
                    self.assertIn(("consume", "legion", "linux/amd64", "11.2.3", "32.3.4", "44.5.6"), run.ledger("consume"))
                    [worker] = run.ledger("worker-input")
                    self.assertIn("PI_ENVOY_VERSION=32.3.4", worker)
                    self.assert_infra_notes(run, "")
                if options.get("superseded") and name != "all-superseded" and name != "codex-superseded":
                    self.assertEqual(run.job_results["legion_build"]["result"], "skipped")
                    self.assertEqual(run.job_results["worker_image"]["result"], "skipped")
                if options.get("deferred"):
                    summary = (run.root / "plan_and_reserve__reserve_releases.summary").read_text()
                    self.assertIn("Its changes remain unreleased for the next eligible main push.", summary)

    def test_failed_build_scan_attestation_or_digest_withholds_only_dependents(self):
        rest = (*ENVOY_GROUPS, "infra", "nats")
        for name, options, groups in (
            ("pi-envoy-build", dict(failures=["pi_envoy_build"]), ("pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("claude-build", dict(failures=["claude_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *rest)),
            ("codex-build", dict(failures=["codex_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("pi-dispatch-build", dict(failures=["pi_dispatch_build"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("worker-and-archives", dict(failures=["worker_image", "envoy_archive_build"]), (*PLUGIN_GROUPS, "infra", "nats")),
            ("legion-and-receiver", dict(failures=["legion_build.1:Build legion", "intake_receiver_docker"]), (*PLUGIN_GROUPS, "worker", "infra", "nats")),
            ("infra-build", dict(failures=["infra_build"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
            ("nats-build", dict(failures=["nats_hub_build"]), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra")),
            ("claude-npm", dict(failures=["publish:claude"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("pi-legion-names", dict(failures=["publish:pi_legion_names"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("worker-attest", dict(failures=["publish:worker_attest"]), (*PLUGIN_GROUPS, *rest)),
            ("worker-digest", dict(plant={"worker-oci": lambda _: {"worker.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, *rest)),
            ("legion-archive", dict(plant={"legion-assets-1": lambda _: {}}), (*PLUGIN_GROUPS, "worker", *rest)),
            ("legion-attest", dict(failures=["publish:legion_attest"]), (*PLUGIN_GROUPS, "worker", "worker_version", *rest)),
            ("nats-digest", dict(plant={"nats-hub-oci": lambda _: {"nats-hub.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
            ("infra-notes", dict(plant={"envoy-infra-notes": lambda _: {"other.md": b"unplanned"}}), (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "nats")),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published(*groups)
                self.assertEqual(("attest", "assets/*.tar.gz") in run.ledger("attest"), "legion_release" in groups)
