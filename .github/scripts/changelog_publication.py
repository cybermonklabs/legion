import json
import re
import subprocess
import sys
from pathlib import Path

from changelog_publication_probe import run_helpers
from workflow_conditions import OPEN, ConditionError, condition_text


WORKFLOW_DIRECTORY = Path(".github/workflows")
PLAN_WORKFLOW = "dispatch-grant-backfill.yaml"
RELEASE_WORKFLOW = "release.yaml"
PUBLISHER_WORKFLOWS = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
PUSH_MAIN = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
CALLER_SUCCESS = "always() && !cancelled() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success'"
INFRA_READY = "needs.plan_and_reserve.outputs.envoy_infra_state == 'reserved' && needs.infra_build.result == 'success'"
MAIN_PLAN = "fromJSON(needs.plan_and_reserve.outputs.plan)"
WORKER_PLAN = "fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan)"
REUSABLE_PLAN = "fromJSON(inputs.release_plan)"
WORKER_WORKFLOW, LISTENER_WORKFLOW, INFRA_WORKFLOW = PUBLISHER_WORKFLOWS
WORKER_PLAN_OUTPUT = "fromJSON(inputs.builds).plan_and_reserve.outputs.plan"
IMAGE_SOURCE = "needs.image_source.result == 'success'"
PUSH = "github.event_name == 'push'"
MANUAL = "github.event_name == 'workflow_dispatch'"
RUN_IF = "always() && !cancelled() && "
NOT_CANCELLED = "!cancelled() && "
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
    try:
        return condition_text(value) if isinstance(value, str) and value.startswith(OPEN) else ""
    except ConditionError:
        return ""


def when(item, expected, detail):
    try:
        enabled = "if" not in item if expected is None else condition_text(item.get("if")) == expected
    except ConditionError as error:
        raise ValueError(f"{detail}: {error}") from error
    require(enabled and "continue-on-error" not in item, detail)


def needs(item, expected, detail):
    uses = item.get("needs", [])
    dependencies = [uses] if isinstance(uses, str) else uses
    require(isinstance(dependencies, list) and all(isinstance(job, str) for job in dependencies) and
            len(dependencies) == len(expected) and set(dependencies) == set(expected), detail)


def by_id(job, step_id, detail):
    found = [step for step in job.get("steps", []) if step.get("id") == step_id]
    require(len(found) == 1, detail)
    return found[0]


def uses(step, action):
    return step.get("uses", "").startswith(action + "@")


def shell_words(command):
    command = command.strip().replace("\\\n", "")
    return [] if "\n" in command else re.split(r"[ \t]+", command)


