import copy
import hashlib
import json
import os
import re
import shutil
import subprocess
import unittest
from unittest.mock import patch

from changelog_publication import check_artifacts, check_checkout, publication_inventory
from release_workflows_test import (
    FAMILIES, IMAGE_DIGEST, PROVIDER_VERSION, SCRIPTS, WORKER_IMAGE, WORKFLOWS,
    ReleaseWorkflowTestCase, WorkflowRun, load_version_args, load_workflow,
)


PLANNING = "dispatch-grant-backfill.yaml"
WORKFLOWS_BY_SITE = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
SITES = {
    "legion": (0, "publish_worker", "legion_release", "legion_release_files"),
    "legion_envoy": (1, "publish", "listener_release", "listener_checksums"),
    "pi_envoy": (0, "publish", "pi_envoy_release", None),
    "pi_legion": (0, "publish", "pi_legion_release", None),
    "pi_dispatch": (0, "publish", "pi_dispatch_release", None),
    "claude_envoy": (0, "publish", "claude_release", None),
    "envoy_infra": (2, "publish", "infra_release", "infra_release_files"),
}
CALLER_JOBS = ("publish", "envoy_publish", "infra_publish")
FALSE_CONDITIONS = (("literal-false", False), ("constant-false", "${{ 1 == 2 }}"))
SOURCE_STEPS = {
    ("release.yaml", "image_source"): ("source",),
    ("worker-image.yaml", "publish"): ("source",),
    ("worker-image.yaml", "publish_worker"): ("source", "legion_source"),
    ("release-envoy-listener.yaml", "publish_indexes"): ("source",),
    ("release-envoy-listener.yaml", "publish"): ("source",),
    ("release-envoy-infra.yaml", "publish"): ("source",),
}
JOB_LABELS = {
    (PLANNING, "plan_releases"): "release planning job",
    (PLANNING, "reserve_releases"): "release reservation job",
    ("release.yaml", "plan_and_reserve"): "release caller must plan and reserve",
    ("worker-image.yaml", "publish"): "worker publishing job",
    ("worker-image.yaml", "publish_worker"): "Legion publishing job",
    ("release-envoy-listener.yaml", "publish_indexes"): "Listener commit-index job",
    ("release-envoy-listener.yaml", "publish"): "Listener release job",
    ("release-envoy-infra.yaml", "publish"): "infrastructure release job",
}


def step_named(job, name):
    [step] = [item for item in job["steps"] if item.get("id") == name]
    return step


def stop_before_current_output(source):
    call, newline, rest = source.partition("\n")
    assert newline and "release-current-source.sh" in call
    return call + "\nexit 0\n" + rest


def jobs_reached_by_needs(workflow, job_id):
    pending = [job_id]
    visited = set()
    while pending:
        name = pending.pop()
        if name in visited:
            continue
        visited.add(name)
        job = workflow["jobs"][name]
        yield name, job
        needs = job.get("needs", [])
        pending.extend([needs] if isinstance(needs, str) else needs)


def publication_jobs(fixtures, family):
    plan, _, release, publishers = fixtures
    index, publisher_job, _, _ = SITES[family]
    filename = WORKFLOWS_BY_SITE[index]
    for name, document, root in (
        (PLANNING, plan, "reserve_releases"),
        ("release.yaml", release, CALLER_JOBS[index]),
        (filename, publishers[index], publisher_job),
    ):
        for job_id, job in jobs_reached_by_needs(document, root):
            yield name, job_id, job


def job_diagnostic(filename, job_id):
    label = JOB_LABELS.get((filename, job_id))
    return rf"\b{job_id}\b" + (f"|{re.escape(label)}" if label else "")


