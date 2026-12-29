import json
import re
import subprocess
import sys
from pathlib import Path

from changelog_publication_probe import run_helpers
from workflow_conditions import OPEN, condition_text


WORKFLOW_DIRECTORY = Path(".github/workflows")
PLAN_WORKFLOW = "dispatch-grant-backfill.yaml"
PUBLISHER_WORKFLOWS = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
PUSH_MAIN = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
CALLER_SUCCESS = "always() && !cancelled() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success'"
INFRA_READY = "needs.plan_and_reserve.outputs.envoy_infra_state == 'reserved' && needs.infra_build.result == 'success'"
MAIN_PLAN = "fromJSON(needs.plan_and_reserve.outputs.plan)"
WORKER_PLAN = "fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan)"
REUSABLE_PLAN = "fromJSON(inputs.release_plan)"
CURRENT_SOURCE = "steps.source.outcome == 'success' && steps.source.outputs.current == 'true'"
NOTE_SCANS = {"legion": "legion_notes", "legion_envoy": "listener_notes", "pi_legion": "pi_legion_notes",
              "pi_dispatch": "pi_dispatch_notes", "claude_envoy": "claude_notes"}
NOTE_SECTIONS = {
    "legion": ("legion_release_files", {"AFTER": "legion-release-after.md"}),
    "legion_envoy": ("listener_checksums", {}),
    "envoy_infra": ("infra_release_files", {"BEFORE": "envoy-infra-release-before.md", "AFTER": "envoy-infra-release-after.md"}),
}
PUBLISHERS = {
    "legion": (3, "legion_release", '--append-notes "$RELEASE_NOTES_AFTER" assets/*'),
    "legion_envoy": (1, "listener_release", "assets/*"),
    "pi_envoy": (0, "pi_envoy_release", '"$RUNNER_TEMP"/packages/pi-envoy-tarball/*.tgz'),
    "pi_legion": (0, "pi_legion_release", '"$RUNNER_TEMP"/packages/pi-legion-tarball/*.tgz'),
    "pi_dispatch": (0, "pi_dispatch_release", '"$RUNNER_TEMP"/packages/pi-dispatch-tarball/*.tgz'),
    "claude_envoy": (0, "claude_release", '"$RUNNER_TEMP"/packages/claude-envoy-tarball/*.tgz'),
    "envoy_infra": (2, "infra_release", '--prepend-notes "$RELEASE_NOTES_BEFORE" --append-notes "$RELEASE_NOTES_AFTER" infra-assets/*'),
}


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def workflow_call(workflow):
    return workflow.get("on", workflow.get(True, {}))["workflow_call"]


def changelog_inventory(registry):
    return {family: entry["changelog"] for family, entry in registry.items() if "changelog" in entry}


def publication_inventory(registry):
    inventory = {
        family: {**(entry.get("changelog") or entry["publication"]), "notes_artifact": entry.get("notes_artifact")}
        for family, entry in registry.items()
        if "changelog" in entry or "publication" in entry
    }
    require("envoy_infra" not in changelog_inventory(registry), "envoy_infra must be publication only")
    return inventory


def binding_text(value):
    # GitHub only evaluates an unwrapped expression in an if condition.
    return condition_text(value) if isinstance(value, str) and value.startswith(OPEN) else ""


def when(item, expected, detail):
    require(condition_text(item.get("if")) == expected and "continue-on-error" not in item, detail)


def needs(item, expected, detail):
    uses = item.get("needs")
    dependencies = [uses] if isinstance(uses, str) else uses or []
    require(len(dependencies) == len(expected) and set(dependencies) == set(expected), detail)


def by_id(job, step_id, detail):
    found = [step for step in job.get("steps", []) if step.get("id") == step_id]
    require(len(found) == 1, detail)
    return found[0]


def uses(step, action):
    return step.get("uses", "").startswith(action + "@")


def shell_words(command):
    command = command.strip().replace("\\\n", "")
    return [] if "\n" in command else re.split(r"[ \t]+", command)


