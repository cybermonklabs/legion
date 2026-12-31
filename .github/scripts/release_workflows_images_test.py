from ast import literal_eval
import copy
import hashlib
import json
import os
import shutil
import subprocess
import tarfile
from unittest.mock import patch

import yaml

from release_workflows_test import (
    CLAUDE_GROUPS,
    ENVOY_GROUPS,
    FAMILIES,
    IMAGE_DIGEST,
    LEGION_GROUPS,
    LISTENER_IMAGE,
    PLUGIN_GROUPS,
    PRIVATE_NAME_TERM,
    SCRIPTS,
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
    oci_bytes,
    planned_calls,
    rendered,
    string,
    truthy,
    version_args,
)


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
        present = WorkflowRun("present", world)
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
        order = [rows.index(row) for row in (("index", self.image), ("attest-image", self.image, IMAGE_DIGEST),
                                              ("image", f"{self.image}:{present.sha}"))]
        self.assertEqual(order, sorted(order))

    def test_merge_proofs_build_failure_skips_publication(self):
        world = self.world("merge-proofs-build-failed")
        failed = WorkflowRun("build-failed", world, failures=["merge_proofs_docker"])
        self.assertEqual(failed.results["merge_proofs_docker"]["result"], "failure")
        self.assertEqual(failed.results["envoy_publish"]["result"], "skipped")
        self.assertEqual(failed.ledger("index"), [])