class ReleasePublicationWiringTest(unittest.TestCase):
    def fixtures(self):
        return copy.deepcopy((load_workflow(PLANNING), publication_inventory(load_version_args()),
                              load_workflow("release.yaml"), [load_workflow(name) for name in WORKFLOWS_BY_SITE]))

    def test_each_family_rejects_missing_upload_download_wrong_file_and_literal_tags(self):
        self.assertEqual(set(check_artifacts(*self.fixtures())), set(SITES))
        for family, (index, job_id, publisher, _) in SITES.items():
            for fault in ("upload", "download", "file", "tag shorter", "tag longer"):
                with self.subTest(family=family, fault=fault):
                    workflow, inventory, release, publishers = self.fixtures()
                    job = publishers[index]["jobs"][job_id]
                    command = step_named(job, publisher)
                    if fault == "upload":
                        steps = workflow["jobs"]["plan_releases"]["steps"]
                        [asset] = [step for step in steps if step.get("with", {}).get("path", "").endswith(f"/{family}/release-notes.md")]
                        steps.remove(asset)
                        message = "needs one notes upload from the plan"
                    elif fault == "download":
                        job["steps"].remove(step_named(job, f"download_{family}_notes"))
                        message = "needs one notes download from the plan"
                    elif fault == "file":
                        command["run"] = command["run"].replace('"$RELEASE_NOTES_FILE"', '"/dev/null"')
                        message = "publisher must pass the downloaded notes file"
                    else:
                        prefix = FAMILIES[family][0]
                        literal = prefix[:-1] if fault.endswith("shorter") else prefix + "1"
                        command["run"] = command["run"].replace('"$RELEASE_TAG"', f'"{literal}1.2.3"')
                        message = "publisher must pass the planned tag"
                    with self.assertRaisesRegex(ValueError, f"release family {family} {message}"):
                        check_artifacts(workflow, inventory, release, publishers)

    def test_wiring_rejects_disabled_steps_and_disconnected_values(self):
        for fault, message in (
            ("plan disabled", "plan helper step"), ("reserve disabled", "reserve helper step"),
            ("reserve condition", "reservation job"), ("listener condition", "caller envoy_publish"),
            ("upload disabled", "wrong notes upload condition"), ("download disabled", "wrong notes download condition"),
            ("quoted literal", "publisher must pass the downloaded notes file"),
            ("assignment", "publisher must pass the planned tag"), ("extra operand", "unexpected command or release asset"),
            ("bad input", "disconnected release_plan"), ("unknown publisher", "unknown or duplicate automatic publisher"),
            ("missing digest", "consume the planned notes_sha256"), ("unchecked listener latest", "listener_latest must require"),
            ("wrong listener scan", "must scan its planned artifact"),
        ):
            with self.subTest(fault=fault):
                workflow, inventory, release, publishers = self.fixtures()
                job = publishers[0]["jobs"]["publish"]
                publish = step_named(job, "pi_envoy_release")
                listener = publishers[1]["jobs"]["publish"]
                if fault.endswith("disabled"):
                    stage = fault.split()[0]
                    if stage in ("plan", "reserve"):
                        job_id = "plan_releases" if stage == "plan" else "reserve_releases"
                        step = step_named(workflow["jobs"][job_id], stage)
                    elif stage == "upload":
                        [step] = [item for item in workflow["jobs"]["plan_releases"]["steps"]
                                  if item.get("with", {}).get("path", "").endswith("/pi_envoy/release-notes.md")]
                    else:
                        step = step_named(job, "download_pi_envoy_notes")
                    step["if"] = False
                elif fault == "reserve condition":
                    workflow["jobs"]["reserve_releases"]["if"] += " && false"
                elif fault == "listener condition":
                    release["jobs"]["envoy_publish"]["if"] += " && false"
                elif fault == "quoted literal":
                    publish["run"] = publish["run"].replace('"$RELEASE_NOTES_FILE"', "'$RELEASE_NOTES_FILE'")
                elif fault == "assignment":
                    publish["run"] = 'RELEASE_TAG="pi-envoy-v0.0.1"\n' + publish["run"]
                elif fault == "extra operand":
                    publish["run"] = publish["run"].rstrip() + " --draft"
                elif fault == "bad input":
                    release["jobs"]["envoy_publish"]["with"]["release_plan"] = "{}"
                elif fault == "unknown publisher":
                    job["steps"].append({"id": "other_release", "run": publish["run"]})
                elif fault == "missing digest":
                    del publish["env"]["RELEASE_NOTES_SHA256"]
                elif fault == "unchecked listener latest":
                    step_named(listener, "listener_latest")["if"] = "inputs.version != ''"
                else:
                    step_named(listener, "listener_notes")["with"]["artifact"] = "unrelated-notes"
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_bindings_require_wrapped_github_actions_expressions(self):
        for field, message in (
            ("PLAN", "must consume the actual planner output"),
            ("RELEASE_TAG", "publisher must pass the planned tag"),
            ("private-name-terms", "must scan its planned artifact"),
            ("release_plan", "has a disconnected release_plan input"),
        ):
            with self.subTest(field=field):
                workflow, inventory, release, publishers = self.fixtures()
                listener = publishers[1]["jobs"]["publish"]
                if field == "PLAN":
                    mapping = step_named(workflow["jobs"]["reserve_releases"], "reserve")["env"]
                elif field == "RELEASE_TAG":
                    mapping = step_named(listener, "listener_release")["env"]
                elif field == "private-name-terms":
                    mapping = step_named(listener, "listener_notes")["with"]
                else:
                    mapping = release["jobs"]["envoy_publish"]["with"]
                original = mapping[field]
                self.assertTrue(original.startswith("${{") and original.endswith("}}"), original)
                mapping[field] = original[3:-2].strip()
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_direct_publication_prerequisites_cannot_silently_skip(self):
        for gate, message in (
            ("pi_dispatch_exists", "Pi Dispatch package lookup must follow"),
            ("worker_ready", "Worker readiness must follow"),
            ("publish_indexes", "Listener commit-index job must run"),
        ):
            with self.subTest(gate=gate):
                workflow, inventory, release, publishers = self.fixtures()
                if gate == "publish_indexes":
                    target = publishers[1]["jobs"][gate]
                else:
                    target = step_named(publishers[0]["jobs"]["publish"], gate)
                target["if"] = False
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_direct_publication_prerequisites_export_positive_outputs(self):
        for step_id, output in (("pi_dispatch_exists", "eligible"), ("worker_ready", "ready")):
            with self.subTest(step=step_id):
                workflow, inventory, release, publishers = self.fixtures()
                step = step_named(publishers[0]["jobs"]["publish"], step_id)
                original = step["run"]
                self.assertEqual(original.count(f"{output}=true"), 1)
                step["run"] = original.replace(f"{output}=true", f"{output}=false")
                with self.assertRaisesRegex(ValueError, f"must export {output}=true"):
                    check_artifacts(workflow, inventory, release, publishers)

    def assert_refuses_publication(self, fixtures, target, change, diagnostic):
        with patch.dict(target, change), self.assertRaisesRegex(ValueError, diagnostic):
            check_artifacts(*fixtures)

    def test_each_family_rejects_disabled_publication_sources(self):
        fixtures = self.fixtures()
        self.assertEqual(set(check_artifacts(*fixtures)), set(SITES))
        for family in SITES:
            for filename, job_id, job in publication_jobs(fixtures, family):
                for step_id in SOURCE_STEPS.get((filename, job_id), ()):
                    step = step_named(job, step_id)
                    for fault, condition in FALSE_CONDITIONS:
                        with self.subTest(family=family, workflow=filename, job=job_id, step=step_id, fault=fault):
                            self.assert_refuses_publication(fixtures, step, {"if": condition}, rf"\b{step_id}\b")

    def test_each_family_rejects_disabled_publication_jobs_and_their_needs(self):
        fixtures = self.fixtures()
        self.assertEqual(set(check_artifacts(*fixtures)), set(SITES))
        for family in SITES:
            for filename, job_id, job in publication_jobs(fixtures, family):
                for fault, condition in FALSE_CONDITIONS:
                    with self.subTest(family=family, workflow=filename, job=job_id, fault=fault):
                        self.assert_refuses_publication(fixtures, job, {"if": condition}, job_diagnostic(filename, job_id))

    def test_rejects_unknown_and_malformed_publication_conditions(self):
        fixtures = self.fixtures()
        _, _, release, publishers = fixtures
        listener = step_named(publishers[1]["jobs"]["publish"], "source")
        for fault, condition in (
            ("unknown context value", "${{ github.unrecognized_release_gate }}"),
            ("malformed expression", "${{ success( }}"),
        ):
            for label, target in (("source", listener), ("image_source", release["jobs"]["image_source"])):
                with self.subTest(fault=fault, target=label):
                    self.assert_refuses_publication(fixtures, target, {"if": condition}, rf"\b{label}\b")

    def test_rejects_disconnected_publication_outcomes_and_outputs(self):
        fixtures = self.fixtures()
        _, _, release, publishers = fixtures
        listener = step_named(publishers[1]["jobs"]["publish"], "source")
        write_current = "'%s\\n' \"$result\""
        self.assertEqual(listener["run"].count(write_current), 1)
        write_other_key = "'checked=%s\\n' \"${result#current=}\""
        package = step_named(publishers[0]["jobs"]["publish"], "pi_envoy_package")
        self.assertEqual(package["if"].count("steps.source.outcome"), 1)
        for label, target, field, value in (
            ("source", listener, "run", listener["run"].replace(write_current, write_other_key)),
            ("pi_envoy_package", package, "if", package["if"].replace("steps.source.outcome", "steps.unrelated.outcome")),
            ("image_source", release["jobs"]["image_source"]["outputs"], "commit", "${{ steps.source.outputs.revision }}"),
        ):
            with self.subTest(target=label, field=field):
                self.assert_refuses_publication(fixtures, target, {field: value}, rf"\b{label}\b")

    def test_rejects_listener_source_that_succeeds_without_a_current_output(self):
        fixtures = self.fixtures()
        _, _, _, publishers = fixtures
        source = step_named(publishers[1]["jobs"]["publish"], "source")
        self.assert_refuses_publication(fixtures, source, {"run": stop_before_current_output(source["run"])},
                                        r"release-envoy-listener\.yaml:publish:source")

    def test_rejects_disconnected_transitive_publication_needs(self):
        fixtures = self.fixtures()
        _, _, release, _ = fixtures
        for job_id, prerequisite in (
            ("worker_image", "image_source"),
            ("dist_build", "worker_image_test"),
            ("envoy_image_build", "image_source"),
            ("postgres_fixture_build", "image_source"),
        ):
            with self.subTest(job=job_id, missing_need=prerequisite):
                job = release["jobs"][job_id]
                needs = job["needs"].copy()
                needs.remove(prerequisite)
                self.assert_refuses_publication(fixtures, job, {"needs": needs}, rf"\b{job_id}\b")

    def test_rejects_listener_source_after_its_notes_download(self):
        fixtures = self.fixtures()
        _, _, _, publishers = fixtures
        job = publishers[1]["jobs"]["publish"]
        source = step_named(job, "source")
        download = step_named(job, "download_legion_envoy_notes")
        steps = job["steps"].copy()
        self.assertLess(steps.index(source), steps.index(download))
        steps.remove(source)
        steps.insert(steps.index(download) + 1, source)
        self.assert_refuses_publication(fixtures, job, {"steps": steps}, r"\bsource\b")