def check_planning(workflow, inventory):
    plan, reserve = (workflow["jobs"][stage] for stage in ("plan_releases", "reserve_releases"))
    when(plan, PUSH_MAIN, "release planning job must run on a push to main")
    when(reserve, "always() && !cancelled() && needs.plan_releases.result == 'success'",
         "release reservation job must run after successful planning")
    needs(reserve, ["plan_releases"], "release reservation job must depend on planning")
    steps = {}
    for job, stage, helper in ((plan, "plan", "plan-publications"), (reserve, "reserve", "reserve-plan")):
        step = by_id(job, stage, f"release job needs one {stage} helper step")
        require("if" not in step and "continue-on-error" not in step,
                f"release {stage} helper step must be unconditional in its job")
        require(shell_words(step.get("run", "")) == [f'"$GITHUB_WORKSPACE/.github/scripts/release-{helper}.sh"'],
                f"release {stage} step must run its checkout helper as its only command")
        steps[stage] = step
    require(binding_text(steps["reserve"].get("env", {}).get("PLAN")) == "needs.plan_releases.outputs.plan",
            "release reservation helper must consume the actual planner output")
    exported = {key: field["value"] for key, field in workflow_call(workflow)["outputs"].items()}
    for stage, outputs, suffix, source in (
        ("plan notes", plan["outputs"], "_notes", "steps.plan.outputs"),
        ("reserve state", reserve["outputs"], "_state", "steps.reserve.outputs"),
        ("reusable workflow state", exported, "_state", "jobs.reserve_releases.outputs"),
    ):
        declared = {key.removesuffix(suffix) for key in outputs if key.endswith(suffix)}
        for family in sorted(inventory.keys() - declared):
            raise ValueError(f"release family {family} for {inventory[family]['package']} is missing {stage} family coverage")
        extra = declared - inventory.keys()
        require(not extra, f"{', '.join(sorted(extra))} has no changelog inventory entry for {stage} family coverage")
        for family in inventory:
            output = family + suffix
            require(binding_text(outputs[output]) == f"{source}.{output}",
                    f"release family {family} has a disconnected {stage} output")
        require(binding_text(outputs.get("plan")) == f"{source}.plan", f"{stage} must export the publication plan")
        if suffix == "_state":
            require(binding_text(outputs.get("worker_any_reserved")) == f"{source}.worker_any_reserved",
                    f"{stage} must export worker reservation readiness")
    return plan, steps["plan"]