def check_planning(workflow, inventory, when):
    plan, reserve = (workflow["jobs"].get(stage, {}) for stage in ("plan_releases", "reserve_releases"))
    plan_detail = f"{PLAN_WORKFLOW}:plan_releases"
    reserve_detail = f"{PLAN_WORKFLOW}:reserve_releases"
    when(plan, PUSH_MAIN, f"{plan_detail}: release planning job must run on a push to main")
    needs(plan, [], f"{plan_detail}: release planning job must have no dependencies")
    when(reserve, "always() && !cancelled() && needs.plan_releases.result == 'success'",
         f"{reserve_detail}: release reservation job must run after successful planning")
    needs(reserve, ["plan_releases"], f"{reserve_detail}: release reservation job must depend on planning")
    steps = {}
    for job, job_detail, stage, helper in (
        (plan, plan_detail, "plan", "plan-publications"),
        (reserve, reserve_detail, "reserve", "reserve-plan"),
    ):
        detail = f"{job_detail}:{stage}"
        step = by_id(job, stage, f"{detail}: release job needs one {stage} helper step")
        when(step, None, f"{detail}: release {stage} helper step must be unconditional in its job")
        require(shell_words(step.get("run", "")) == [f'"$GITHUB_WORKSPACE/.github/scripts/release-{helper}.sh"'],
                f"{detail}: release {stage} step must run its checkout helper as its only command")
        steps[stage] = step
    require(binding_text(steps["reserve"].get("env", {}).get("PLAN")) == "needs.plan_releases.outputs.plan",
            f"{reserve_detail}:reserve: release reservation helper must consume the actual planner output")
    exported = {key: field.get("value") for key, field in workflow_call(workflow)["outputs"].items()}
    for stage, outputs, suffix, source in (
        (f"{plan_detail}: plan notes", plan.get("outputs", {}), "_notes", "steps.plan.outputs"),
        (f"{reserve_detail}: reserve state", reserve.get("outputs", {}), "_state", "steps.reserve.outputs"),
        (f"{PLAN_WORKFLOW}:workflow_call: reusable workflow state", exported, "_state", "jobs.reserve_releases.outputs"),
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


def check_callers(release, publishers, when):
    jobs = release["jobs"]
    plan = jobs.get("plan_and_reserve", {})
    detail = f"{RELEASE_WORKFLOW}:plan_and_reserve"
    when(plan, PUSH_MAIN, f"{detail}: release caller must plan and reserve on a push to main")
    needs(plan, [], f"{detail}: release caller must plan and reserve without dependencies")
    require(plan.get("uses") == "./.github/workflows/" + PLAN_WORKFLOW,
            f"{detail}: release caller must use the retained planning and reservation workflow")
    forwarded = {}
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
          "release_plan": f"{INFRA_READY} && toJSON({MAIN_PLAN}.envoy_infra) || '{{}}'",
          "provider_version": "needs.infra_build.outputs.provider_version",
          "nats_digest": "needs.nats_hub_build.result == 'success' && needs.nats_hub_build.outputs.digest || ''",
          "postgres_digest": "needs.postgres_fixture_build.result == 'success' && needs.postgres_fixture_build.outputs.digest || ''"}),
    ):
        job = jobs.get(job_name, {})
        detail = f"{RELEASE_WORKFLOW}:{job_name}: release caller {job_name}"
        when(job, f"{CALLER_SUCCESS} && {active}", f"{detail} has the wrong publication condition")
        needs(job, ["plan_and_reserve", *dependencies], f"{detail} has disconnected build or plan dependencies")
        require(job.get("uses") == "./.github/workflows/" + workflow, f"{detail} has the wrong reusable workflow")
        for key, expression in forwarding.items():
            require(binding_text(job.get("with", {}).get(key)) == expression, f"{detail} has a disconnected {key} input")
        forwarded[job_name] = forwarding.values()
    for filename, workflow in zip(PUBLISHER_WORKFLOWS[1:], publishers[1:]):
        definition = workflow_call(workflow)["inputs"].get("release_plan", {})
        require(definition.get("type") == "string" and definition.get("default") == "{}" and not definition.get("required"),
                f"{filename}:workflow_call: reusable publisher needs an inactive release_plan object")
    for filename, workflow, input_name in (
        (PUBLISHER_WORKFLOWS[0], publishers[0], "builds"),
        (PUBLISHER_WORKFLOWS[1], publishers[1], "version"),
    ):
        definition = workflow_call(workflow)["inputs"].get(input_name, {})
        require(definition.get("type") == "string" and definition.get("required") is True,
                f"{filename}:workflow_call: reusable publisher needs required string input {input_name}")
    jobs = [workflow["jobs"].get("publish", {}) for workflow in publishers]
    for filename, job in zip(PUBLISHER_WORKFLOWS, jobs):
        if filename != PUBLISHER_WORKFLOWS[1]:
            needs(job, [], f"{filename}:publish: publishing job must have no dependencies")
    worker_detail = f"{PUBLISHER_WORKFLOWS[0]}:publish"
    when(jobs[0], None, f"{worker_detail}: worker publishing job must remain enabled")
    readiness = by_id(jobs[0], "worker_ready", f"{worker_detail}: worker publishing job needs its readiness check")
    when(
        readiness,
        f"!cancelled() && steps.validated.outcome == 'success' && {CURRENT_SOURCE} && "
        "steps.source.outputs.pi_envoy == 'true' && steps.source.outputs.pi_legion == 'true' && "
        "steps.source.outputs.claude == 'true' && fromJSON(inputs.builds).worker_image.result == 'success' && "
        f"{WORKER_PLAN}.legion_embed_ready && (env.LEGION_STATE == 'reserved' || env.LEGION_STATE == 'skipped') && "
        "(env.PI_ENVOY_STATE == 'skipped' || (env.PI_ENVOY_STATE == 'reserved' && steps.pi_envoy_release.outcome == 'success')) && "
        "(env.PI_LEGION_STATE == 'skipped' || (env.PI_LEGION_STATE == 'reserved' && steps.pi_legion_release.outcome == 'success')) && "
        "(env.CLAUDE_STATE == 'skipped' || (env.CLAUDE_STATE == 'reserved' && steps.claude_names.outcome == 'success'))",
        f"{worker_detail}:worker_ready: Worker readiness must follow successful builds, source checks and eligible plugin publication",
    )
    require(shell_words(readiness.get("run", "")) == ["echo", "'ready=true'", ">>", '"$GITHUB_OUTPUT"'],
            f"{worker_detail}:worker_ready: Worker readiness must export ready=true")
    require(binding_text(jobs[0].get("outputs", {}).get("worker")) == "steps.worker_ready.outputs.ready",
            f"{worker_detail}: Worker publishing job must export the readiness result")
    index_detail = f"{PUBLISHER_WORKFLOWS[1]}:publish_indexes"
    indexes = publishers[1]["jobs"].get("publish_indexes", {})
    when(indexes, "github.event_name == 'push'", f"{index_detail}: Listener commit-index job must run on a push")
    needs(indexes, [], f"{index_detail}: Listener commit-index job must have no dependencies")
    index = by_id(indexes, "listener", f"{index_detail}: Listener commit-index job needs its Listener index")
    when(index, f"inputs.version == '' || ({CURRENT_SOURCE})",
         f"{index_detail}:listener: Listener commit-index publication must allow an inactive version and check an active source")
    require(binding_text(indexes.get("outputs", {}).get("digest")) == "steps.listener.outputs.digest",
            f"{index_detail}: Listener commit-index job must export the Listener index digest")
    listener_detail = f"{PUBLISHER_WORKFLOWS[1]}:publish"
    when(jobs[1], "always() && !cancelled() && github.event_name == 'push' && inputs.version != '' && "
         "needs.publish_indexes.result == 'success' && needs.publish_indexes.outputs.digest != ''",
         f"{listener_detail}: Listener release job must follow successful commit indexes and an active release")
    needs(jobs[1], ["publish_indexes"], f"{listener_detail}: Listener release job must depend on its commit indexes")
    when(jobs[2], "inputs.nats_digest != '' || inputs.infra_version != '' || inputs.provider_identity != ''",
         f"{PUBLISHER_WORKFLOWS[2]}:publish: infrastructure release job has the wrong activation condition")
    legion_detail = f"{PUBLISHER_WORKFLOWS[0]}:publish_worker"
    legion = publishers[0]["jobs"].get("publish_worker", {})
    when(legion, "!cancelled() && needs.publish.outputs.worker == 'true'",
         f"{legion_detail}: Legion publishing job must follow the Worker and plugin readiness check")
    needs(legion, ["publish"], f"{legion_detail}: Legion publishing job must depend on Worker and plugin readiness")
    jobs.append(legion)
    return jobs, forwarded