class ReleaseReservationWiringTest(ReleaseWorkflowTestCase):
    def guard_source(self):
        root = self.work / "guard"
        github = root / ".github"
        scripts = github / "scripts"
        scripts.mkdir(parents=True)
        for name in ("release-plan-publications.sh", "release-plan-envoy-infra.sh", "release-push.sh", "release-create.sh",
                     "release-reserve-plan.sh", "release-version-args.jq", "changelog-families.jq"):
            shutil.copy(SCRIPTS / name, scripts)
        for name in ("go-release-targets.json", "envoy-infra-targets.json", "release-version-args.json"):
            shutil.copy(SCRIPTS.parent / name, github)
        (github / "workflows").mkdir()
        for name in (PLANNING, "release.yaml", *WORKFLOWS_BY_SITE):
            shutil.copy(WORKFLOWS / name, github / "workflows")
        return root, scripts

    def test_each_family_must_reserve_even_when_state_matches(self):
        workflow = WorkflowRun("reserve-clean", self.world("reserve-clean"), workflow_name=PLANNING,
                               workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main")
        clean = workflow.results["reserve_releases"]["outputs"]
        self.assertEqual(len(workflow.ledger("reserve")), len(SITES))
        root, scripts = self.guard_source()
        helper = scripts / "release-reserve-plan.sh"
        source = helper.read_text()
        call = 'reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$tag" < /dev/null)'
        self.assertEqual(source.count(call), 1)
        for family in SITES:
            with self.subTest(family=family):
                helper.write_text(source.replace(call, f'if [ "$family" = {family} ]; then reservation=state=reserved; else {call}; fi'))
                run = WorkflowRun(f"reserve-{family}", self.world(f"reserve-{family}"), workflow_name=PLANNING,
                                  workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main", reserve_helper=helper)
                self.assertEqual(run.results["reserve_releases"]["outputs"], clean)
                missing = ("reserve", FAMILIES[family][0] + FAMILIES[family][1])
                self.assertEqual(run.ledger("reserve"), [call for call in workflow.ledger("reserve") if call != missing])
                with self.assertRaisesRegex(ValueError, f"release family {family} needs one reservation from the plan"):
                    check_checkout(root)

    def test_omitting_both_renderer_and_declared_family_does_not_hide_the_family(self):
        root, scripts = self.guard_source()
        helper = scripts / "release-plan-publications.sh"
        source = helper.read_text()
        loop = "while IFS=$'\\t' read -r family prefix package artifact; do\n"
        self.assertEqual(source.count(loop), 1)
        for omit_list in (False, True):
            with self.subTest(omit_list=omit_list):
                omission = '  if [ "$family" = pi_envoy ]; then\n'
                if omit_list:
                    omission += '''    plans=$(jq -c --arg family "$family" '.families -= [$family]' <<< "$plans")\n'''
                omission += '    continue\n  fi\n'
                helper.write_text(source.replace(loop, loop + omission))
                with self.assertRaisesRegex(ValueError, "release family pi_envoy is missing from the rendered publication plan"):
                    check_checkout(root)


class ReleasePlannedNotesTest(ReleaseWorkflowTestCase):
    def prepare(self, name, *, notes_by_family=None, unnoted=()):
        return WorkflowRun(name, self.world(name), workflow_name=PLANNING,
                           workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main",
                           notes=notes_by_family, unnoted=unnoted)

    def publish(self, run, family, arm, plant, *, expected_digest=None, transform=None):
        index, job_id, publisher, prep = SITES[family]
        document = load_workflow(WORKFLOWS_BY_SITE[index])
        job = document["jobs"][job_id]
        scoped = f"{family}-{arm}"
        output = run.results["reserve_releases"]["outputs"]["plan"]
        plan = json.loads(output)
        row = plan[family]
        if expected_digest is not None:
            row["notes_sha256"] = expected_digest
            output = json.dumps(plan)
        artifact = row["notes_artifact"]
        tag = row["tag"]
        inputs = {"builds": json.dumps({"plan_and_reserve": {"outputs": {"plan": output}},
                                        "legion_build": {"result": "success"}}),
                  "version": row["version"], "infra_version": row["version"], "release_plan": json.dumps(row)}
        dependencies = job.get("needs", [])
        results = {key: {"result": "success", "outputs": {}} for key in ([dependencies] if isinstance(dependencies, str) else dependencies)}
        ctx = run.context(scoped, document, job, results, inputs)
        ctx["workflow_file"] = WORKFLOWS_BY_SITE[index]
        ctx["env"].update(LEGION_STATE="reserved", WORKER_IMAGE=WORKER_IMAGE, WORKER_DIGEST=IMAGE_DIGEST, AWS_VERSION=PROVIDER_VERSION)
        ctx["steps"].update({key: {"outcome": "success", "outputs": {"current": "true", "eligible": "true",
                                                                     family: "true", "claude": "true"}}
                             for key in ("source", "worker", "legion_source", "legion_attest", "pi_envoy_package", "pi_legion_package",
                                         "pi_dispatch_package", "claude_package", "codex_package", "pi_envoy_npm", "pi_legion_npm",
                                         "pi_dispatch_npm", "pi_dispatch_exists", "claude", "codex", "legion_notes", "listener_notes",
                                         "pi_legion_notes", "pi_dispatch_notes", "claude_notes")})
        temporary = run.root / scoped / "temp"
        repo = run.root / "publisher-checkout"
        temporary.mkdir(parents=True)
        if not repo.exists():
            shutil.copytree(run.world.seed / "repo", repo)
            run.world.fixtures.checkout(repo, run.world.origin, run.sha)
        if transform is not None:
            publisher_file = repo / ".github/scripts/real-release/release-create.sh"
            publisher_file.write_text(transform(publisher_file.read_text()))
        if family in ("legion", "legion_envoy", "envoy_infra"):
            assets = repo / ("infra-assets" if family == "envoy_infra" else "assets")
            assets.mkdir(exist_ok=True)
            (assets / "build.tar.gz").write_text("fixture archive")
            if family == "legion_envoy":
                (assets / "dispatch-grant.json").write_text("{}")
        else:
            package = temporary / "packages" / (family.replace("_", "-") + "-tarball")
            package.mkdir(parents=True)
            (package / "fixture.tgz").write_text("fixture archive")
        run.plant[artifact] = plant
        base = run.base | {"FIXTURE_REAL_NOTES": "true"}
        for name in [f"download_{family}_notes", *([prep] if prep else []), publisher]:
            step = step_named(job, name)
            self.assertTrue(run.met(step, ctx, True), (name, ctx))
            done, outputs = run.run_step(scoped, job_id, name, step, job, ctx, "publisher", repo, temporary, base)
            ctx["steps"][name] = {"outcome": "success" if done else "failure", "outputs": outputs}
            if name != publisher:
                self.assertTrue(done, run.ledger("failure"))
        return done, tag

    def test_listener_source_skip_leaves_a_reserved_plan_without_a_release(self):
        family = "legion_envoy"
        filename = "release-envoy-listener.yaml"
        job = "envoy_publish/publish"
        tag = "legion-envoy-v22.3.4"
        notes = b"## Listener fixture\n\nThese bytes must reach the release.\n\n\n"
        steps = ("source", "listener_notes", "download_legion_envoy_notes", "listener_checksums",
                 "listener_release", "listener_latest", "listener_pin")
        for arm, condition in (*FALSE_CONDITIONS, ("missing-output", None), ("clean", None)):
            with self.subTest(arm=arm):
                listener = copy.deepcopy(load_workflow(filename))
                source = step_named(listener["jobs"]["publish"], "source")
                if condition is not None:
                    source["if"] = condition
                if arm == "missing-output":
                    source["run"] = stop_before_current_output(source["run"])
                with patch("release_workflows_test.load_workflow", side_effect=lambda name: (
                    listener if name == filename else load_workflow(name)
                )):
                    run = WorkflowRun(arm, self.world(arm), skipped=set(FAMILIES) - {family},
                                      notes={family: notes}, real_notes_jobs=(job,),
                                      on_before_job={job: lambda run: run.base.update(FIXTURE_LISTENER_LATEST="missing")})

                _, inputs = run.saved_calls["envoy_publish"]
                row = json.loads(inputs["release_plan"])
                self.assertEqual((row["state"], row["tag"], row["notes"], row["notes_sha256"]),
                                 ("reserved", tag, "true", hashlib.sha256(notes).hexdigest()))
                self.assertEqual(run.ledger("reserve"), [("reserve", tag)])
                self.assertEqual(run.artifacts["envoy-release-notes"], {"release-notes.md": notes})
                self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "success")
                self.assertEqual(run.job_results[job]["result"], "success", run.ledger("failure"))
                outcomes = {name: run.step_results[job][name]["outcome"] for name in steps}
                creates = run.ledger("gh-release-create-attempt", "gh-release-create")
                downloaded = run.root / "envoy_publish__publish/temp/notes/legion_envoy/release-notes.md"
                receipt = run.root / f"events.{tag}.md"
                if arm == "clean":
                    self.assertEqual(outcomes, dict.fromkeys(steps, "success"))
                    self.assertEqual(creates, [("gh-release-create-attempt", tag), ("gh-release-create", tag)])
                    self.assertEqual(downloaded.read_bytes(), notes)
                    self.assertEqual(receipt.read_bytes(), notes)
                    self.assertTrue((run.world.releases / tag).is_file())
                else:
                    expected = dict.fromkeys(steps, "skipped")
                    if arm == "missing-output":
                        expected["source"] = "success"
                        self.assertNotIn("current", run.step_results[job]["source"]["outputs"])
                    self.assertEqual(outcomes, expected)
                    self.assertEqual(creates, [])
                    self.assertFalse(downloaded.exists())
                    self.assertFalse(receipt.exists())
                    self.assertFalse((run.world.releases / tag).exists())
                    self.assertEqual(run.ledger("pin-attempt", "pin"), [])

    def test_planned_bytes_and_tag_at_each_publication_boundary(self):
        bodies = {family: f"# {family}\n\nSecond line".encode() + ending
                  for family, ending in zip(SITES, (b"", b"\n\n\n", b"\n", b"\n", b"\n", b"\n", b"\n\n"), strict=True)}
        run = self.prepare("notes", notes_by_family=bodies)
        plan = json.loads(run.results["reserve_releases"]["outputs"]["plan"])
        for family, planned in bodies.items():
            artifact = plan[family]["notes_artifact"]
            self.assertEqual(run.artifacts[artifact]["release-notes.md"], planned)
            self.assertEqual(plan[family]["notes_sha256"], hashlib.sha256(planned).hexdigest())
            other = next(data for name, data in bodies.items() if name != family)
            for arm, replacement, message in (
                ("empty", b"", f"Planned release notes for {family} are empty."),
                ("foreign", other, f"Release notes SHA-256 mismatch for {family}"),
                ("edited", planned + b"post-plan edit\n", f"Release notes SHA-256 mismatch for {family}"),
                ("missing", None, f"Reading release notes for {family} failed."),
            ):
                with self.subTest(family=family, arm=arm):
                    result, tag = self.publish(run, family, arm, lambda _: {} if replacement is None else {"release-notes.md": replacement})
                    self.assertFalse(result)
                    self.assertIn(message, run.ledger("failure")[-1][-1])
                    self.assertNotIn(("gh-release-create-attempt", tag), run.ledger("gh-release-create-attempt"))
            with self.subTest(family=family, arm="matching empty digest"):
                result, tag = self.publish(run, family, "empty-digest", lambda _: {"release-notes.md": b""},
                                           expected_digest=hashlib.sha256(b"").hexdigest())
                self.assertFalse(result)
                self.assertIn(f"Planned release notes for {family} are empty.", run.ledger("failure")[-1][-1])
                self.assertNotIn(("gh-release-create-attempt", tag), run.ledger("gh-release-create-attempt"))
            done, tag = self.publish(run, family, "clean", dict)
            self.assertTrue(done, run.ledger("failure"))
            self.assertEqual(tag, FAMILIES[family][0] + FAMILIES[family][1])
            self.assertEqual(run.ledger("gh-release-create-attempt").count(("gh-release-create-attempt", tag)), 1)
            self.assertEqual(run.ledger("gh-release-create").count(("gh-release-create", tag)), 1)
            self.assert_clean_notes(run, family, tag, planned)
        self.assertEqual(len(run.ledger("gh-release-create-attempt")), len(SITES))

    def test_assembly_command_substitution_loses_bytes_and_fails_the_exact_output_check(self):
        family = "legion"
        planned = b"No terminal newline in this contribution."
        run = self.prepare("assembly-control", notes_by_family={family: planned})
        assembly = 'cat -- "${before[@]}" "$notes" "${after[@]}" > "$work/final-notes.md"'

        def strip_trailing_newlines(text):
            self.assertEqual(text.count(assembly), 1)
            return text.replace(assembly, '''printf '%s' "$(cat -- "${before[@]}" "$notes" "${after[@]}")" > "$work/final-notes.md"''')

        done, tag = self.publish(run, family, "assembly-control", dict, transform=strip_trailing_newlines)
        self.assertTrue(done, run.ledger("failure"))
        [attempt] = run.ledger("gh-release-create-attempt")
        self.assertEqual(attempt, ("gh-release-create-attempt", tag))
        with self.assertRaises(AssertionError):
            self.assert_clean_notes(run, family, tag, planned)

    def test_deliberately_empty_notes_publish_in_all_families(self):
        run = self.prepare("empty-plans", unnoted=set(SITES))
        plan = json.loads(run.results["reserve_releases"]["outputs"]["plan"])
        for family in SITES:
            with self.subTest(family=family):
                row = plan[family]
                self.assertEqual(row["notes"], "false")
                self.assertEqual(run.artifacts[row["notes_artifact"]]["release-notes.md"], b"")
                self.assertEqual(row["notes_sha256"], hashlib.sha256(b"").hexdigest())
                done, tag = self.publish(run, family, "unnoted", dict)
                self.assertTrue(done, run.ledger("failure"))
                self.assert_clean_notes(run, family, tag, b"")
        self.assertEqual(len(run.ledger("gh-release-create-attempt")), len(SITES))

    def test_real_infrastructure_leaf_materializes_empty_notes_for_tracked_change(self):
        world = self.world("infra-without-fragments")
        repo = self.work / "infra-checkout"
        shutil.copytree(world.seed / "repo", repo)
        world.fixtures.checkout(repo, world.origin, world.source_sha)
        scripts = repo / ".github/scripts"
        for name in ("release-plan.sh", "release-bump.sh", "release-push.sh"):
            shutil.copy(SCRIPTS / name, scripts / name)
        registry = {"envoy_infra": load_version_args()["envoy_infra"]}
        (repo / ".github/release-version-args.json").write_text(json.dumps(registry))
        env = {
            "PATH": f"{world.seed / 'bin'}:{os.environ['PATH']}", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
            "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main",
            "GITHUB_REPOSITORY": "example/project", "GITHUB_WORKSPACE": str(repo),
            "GITHUB_WORKFLOW_REF": "example/project/.github/workflows/release.yaml@refs/heads/main",
        }

        def planned(arm):
            temporary = self.work / arm
            temporary.mkdir()
            result = subprocess.run([scripts / "release-plan-publications.sh"], cwd=repo, check=True, capture_output=True,
                                    env=env | {"RUNNER_TEMP": str(temporary), "GITHUB_OUTPUT": str(temporary / "output")})
            self.assertIn(b"A version is cut from commits to:", result.stderr)
            record = dict(line.split("=", 1) for line in (temporary / "output").read_text().splitlines())
            return json.loads(record["plan"])["envoy_infra"], temporary / "release-notes/envoy_infra/release-notes.md"

        before, missing = planned("no-dependency-change")
        self.assertEqual((before["skip"], before["notes"], before["tag"]), ("true", "false", ""))
        self.assertFalse(missing.exists())
        changed = "scripts/go-third-party-notices.sh"
        dependency = repo / changed
        dependency.parent.mkdir(exist_ok=True)
        dependency.write_text("fixture dependency\n")
        subprocess.run(["git", "read-tree", "HEAD"], cwd=repo, env=env, check=True)
        subprocess.run(["git", "add", "--", changed], cwd=repo, env=env, check=True)
        subprocess.run(["git", "commit", "-qm", "fix: update a build input"], cwd=repo, env=env, check=True)
        paths = subprocess.check_output(["git", "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"], cwd=repo, env=env)
        self.assertEqual(paths.decode().splitlines(), [changed])
        after, staged = planned("tracked-dependency-change")
        self.assertEqual((after["skip"], after["notes"], after["tag"]), ("false", "false", "envoy-infra-v0.0.1"))
        self.assertEqual(staged.read_bytes(), b"")
        self.assertEqual(after["notes_sha256"], hashlib.sha256(b"").hexdigest())

    def assert_clean_notes(self, run, family, tag, planned):
        if family == "envoy_infra":
            self.assert_infra_notes(run, planned)
        else:
            footer = f"\n## Worker image\n\n`{WORKER_IMAGE}@{IMAGE_DIGEST}`\n".encode() if family == "legion" else b""
            self.assertEqual((run.root / f"events.{tag}.md").read_bytes(), planned + footer)