def check_callers(release, publishers):
    jobs = release["jobs"]
    plan = jobs["plan_and_reserve"]
    when(plan, PUSH_MAIN, "release caller must plan and reserve on a push to main")
    require(plan.get("uses") == "./.github/workflows/" + PLAN_WORKFLOW,
            "release caller must use the retained planning and reservation workflow")
    for job_name, workflow, dependencies, active, forwarding in (
        ("publish", PUBLISHER_WORKFLOWS[0],
         ["legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build", "worker_image", "dist_build"],
         "(needs.plan_and_reserve.outputs.worker_any_reserved == 'true' || needs.worker_image.result == 'success')",
         {"builds": "toJSON(needs)"}),
        ("envoy_publish", PUBLISHER_WORKFLOWS[1],
         ["envoy_image_build", "merge_window_docker", "intake_receiver_docker", "envoy_archive_build"],
         "needs.envoy_image_build.result == 'success' && needs.merge_window_docker.result == 'success' && "
         "needs.intake_receiver_docker.result == 'success' && (needs.plan_and_reserve.outputs.legion_envoy_state == 'skipped' || "
         "(needs.plan_and_reserve.outputs.legion_envoy_state == 'reserved' && needs.envoy_archive_build.result == 'success'))",
         {"version": MAIN_PLAN + ".legion_envoy.version", "release_plan": f"toJSON({MAIN_PLAN}.legion_envoy)"}),
        ("infra_publish", PUBLISHER_WORKFLOWS[2], ["infra_build", "nats_hub_build", "postgres_fixture_build"],
         f"(needs.nats_hub_build.result == 'success' || needs.postgres_fixture_build.result == 'success' || ({INFRA_READY}))",
         {"infra_version": f"{INFRA_READY} && {MAIN_PLAN}.envoy_infra.version || ''",
          "release_plan": f"{INFRA_READY} && toJSON({MAIN_PLAN}.envoy_infra) || '{{}}'"}),
    ):
        job = jobs[job_name]
        detail = f"release caller {job_name}"
        when(job, f"{CALLER_SUCCESS} && {active}", f"{detail} has the wrong publication condition")
        needs(job, ["plan_and_reserve", *dependencies], f"{detail} has disconnected build or plan dependencies")
        require(job.get("uses") == "./.github/workflows/" + workflow, f"{detail} has the wrong reusable workflow")
        for key, expression in forwarding.items():
            require(binding_text(job["with"].get(key)) == expression, f"{detail} has a disconnected {key} input")
    for workflow in publishers[1:]:
        definition = workflow_call(workflow)["inputs"].get("release_plan", {})
        require(definition.get("type") == "string" and definition.get("default") == "{}" and not definition.get("required"),
                "reusable publisher needs an inactive release_plan object")
    jobs = [workflow["jobs"]["publish"] for workflow in publishers]
    require("if" not in jobs[0] and "continue-on-error" not in jobs[0], "worker publishing job must remain enabled")
    readiness = by_id(jobs[0], "worker_ready", "worker publishing job needs its readiness check")
    when(
        readiness,
        f"!cancelled() && steps.validated.outcome == 'success' && {CURRENT_SOURCE} && "
        "steps.source.outputs.pi_envoy == 'true' && steps.source.outputs.pi_legion == 'true' && "
        "steps.source.outputs.claude == 'true' && fromJSON(inputs.builds).worker_image.result == 'success' && "
        f"{WORKER_PLAN}.legion_embed_ready && (env.LEGION_STATE == 'reserved' || env.LEGION_STATE == 'skipped') && "
        "(env.PI_ENVOY_STATE == 'skipped' || (env.PI_ENVOY_STATE == 'reserved' && steps.pi_envoy_release.outcome == 'success')) && "
        "(env.PI_LEGION_STATE == 'skipped' || (env.PI_LEGION_STATE == 'reserved' && steps.pi_legion_release.outcome == 'success')) && "
        "(env.CLAUDE_STATE == 'skipped' || (env.CLAUDE_STATE == 'reserved' && steps.claude_names.outcome == 'success'))",
        "Worker readiness must follow successful builds, source checks and eligible plugin publication",
    )
    require(shell_words(readiness.get("run", "")) == ["echo", "'ready=true'", ">>", '"$GITHUB_OUTPUT"'],
            "Worker readiness must export ready=true")
    require(binding_text(jobs[0].get("outputs", {}).get("worker")) == "steps.worker_ready.outputs.ready",
            "Worker publishing job must export the readiness result")
    indexes = publishers[1]["jobs"]["publish_indexes"]
    when(indexes, "github.event_name == 'push'", "Listener commit-index job must run on a push")
    index = by_id(indexes, "listener", "Listener commit-index job needs its Listener index")
    when(index, f"inputs.version == '' || ({CURRENT_SOURCE})",
         "Listener commit-index publication must allow an inactive version and check an active source")
    require(binding_text(indexes.get("outputs", {}).get("digest")) == "steps.listener.outputs.digest",
            "Listener commit-index job must export the Listener index digest")
    when(jobs[1], "always() && !cancelled() && github.event_name == 'push' && inputs.version != '' && "
         "needs.publish_indexes.result == 'success' && needs.publish_indexes.outputs.digest != ''",
         "Listener release job must follow successful commit indexes and an active release")
    needs(jobs[1], ["publish_indexes"], "Listener release job must depend on its commit indexes")
    when(jobs[2], "inputs.nats_digest != '' || inputs.infra_version != '' || inputs.provider_identity != ''",
         "infrastructure release job has the wrong activation condition")
    legion = publishers[0]["jobs"]["publish_worker"]
    when(legion, "!cancelled() && needs.publish.outputs.worker == 'true'",
         "Legion publishing job must follow the Worker and plugin readiness check")
    needs(legion, ["publish"], "Legion publishing job must depend on Worker and plugin readiness")
    jobs.append(legion)
    return jobs