class ReleaseWorkflowImagesTest(ReleaseWorkflowTestCase):
    def test_manual_images_use_selected_sources_and_trusted_judges(self):
        world = self.world("manual")
        workflow, selected = world.source_sha, world.base_sha
        jobs = ("image_source", "daemon_rollback", "worker_image_test", "envoy_image_test", "merge_window_docker", "intake_receiver_docker",
                "nats_hub_build", "postgres_fixture_test", "loadtest_image_build", "dist_build")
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
                                 "PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6"} <= set(worker))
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
                    self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6"} <= set(dist))
                    self.assertEqual(run.ledger("dist-archive"), [("dist-archive", selected, selected, "11.2.3")])
                else:
                    self.assertEqual(run.ledger("dist-input", "dist-archive"), [])
                self.assertEqual(run.ledger("notices"), notices)
                planned = {call[0]: call[3:] for call in planned_calls(run.planned)}
                self.assertEqual(planned, {FAMILIES[family][0]: version_args(family) for family in ("legion", "pi_envoy", "pi_legion")})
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

    def test_manual_publisher_requires_the_build_attempt_rollback_pass(self):
        job = load_workflow("release-envoy-listener.yaml")["jobs"]["publish_test_images"]
        step, = [step for step in job["steps"] if step.get("name") == "Require the build run's daemon rollback check"]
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

    def test_worker_image_writes_every_output_on_push_and_dispatch(self):
        workflow = load_workflow("release.yaml")
        revision = "ac" * 20
        planned = json.dumps({
            "legion": {"version": "11.2.3"},
            "pi_envoy": {"resolved_version": "33.4.5"},
            "pi_legion": {"resolved_version": "44.5.6"},
            "legion_embed_ready": True,
        })
        source = self.work / ".release-source"
        scripts = source / ".github/scripts"
        scripts.mkdir(parents=True)
        shutil.copy(SCRIPTS / "repo-paths.sh", scripts)
        (source / ".omp-pin").write_text("example/omp@2.0.1\n")
        output = self.work / "image-outputs"

        def observe(event, omit_push_plugin=False):
            job_id = "worker_image" if event == "push" else "worker_image_test"
            job = workflow["jobs"][job_id]
            fixtures = {"version": {"version": ""}, "plugins": {"pi_envoy": "55.6.7", "pi_legion": "66.7.8"}}
            context = {
                "github": {"event_name": event, "workflow_sha": revision, "ref": "refs/heads/main"},
                "needs": {
                    "image_source": {"result": "success", "outputs": {"commit": revision}},
                    "plan_and_reserve": {"result": "success", "outputs": {"plan": planned, "legion_state": "reserved"}},
                },
                "env": {},
                "steps": {},
            }
            for mapping in (workflow.get("env", {}), job["env"]):
                context["env"].update({key: string(rendered(value, context)) for key, value in mapping.items()})
            for step in job["steps"]:
                step_id = step.get("id")
                if step_id in fixtures:
                    reached = truthy(eval_expr(step["if"], context)[1])
                    self.assertEqual(reached, event == "workflow_dispatch", (event, step_id))
                    context["steps"][step_id] = {"outputs": fixtures[step_id] if reached else {}}
                if step_id == "image":
                    break
            else:
                self.fail(f"{job_id} has no image writer")
            self.assertEqual(set(context["steps"]), set(fixtures))
            values = dict(step["env"])
            if omit_push_plugin:
                values["PI_LEGION"] = "${{ steps.plugins.outputs.pi_legion }}"
            environment = {key: string(rendered(value, context)) for key, value in values.items()}
            output.unlink(missing_ok=True)
            subprocess.run(["bash", "-e", "-c", step["run"]], cwd=source, check=True, env={
                "PATH": os.environ["PATH"],
                **environment,
                "RELEASE_SHA": context["env"]["RELEASE_SHA"],
                "GITHUB_REPOSITORY": "example/project",
                "GITHUB_OUTPUT": str(output),
            })
            pairs = [line.split("=", 1) for line in output.read_text().splitlines()]
            self.assertEqual(len(pairs), 5)
            return dict(pairs)

        self.assertEqual(observe("push", omit_push_plugin=True), {
            "omp_version": "2.0.1", "name": "ghcr.io/example/project-worker", "label": "11.2.3",
            "pi_legion": "", "pi_envoy": "33.4.5",
        })
        self.assertEqual(observe("push"), {
            "omp_version": "2.0.1", "name": "ghcr.io/example/project-worker", "label": "11.2.3",
            "pi_legion": "44.5.6", "pi_envoy": "33.4.5",
        })
        self.assertEqual(observe("workflow_dispatch"), {
            "omp_version": "2.0.1", "name": "ghcr.io/example/project-worker", "label": "sha-acacacacacac",
            "pi_legion": "66.7.8", "pi_envoy": "55.6.7",
        })

    def test_notice_cache_states_drive_the_save_step(self):
        action = yaml.safe_load((SCRIPTS.parent / "actions/worker-notice-sources/action.yml").read_text())
        [save] = [step for step in action["runs"]["steps"] if step.get("uses", "").startswith("actions/cache/save@")]
        workflow = load_workflow("release.yaml")
        contexts = {}
        for job_id, step_id, event in (
            ("worker_image", "worker_notices", "push"),
            ("worker_image_test", "worker_notices", "workflow_dispatch"),
            ("dist_build", "notices", "push"),
        ):
            [call] = [step for step in workflow["jobs"][job_id]["steps"] if step.get("id") == step_id]
            supplied = call.get("with", {}).get("save-repository-cache", action["inputs"]["save-repository-cache"]["default"])
            contexts[job_id] = event, supplied

        states = {
            "exact_hit": ("staged", "true", "primary", "primary", True, "refs/heads/main"),
            "prefix_hit": ("staged", "false", "primary", "prefix", True, "refs/heads/main"),
            "valid_miss": ("staged", "", "primary", "", True, "refs/heads/main"),
            "feature_unavailable": ("staged", "false", "", "", False, "refs/heads/main"),
            "invalid_event": ("staged", "", "", "", True, None),
            "not_invoked": ("inline", "", "", "", True, "refs/heads/main"),
        }
        expected = {
            "exact_hit": ((False, "primary", "skipped"), (False, "primary", "skipped"), (False, "primary", "skipped")),
            "prefix_hit": ((True, "primary", "attempted"), (False, "primary", "skipped"), (False, "primary", "skipped")),
            "valid_miss": ((True, "primary", "attempted"), (False, "primary", "skipped"), (False, "primary", "skipped")),
            "feature_unavailable": ((True, "", "returns"), (False, "", "skipped"), (False, "", "skipped")),
            "invalid_event": ((False, "", "skipped"), (False, "", "skipped"), (False, "", "skipped")),
            "not_invoked": ((False, "", "skipped"), (False, "", "skipped"), (False, "", "skipped")),
        }

        def outcome(invoked, key, available):
            # saveImpl.ts:22-24 checks availability before saveCache:65-70.
            # Lines 72-74 distinguish an attempt from a successful upload.
            if not invoked:
                return "skipped"
            return "attempted" if available and key else "returns"

        def observe(condition, key_expr):
            cells = {}
            for state, (mode, hit, primary, matched, available, ref) in states.items():
                cells[state] = []
                for event, supplied in contexts.values():
                    context = {
                        "github": {"event_name": event, **({"ref": ref} if ref else {})},
                        "inputs": {"save-repository-cache": supplied},
                        "steps": {
                            "recipe": {"outputs": {"mode": mode}},
                            "notice-cache": {"outputs": {
                                "cache-hit": hit, "cache-primary-key": primary, "cache-matched-key": matched,
                            }},
                        },
                    }
                    invoked = truthy(eval_expr(condition, context)[1])
                    key = string(rendered(key_expr, context))
                    cells[state].append((invoked, key, outcome(invoked, key, available)))
            return {state: tuple(row) for state, row in cells.items()}

        def changed(cells, field):
            return {
                (state, job)
                for state, row in cells.items()
                for job, actual, wanted in zip(contexts, row, expected[state], strict=True)
                if actual[field] != wanted[field]
            }

        condition, key_expr = save["if"], save["with"]["key"]
        hit_mutant = observe(condition.replace("cache-hit != 'true'", "cache-hit == 'true'"), key_expr)
        self.assertEqual(changed(hit_mutant, 0), {
            (state, "worker_image") for state in ("exact_hit", "prefix_hit", "valid_miss", "feature_unavailable")
        })
        key_mutant = observe(condition, key_expr.replace("cache-primary-key", "cache-matched-key"))
        self.assertEqual(changed(key_mutant, 1), {
            (state, job) for state in ("prefix_hit", "valid_miss") for job in contexts
        })
        self.assertEqual(observe(condition, key_expr), expected)

    def test_listener_smoke_checks_the_selected_revision(self):
        check_listener_smoke_source(WORKFLOWS, self.work)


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
                before = len(run.ledger("npm", "release", "image", "index", "pin"))
                for caller in ("envoy_publish", "infra_publish", "publish"):
                    run.rerun_call(caller)
                self.assertEqual(run.ledger("npm", "release", "image", "index", "pin")[before:],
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
        for filename, job, step_id, directory, assets in (
            ("worker-image.yaml", "publish_worker", "legion_release_files", "assets", {"legion-linux-amd64.tar.gz"}),
            ("release-envoy-listener.yaml", "publish", "listener_checksums", "assets", {"legion-envoy-amd64.tar.gz", "agent-secrets-amd64.tar.gz", "dispatch-grant.json"}),
            ("release-envoy-infra.yaml", "publish", "infra_release_files", "infra-assets", {"envoy-infra-linux-amd64.tar.gz"}),
        ):
            root = self.work / filename
            target = root / directory
            target.mkdir(parents=True)
            for asset in assets:
                (target / asset).write_text(asset)
            [prepare] = [step["run"] for step in load_workflow(filename)["jobs"][job]["steps"] if step.get("id") == step_id]
            [checksum] = [line for line in prepare.splitlines() if "sha256sum" in line and "SHA256SUMS" in line]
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

    def test_listener_latest_never_moves_backwards(self):
        [step] = [step for step in load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]["steps"] if step.get("id") == "listener_latest"]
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
    if [ "$4" = --format ]; then printf '%s\\n' "$DIGEST"; exit; fi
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
        writes = self.work / "tag-writes"
        def latest(candidate, held, diagnostic=""):
            writes.write_text("")
            env = os.environ | {"PATH": f"{docker.parent}:{os.environ['PATH']}", "IMAGE": LISTENER_IMAGE, "DIGEST": IMAGE_DIGEST,
                                "RUNNER_TEMP": str(self.work), "GITHUB_SHA": candidate, "HELD": held, "TAG_WRITES": str(writes),
                                "DIAGNOSTIC": diagnostic}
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

    def test_listener_release_and_deployment_scan_gate_latest_and_pin(self):
        filename = "release-envoy-listener.yaml"
        job = "envoy_publish/publish"
        tag = "legion-envoy-v22.3.4"
        clean_notes = b"## Listener fixture\n\nA public release note.\n"
        private_notes = b"## Listener fixture\n\n" + PRIVATE_NAME_TERM.encode() + b"\n"
        sibling_notes = b"## Pi Envoy fixture\n\nA different public release note.\n"
        for case, notes in (("term-match", private_notes), ("skip-release", clean_notes), ("clean", clean_notes)):
            with self.subTest(case=case):
                listener = copy.deepcopy(load_workflow(filename))
                if case == "skip-release":
                    [release] = [step for step in listener["jobs"]["publish"]["steps"] if step.get("id") == "listener_release"]
                    release["if"] = False
                with patch("release_workflows_test.load_workflow", side_effect=lambda name: (
                    listener if name == filename else load_workflow(name)
                )):
                    run = WorkflowRun(
                        case, self.world(case), skipped=set(FAMILIES) - {"legion_envoy", "pi_envoy"}, deferred=["pi_envoy"],
                        notes={"legion_envoy": notes, "pi_envoy": sibling_notes},
                        real_notes_jobs=(job,), real_notes_scan_steps=(f"{job}:listener_notes",),
                        on_before_job={job: lambda run: run.base.update(FIXTURE_LISTENER_LATEST="missing")},
                    )
                _, inputs = run.saved_calls["envoy_publish"]
                row = json.loads(inputs["release_plan"])
                self.assertEqual((row["tag"], row["notes"], row["notes_sha256"]),
                                 (tag, "true", hashlib.sha256(notes).hexdigest()))
                self.assertEqual(run.artifacts["envoy-release-notes"], {"release-notes.md": notes})
                self.assertEqual(run.artifacts["pi-envoy-notes"], {"release-notes.md": sibling_notes})
                scanned = run.root / "envoy_publish__publish/temp/private-names-release-notes/release-notes.md"
                self.assertEqual(scanned.read_bytes(), notes)
                [(_, scope, step_id, exit_code, out, err)] = run.ledger("notes-scan")
                stdout, stderr = literal_eval(out), literal_eval(err)
                self.assertEqual((scope, step_id), (job, "listener_notes"))
                self.assertIn("PRIVATE_NAME_TERMS: 1 term read", stdout)
                self.assertNotIn(PRIVATE_NAME_TERM, stdout + stderr)
                steps = run.step_results[job]
                self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "success")
                self.assertEqual(steps["Tag the verified Listener image"]["outcome"], "success")
                self.assertEqual(run.ledger("exposed"), [])
                attempts = run.ledger("gh-release-create-attempt", "gh-release-create", "listener-latest", "pin-attempt", "pin")
                receipt = run.root / f"events.{tag}.md"
                if case == "clean":
                    self.assertEqual(exit_code, "0")
                    self.assert_publish_steps(run, job, "listener_notes", "listener_checksums", "listener_release", "listener_latest", "listener_pin")
                    self.assertEqual(attempts, [
                        ("gh-release-create-attempt", tag), ("gh-release-create", tag),
                        ("listener-latest", f"{LISTENER_IMAGE}:latest", f"{LISTENER_IMAGE}@{IMAGE_DIGEST}"),
                        ("pin-attempt", tag), ("pin", tag),
                    ])
                    self.assertEqual(receipt.read_bytes(), notes)
                else:
                    self.assertEqual(attempts, [])
                    self.assertFalse(receipt.exists())
                    self.assertEqual([steps[name]["outcome"] for name in ("listener_release", "listener_latest", "listener_pin")],
                                     ["skipped", "skipped", "skipped"])
                    if case == "term-match":
                        self.assertEqual((exit_code, steps["listener_notes"]["outcome"]), ("1", "failure"))
                        self.assertIn("1 finding(s)", stdout)
                        self.assertRegex(stdout, r"::error file=[^,]+/private-names-release-notes/release-notes\.md,line=3::")
                        self.assertIn("names a term of the deployment's own list (PRIVATE_NAME_TERMS)", stdout)
                    else:
                        self.assertEqual(exit_code, "0")
                        self.assert_publish_steps(run, job, "listener_notes", "download_legion_envoy_notes", "listener_checksums")

    def test_merge_bot_check_archives_execute_both_arches_and_publish_checked_bytes(self):
        job = load_workflow("release.yaml")["jobs"]["envoy_image_build"]
        matrix = job["strategy"]["matrix"]["include"]
        self.assertEqual(sorted(row["arch"] for row in matrix), ["amd64", "arm64"])
        for row in matrix:
            self.assertEqual(row["runner"].endswith("-arm"), row["arch"] == "arm64")
        [build] = [step for step in job["steps"] if "./cmd/merge-bot-check" in step.get("run", "")]
        [upload] = [step for step in job["steps"] if step.get("uses", "").startswith("actions/upload-artifact@")
                    and "merge-bot-check" in step["with"]["path"]]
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
        world = self.world("listener-archives")
        sha = world.source_sha
        artifacts = {}
        expected_assets = {}
        for row in matrix:
            arch = row["arch"]
            ctx = {"env": {"RELEASE_SHA": sha}, "matrix": row, "github": {"event_name": "push"}}
            env = os.environ | {"PATH": f"{go.parent}:{os.environ['PATH']}", "GO_CALLS": str(calls), "SMOKE_CALLS": str(smoke)} | {
                name: string(rendered(value, ctx)) for name, value in build["env"].items()
            }
            subprocess.run(["bash", "-e", "-o", "pipefail", "-c", build["run"]], cwd=envoy, env=env, check=True)
            name = rendered(upload["with"]["name"], ctx)
            archive = root / rendered(upload["with"]["path"], ctx)
            self.assertEqual(archive.name, f"merge-bot-check-{arch}.tar.gz")
            with tarfile.open(archive) as tar:
                members = {member.name: member for member in tar.getmembers()}
                self.assertEqual(set(members), {"merge-bot-check", "THIRD_PARTY_NOTICES"})
                self.assertTrue(members["merge-bot-check"].mode & 0o111)
                self.assertIn(f"'%s %s\\n' {arch} ", tar.extractfile("merge-bot-check").read().decode())
                self.assertEqual(tar.extractfile("THIRD_PARTY_NOTICES").read(), b"notices of ./cmd/merge-bot-check\n")
            content = archive.read_bytes()
            _, upload_runs = eval_expr(upload.get("if", "success()"), ctx)
            if truthy(upload_runs):
                artifacts[name] = {archive.name: content}
            expected_assets[archive.name] = content
        self.assertCountEqual(artifacts, [
            "legion-envoy-merge-bot-check-amd64", "legion-envoy-merge-bot-check-arm64",
        ])
        for row, line in zip(matrix, calls.read_text().splitlines()):
            self.assertTrue(line.startswith(f"linux {row['arch']} 0 build "))
            self.assertIn(f"buildversion.commit={sha}", line)
        self.assertEqual(len(calls.read_text().splitlines()), 2)
        self.assertEqual(smoke.read_text().splitlines(), [f"{row['arch']} {command} --help" for row in matrix
                                                        for command in ("failed-targets", "executed-inputs")])
        companion_artifacts = {
            "legion-envoy-amd64": {"legion-envoy-amd64.tar.gz": b"Listener archive fixture\n"},
            "legion-envoy-dispatch-grant": {"dispatch-grant.json": b"{}\n"},
            "agent-secrets-assets": {"agent-secrets-amd64.tar.gz": b"Agent secrets archive fixture\n"},
        }
        artifacts.update(companion_artifacts)
        expected_assets.update({name: content for files in companion_artifacts.values() for name, content in files.items()})
        notes = b"## Listener fixture\n\nPublish the checked archives.\n\n"
        artifacts["envoy-release-notes"] = {"release-notes.md": notes}
        oci = oci_bytes(IMAGE_DIGEST)
        for label, archive in (("envoy", "envoy"), ("merge-window", "envoy-merge-window"),
                               ("intake-receiver", "envoy-intake-receiver")):
            for row in matrix:
                arch = row["arch"]
                artifacts[f"{label}-image-oci-{arch}"] = {f"{archive}-{arch}.oci.tar": oci}
        artifacts["merge-proofs-image-oci-amd64"] = {"envoy-merge-proofs-amd64.oci.tar": oci}

        version = "1.2.3"
        tag = f"legion-envoy-v{version}"
        release_plan = json.dumps({
            "family": "legion_envoy", "version": version, "tag": tag, "tag_prefix": "legion-envoy-v",
            "notes": "true", "notes_artifact": "envoy-release-notes", "notes_sha256": hashlib.sha256(notes).hexdigest(),
            "skip": "false", "superseded": "false", "state": "reserved",
        })
        world.tag(tag, world.source_sha)
        run = WorkflowRun(
            "archive-publication", world, "release-envoy-listener.yaml",
            workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main",
            inputs={"version": version, "release_plan": release_plan}, real_notes_jobs=("publish",),
            on_before_job={
                "publish_indexes": lambda run: run.artifacts.update(artifacts),
                "publish": lambda run: run.base.update(FIXTURE_CAPTURE_RELEASE_ASSETS="true"),
            },
        )
        receipt = run.root / f"events.{tag}.md"
        self.assertEqual((run.ledger("gh-release-create"), receipt.is_file()),
                         ([("gh-release-create", tag)], True), run.ledger("failure"))
        self.assertEqual(receipt.read_bytes(), notes)
        self.assert_publish_steps(run, "publish", "listener_checksums", "listener_release")
        [uploaded] = [row[2:] for row in run.ledger("assets") if row[1] == tag]
        self.assertCountEqual(uploaded, [f"assets/{name}" for name in (*expected_assets, "SHA256SUMS")])
        assets = run.root / f"events.{tag}.assets"
        for name, content in expected_assets.items():
            self.assertEqual((assets / name).read_bytes(), content, name)
        sums = {name: digest for digest, name in (
            line.split(maxsplit=1) for line in (assets / "SHA256SUMS").read_text().splitlines()
        )}
        self.assertEqual(sums, {name: hashlib.sha256(content).hexdigest() for name, content in expected_assets.items()})
        subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=assets, check=True)