def outcome(step_id):
    return f"steps.{step_id}.outcome == 'success'"


def check_publisher_conditions(job, family, row, download, publish, when, location):
    detail = f"{location}: release family {family}"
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
                 f"{detail} pi_dispatch_exists: Pi Dispatch package lookup must follow the source, package and notes checks")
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
            when(npm, " && ".join([eligible, *exists]), f"{detail} pi_dispatch_npm: npm write requires a successful package lookup")
            inputs.extend(exists)
    when(download, download_condition, f"{detail} {download['id']} has the wrong notes download condition")
    if scan_id is not None:
        scan = by_id(job, scan_id, f"{detail} needs its deployment private-name check")
        scan_start = download_condition if family == "legion_envoy" else f"!cancelled() && {downloaded}"
        when(scan, f"{scan_start} && {row}.notes == 'true'", f"{detail} {scan_id} has the wrong deployment private-name condition")
        require(scan.get("uses") == "./.github/actions/private-names-release-notes" and
                binding_text(scan["with"].get("artifact")) == row + ".notes_artifact" and
                binding_text(scan["with"].get("private-name-terms")) == "secrets.PRIVATE_NAME_TERMS" and
                job["steps"].index(scan) < job["steps"].index(publish),
                f"{detail} must scan its planned artifact before publication")
        inputs.append(scan_ok)
    when(publish, " && ".join(inputs), f"{detail} {publish['id']} has the wrong publisher condition")
    if preparation is not None:
        prep_id, sections = NOTE_SECTIONS[family]
        prep = by_id(job, prep_id, f"{detail} needs its release file preparation step")
        when(prep, preparation, f"{detail} {prep_id} has the wrong release file preparation condition")
        require(job["steps"].index(prep) < job["steps"].index(publish),
                f"{detail} must prepare its release files before publication")
        for direction, file in sections.items():
            field = "RELEASE_NOTES_" + direction
            expected = "${{ runner.temp }}/" + file
            require(prep.get("env", {}).get(field) == expected and publish.get("env", {}).get(field) == expected,
                    f"{detail} publisher must use its own generated notes section")