def outcome(step_id):
    return f"steps.{step_id}.outcome == 'success'"


def check_publisher_conditions(job, family, row, download, publish):
    detail = f"release family {family}"
    downloaded = outcome(download["id"])
    scan_id = NOTE_SCANS.get(family)
    scan_ok = f"({row}.notes == 'false' || {outcome(scan_id)})" if scan_id is not None else None
    preparation = None
    if family == "legion_envoy":
        download_condition = f"inputs.version != '' && {CURRENT_SOURCE}"
        preparation = f"{download_condition} && {downloaded}"
        inputs = [preparation, outcome("listener_checksums")]
        next_condition = f"{download_condition} && {outcome('listener_release')}"
        for step_id in ("listener_latest", "listener_pin"):
            step = by_id(job, step_id, f"{detail} needs its {step_id} step")
            when(step, next_condition, f"{detail} {step_id} must require successful publication")
            require(job["steps"].index(step) > job["steps"].index(publish),
                    f"{detail} {step_id} must follow publication")
        pin = by_id(job, "listener_pin", f"{detail} needs its comparison pin")
        require(binding_text(pin["env"].get("RELEASE_TAG")) == row + ".tag" and
                shell_words(pin.get("run", "")) == shell_words('"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$RELEASE_TAG"'),
                f"{detail} must advance the comparison pin at the planned tag")
    elif family == "envoy_infra":
        download_condition = f"inputs.infra_version != '' && {CURRENT_SOURCE}"
        preparation = f"{download_condition} && {downloaded}"
        inputs = [preparation, outcome("infra_release_files")]
    elif family == "legion":
        download_condition = ("!cancelled() && steps.worker.outcome == 'success' && "
                              "fromJSON(inputs.builds).legion_build.result == 'success' && env.LEGION_STATE == 'reserved'")
        checks = [f"!cancelled() && {CURRENT_SOURCE}", outcome("legion_attest"), "steps.legion_source.outputs.current == 'true'"]
        preparation = " && ".join(checks)
        inputs = [*checks, downloaded, outcome("legion_release_files")]
    else:
        source = "claude" if family == "claude_envoy" else family
        eligible = f"!cancelled() && {outcome('source')} && steps.source.outputs.{source} == 'true'"
        if family == "claude_envoy":
            download_condition = f"!cancelled() && ({outcome('claude_package')} || {outcome('codex_package')})"
            inputs = [eligible, downloaded, outcome("claude"), outcome("codex")]
        else:
            download_condition = f"!cancelled() && {outcome(family + '_package')}"
            inputs = [eligible, downloaded, outcome(family + "_npm")]
        if family == "pi_dispatch":
            lookup = by_id(job, "pi_dispatch_exists", f"{detail} needs its npm package lookup")
            when(lookup,
                 " && ".join([eligible, outcome("npm"), outcome("pi_dispatch_names"), downloaded, scan_ok]),
                 "Pi Dispatch package lookup must follow the source, package and notes checks")
            expected_lookup = r'''exists=$("$GITHUB_WORKSPACE/.github/scripts/release-npm-package-exists.sh" @sjawhar/pi-dispatch)
if [ "$exists" = true ]; then
  printf 'eligible=true\n' >> "$GITHUB_OUTPUT"
else
  echo "::notice::@sjawhar/pi-dispatch is not on npm: its first version is published by hand, so this release publishes nothing (it planned $PI_DISPATCH)"
fi'''
            require(lookup.get("run", "").strip() == expected_lookup,
                    "Pi Dispatch package lookup must export eligible=true only for a package on npm")
            exists = [outcome("pi_dispatch_exists"), "steps.pi_dispatch_exists.outputs.eligible == 'true'"]
            npm = by_id(job, "pi_dispatch_npm", f"{detail} needs the eligible npm publish step")
            position = job["steps"].index
            require(position(download) < position(lookup) < position(npm) < position(publish),
                    f"{detail} must download its notes and look up the package before publishing")
            when(npm, " && ".join([eligible, *exists]), f"{detail} npm write requires a successful package lookup")
            inputs.extend(exists)
    when(download, download_condition, f"{detail} has the wrong notes download condition")
    if scan_id is not None:
        scan = by_id(job, scan_id, f"{detail} needs its deployment private-name check")
        scan_start = download_condition if family == "legion_envoy" else f"!cancelled() && {downloaded}"
        when(scan, f"{scan_start} && {row}.notes == 'true'", f"{detail} has the wrong deployment private-name condition")
        require(scan.get("uses") == "./.github/actions/private-names-release-notes" and
                binding_text(scan["with"].get("artifact")) == row + ".notes_artifact" and
                binding_text(scan["with"].get("private-name-terms")) == "secrets.PRIVATE_NAME_TERMS" and
                job["steps"].index(scan) < job["steps"].index(publish),
                f"{detail} must scan its planned artifact before publication")
        inputs.append(scan_ok)
    when(publish, " && ".join(inputs), f"{detail} has the wrong publisher condition")
    if preparation is not None:
        prep_id, sections = NOTE_SECTIONS[family]
        prep = by_id(job, prep_id, f"{detail} needs its release file preparation step")
        when(prep, preparation, f"{detail} has the wrong release file preparation condition")
        require(job["steps"].index(prep) < job["steps"].index(publish),
                f"{detail} must prepare its release files before publication")
        for direction, file in sections.items():
            field = "RELEASE_NOTES_" + direction
            expected = "${{ runner.temp }}/" + file
            require(prep.get("env", {}).get(field) == expected and publish.get("env", {}).get(field) == expected,
                    f"{detail} publisher must use its own generated notes section")


