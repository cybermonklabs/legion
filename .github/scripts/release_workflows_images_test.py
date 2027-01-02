import copy
import fnmatch
import hashlib
import json
import os
import re
import shlex
import shutil
import subprocess
import tarfile
from unittest import mock

import release_workflows_test
from release_workflows_test import (
    CLAUDE_GROUPS,
    ENVOY_GROUPS,
    FAMILIES,
    IMAGE_DIGEST,
    LEGION_GROUPS,
    LISTENER_IMAGE,
    PLUGIN_GROUPS,
    WORKER_IMAGE,
    WORKFLOWS,
    ReleaseWorkflowTestCase,
    WorkflowRun,
    check_listener_smoke_source,
    check_test_image_tags,
    check_worker_notice_bazel,
    check_worker_notice_recipes,
    eval_expr,
    expected_effects,
    load_workflow,
    rendered,
    run_job,
    string,
    truthy,
    version_args,
    workflow_on,
)


class ReceiverArchiveRun(WorkflowRun):
    require_receiver_archives = True


class ReleaseWorkflowMergeProofsImageTest(ReleaseWorkflowTestCase):
    artifact = "merge-proofs-image-oci-amd64"
    archive = "envoy-merge-proofs-amd64.oci.tar"
    image = f"{LISTENER_IMAGE}-merge-proofs"

    def test_merge_proofs_archive_is_required_before_listener_publication(self):
        world = self.world("merge-proofs-missing")
        missing = WorkflowRun("missing", world, plant={self.artifact: lambda _: {}})
        self.assertEqual(missing.results["envoy_publish"]["result"], "failure", missing.ledger("failure"))
        self.assertIn(self.archive, str(missing.ledger("failure")))
        self.assertEqual(missing.ledger("index"), [])
        self.assertFalse(any(row[1].startswith(LISTENER_IMAGE) for row in missing.ledger("image", "attest-image")))
        self.assertEqual(set(missing.artifacts[self.artifact]), {self.archive})

    def test_merge_proofs_archive_publishes_with_attestation(self):
        world = self.world("merge-proofs-present")
        present = ReceiverArchiveRun("present", world)
        self.assertEqual(present.results["envoy_publish"]["result"], "success", present.ledger("failure"))
        self.assertEqual({name for name in present.artifacts if name.startswith("merge-proofs-image-oci-")},
                         {self.artifact})
        self.assertEqual(set(present.artifacts[self.artifact]), {self.archive})
        listener_indexes = [row for row in present.ledger("index-archives")
                            if row[1] == LISTENER_IMAGE or row[1].startswith(f"{LISTENER_IMAGE}-")]
        self.assertCountEqual(listener_indexes, [
            ("index-archives", LISTENER_IMAGE, "envoy-amd64.oci.tar", "envoy-arm64.oci.tar"),
            ("index-archives", f"{LISTENER_IMAGE}-merge-window",
             "envoy-merge-window-amd64.oci.tar", "envoy-merge-window-arm64.oci.tar"),
            ("index-archives", f"{LISTENER_IMAGE}-intake-receiver",
             "envoy-intake-receiver-amd64.oci.tar", "envoy-intake-receiver-arm64.oci.tar"),
            ("index-archives", self.image, self.archive),
        ])
        [build] = [row for row in present.ledger("image-input") if row[1] == "merge_proofs_docker"]
        self.assertEqual(build[2:4], (present.sha, present.sha))
        self.assertIn(f"LEGION_COMMIT={present.sha}", build)
        rows = present.ledger()
        for _, image, *_ in listener_indexes:
            order = [rows.index(row) for row in (("index", image), ("attest-image", image, IMAGE_DIGEST),
                                                 ("image", f"{image}:{present.sha}"))]
            self.assertEqual(order, sorted(order), image)

    def test_merge_proofs_build_failure_skips_publication(self):
        world = self.world("merge-proofs-build-failed")
        failed = WorkflowRun("build-failed", world, failures=["merge_proofs_docker"])
        self.assertEqual(failed.results["merge_proofs_docker"]["result"], "failure")
        self.assertEqual(failed.results["envoy_publish"]["result"], "skipped")
        self.assertEqual(failed.ledger("index"), [])


