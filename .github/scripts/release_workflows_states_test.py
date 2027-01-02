import hashlib
import io
import json
import re
import tarfile

import yaml

from release_workflows_test import (
    CLAUDE_GROUPS,
    CLI_PUBLISHED_SUMS,
    CLI_TARGETS,
    CODEX_GROUPS,
    ENVOY_PLUGINS,
    ENVOY_GROUPS,
    FAMILIES,
    GITHUB_REPOSITORY,
    LEGION_GROUPS,
    PLUGIN_GROUPS,
    POSTGRES_INDEX,
    WORKFLOWS,
    ReleaseWorkflowTestCase,
    WorkflowRun,
    cli_verify_options,
    cli_packages,
    oci_bytes,
    packed,
)

CIPHER_GROUPS = ("pi_cipher", "claude_code_cipher", "codex_cipher")
DISPATCH_GROUPS = ("claude_code_dispatch", "codex_dispatch")


def listed_binaries(notes):
    """The program names a Binaries section lists, one `- `name`` bullet each."""
    return re.findall(r"^- `([^`]+)`$", notes, re.MULTILINE)


def built_packages(assets):
    """The npm package names in the manifests of the build's packed tarballs."""
    return [json.loads(tarfile.open(fileobj=io.BytesIO(data)).extractfile("package/package.json").read())["name"]
            for name, data in assets.items() if name.endswith(".tgz")]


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