def check_artifacts(workflow, inventory, release, publishers):
    plan, plan_step = check_planning(workflow, inventory)
    jobs = check_callers(release, publishers)
    extras = inventory.keys() - PUBLISHERS.keys()
    require(not extras, f"{', '.join(sorted(extras))} has no release publisher for its changelog inventory entry")
    for family in PUBLISHERS.keys() - inventory.keys():
        raise ValueError(f"release family {family} has no changelog inventory entry")
    artifacts = {}
    used_uploads, used_downloads, used_publishers = set(), set(), set()
    for family, entry in inventory.items():
        detail = f"release family {family}"
        row = f"fromJSON(steps.plan.outputs.plan).{family}"
        upload_path = "${{ runner.temp }}/release-notes/" + family + "/release-notes.md"
        uploads = [step for step in plan["steps"] if uses(step, "actions/upload-artifact") and
                   (step.get("with", {}).get("path") == upload_path or
                    binding_text(step.get("with", {}).get("name")) == row + ".notes_artifact")]
        require(len(uploads) == 1, f"{detail} needs one notes upload from the plan")
        [upload] = uploads
        used_uploads.add(id(upload))
        require(plan["steps"].index(plan_step) < plan["steps"].index(upload) and upload["with"].get("path") == upload_path and
                binding_text(upload["with"].get("name")) == row + ".notes_artifact" and upload["with"].get("if-no-files-found") == "error",
                f"{detail} needs one notes upload from the plan")
        when(upload, row + f".skip == 'false' && {row}.superseded == 'false'", f"{detail} has the wrong notes upload condition")
        publisher_index, step_id, assets = PUBLISHERS[family]
        job = jobs[publisher_index]
        steps = job["steps"]
        download = by_id(job, f"download_{family}_notes", f"{detail} needs one notes download from the plan")
        download_path = "${{ runner.temp }}/notes/" + family
        row = f"{WORKER_PLAN}.{family}" if publisher_index in (0, 3) else REUSABLE_PLAN
        require(uses(download, "actions/download-artifact") and binding_text(download["with"].get("name")) == row + ".notes_artifact" and
                download["with"].get("path") == download_path,
                f"{detail} needs one notes download from the plan")
        used_downloads.add(id(download))
        publish = by_id(job, step_id, f"{detail} needs one planned release publisher")
        used_publishers.add(id(publish))
        command = shell_words(publish.get("run", ""))
        env = publish.get("env", {})
        require(len(command) >= 7 and command[5] == '"$RELEASE_TAG"' and
                binding_text(env.get("RELEASE_TAG")) == row + ".tag", f"{detail} publisher must pass the planned tag")
        require(command[6] == '"$RELEASE_NOTES_FILE"' and env.get("RELEASE_NOTES_FILE") == download_path + "/release-notes.md",
                f"{detail} publisher must pass the downloaded notes file")
        expected = '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --notes-digest "$RELEASE_NOTES_FAMILY" '
        expected += '"$RELEASE_NOTES_SHA256" "$RELEASE_NOTES_PRESENT" "$RELEASE_TAG" "$RELEASE_NOTES_FILE" ' + assets
        require(command == shell_words(expected), f"{detail} publisher has an unexpected command or release asset argument")
        for key, field in (("FAMILY", "family"), ("SHA256", "notes_sha256"), ("PRESENT", "notes")):
            require(binding_text(env.get(f"RELEASE_NOTES_{key}")) == row + "." + field,
                    f"{detail} publisher must consume the planned {field}")
        require(steps.index(download) < steps.index(publish), f"{detail} must download before publication")
        check_publisher_conditions(job, family, row, download, publish)
        artifacts[family] = entry["notes_artifact"]
    require(all(id(step) in used_uploads for step in plan["steps"] if uses(step, "actions/upload-artifact")),
            "release planning has an upload for an unknown or duplicate release family")
    for job in jobs:
        for step in job["steps"]:
            options = step.get("with", {})
            if uses(step, "actions/download-artifact") and (
                options.get("path", "").startswith("${{ runner.temp }}/notes/") or
                ".notes_artifact" in options.get("name", "")
            ):
                require(id(step) in used_downloads, "release publishing has an unknown or duplicate notes download")
            command = step.get("run", "")
            if "release-create.sh" in command and "--notes-digest" in command:
                require(id(step) in used_publishers, "release publishing has an unknown or duplicate automatic publisher")
    return artifacts