class ReleaseWorkflowImagesTest(ReleaseWorkflowTestCase):
    def test_automatic_receiver_index_requires_both_archives(self):
        arm64_artifact = "intake-receiver-image-oci-arm64"
        amd64_archive = "envoy-intake-receiver-amd64.oci.tar"
        arm64_archive = "envoy-intake-receiver-arm64.oci.tar"
        image = f"{LISTENER_IMAGE}-intake-receiver"
        publisher = "envoy_publish/publish"
        for missing in (True, False):
            with self.subTest(missing_arm64=missing):
                name = "receiver-arm64-missing" if missing else "receiver-archives-present"
                plant = {arm64_artifact: lambda _: {}} if missing else None
                run = ReceiverArchiveRun(name, self.world(name), plant=plant)
                failures = run.ledger("failure")
                self.assertEqual(run.results["intake_receiver_docker"]["result"], "success", failures)
                self.assertEqual(run.job_results[publisher]["result"], "failure" if missing else "success", failures)
                self.assertEqual(
                    {artifact: set(files) for artifact, files in run.artifacts.items()
                     if artifact.startswith("intake-receiver-image-oci-")},
                    {"intake-receiver-image-oci-amd64": {amd64_archive}, arm64_artifact: {arm64_archive}},
                )
                self.assertCountEqual(
                    [row[-2] for row in run.ledger("image-input") if row[1] == "intake_receiver_docker" and row[-2]],
                    ["linux/amd64", "linux/arm64"],
                )
                tag = f"{image}:{run.sha}"
                published = [row for row in run.ledger("index-archives", "index", "attest-image", "image")
                             if row[1] in (image, tag)]
                if missing:
                    self.assertTrue(any(row[1:3] == (publisher, "indexes") and arm64_archive in row[3]
                                        for row in failures), failures)
                    self.assertEqual(published, [])
                else:
                    self.assertEqual(published, [
                        ("index-archives", image, amd64_archive, arm64_archive),
                        ("index", image),
                        ("attest-image", image, IMAGE_DIGEST),
                        ("image", tag),
                    ])

    def test_manual_images_use_selected_sources_and_trusted_judges(self):
        world = self.world("manual")
        workflow, selected = world.source_sha, world.base_sha
        jobs = ("image_source", "daemon_rollback", "worker_image_test", "envoy_image_test", "merge_window_docker",
                "intake_receiver_docker", "nats_hub_build", "postgres_fixture_test", "loadtest_image_build", "dist_build")
        required = {"worker-oci", "envoy-image-oci-amd64", "merge-window-image-oci-amd64", "intake-receiver-image-oci-amd64", "nats-hub-oci"}
        optional = {
            "bazel/images/postgres/BUILD.bazel": ("postgres-fixture-oci",),
            "packages/envoy/docker/loadtest.Dockerfile": ("loadtest-oci-amd64",),
            "bazel/images/legion-dist/BUILD.bazel": ("legion-dist-oci", "legion-dist-inventory"),
        }
        def reached(run):
            return {job: result["result"] for job, result in run.results.items() if result["result"] != "skipped"}
        for name, missing in (("present", ()), ("absent", tuple(optional))):
            with self.subTest(name=name):
                world.missing = {selected: (*missing, ".github/release-version-args.json", ".github/scripts/release-plan.sh")} if missing else {}
                run = WorkflowRun(name, world, event="workflow_dispatch", source_commit=selected)
                run.assert_published()
                self.assert_probed_before_upload(run, "worker_image_test")
                self.assertEqual(reached(run), dict.fromkeys(jobs, "success"))
                self.assertEqual(run.ledger("rollback-target"), [("rollback-target", "legion-v", workflow, selected, "")])
                self.assertEqual(run.ledger("daemon-rollback"), [("daemon-rollback", "10.1.2", selected, "")])
                self.assertEqual(set(run.artifacts), required | {artifact for path, artifacts in optional.items()
                                                                if path not in missing for artifact in artifacts})
                self.assertEqual(run.ledger("reserve", "attest", "consume"), [])
                [worker] = run.ledger("worker-input")
                self.assertEqual(worker[1], selected)
                self.assertTrue(worker[2].startswith("worker-notice-sources="))
                self.assertTrue({f"LEGION_REVISION={selected}", f"org.opencontainers.image.revision={selected}",
                                 "PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "PI_DISPATCH_VERSION=77.8.9"} <= set(worker))
                self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", worker)
                stamped = ("worker_image_test",) if missing else ("worker_image_test", "dist_build")
                self.assertEqual(sorted(row[1] for row in run.ledger("contract-stamp")), sorted(stamped))
                for job in stamped:
                    self.assertIn(("checkout", job, "0", "blob:none"), run.ledger("checkout"))
                notices = [("notices", workflow, selected)]
                if not missing:
                    notices.append(("notices", workflow, selected))
                    [dist] = run.ledger("dist-input")
                    self.assertEqual(dist[1:3], (selected, selected))
                    self.assertIn(f"LEGION_REVISION={selected}", dist)
                    self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", dist)
                    self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "PI_DISPATCH_VERSION=77.8.9"} <= set(dist))
                    self.assertEqual(run.ledger("dist-archive"), [("dist-archive", selected, selected, "11.2.3")])
                else:
                    self.assertEqual(run.ledger("dist-input", "dist-archive"), [])
                self.assertEqual(run.ledger("notices"), notices)
                planned = {call[0]: call[3:] for call in (shlex.split(line) for line in run.planned.read_text().splitlines())}
                self.assertEqual(planned, {FAMILIES[family][0]: version_args(family) for family in ("legion", "pi_envoy", "pi_legion", "pi_dispatch")})
                rows, images = run.ledger(), run.ledger("image-input")
                for row in images:
                    self.assertEqual(row[2:4], (selected, selected))
                    self.assertIn(f"LEGION_COMMIT={selected}", row)
                judges = [("judge", "intake", workflow), ("judge", "receiver", f"legion-intake-receiver:{selected}")]
                self.assertEqual(run.ledger("judge"), judges + ([] if missing else [("judge", "loadtest", workflow, "legion-loadtest:smoke")]))
                smoke, export = (rows.index(row) for row in images if row[1] == "intake_receiver_docker")
                order = [smoke, *map(rows.index, judges), export]
                self.assertEqual(order, sorted(order))
                self.assertIn(("toolchain", "intake_receiver_docker", workflow), rows)
        world.missing = {}
        self.assert_probe_changes_refused("worker_image_test", ("disabled", "after upload"), event="workflow_dispatch", source_commit=selected)
        run = WorkflowRun("rollback-target", world, event="workflow_dispatch", source_commit=selected, rollback_target="legion-v9.8.7")
        self.assertEqual(run.ledger("rollback-target"), [("rollback-target", "legion-v", workflow, selected, "legion-v9.8.7")])
        self.assertEqual(run.ledger("daemon-rollback"), [("daemon-rollback", "9.8.7", selected, "")])
        world.missing = {workflow: (".github/release-version-args.json",)}
        missing_args = WorkflowRun("missing-workflow-version-args", world, event="workflow_dispatch", source_commit=selected)
        missing_args.assert_published()
        expected = dict.fromkeys(jobs, "success") | {"worker_image_test": "failure"}
        del expected["dist_build"]
        self.assertEqual(reached(missing_args), expected)
        self.assertNotIn("worker-oci", missing_args.artifacts)
        world.missing = {}
        for judge, job, artifact in (("intake", "intake_receiver_docker", "intake-receiver-image-oci-amd64"),
                                     ("loadtest", "loadtest_image_build", "loadtest-oci-amd64")):
            with self.subTest(judge=judge):
                run = WorkflowRun("rejected-" + judge, world, event="workflow_dispatch", source_commit=selected, judge_failure=judge)
                run.assert_published()
                self.assertEqual(reached(run), dict.fromkeys(jobs, "success") | {job: "failure"})
                self.assertNotIn(artifact, run.artifacts)
        for name, options in (
            ("missing-source", {}),
            ("branch-source", dict(source_commit="main")),
            ("short-source", dict(source_commit=selected[:12])),
            ("uppercase-source", dict(source_commit="A" * 40)),
            ("topic-workflow", dict(source_commit=selected, ref="refs/heads/topic")),
            ("wrong-case-workflow", dict(source_commit=selected, ref="refs/heads/MAIN")),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, world, event="workflow_dispatch", **options)
                run.assert_published()
                self.assertEqual((reached(run), run.artifacts), ({"image_source": "failure"}, {}))

    def test_a_run_of_dispatch_or_loadtest_builds_its_images_alone(self):
        world = self.world("manual-alone")
        selected = world.base_sha
        for images, jobs, artifacts in (
            ("dispatch", ("envoy_image_test", "merge_window_docker"), {"envoy-image-oci-amd64", "merge-window-image-oci-amd64"}),
            ("loadtest", ("loadtest_image_build",), {"loadtest-oci-amd64"}),
        ):
            with self.subTest(images=images):
                run = WorkflowRun(images, world, event="workflow_dispatch", source_commit=selected, images=images)
                run.assert_published()
                reached = {job: result["result"] for job, result in run.results.items() if result["result"] != "skipped"}
                self.assertEqual(reached, dict.fromkeys(("image_source", *jobs), "success"))
                self.assertEqual(set(run.artifacts), artifacts)
                for row in run.ledger("image-input"):
                    self.assertEqual(row[2:4], (selected, selected))

    def test_a_loadtest_run_fails_for_a_commit_without_its_dockerfile(self):
        world = self.world("manual-loadtest-absent")
        dockerfile = "packages/envoy/docker/loadtest.Dockerfile"
        world.missing = {world.base_sha: (dockerfile,)}
        run = WorkflowRun("loadtest-absent", world, event="workflow_dispatch", source_commit=world.base_sha, images="loadtest")
        run.assert_published()
        self.assertEqual(run.results["loadtest_image_build"]["result"], "failure")
        self.assertEqual(run.artifacts, {})
        self.assertIn(f"the selected commit has no {dockerfile}.", str(run.ledger("failure")))

    def test_a_job_that_compares_packed_plugins_has_bun(self):
        planners = set()
        for path in sorted(WORKFLOWS.glob("*.yaml")):
            for name, job in load_workflow(path.name)["jobs"].items():
                for index, step in enumerate(job.get("steps", [])):
                    run = step.get("run", "")
                    if "pi-envoy-v" not in run or not re.search(r"release-(plan|resolve-version)\.sh", run):
                        continue
                    planners.add((path.name, name))
                    installs = {before.get("if") for before in job["steps"][:index] if before.get("uses") == "./.github/actions/setup-bun"}
                    self.assertTrue(installs & {None, step.get("if")}, f"{path.name} {name}: no bun for {step['name']}")
        self.assertEqual(planners, {("dispatch-grant-backfill.yaml", "plan_releases"), ("release.yaml", "worker_image"), ("release.yaml", "worker_image_test")})

    def test_a_called_image_job_holds_no_more_than_its_caller_grants(self):
        world = self.world("called-grant")

        def setting(*path, value):
            def plant(document):
                node = document
                for key in path[:-1]:
                    node = node[key]
                node[path[-1]] = value
            return plant

        def require_secret(document):
            workflow_on(document)["workflow_call"]["secrets"] = {"KEY": {"required": True}}

        def run(name, plants):
            def load(filename):
                document = copy.deepcopy(load_workflow(filename))
                for plant in plants.get(filename, ()):
                    plant(document)
                return document
            with mock.patch.object(release_workflows_test, "load_workflow", load):
                return WorkflowRun(name, world, event="workflow_dispatch", source_commit=world.base_sha, images="dispatch")

        with self.subTest(case="caller cache-mode write"):
            writable = run("caller-cache-write", {"release.yaml": [setting("jobs", "envoy_image_test", "cache-mode", value="write")]})
            self.assertEqual(writable.ledger("exposed"), [("exposed", "envoy_image_test/image", "writable cache")])
        called = "release-envoy-image.yaml job image"
        for case, plants, refusal in (
            ("called job packages write", {"release-envoy-image.yaml": [setting("jobs", "image", "permissions", value={"contents": "read", "packages": "write"})]},
             f"{called}: requests ['packages'] beyond its caller's permissions {{'contents': 'read'}}; GitHub refuses the run"),
            ("called job cache-mode write", {"release-envoy-image.yaml": [setting("jobs", "image", "cache-mode", value="write")]},
             f"{called}: cache-mode 'write' exceeds its caller's 'read'; GitHub refuses the run"),
            ("call passes an undeclared secret", {"release.yaml": [setting("jobs", "envoy_image_test", "secrets", value={"KEY": "${{ secrets.DEPLOY_KEY }}"})]},
             "envoy_image_test: passes secrets ['KEY'] that release-envoy-image.yaml does not declare; GitHub refuses the run"),
            ("call omits a required secret", {"release-envoy-image.yaml": [require_secret]},
             "envoy_image_test: omits the secrets ['KEY'] that release-envoy-image.yaml requires; GitHub refuses the run"),
        ):
            with self.subTest(case=case):
                with self.assertRaises(AssertionError) as refused:
                    run(case.replace(" ", "-"), plants)
                self.assertIn(refusal, str(refused.exception))

    def test_a_dispatch_run_refuses_the_id_of_a_tag(self):
        repo = self.work / "tagged"
        def git(*args):
            return subprocess.check_output(["git", "-C", str(repo), "-c", "user.name=x", "-c", "user.email=x@example.invalid", *args], text=True).strip()
        repo.mkdir()
        git("init", "-q")
        git("commit", "-q", "--allow-empty", "-m", "source")
        git("tag", "-a", "-m", "tag", "annotated")
        commit, tag = git("rev-parse", "HEAD"), git("rev-parse", "annotated")
        for name in ("envoy_image_test", "merge_window_docker", "loadtest_image_build"):
            step, = [step for step in run_job("release.yaml", name)["steps"] if step.get("name") == "Require the commit itself, not a tag's id"]
            for selected, refused in ((commit, False), (tag, True)):
                result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=repo, env=dict(os.environ, RELEASE_SHA=selected),
                                        capture_output=True, text=True)
                self.assertEqual((result.returncode != 0, f"{tag} is not a commit" in result.stdout), (refused, refused), result)

    def test_manual_publisher_requires_the_build_attempt_rollback_pass(self):
        job = load_workflow("release-envoy-listener.yaml")["jobs"]["publish_test_images"]
        step, = [step for step in job["steps"] if step.get("name") == "Require the build run's daemon rollback check"]
        for images, required in (("all", True), ("", True), ("dispatch", False), ("loadtest", False)):
            _, value = eval_expr(step["if"], {"steps": {"source": {"outputs": {"images": images}}}})
            self.assertEqual(truthy(value), required, images)
        bin_dir = self.work / "rollback-bin"
        bin_dir.mkdir()
        gh = bin_dir / "gh"
        gh.write_text("#!/usr/bin/env bash\nset -eu\n"
                      "[[ \"$*\" == 'api --paginate --slurp repos/example/project/actions/runs/123/attempts/4/jobs' ]]\n"
                      "printf '%s\\n' \"$FIXTURE_JOBS\"\n")
        gh.chmod(0o755)
        guard = dict(name="daemon_rollback", conclusion="success")
        for name, jobs, code in (
            ("checked", [guard], 0),
            ("old build", [], 1),
            ("refused", [guard | {"conclusion": "failure"}], 1),
            ("duplicate approval", [guard, guard], 1),
        ):
            with self.subTest(name=name):
                env = os.environ | {"PATH": f"{bin_dir}:{os.environ['PATH']}", "BUILD_RUN": "123",
                                    "BUILD_ATTEMPT": "4", "GITHUB_REPOSITORY": "example/project",
                                    "FIXTURE_JOBS": json.dumps([{"jobs": jobs}])}
                result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], env=env,
                                        cwd=self.work, capture_output=True, text=True)
                self.assertEqual(result.returncode, code, result.stderr)

    def test_manual_publisher_tags_only_checked_images(self):
        check_test_image_tags(WORKFLOWS, self.work)

    def test_worker_notice_recipes_select_staged_or_inline_sources(self):
        check_worker_notice_recipes(WORKFLOWS, self.work)

    def test_worker_notices_use_only_the_verified_bazel(self):
        check_worker_notice_bazel(WORKFLOWS, self.work)

    def test_listener_smoke_checks_the_selected_revision(self):
        check_listener_smoke_source(WORKFLOWS, self.work)

    def test_listener_contract_generation_uses_the_selected_sources_script(self):
        job = run_job("release.yaml", "envoy_image_build")
        [step] = [s for s in job["steps"] if s.get("name") == "Generate Go contracts"]
        old, web, fails = "printf 'old\\n' >> generated", "printf 'web\\n' >> generated", "; exit 23"
        for name, scripts, status, generated in (
            ("old", {"gen:go": old}, 0, "old\n"),
            ("old-failure", {"gen:go": old + fails}, 23, "old\n"),
            ("current", {"gen:go": old, "gen:go:envoy-web": web}, 0, "web\n"),
            ("current-failure", {"gen:go": old, "gen:go:envoy-web": web + fails}, 23, "web\n"),
        ):
            with self.subTest(source=name):
                source = self.work / name
                contracts = source / "packages/contracts"
                contracts.mkdir(parents=True)
                (contracts / "package.json").write_text(json.dumps({"scripts": scripts}))
                output = contracts / "generated"
                output.touch()
                result = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=source / step["working-directory"],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, status, result)
                self.assertEqual(output.read_text(), generated, result)