class ReleaseWorkflowCliStatesTest(ReleaseWorkflowTestCase):
    def test_legion_cli_distribution_selects_npm_without_changing_release_assets(self):
        all_packages = cli_packages()
        version, tag = "88.9.10", "legion-cli-v88.9.10"
        assets = {name: b"archive" for name in (
            "legion-cli-darwin-amd64.tar.gz", "legion-cli-darwin-arm64.tar.gz",
            "legion-cli-linux-amd64.tar.gz", "legion-cli-linux-arm64.tar.gz",
        )}
        for package in all_packages:
            name = package.removeprefix("@").replace("/", "-")
            assets[f"{name}-{version}.tgz"] = packed("package/package.json", {"name": package, "version": version})
        assets["SHA256SUMS"] = "".join(
            f"{hashlib.sha256(data).hexdigest()}  {asset}\n" for asset, data in assets.items()
        ).encode()
        skipped = {"state": "skipped", "notes": "false", "version": "", "tag": "", "previous": "87.8.9",
                   "resolved_version": "87.8.9"}
        plan = {family: skipped for family in FAMILIES}
        plan.update(legion_embed_ready=True,
                    legion_cli=skipped | {"state": "reserved", "version": version, "tag": tag, "resolved_version": version})
        builds = {name: {"result": "skipped", "outputs": {}} for name in (
            "legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build",
            "codex_envoy_build", "pi_cipher_build", "claude_code_cipher_build", "codex_cipher_build",
            "claude_code_dispatch_build", "codex_dispatch_build", "worker_image", "dist_build",
        )}
        builds.update(
            plan_and_reserve={"result": "success", "outputs": {"plan": json.dumps(plan)}},
            legion_cli_build={"result": "success", "outputs": {
                "sums": json.dumps(assets["SHA256SUMS"].decode()), "notes": json.dumps("## Binaries\n\n- `envoy`\n"),
            }},
        )
        absent = "@sjawhar/legion-cli-darwin-arm64"
        for mode, packages, missing, failures, publishes in (
            ("assets", (), absent, ["publish:npm"], True),
            ("npm", all_packages, "", [], True),
            ("missing-npm", all_packages, absent, [], False),
        ):
            with self.subTest(mode=mode):
                world = self.world(mode)
                world.cli = []
                world.cli_platform_npm = packages
                world.tag(tag, world.source_sha)
                run = WorkflowRun(
                    mode, world, workflow_name="worker-image.yaml",
                    workflow_ref=f"{GITHUB_REPOSITORY}/.github/workflows/release.yaml@refs/heads/main",
                    call_inputs={"builds": json.dumps(builds)}, seed_artifacts={"legion-cli-assets": assets},
                    missing_npm=missing, failures=failures,
                )
                self.assertEqual(run.job_results["publish"]["result"], "success" if publishes else "failure",
                                 run.ledger("failure", "template-error"))
                self.assertCountEqual(run.ledger("npm-check"), [("npm-check", package) for package in packages])
                release = [row[2:] for row in run.ledger("assets") if row[1] == tag]
                self.assertEqual(len(release), int(publishes), run.ledger("failure"))
                if publishes:
                    self.assertCountEqual([asset.removeprefix("./") for asset in release[0]], assets)
                published_packages = [row[1] for row in run.ledger("npm")]
                self.assertCountEqual(published_packages, packages if publishes else ())
                attested = [row for row in run.ledger("attest") if "legion-cli-assets/" in row[1]]
                self.assertEqual(len(attested), int(publishes), attested)

    def test_cli_rollout_switches(self):
        others = ("pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
        for name, plugins in (("empty", None), ("assets", []), ("carry", ENVOY_PLUGINS)):
            with self.subTest(name=name):
                world = self.world(name)
                world.cli = plugins
                run = WorkflowRun(name, world, skipped=("pi_envoy", "claude_envoy"))
                plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
                self.assertEqual(plan["legion_cli"]["state"], "skipped" if plugins is None else "reserved")
                self.assertEqual(run.results["legion_cli_build"]["result"], "skipped" if plugins is None else "success")
                groups = ("legion_cli",) if plugins is not None else ()
                run.assert_published(*others, "worker", *LEGION_GROUPS, *groups,
                                     *(("pi_envoy", *CLAUDE_GROUPS) if plugins else ()))
                [worker] = run.ledger("worker-input")
                [dist] = run.ledger("dist-input")
                for build, contexts in ((worker, worker[2]), (dist, dist[3])):
                    self.assertIn("LEGION_CLI_VERSION=" + ("88.9.10" if plugins is not None else ""), build)
                    self.assertEqual("legion-cli-assets=" in contexts, plugins is not None)
                self.assertEqual(run.ledger("cli-image", "cli-attest"), [])
                if plugins:
                    built = run.artifacts["legion-cli-assets"]["SHA256SUMS"].decode().rstrip("\n").replace("\n", " ")
                    self.assertIn("sjawhar-legion-cli-darwin-arm64-88.9.10.tgz", built)
                self.assertCountEqual(run.ledger("cli-carry"),
                                      [("cli-carry", plugin, "88.9.10", built) for plugin in plugins or ()])
                self.assertEqual(run.ledger("cli-sums"), [])
                # Each native check runs on its target's runner, with the tool built for that target.
                self.assertCountEqual(run.ledger("cli-ship"), [("cli-ship", runner, target, target, "88.9.10")
                                                               for target, runner in CLI_TARGETS.items()]
                                      if plugins is not None else [])
                self.assertEqual(run.ledger("cli-notes"), [("cli-notes", "assets")] if plugins is not None else [])
                if plugins is not None:
                    notes = json.loads(run.results["legion_cli_build"]["outputs"]["notes"])
                    self.assertEqual(listed_binaries(notes), ["envoy"])
                    self.assertEqual(notes, (run.root / "legion_cli_build__build.summary").read_text())
                    self.assertTrue((run.root / "events.legion-cli-v88.9.10.md").read_text().endswith(notes))
                if plugins:
                    rows = run.ledger("npm", "release")
                    released = rows.index(("release", "legion-cli-v88.9.10"))
                    for _, package, *_ in run.ledger("npm"):
                        if package.rsplit("/", 1)[-1] in ENVOY_PLUGINS:
                            self.assertGreater(next(i for i, row in enumerate(rows) if row[:2] == ("npm", package)), released)
                    self.assertCountEqual([row[1] for row in rows[:released] if row[0] == "npm" and row[1].startswith("@sjawhar/legion-cli-")],
                                          built_packages(run.artifacts["legion-cli-assets"]))

    def test_cli_carry_uses_only_a_resolved_public_release_on_skip(self):
        others = ("pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
        for name, options, resolved, carried in (
            ("published", {"skipped": ["legion_cli"]}, "87.8.9", True),
            ("unchanged", {"skipped": ["legion_cli", "pi_envoy", "claude_envoy"]}, "87.8.9", False),
            ("unresolved", {"skipped": ["legion_cli"], "cli_previous": ""}, "", False),
            ("superseded", {"superseded": ["legion_cli"]}, "", False),
            ("deferred", {"deferred": ["legion_cli"]}, "", False),
        ):
            with self.subTest(name=name):
                world = self.world(name)
                world.cli = ENVOY_PLUGINS
                if resolved:
                    world.set_release("legion-cli-v" + resolved)
                run = WorkflowRun(name, world, **options)
                run.assert_published(*others, *(("pi_envoy", *CLAUDE_GROUPS) if carried else ()),
                                     *(("worker", *LEGION_GROUPS) if resolved else ()))
                self.assertEqual(run.ledger("cli-build", "cli-ship"), [])
                self.assertEqual(run.ledger("cli-sums", "cli-sums-attest"), [
                    ("cli-sums", "legion-cli-v" + resolved), ("cli-sums-attest", "SHA256SUMS", *cli_verify_options())
                ] if resolved else [])
                self.assertCountEqual(run.ledger("cli-carry"), [
                    ("cli-carry", plugin, resolved, CLI_PUBLISHED_SUMS.rstrip("\n").replace("\n", " "))
                    for plugin in ENVOY_PLUGINS
                ] if carried else [])
                images = run.ledger("cli-image")
                self.assertEqual(set(images), {("cli-image", "legion-cli-v" + resolved)} if resolved else set())
                self.assertCountEqual(run.ledger("cli-attest"), [
                    ("cli-attest", f"sjawhar-legion-cli-linux-{cpu}-{resolved}.tgz", *cli_verify_options())
                    for _ in images for cpu in ("x64", "arm64")
                ])
                for build, contexts in ((build, build[2]) for build in run.ledger("worker-input")):
                    self.assertIn("legion-cli-assets=", contexts)
                    self.assertIn("LEGION_CLI_VERSION=" + resolved, build)


class ReleaseWorkflowCliChecksTest(ReleaseWorkflowTestCase):
    def test_cli_plan_refuses_unattested_checksums(self):
        world = self.world("unattested-sums")
        world.cli = ENVOY_PLUGINS
        world.set_release("legion-cli-v87.8.9")
        run = WorkflowRun("unattested-sums", world, workflow_name="dispatch-grant-backfill.yaml",
                          workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main",
                          skipped=("legion_cli",), cli_verified={"SHA256SUMS": False, "*": True})
        self.assertEqual(run.ledger("cli-sums"), [("cli-sums", "legion-cli-v87.8.9")])
        self.assertEqual(run.ledger("cli-sums-attest"), [("cli-sums-attest", "SHA256SUMS", *cli_verify_options())])
        self.assertEqual(run.results["plan_releases"]["result"], "failure")
        self.assertIn("the case declares no verified attestation of SHA256SUMS", str(run.ledger("failure")))
        self.assertEqual(run.results["reserve_releases"]["result"], "skipped")
        self.assertEqual(run.ledger("reserve"), [])

    def test_cli_plan_refuses_a_listed_plugin_no_release_step_carries(self):
        world = self.world("uncarried-plugin")
        world.cli = ("pi-enovy",)
        run = WorkflowRun("uncarried-plugin", world, workflow_name="dispatch-grant-backfill.yaml",
                          workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main")
        self.assertEqual(run.results["plan_releases"]["result"], "failure")
        self.assertIn("lists the plugin pi-enovy, which no release step carries", str(run.ledger("failure")))
        self.assertEqual(run.results["reserve_releases"]["result"], "skipped")
        self.assertEqual(run.ledger("reserve"), [])

    def test_cli_image_takes_only_packages_the_release_attested(self):
        # SHA256SUMS keeps the release's own attestation, so the plan resolves the release and each case
        # reaches image-assets in both image jobs. Each package is verified with the release's policy;
        # gh's answer is the case's.
        others = ("pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
        for name, verified in (("verified", True), ("refused", False)):
            with self.subTest(name=name):
                world = self.world(f"image-{name}")
                world.cli = ENVOY_PLUGINS
                world.set_release("legion-cli-v87.8.9")
                run = WorkflowRun(name, world, skipped=["legion_cli"], cli_verified={"SHA256SUMS": True, "*": verified})
                run.assert_published(*others, "pi_envoy", *CLAUDE_GROUPS, *(("worker", *LEGION_GROUPS) if verified else ()))
                images = run.ledger("cli-image")
                self.assertEqual(set(images), {("cli-image", "legion-cli-v87.8.9")})
                refused = {row[1]: row[3] for row in run.ledger("failure") if row[2] == "legion_cli"}
                for job in ("worker_image", "dist_build"):
                    self.assertEqual(run.results[job]["result"], "success" if verified else "failure", run.ledger("failure"))
                    if verified:
                        self.assertNotIn(job, refused)
                    else:
                        self.assertIn("declares no verified attestation", refused.get(job, ""), run.ledger("failure"))
                for kind in ("worker-input", "dist-input"):
                    self.assertEqual(len(run.ledger(kind)), 1 if verified else 0)
                attested = run.ledger("cli-attest")
                self.assertTrue(attested)
                self.assertEqual({row[2:] for row in attested}, {cli_verify_options()})
                if verified:
                    self.assertEqual(len(attested), 2 * len(images))

    def test_cli_build_failure_allows_plugins_that_carry_nothing_to_publish(self):
        world = self.world("partial-carry")
        world.cli = ("pi-envoy",)
        run = WorkflowRun("partial-carry", world,
                          skipped=("legion", "legion_envoy", "pi_legion", "pi_dispatch", "envoy_infra"),
                          failures=("legion_cli_build/build", "worker_image", "envoy_image_build",
                                    "nats_hub_build", "postgres_fixture_build"))
        plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
        self.assertEqual(plan["legion_cli"]["state"], "reserved")
        self.assertEqual(run.results["legion_cli_build"]["result"], "failure")
        self.assertEqual(run.results["claude_envoy_build"]["result"], "success", run.ledger("failure"))
        run.assert_published(*CLAUDE_GROUPS)

    def test_cli_build_failure_withholds_claude_and_codex_envoy_together(self):
        world = self.world("codex-carry")
        world.cli = ("codex-envoy",)
        run = WorkflowRun("codex-carry", world, failures=("legion_cli_build/build",))
        plan = json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])
        self.assertEqual(plan["legion_cli"]["state"], "reserved")
        self.assertEqual(run.results["legion_cli_build"]["result"], "failure")
        run.assert_published("pi_envoy", "pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
        self.assertEqual(run.results["pi_envoy_build"]["result"], "success", run.ledger("failure"))
        # Claude and Codex Envoy are one release family: one build job and one GitHub release. The
        # Claude plugin carries nothing and packs, but the Codex carry fails the shared job.
        self.assertEqual(run.results["claude_envoy_build"]["result"], "failure")
        self.assertIn("claude-envoy-tarball", run.artifacts)
        self.assertNotIn("codex-envoy-tarball", run.artifacts)

    def test_cli_missing_npm_or_failed_ship_check_withholds_only_dependents(self):
        # The native check of one target fails (the case declares it: the ship check itself is the Go
        # tool's, which its own tests run).
        leg = list(CLI_TARGETS).index("darwin/arm64")
        ship = f"legion_cli_build/ship_check{f'.{leg}' if leg else ''}:#3"
        for name, options in (
            ("npm", {"missing_npm": "@sjawhar/legion-cli-darwin-arm64"}),
            ("ship", {"failures": [ship]}),
        ):
            with self.subTest(name=name):
                world = self.world(name)
                world.cli = ENVOY_PLUGINS
                run = WorkflowRun(name, world, **options)
                run.assert_published("pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
                if name == "npm":
                    errors = str(run.ledger("failure"))
                    self.assertIn("@sjawhar/legion-cli-darwin-arm64", errors)
                    self.assertIn("trusted publisher", errors)
                    self.assertEqual(run.job_results["publish/publish"]["result"], "failure")
                else:
                    self.assertEqual(run.job_results["legion_cli_build/ship_check"]["result"], "failure")
                    self.assertCountEqual(run.ledger("cli-ship"), [("cli-ship", runner, target, target, "88.9.10")
                                                                   for target, runner in CLI_TARGETS.items()
                                                                   if target != "darwin/arm64"])

    def test_cli_publisher_refuses_assets_that_differ_from_the_build_sums(self):
        swapped = {}

        def swap_one_package(files):
            # A consistent swap: one package replaced and its SHA256SUMS line rewritten to match, so
            # that only the build job's own sums tell the artifact apart from what the build made.
            if not swapped:
                name = min(path for path in files if path.endswith(".tgz"))
                with tarfile.open(fileobj=io.BytesIO(files[name])) as archive:
                    manifest = json.load(archive.extractfile("package/package.json"))
                package = packed("package/package.json", manifest)
                old, new = (f"{hashlib.sha256(data).hexdigest()}  {name}\n" for data in (files[name], package))
                sums = files["SHA256SUMS"].decode()
                self.assertNotEqual(old, new)
                self.assertEqual(sums.count(old), 1)
                swapped.update({name: package, "SHA256SUMS": sums.replace(old, new).encode()})
            return files | swapped

        def swap_for_the_publisher(run):
            run.plant["legion-cli-assets"] = swap_one_package

        independent = ("pi_legion", "pi_dispatch", *ENVOY_GROUPS, "infra", "nats", "postgres")
        for name, hooks, groups in (
            ("unchanged", {}, (*independent, "legion_cli", "pi_envoy", *CLAUDE_GROUPS, "worker", *LEGION_GROUPS)),
            ("swapped", {"publish/publish": swap_for_the_publisher}, independent),
        ):
            with self.subTest(name=name):
                world = self.world(f"sums-{name}")
                world.cli = ENVOY_PLUGINS
                run = WorkflowRun(name, world, on_before_job=hooks)
                run.assert_published(*groups)
                built = run.artifacts["legion-cli-assets"]["SHA256SUMS"].decode()
                builds = json.loads(run.saved_calls["publish"][1]["builds"])
                self.assertEqual(json.loads(builds["legion_cli_build"]["outputs"]["sums"]), built)
                self.assertEqual(bool(swapped) and swapped["SHA256SUMS"].decode() != built, name == "swapped")
                failed = [row[1:3] for row in run.ledger("failure")]
                self.assertEqual(("publish/publish", "legion_cli_inputs") in failed, name == "swapped", failed)
                publisher = str(run.root / "publish__publish") + "/"
                attested = [row for row in run.ledger("attest") if row[1].startswith(publisher)]
                self.assertEqual(len(attested), 1 if name == "unchanged" else 0, attested)

    def test_cli_pull_request_checks_native_packages_without_publishing(self):
        for name, draft, plugins in (("draft", True, []), ("empty", False, None), ("listed", False, [])):
            with self.subTest(name=name):
                world = self.world(name)
                world.cli = plugins
                run = WorkflowRun(name, world, workflow_name="release-legion-cli.yaml",
                                  event="pull_request", draft=draft)
                run.assert_published()
                self.assertCountEqual(run.ledger("cli-ship"), [("cli-ship", runner, target, target, "0.0.0-ci")
                                                               for target, runner in CLI_TARGETS.items()]
                                      if name == "listed" else [])
                self.assertEqual(set(run.artifacts.get("legion-cli-ship-tools", {})),
                                 {target.replace("/", "-") + "/legion-cli-release" for target in CLI_TARGETS}
                                 if name == "listed" else set())
                # The build job sets Go up through the release tool's composite action; a ship check
                # runs the tool the build job built for its target, and neither sets Go up nor runs it.
                self.assertEqual([row[1] for row in run.ledger("toolchain")], ["build"] if name == "listed" else [])
                ship_steps = yaml.safe_load((WORKFLOWS / "release-legion-cli.yaml").read_text())["jobs"]["ship_check"]["steps"]
                self.assertFalse([step for step in ship_steps if re.search(r"(^|\s)go\s", step.get("run", ""))])
                if name == "listed":
                    self.assertEqual(run.results["ship_check"]["result"], "success")
                    notes = json.loads(run.results["build"]["outputs"].get("notes") or "null")
                    self.assertEqual(listed_binaries(notes), ["envoy"])
                    self.assertEqual((run.root / "build.summary").read_text(), notes)
                    self.assertEqual(run.ledger("cli-notes"), [("cli-notes", "assets")])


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
                self.assertNotIn("legion-dist-oci", run.artifacts)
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
            ("pi-legion-package", dict(failures=["publish:pi_legion_package"]), ("pi_envoy", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("claude-build", dict(failures=["claude_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, *rest)),
            ("codex-build", dict(failures=["codex_envoy_build"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("pi-dispatch-build", dict(failures=["pi_dispatch_build"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-dispatch-package", dict(failures=["publish:pi_dispatch_package"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("pi-dispatch-notes", dict(failures=["publish:download_pi_dispatch_notes"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
            ("worker-and-archives", dict(failures=["worker_image", "envoy_archive_build"]), (*PLUGIN_GROUPS, "infra", "nats", "postgres")),
            ("legion-and-receiver", dict(failures=["legion_build.1:Build legion", "intake_receiver_docker"]), (*PLUGIN_GROUPS, "worker", "infra", "nats", "postgres")),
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
            ("claude-npm", dict(failures=["publish:claude"]), ("pi_envoy", "pi_legion", "pi_dispatch", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CODEX_GROUPS, "worker", *LEGION_GROUPS, *rest)),
            ("worker-attest", dict(failures=["publish_worker:worker_attest"]), (*PLUGIN_GROUPS, *rest)),
            ("worker-digest", dict(plant={"worker-oci": lambda _: {"worker.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), (*PLUGIN_GROUPS, *rest)),
            ("legion-archive", dict(plant={"legion-assets-1": lambda _: {}}), (*PLUGIN_GROUPS, "worker", *rest)),
            ("legion-extra-artifact", dict(on_before_job={"publish/publish_worker": extra_artifact("legion-assets-extra", "legion-linux-amd64.tar.gz")}),
             (*PLUGIN_GROUPS, "worker", *rest)),
            ("legion-attest", dict(failures=["publish_worker:legion_attest"]), (*PLUGIN_GROUPS, "worker", "worker_version", *rest)),
            ("distribution-build", dict(failures=["dist_build"]), without_dist),
            ("distribution-attest", dict(failures=["publish_worker:dist_attest"]), without_dist),
            ("distribution-digest", dict(plant={"legion-dist": lambda _: {"dist.oci.tar": oci_bytes("sha256:" + "0" * 64)}}), without_dist),
            ("pi-dispatch-publish", dict(failures=["publish:pi_dispatch"]), ("pi_envoy", "pi_legion", *CIPHER_GROUPS, *DISPATCH_GROUPS, *CLAUDE_GROUPS, *CODEX_GROUPS, *rest)),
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
                self.assertEqual(("attest", "assets/*.tar.gz") in run.ledger("attest"), "legion_release" in groups)
                self.assertEqual(("attest", "infra-assets/*.tar.gz") in run.ledger("attest"), "infra" in groups or name == "infra-notes")
                if name == "pi-dispatch-publish":
                    self.assertEqual(run.results["publish"]["result"], "failure")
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