def release_build_conditions():
    plan = ["plan_and_reserve"]
    source = ["plan_and_reserve", "image_source"]
    plan_ok = "needs.plan_and_reserve.result == 'success'"
    reserved = "needs.plan_and_reserve.outputs."
    embed = MAIN_PLAN + ".legion_embed_ready"
    legion = reserved + "legion_state"
    listener = reserved + "legion_envoy_state"
    listener_active = f"({listener} == 'reserved' || {listener} == 'skipped')"
    with_source = RUN_IF + IMAGE_SOURCE
    image_build = f"{with_source} && ({MANUAL} || ({PUSH} && {plan_ok}"
    return {
        "image_source": (plan, f"{RUN_IF}({MANUAL} || ({PUSH} && {plan_ok}))"),
        **{job: (plan, f"{CALLER_SUCCESS} && {reserved}{family}_state == 'reserved'")
           for job, family in (
               ("pi_envoy_build", "pi_envoy"), ("pi_legion_build", "pi_legion"), ("pi_dispatch_build", "pi_dispatch"),
               ("claude_envoy_build", "claude_envoy"), ("envoy_archive_build", "legion_envoy"), ("infra_build", "envoy_infra"),
           )},
        "legion_build": (plan, f"{CALLER_SUCCESS} && {legion} == 'reserved' && {embed}"),
        "worker_image": (source, f"{RUN_IF}{PUSH} && {IMAGE_SOURCE} && {plan_ok} && "
                         f"({legion} == 'reserved' || {legion} == 'skipped') && {embed}"),
        "worker_image_test": (["image_source"], f"{RUN_IF}{MANUAL} && {IMAGE_SOURCE}"),
        "dist_build": ([*source, "worker_image_test"],
                       f"{with_source} && (({MANUAL} && needs.worker_image_test.result == 'success') || "
                       f"({PUSH} && {plan_ok} && {legion} == 'reserved' && {embed}))"),
        "envoy_image_build": (source, f"{RUN_IF}{PUSH} && {IMAGE_SOURCE} && {plan_ok} && {listener_active}"),
        "merge_window_docker": (source, f"{image_build} && {listener_active}))"),
        "intake_receiver_docker": (source, f"{image_build} && {listener_active}))"),
        "nats_hub_build": (source, f"{image_build}))"),
        "postgres_fixture_build": (source, f"{CALLER_SUCCESS} && {IMAGE_SOURCE}"),
    }