LISTENER_BUILDS = {
    "envoy_image_build": "envoy-image-oci-amd64", "merge_window_docker": "merge-window-image-oci-amd64",
    "merge_proofs_docker": "merge-proofs-image-oci-amd64", "intake_receiver_docker": "intake-receiver-image-oci-amd64",
}


class ReleaseWorkflowListenerTest(ReleaseWorkflowTestCase):
    def test_the_listener_images_build_without_waiting_for_the_plan(self):
        jobs = load_workflow("release.yaml")["jobs"]

        def ancestors(name):
            needs = jobs[name].get("needs", [])
            needs = [needs] if isinstance(needs, str) else needs
            return set(needs).union(*map(ancestors, needs))

        self.assertEqual({name: ancestors(name) for name in LISTENER_BUILDS}, {
            "envoy_image_build": set(), "merge_proofs_docker": set(),
            "merge_window_docker": {"image_source"}, "intake_receiver_docker": {"image_source"},
        })

    def test_an_image_of_a_commit_without_an_envoy_release_is_built_and_never_published(self):
        def published(run):
            return [row for row in run.ledger("index", "image", "attest-image", "release")
                    if row[1].startswith((LISTENER_IMAGE, "legion-envoy-v"))]

        for name, options in (
            ("deferred", dict(deferred=["legion_envoy"])),
            ("superseded", dict(superseded=["legion_envoy"])),
            ("plan-failed", dict(failures=["plan_and_reserve/plan_releases"])),
            ("reservation-failed", dict(failures=["plan_and_reserve/reserve_releases"])),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                self.assertEqual({job: run.results[job]["result"] for job in LISTENER_BUILDS}, dict.fromkeys(LISTENER_BUILDS, "success"))
                self.assertLessEqual(set(LISTENER_BUILDS.values()), set(run.artifacts))
                self.assertEqual(run.results["envoy_publish"]["result"], "skipped")
                self.assertEqual(published(run), [])

        def without_the_plan(filename):
            document = copy.deepcopy(load_workflow(filename))
            if filename == "release.yaml":
                document["jobs"]["envoy_publish"]["if"] = "always() && needs.envoy_image_build.result == 'success'"
            return document

        for name, options, result in (
            ("control-superseded", dict(superseded=["legion_envoy"]), "success"),
            ("control-deferred", dict(deferred=["legion_envoy"]), "failure"),
        ):
            with self.subTest(name=name), mock.patch.object(release_workflows_test, "load_workflow", without_the_plan):
                run = WorkflowRun(name, self.world(name), **options)
                self.assertEqual(run.results["envoy_publish"]["result"], result)
                self.assertEqual(bool(published(run)), name == "control-superseded")

    def test_two_lanes_publish_envoy_in_commit_order_at_every_point_the_queue_allows(self):
        self.assert_commit_order("legion_envoy", "22.3.3", "release-envoy-listener.yaml", "envoy_publish", "publish",
                                 "Publish the Listener archives and grants")

    def upload_indexes(self, name, failing=""):
        """Runs each step that uploads an index, with an upload that ends only once all four have started."""
        steps = [step for job in load_workflow("release-envoy-listener.yaml")["jobs"].values() for step in job.get("steps", [])
                 if "release-publish-index.sh" in step.get("run", "")]
        root = self.work / name
        started, output = root / "started", root / "output"
        started.mkdir(parents=True)
        upload = root / ".github/scripts/release-publish-index.sh"
        upload.parent.mkdir(parents=True)
        upload.write_text("""#!/usr/bin/env bash
set -euo pipefail
name=${1##*/}
touch "$STARTED/$name"
for _ in {1..50}; do
  running=("$STARTED"/*)
  if ((${#running[@]} == 4)); then
    printf '%s reached the registry\\n' "$name" >&2
    [[ $name != "$FAILING" ]]
    printf 'digest=%s\\nsigned=false\\n' "$name"
    exit
  fi
  sleep 0.1
done
printf '%s waited for the other uploads\\n' "$name" >&2
exit 1
""")
        upload.chmod(0o755)
        output.touch()
        env = os.environ | {"GITHUB_WORKSPACE": str(root), "RUNNER_TEMP": str(root), "GITHUB_OUTPUT": str(output), "STARTED": str(started),
                            "FAILING": failing, "IMAGE": "example.invalid/envoy", "MERGE_PROOFS_ARCHIVE": "proofs.tar"}
        results = [subprocess.run(["bash", "-e", "-c", step["run"]], env=env, capture_output=True, text=True) for step in steps]
        return results, dict(line.split("=", 1) for line in output.read_text().splitlines())

    def test_the_four_indexes_upload_at_once_and_keep_their_own_digests(self):
        results, outputs = self.upload_indexes("together")
        self.assertEqual([result.returncode for result in results], [0], results)
        self.assertEqual(outputs, {
            "listener_digest": "envoy", "listener_signed": "false",
            "merge_window_digest": "envoy-merge-window", "merge_window_signed": "false",
            "intake_digest": "envoy-intake-receiver", "intake_signed": "false",
            "merge_proofs_digest": "envoy-merge-proofs", "merge_proofs_signed": "false",
        })

    def test_a_failed_index_upload_is_named_after_the_others_end(self):
        [result], outputs = self.upload_indexes("one-fails", failing="envoy-merge-window")
        self.assertEqual(result.returncode, 1, result)
        self.assertIn("::error::These index uploads failed: merge_window\n", result.stderr)
        for name in ("envoy", "envoy-merge-window", "envoy-intake-receiver", "envoy-merge-proofs"):
            self.assertIn(f"{name} reached the registry\n", result.stderr)
        self.assertNotIn("merge_window_digest", outputs)

    def test_a_failed_index_upload_tags_nothing_and_a_rerun_publishes_every_image(self):
        broken = {"intake-receiver-image-oci-arm64": lambda _: {}}
        run = ReceiverArchiveRun("upload-failed", self.world("upload-failed"), plant=broken)
        self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "failure")
        written = ("image", "attest-image", "release")
        self.assertEqual([row for row in run.ledger(*written) if row[1].startswith((LISTENER_IMAGE, "legion-envoy-v"))], [])
        broken.clear()
        before = len(run.ledger())
        rerun = run.rerun_call("envoy_publish")
        self.assertEqual(rerun["publish"]["result"], "success", run.ledger("failure"))
        wanted = [effect for group in ENVOY_GROUPS for effect in expected_effects(run.sha)[group]]
        self.assertCountEqual([row for row in run.ledger()[before:] if row[0] in ("index", "image", "release")], wanted)