def load_workflows(*paths):
    result = subprocess.run(["yq", "eval-all", "-o=json", ". as $workflow ireduce ([]; . + [$workflow])", *paths],
                            check=True, stdout=subprocess.PIPE, text=True)
    return json.loads(result.stdout)


def check_checkout(root):
    workflow_directory = root / WORKFLOW_DIRECTORY
    inventory = publication_inventory(json.loads((root / ".github/release-version-args.json").read_text()))
    plan, release, *publishers = load_workflows(
        *(workflow_directory / name for name in (PLAN_WORKFLOW, "release.yaml", *PUBLISHER_WORKFLOWS)))
    check_artifacts(plan, inventory, release, publishers)
    publisher = root / ".github/scripts/release-create.sh"
    for family, entry in inventory.items():
        prefix = entry["prefix"]
        result = subprocess.run(["bash", publisher, "--classify-automatic-tag", prefix + "0.0.0"],
                                capture_output=True, text=True)
        require(result.returncode == 0 and result.stdout == f"{family}\t{prefix}\n",
                f"release family {family} for {entry['package']} has prefix {prefix!r}, "
                "which does not match the publisher's tag prefix for that family")
    run_helpers(root, inventory, require)


if __name__ == "__main__":
    try:
        check_checkout(Path(sys.argv[1]))
    except subprocess.CalledProcessError as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: release probe failed: {error.stderr or error}")
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: {error}")