def publication_step_conditions():
    source = NOT_CANCELLED + CURRENT_SOURCE
    worker = {
        "worker_registry": source,
        "held": NOT_CANCELLED + outcome("worker_registry"),
        "worker_archive": f"{NOT_CANCELLED}{outcome('held')} && steps.held.outputs.present != 'true'",
        "worker_layout": NOT_CANCELLED + outcome("worker_archive"),
        "worker_attest": f"{source} && {outcome('worker_layout')}",
        "worker": f"{source} && {outcome('held')} && (steps.held.outputs.present == 'true' || {outcome('worker_attest')})",
        "download_legion_assets": (
            f"{NOT_CANCELLED}{outcome('worker')} && fromJSON(inputs.builds).legion_build.result == 'success' && "
            f"env.LEGION_STATE == 'reserved' && {WORKER_PLAN}.legion_embed_ready && {outcome('download_legion_notes')} && "
            f"({WORKER_PLAN}.legion.notes == 'false' || {outcome('legion_notes')})"
        ),
        "legion_assets": NOT_CANCELLED + outcome("download_legion_assets"),
        "legion_source": NOT_CANCELLED + outcome("legion_assets"),
        "worker_version": f"{source} && {outcome('legion_assets')} && steps.legion_source.outputs.current == 'true'",
        "legion_attest": f"{source} && {outcome('worker_version')} && steps.legion_source.outputs.current == 'true'",
    }
    plugins = {}
    npm = []
    for family, state in (("pi_envoy", "PI_ENVOY"), ("pi_legion", "PI_LEGION"),
                          ("pi_dispatch", "PI_DISPATCH"), ("claude_envoy", "CLAUDE")):
        reserved = f"env.{state}_STATE == 'reserved'"
        plugin = "claude" if family == "claude_envoy" else family
        current = f"steps.source.outputs.{plugin} == 'true'"
        npm.append(f"({reserved} && {current})")
        eligible = f"{NOT_CANCELLED}{outcome('source')} && {current}"
        downloaded = outcome(f"download_{family}_notes")
        for package in ("claude", "codex") if plugin == "claude" else (plugin,):
            plugins[f"{package}_package"] = (
                f"{NOT_CANCELLED}{outcome('validated')} && {outcome('source')} && {current} && "
                f"fromJSON(inputs.builds).{family}_build.result == 'success' && {reserved}"
            )
            plugins[f"{package}_names"] = NOT_CANCELLED + outcome(f"{package}_package")
            if package == "pi_dispatch":
                continue
            gate = [eligible, outcome("npm")]
            if package != "pi_envoy":
                gate.append(outcome(f"{package}_names"))
            gate.append(downloaded)
            if package != "pi_envoy":
                gate.append(f"({WORKER_PLAN}.{family}.notes == 'false' || {outcome(NOTE_SCANS[family])})")
            plugins[package if plugin == "claude" else f"{package}_npm"] = " && ".join(gate)
    plugins["npm"] = f"{NOT_CANCELLED}{outcome('validated')} && {outcome('source')} && (" + " || ".join(npm) + ")"
    return {
        (WORKER_WORKFLOW, "publish"): plugins,
        (WORKER_WORKFLOW, "publish_worker"): worker,
        (LISTENER_WORKFLOW, "publish_indexes"): {"source": "inputs.version != ''"},
        (INFRA_WORKFLOW, "publish"): {"source": "inputs.infra_version != '' || inputs.provider_identity != ''"},
        (RELEASE_WORKFLOW, "dist_build"): {"archive": "steps.dist_recipe.outputs.present == 'true'"},
    }


JOB_OUTPUTS = {
    (RELEASE_WORKFLOW, "image_source"): {"commit": "steps.source.outputs.commit"},
    (RELEASE_WORKFLOW, "worker_image"): {"image": "steps.image.outputs.name", "digest": "steps.archive.outputs.digest"},
    (RELEASE_WORKFLOW, "dist_build"): {"image": "steps.archive.outputs.image", "digest": "steps.archive.outputs.digest"},
    (RELEASE_WORKFLOW, "infra_build"): {"provider_version": "steps.provider.outputs.version"},
    (RELEASE_WORKFLOW, "nats_hub_build"): {"digest": "steps.archive.outputs.digest"},
    (RELEASE_WORKFLOW, "postgres_fixture_build"): {"digest": "steps.archive.outputs.digest"},
    (WORKER_WORKFLOW, "publish"): {"worker": "steps.worker_ready.outputs.ready"},
    (LISTENER_WORKFLOW, "publish_indexes"): {"digest": "steps.listener.outputs.digest"},
}