class ReleaseWorkflowImageTagsTest(ReleaseWorkflowTestCase):
    def test_newer_bare_tags_do_not_supersede_but_public_releases_gate_each_family(self):
        for public in (False, True):
            world = self.world(f"coverage-{public}")
            sha = world.source_sha
            newer = world.commit()
            def cover(_run):
                for family, (prefix, version, *_rest) in FAMILIES.items():
                    next_version = version.rsplit(".", 1)[0] + ".99"
                    world.tag(prefix + next_version, newer)
                    if public:
                        world.set_release(prefix + next_version)
            run = WorkflowRun(f"coverage-{public}", world, sha=sha, on_before_job={"envoy_publish": cover})
            groups = () if public else (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra")
            run.assert_published(*groups, "nats", "postgres")
            if public:
                before = len(run.ledger("npm", "release", "image", "index"))
                for caller in ("envoy_publish", "infra_publish", "publish"):
                    run.rerun_call(caller)
                self.assertEqual(run.ledger("npm", "release", "image", "index")[before:],
                                 expected_effects(run.sha)["nats"] + expected_effects(run.sha)["postgres"])
        for family, stopped in (("legion", ("worker", *LEGION_GROUPS)), ("pi_envoy", ("pi_envoy", "worker", *LEGION_GROUPS)),
                                ("pi_legion", ("pi_legion", "worker", *LEGION_GROUPS)), ("claude_envoy", (*CLAUDE_GROUPS, "worker", *LEGION_GROUPS))):
            with self.subTest(family=family):
                world = self.world("only-" + family)
                sha, newer = world.source_sha, world.commit()
                prefix, version, *_ = FAMILIES[family]
                tag = prefix + version.rsplit(".", 1)[0] + ".99"
                world.tag(tag, newer)
                world.set_release(tag)
                run = WorkflowRun(family, world, sha=sha)
                all_groups = (*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")
                run.assert_published(*(group for group in all_groups if group not in stopped))

    def test_checksums_and_local_worker_tags(self):
        for filename, job, step_name, directory, assets in (
            ("worker-image.yaml", "publish_worker", "Publish Legion", "assets", {"legion-linux-amd64.tar.gz"}),
            ("release-envoy-listener.yaml", "publish", "Publish the Listener archives and grants", "assets", {"legion-envoy-amd64.tar.gz", "agent-secrets-amd64.tar.gz", "envoy-follow-amd64.tar.gz", "dispatch-grant.json", "listener-grant.json"}),
            ("release-envoy-infra.yaml", "publish", "Publish the Pulumi component", "infra-assets", {"envoy-infra-linux-amd64.tar.gz"}),
        ):
            root = self.work / filename
            target = root / directory
            target.mkdir(parents=True)
            for asset in assets:
                (target / asset).write_text(asset)
            [publish] = [step["run"] for step in load_workflow(filename)["jobs"][job]["steps"] if step.get("name") == step_name]
            [checksum] = [line for line in publish.splitlines() if "sha256sum" in line and "SHA256SUMS" in line]
            subprocess.run(["bash", "-e", "-c", checksum], cwd=root, check=True)
            self.assertEqual({line.split(maxsplit=1)[1] for line in (target / "SHA256SUMS").read_text().splitlines()}, assets)
            subprocess.run(["sha256sum", "--check", "SHA256SUMS"], cwd=target, check=True)
        root = self.work / "worker-tags"
        tools, scripts = root / "tools", root / ".github/scripts"
        tools.mkdir(parents=True)
        scripts.mkdir(parents=True)
        calls = root / "calls"
        for directory, name, body in (
            (tools, "docker", 'echo "unexpected registry digest lookup" >&2\nexit 1\n'),
            (tools, "skopeo", 'test "$#" = 5\ntest "$1 $2 $3" = "copy --all --preserve-digests"\nprintf "copy %s %s\\n" "$4" "$5" >> "$CALLS"\n'),
            (scripts, "release-registry-image.sh", 'test "$1 $2 $3" = "$WORKER_IMAGE:$LEGION worker-image.yaml $WORKER_DIGEST"\nif [ "$VERSION_HELD" = true ]; then echo "digest=$WORKER_DIGEST"; fi\n'),
        ):
            path = directory / name
            path.write_text("#!/bin/bash\nset -eu\n" + body)
            path.chmod(0o755)
        steps = {step["id"]: step for step in load_workflow("worker-image.yaml")["jobs"]["publish_worker"]["steps"] if "id" in step}
        sha, version = "1" * 40, "35.4.1"
        env = os.environ | {"PATH": f"{tools}:{os.environ['PATH']}", "RUNNER_TEMP": str(root), "GITHUB_WORKSPACE": str(root),
                            "GITHUB_SHA": sha, "WORKER_IMAGE": WORKER_IMAGE, "WORKER_DIGEST": IMAGE_DIGEST, "LEGION": version, "CALLS": str(calls)}
        def step(name, present="", held=""):
            subprocess.run(["bash", "-e", "-c", steps[name]["run"]], env=env | {"PRESENT": present, "VERSION_HELD": held}, check=True)
        step("worker")
        step("worker_version")
        self.assertEqual(calls.read_text().splitlines(), [f"copy oci:{root}/worker-oci docker://{WORKER_IMAGE}:sha-{sha[:12]}", f"copy oci:{root}/worker-oci docker://{WORKER_IMAGE}:{version}"])
        calls.write_text("")
        step("worker", "true")
        step("worker_version", "true")
        step("worker_version", "true", "true")
        self.assertEqual(calls.read_text().splitlines(), [f"copy docker://{WORKER_IMAGE}@{IMAGE_DIGEST} docker://{WORKER_IMAGE}:{version}"])

    def test_the_listener_release_is_not_created_without_each_grant(self):
        [publish] = [step["run"] for step in load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"]
                     if step.get("name") == "Publish the Listener archives and grants"]
        grants = ("dispatch-grant.json", "listener-grant.json")
        for missing in grants:
            with self.subTest(missing=missing):
                root = self.work / missing
                assets, create, created = root / "assets", root / ".github/scripts/release-create.sh", root / "created"
                assets.mkdir(parents=True)
                create.parent.mkdir(parents=True)
                for name in {"legion-envoy-amd64.tar.gz", *grants} - {missing}:
                    (assets / name).write_text(name)
                create.write_text('#!/bin/sh\ntouch "$CREATED"\n')
                create.chmod(0o755)
                env = os.environ | {"GITHUB_WORKSPACE": str(root), "VERSION": "1.2.3", "CREATED": str(created)}
                run = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", publish], cwd=root, env=env, capture_output=True, text=True)
                self.assertNotEqual(run.returncode, 0)
                self.assertIn(missing, run.stderr)
                self.assertFalse(created.exists())

    def test_listener_latest_never_moves_backwards(self):
        [step] = [step for step in load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"] if step.get("name") == "Advance the latest Listener image"]
        world = self.world("latest")
        newer = world.commit()
        repo = self.work / "latest-repo"
        repo.mkdir()
        self.fixtures.checkout(repo, world.origin, newer)
        docker = repo / "bin/docker"
        docker.parent.mkdir()
        docker.write_text('''#!/bin/bash
case "$3" in
  inspect)
    if [ "$4" = --format ]; then
      reads=$(( $(cat "$READS") + 1 ))
      printf '%s' "$reads" > "$READS"
      if [ "$reads" -le "$FAILED_READS" ]; then printf '%s\\n' "$DIAGNOSTIC" >&2; exit 1; fi
      if [ "$reads" -le "$((FAILED_READS + STALE_READS))" ]; then printf '%s\\n' "$STALE"; else printf '%s\\n' "$DIGEST"; fi
      exit
    fi
    case "$HELD" in
      missing) printf 'ERROR: %s: not found' "$IMAGE:latest" >&2; exit 1 ;;
      offline) printf '%s' "$DIAGNOSTIC" >&2; exit 9 ;;
      *) printf '%s\\n' "$HELD" ;;
    esac ;;
  create) printf '%s\\n' "$*" >> "$TAG_WRITES" ;;
  *) exit 2 ;;
esac
''')
        docker.chmod(0o755)
        (repo / "bin/sleep").write_text('#!/bin/bash\nprintf "%s\\n" "$*" >> "$SLEEPS"\n')
        (repo / "bin/sleep").chmod(0o755)
        writes, reads, sleeps = self.work / "tag-writes", self.work / "tag-reads", self.work / "sleeps"
        stale = "sha256:" + "7" * 64
        def latest(candidate, held, diagnostic="", stale_reads=0, failed_reads=0):
            writes.write_text("")
            reads.write_text("0")
            sleeps.write_text("")
            env = os.environ | {"PATH": f"{docker.parent}:{os.environ['PATH']}", "IMAGE": LISTENER_IMAGE, "DIGEST": IMAGE_DIGEST,
                                "RUNNER_TEMP": str(self.work), "GITHUB_SHA": candidate, "HELD": held, "TAG_WRITES": str(writes),
                                "DIAGNOSTIC": diagnostic, "READS": str(reads), "STALE_READS": str(stale_reads), "STALE": stale,
                                "FAILED_READS": str(failed_reads), "SLEEPS": str(sleeps)}
            return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=repo, env=env, capture_output=True, text=True)
        manifest = lambda sha: json.dumps({"annotations": {"org.opencontainers.image.revision": sha}})
        for candidate, held in ((world.source_sha, manifest(newer)), (newer, manifest(newer))):
            self.assertEqual(latest(candidate, held).returncode, 0)
            self.assertEqual(writes.read_text(), "")
        self.assertNotEqual(latest(newer, manifest("0" * 40)).returncode, 0)
        self.assertEqual(writes.read_text(), "")
        message = "  ::notice::registry response\nregistry read failed ##[notice]fixture"
        tokens = set()
        for ending in ("", "\n"):
            result = latest(newer, "offline", message + ending)
            self.assertEqual((result.returncode, result.stdout, writes.read_text()), (1, "", ""))
            pause = result.stderr.split("\n", 1)[0]
            self.assertRegex(pause, r"^::stop-commands::[0-9a-f-]{16,}$")
            token = pause.removeprefix("::stop-commands::")
            self.assertNotIn(token, tokens)
            self.assertEqual(result.stderr, f"{pause}\n{message}{ending}\n::{token}::\n")
            tokens.add(token)
        for held in ("missing", manifest(world.source_sha)):
            self.assertEqual(latest(newer, held).returncode, 0)
            self.assertEqual(len(writes.read_text().splitlines()), 1)
            self.assertEqual((reads.read_text(), sleeps.read_text()), ("1", ""))
        for stale_reads in (1, 11):
            result = latest(newer, "missing", stale_reads=stale_reads)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(writes.read_text().splitlines()), 1)
            self.assertEqual((reads.read_text(), sleeps.read_text()), (str(stale_reads + 1), "5\n" * stale_reads))
        result = latest(newer, "missing", stale_reads=12)
        self.assertEqual(result.returncode, 1)
        self.assertEqual((reads.read_text(), sleeps.read_text()), ("12", "5\n" * 11))
        self.assertIn(f"{LISTENER_IMAGE}:latest holds digest {stale} after 12 reads; expected {IMAGE_DIGEST}.", result.stderr)
        by_tag = f"ERROR: {LISTENER_IMAGE}:latest: not found"
        manifest_url = f"https://ghcr.io/v2/{LISTENER_IMAGE.removeprefix('ghcr.io/')}/manifests/{IMAGE_DIGEST}"
        by_url = f"ERROR: failed to copy: httpReadSeeker: failed open: content at {manifest_url} not found: not found"
        held_stale = f"{LISTENER_IMAGE}:latest holds digest {stale} after 12 reads; expected {IMAGE_DIGEST}."
        for name, error, failed_reads, stale_reads, code, count, message in (
            ("late tag", by_tag, 2, 0, 0, 3, ""),
            ("late manifest", by_url, 2, 0, 0, 3, ""),
            ("late tag, then the old digest", by_tag, 2, 2, 0, 5, ""),
            ("late tag, then the old digest until the last read", by_tag, 6, 6, 1, 12, held_stale),
            ("absent", by_tag, 99, 0, 1, 12, by_tag),
            ("refused", f"ERROR: unexpected status from HEAD request to {manifest_url}: 403 Forbidden", 1, 0, 1, 1, "403 Forbidden"),
            ("another image", f"ERROR: {LISTENER_IMAGE}-merge-window:latest: not found", 1, 0, 1, 1, "-merge-window:latest: not found"),
            ("another digest", "", 0, 99, 1, 12, held_stale),
        ):
            with self.subTest(name=name):
                result = latest(newer, "missing", error, stale_reads, failed_reads)
                self.assertEqual((result.returncode, reads.read_text(), sleeps.read_text()), (code, str(count), "5\n" * (count - 1)), result.stderr)
                if code:
                    self.assertTrue(result.stderr.endswith(f"{message}\n"), result.stderr)
                self.assertEqual(len(writes.read_text().splitlines()), 1)

    def test_merge_bot_check_archives_execute_both_arches_and_publish_checked_bytes(self):
        job = run_job("release.yaml", "envoy_image_build")
        matrix = job["strategy"]["matrix"]["include"]
        # packages/envoy/cmd/merge-bot-check/README.md: each legion-envoy release holds
        # merge-bot-check-amd64.tar.gz and merge-bot-check-arm64.tar.gz (INFRA-7964).
        listed = json.loads((WORKFLOWS.parent / "go-release-targets.json").read_text())["envoy"]
        self.assertEqual(sorted(row["arch"] for row in matrix), sorted(listed))
        for row in matrix:
            self.assertEqual(row["runner"].endswith("-arm"), row["arch"] == "arm64")
        [build] = [step for step in job["steps"] if "./cmd/merge-bot-check" in step.get("run", "")]
        [upload] = [step for step in job["steps"] if step.get("uses", "").startswith("actions/upload-artifact@")
                    and "merge-bot-check" in step["with"]["path"]]
        listener = load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"]
        [download] = [step for step in listener if step.get("uses", "").startswith("actions/download-artifact@")
                      and step.get("with", {}).get("path") == "assets" and "pattern" in step["with"]]
        [publish] = [step["run"] for step in listener if step.get("name") == "Publish the Listener archives and grants"]
        root = self.work / "writer"
        envoy = root / build["working-directory"]
        envoy.mkdir(parents=True)
        notices = root / "scripts/go-third-party-notices.sh"
        notices.parent.mkdir()
        notices.write_text('#!/bin/sh\nset -eu\n[ "$#" -eq 2 ] && [ "$2" = ./cmd/merge-bot-check ]\nprintf "notices of %s\\n" "$2" > "$1"\n')
        notices.chmod(0o755)
        go = root / "bin/go"
        go.parent.mkdir()
        go.write_text(r'''#!/bin/bash
set -eu
case "$1" in
  build)
    printf '%s %s %s %s\n' "$GOOS" "$GOARCH" "$CGO_ENABLED" "$*" >> "$GO_CALLS"
    out='' ldflags='' last=''
    while [ "$#" -gt 0 ]; do
      case "$1" in -o) out=$2 ;; -ldflags) ldflags=$2 ;; esac
      last=$1
      shift
    done
    [ "$last" = ./cmd/merge-bot-check ] && [ -n "$out" ]
    cat > "$out" <<EOF
#!/bin/sh
printf '%s %s\n' $GOARCH "\$*" >> "\$SMOKE_CALLS"
case "\$*" in
  'failed-targets --help'|'executed-inputs --help') echo usage >&2 ;;
  *) exit 2 ;;
esac
EOF
    chmod +x "$out"
    printf '%s\n' "$ldflags" > "$out.ldflags" ;;
  version)
    [ "$2" = -m ]
    printf '%s: go1\n\tbuild\t-ldflags="%s"\n' "$3" "$(cat "$3.ldflags")" ;;
  *) exit 2 ;;
esac
''')
        go.chmod(0o755)
        calls, smoke = root / "go-calls", root / "smoke-calls"
        sha = "0123456789abcdef" * 2 + "01234567"
        archives, names = {}, set()
        for row in matrix:
            arch = row["arch"]
            ctx = {"env": {"RELEASE_SHA": sha}, "matrix": {"arch": arch}}
            env = os.environ | {"PATH": f"{go.parent}:{os.environ['PATH']}", "GO_CALLS": str(calls), "SMOKE_CALLS": str(smoke)} | {
                name: string(rendered(value, ctx)) for name, value in build["env"].items()
            }
            subprocess.run(["bash", "-e", "-o", "pipefail", "-c", build["run"]], cwd=envoy, env=env, check=True)
            name = rendered(upload["with"]["name"], ctx)
            self.assertTrue(fnmatch.fnmatchcase(name, download["with"]["pattern"]))
            names.add(name)
            archive = root / rendered(upload["with"]["path"], ctx)
            self.assertEqual(archive.name, f"merge-bot-check-{arch}.tar.gz")
            with tarfile.open(archive) as tar:
                members = {member.name: member for member in tar.getmembers()}
                self.assertEqual(set(members), {"merge-bot-check", "THIRD_PARTY_NOTICES"})
                self.assertTrue(members["merge-bot-check"].mode & 0o111)
                self.assertIn(f"'%s %s\\n' {arch} ", tar.extractfile("merge-bot-check").read().decode())
                self.assertEqual(tar.extractfile("THIRD_PARTY_NOTICES").read(), b"notices of ./cmd/merge-bot-check\n")
            archives[arch] = archive
        self.assertEqual(len(names), 2)
        for row, line in zip(matrix, calls.read_text().splitlines()):
            self.assertTrue(line.startswith(f"linux {row['arch']} 0 build "))
            self.assertIn(f"buildversion.commit={sha}", line)
        self.assertEqual(len(calls.read_text().splitlines()), 2)
        self.assertEqual(smoke.read_text().splitlines(), [f"{row['arch']} {command} --help" for row in matrix
                                                        for command in ("failed-targets", "executed-inputs")])
        published = root / "publish"
        assets = published / "assets"
        assets.mkdir(parents=True)
        for arch, archive in archives.items():
            destination = assets if download["with"].get("merge-multiple") else assets / arch
            destination.mkdir(exist_ok=True)
            shutil.copy(archive, destination)
        for name in ("legion-envoy-amd64.tar.gz", "dispatch-grant.json", "listener-grant.json"):
            (assets / name).write_text(name)
        create = published / ".github/scripts/release-create.sh"
        create.parent.mkdir(parents=True)
        create.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > "$CREATE_CALLS"\n')
        create.chmod(0o755)
        created = root / "create-calls"
        env = os.environ | {"GITHUB_WORKSPACE": str(published), "VERSION": "1.2.3", "CREATE_CALLS": str(created)}
        subprocess.run(["bash", "-e", "-o", "pipefail", "-c", publish], cwd=published, env=env, check=True)
        args = created.read_text().splitlines()
        self.assertEqual(args[:2], ["legion-envoy-v1.2.3", f"{published}/notes/release-notes.md"])
        for asset in ("SHA256SUMS", *(archive.name for archive in archives.values())):
            self.assertIn(f"assets/{asset}", args[2:])
        sums = {name: digest for digest, name in (line.split(maxsplit=1) for line in (assets / "SHA256SUMS").read_text().splitlines())}
        for archive in archives.values():
            self.assertEqual(sums[archive.name], hashlib.sha256(archive.read_bytes()).hexdigest())
        subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=assets, check=True)