DIST_OUTPUT = r'''printf 'image=%s\ndigest=%s\n' "$image" "$digest" >> "$GITHUB_OUTPUT"'''
DIGEST_OUTPUT = r'''printf 'digest=%s\n' "$digest" >> "$GITHUB_OUTPUT"'''
PRESENT_OUTPUT = '''echo 'present=true' >> "$GITHUB_OUTPUT"'''
STEP_OUTPUT_LINES = {
    (RELEASE_WORKFLOW, "image_source", "source", "commit"): r'''printf 'commit=%s\n' "$SOURCE_COMMIT" >> "$GITHUB_OUTPUT"''',
    (RELEASE_WORKFLOW, "worker_image", "image", "name"):
        r'''printf 'name=%s\nlabel=%s\n' "$image" "${VERSION:-sha-${RELEASE_SHA::12}}" >> "$GITHUB_OUTPUT"''',
    (RELEASE_WORKFLOW, "worker_image", "archive", "digest"): DIGEST_OUTPUT,
    (RELEASE_WORKFLOW, "dist_build", "archive", "image"): DIST_OUTPUT,
    (RELEASE_WORKFLOW, "dist_build", "archive", "digest"): DIST_OUTPUT,
    (RELEASE_WORKFLOW, "dist_build", "dist_recipe", "present"): PRESENT_OUTPUT,
    (RELEASE_WORKFLOW, "infra_build", "provider", "version"): r'''printf 'version=%s\n' "$version" >> "$GITHUB_OUTPUT"''',
    (RELEASE_WORKFLOW, "nats_hub_build", "archive", "digest"): 'echo "digest=$digest" >> "$GITHUB_OUTPUT"',
    (RELEASE_WORKFLOW, "postgres_fixture_build", "archive", "digest"): DIGEST_OUTPUT,
    (WORKER_WORKFLOW, "publish_worker", "held", "present"): PRESENT_OUTPUT,
    (LISTENER_WORKFLOW, "publish_indexes", "image", "name"): r'''printf 'name=%s\n' "$image" >> "$GITHUB_OUTPUT"''',
    (LISTENER_WORKFLOW, "publish_indexes", "listener", "digest"):
        '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" "$IMAGE" '
        '"$RUNNER_TEMP"/oci/envoy-{amd64,arm64}.oci.tar >> "$GITHUB_OUTPUT"',
}


SOURCE_BY_TAG = 'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" "$RELEASE_TAG_PREFIX" --tag "$RELEASE_TAG")'
WRITE_CURRENT = r'''case "$result" in
  current=true|current=false) printf '%s\n' "$result" >> "$GITHUB_OUTPUT" ;;
  *) exit 1 ;;
esac'''
INFRA_SOURCE = f'''if [ -n "$VERSION" ]; then
  {SOURCE_BY_TAG}
else
  result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" envoy-infra-aws-v --tag "envoy-infra-aws-v$AWS_VERSION")
fi
{WRITE_CURRENT}'''
WORKER_SOURCE_CHECK = r'''check() {
  local family=$1 prefix=$2 output=$3 state tag result value=false
  state=$(jq -er --arg family "$family" '.[$family].state' <<< "$PLAN")
  case "$state" in
    reserved)
      tag=$(jq -er --arg family "$family" '.[$family].tag' <<< "$PLAN")
      result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" "$prefix" --tag "$tag")
      case "$result" in
        current=true|current=false) value=${result#current=} ;;
        *) exit 1 ;;
      esac ;;
    skipped) value=true ;;
    superseded|deferred) ;;
    *) exit 1 ;;
  esac
  printf '%s=%s\n' "$output" "$value" >> "$GITHUB_OUTPUT"
}'''


def worker_source_families(job_id):
    legion = (("LEGION", "legion", "current"),)
    if job_id == "publish_worker":
        return legion
    return (*legion, ("PI_ENVOY", "pi_envoy", "pi_envoy"), ("PI_LEGION", "pi_legion", "pi_legion"),
            ("PI_DISPATCH", "pi_dispatch", "pi_dispatch"), ("CLAUDE", "claude_envoy", "claude"))


def source_writer(filename, job_id, step_id, output):
    if filename == WORKER_WORKFLOW and step_id == "source":
        families = worker_source_families(job_id)
        if output in {field for _, _, field in families}:
            return "\n".join([WORKER_SOURCE_CHECK, *(
                f'check {family} "${prefix}_TAG_PREFIX" {field}' for prefix, family, field in families
            )])
    if output == "current":
        if filename == INFRA_WORKFLOW:
            return INFRA_SOURCE
        if filename == LISTENER_WORKFLOW or step_id == "legion_source":
            return f"{SOURCE_BY_TAG}\n{WRITE_CURRENT}"
    return None


def check_step_output(filename, job_id, step, output, detail):
    step_id = step["id"]
    if filename == PLAN_WORKFLOW or step_id in ("worker_ready", "pi_dispatch_exists"):
        return
    program = step.get("run", "").strip()
    expected_writer = source_writer(filename, job_id, step_id, output)
    if expected_writer is not None:
        require(program == expected_writer and step.get("shell", "bash") == "bash",
                f"{detail}: disconnected step output {output}")
        return
    expected_line = STEP_OUTPUT_LINES.get((filename, job_id, step_id, output))
    require(expected_line in {line.strip() for line in program.splitlines()},
            f"{detail}: disconnected step output {output}")


def publication_bindings(filename, job_id, step_id):
    if (step_id == "source" and filename in (LISTENER_WORKFLOW, INFRA_WORKFLOW)) or step_id == "legion_source":
        plan = WORKER_PLAN + ".legion" if step_id == "legion_source" else REUSABLE_PLAN
        return {"RELEASE_TAG_PREFIX": plan + ".tag_prefix", "RELEASE_TAG": plan + ".tag"}
    if filename == WORKER_WORKFLOW:
        if step_id == "validated":
            return {"BUILDS": "inputs.builds", "PLAN": WORKER_PLAN_OUTPUT}
        if step_id == "source":
            families = worker_source_families(job_id)
            return {"PLAN": WORKER_PLAN_OUTPUT, **{
                name + "_TAG_PREFIX": f"{WORKER_PLAN}.{family}.tag_prefix" for name, family, _ in families
            }}
        if step_id in ("worker", "worker_version"):
            return {"PRESENT": "steps.held.outputs.present"}
        if step_id is None and job_id == "publish_worker":
            return {f"{prefix}_{output.upper()}": f"fromJSON(inputs.builds).{build}.outputs.{output}"
                    for prefix, build in (("WORKER", "worker_image"), ("DIST", "dist_build"))
                    for output in ("image", "digest")}
    if filename == LISTENER_WORKFLOW and step_id == "listener":
        return {"IMAGE": "steps.image.outputs.name"}
    if filename == PLAN_WORKFLOW and step_id == "reserve":
        return {"PLAN": "needs.plan_releases.outputs.plan"}
    return {}


def check_reachability(workflows, roots, checked_conditions, forwarded):
    build_conditions = release_build_conditions()
    step_conditions = publication_step_conditions()
    pending = [(*root, None) for root in roots]
    visited = set()
    while pending:
        filename, job_id, step, output = pending.pop()
        key = (filename, job_id, id(step), output)
        if key in visited:
            continue
        visited.add(key)
        detail = f"{filename}:{job_id}"
        job = workflows[filename]["jobs"].get(job_id)
        require(job is not None, f"{detail}: missing publication dependency job")
        step_id = step.get("id") if step is not None else None
        if step is not None:
            detail += ":" + step.get("id", step.get("name", step.get("uses", "step")))
            pending.append((filename, job_id, None, None))
        item = job if step is None else step
        dependencies = job.get("needs", [])
        if isinstance(dependencies, str):
            dependencies = [dependencies]
        if output is not None:
            pending.append((filename, job_id, step, None))
            if step is not None:
                check_step_output(filename, job_id, step, output, detail)
                continue
            value = binding_text(job.get("outputs", {}).get(output))
            expected = JOB_OUTPUTS.get((filename, job_id), {}).get(output) if filename != PLAN_WORKFLOW else value
            require(value and value == expected, f"{detail}: disconnected job output {output}")
            expressions = [value]
        else:
            condition = checked_conditions.get(id(item))
            if id(item) not in checked_conditions:
                if step is None:
                    require(filename == RELEASE_WORKFLOW and job_id in build_conditions,
                            f"{detail}: unknown release dependency job")
                    expected_needs, condition = build_conditions[job_id]
                    needs(job, expected_needs, f"{detail}: disconnected needs")
                else:
                    condition = step_conditions.get((filename, job_id), {}).get(step_id)
                when(item, condition, f"{detail}: wrong publication dependency condition")
            expressions = [condition or ""]
            if step is None:
                pending.extend((filename, dependency, None, None) for dependency in dependencies)
                if filename == RELEASE_WORKFLOW:
                    expressions.extend(forwarded.get(job_id, ()))
                    if job_id == "plan_and_reserve":
                        pending.append((PLAN_WORKFLOW, "reserve_releases", None, None))
            expected = publication_bindings(filename, job_id, step_id)
            if step is None and filename == RELEASE_WORKFLOW and "image_source" in dependencies:
                expected["RELEASE_SHA"] = "needs.image_source.outputs.commit"
            for name in re.findall(r"\benv\.(\w+)_STATE\b", condition or ""):
                family = {"CLAUDE": "claude_envoy"}.get(name, name.lower())
                state = f"{name}_STATE"
                expected_state = f"{WORKER_PLAN}.{family}.state"
                value = item.get("env", {}).get(state, job.get("env", {}).get(state))
                require(binding_text(value) == expected_state, f"{detail}: disconnected {state} binding")
                expressions.append(expected_state)
            for name, value in expected.items():
                require(binding_text(item.get("env", {}).get(name)) == value, f"{detail}: disconnected {name} binding")
                expressions.append(value)
        for expression in expressions:
            for producer, field in re.findall(r"\bsteps\.([\w-]+)\.(?:outcome|conclusion|outputs\.([\w-]+))", expression):
                upstream = by_id(job, producer, f"{detail}: missing or duplicate producer step {producer}")
                require(step is None or job["steps"].index(upstream) < job["steps"].index(step),
                        f"{detail}: producer step {producer} must precede its consumer")
                pending.append((filename, job_id, upstream, field or None))
            for context, producer, field in re.findall(
                r"\b(needs|fromJSON\(inputs\.builds\))\.([\w-]+)\.(?:result|outputs\.([\w-]+))", expression
            ):
                if context == "needs":
                    origin, direct_needs = filename, dependencies
                else:
                    origin = RELEASE_WORKFLOW
                    direct_needs = workflows[origin]["jobs"]["publish"]["needs"]
                require(producer in direct_needs, f"{detail}: disconnected {context} dependency {producer}")
                if origin == RELEASE_WORKFLOW and producer == "plan_and_reserve":
                    pending.append((PLAN_WORKFLOW, "reserve_releases", None, field or None))
                    field = ""
                pending.append((origin, producer, None, field or None))


def check_artifacts(workflow, inventory, release, publishers):
    checked_conditions = {}

    def check_condition(item, expected, detail):
        when(item, expected, detail)
        checked_conditions[id(item)] = expected

    plan, plan_step = check_planning(workflow, inventory, check_condition)
    jobs, forwarded = check_callers(release, publishers, check_condition)
    workflows = dict(zip((PLAN_WORKFLOW, RELEASE_WORKFLOW, *PUBLISHER_WORKFLOWS), (workflow, release, *publishers)))
    publication_jobs = ((WORKER_WORKFLOW, "publish"), (LISTENER_WORKFLOW, "publish"),
                        (INFRA_WORKFLOW, "publish"), (WORKER_WORKFLOW, "publish_worker"))
    roots = [(RELEASE_WORKFLOW, job_id, None) for job_id in forwarded]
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
        check_condition(upload, row + f".skip == 'false' && {row}.superseded == 'false'",
                        f"{PLAN_WORKFLOW}:plan_releases: {detail} has the wrong notes upload condition")
        roots.append((PLAN_WORKFLOW, "plan_releases", upload))
        publisher_index, step_id, assets = PUBLISHERS[family]
        filename, job_id = publication_jobs[publisher_index]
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
        check_publisher_conditions(job, family, row, download, publish, check_condition, f"{filename}:{job_id}")
        roots.append((filename, job_id, publish))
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
    check_reachability(workflows, roots, checked_conditions, forwarded)
    return artifacts


def load_workflows(*paths):
    result = subprocess.run(["yq", "eval-all", "-o=json", ". as $workflow ireduce ([]; . + [$workflow])", *paths],
                            check=True, stdout=subprocess.PIPE, text=True)
    return json.loads(result.stdout)


def check_checkout(root):
    workflow_directory = root / WORKFLOW_DIRECTORY
    inventory = publication_inventory(json.loads((root / ".github/release-version-args.json").read_text()))
    plan, release, *publishers = load_workflows(
        *(workflow_directory / name for name in (PLAN_WORKFLOW, RELEASE_WORKFLOW, *PUBLISHER_WORKFLOWS)))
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
