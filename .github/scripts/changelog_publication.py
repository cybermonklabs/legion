import hashlib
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
# infra_check and infra_build each run only for a reserved envoy-infra release (release_build_conditions).
INFRA_READY = "needs.infra_check.result == 'success' && needs.infra_build.result == 'success'"
MAIN_PLAN = "fromJSON(needs.plan_and_reserve.outputs.plan)"
WORKER_PLAN = "fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan)"
REUSABLE_PLAN = "fromJSON(inputs.release_plan)"
WORKER_WORKFLOW, LISTENER_WORKFLOW, INFRA_WORKFLOW = PUBLISHER_WORKFLOWS
WORKER_PLAN_OUTPUT = "fromJSON(inputs.builds).plan_and_reserve.outputs.plan"
IMAGE_SOURCE = "needs.image_source.result == 'success'"
# The daemon rollback check gates the Legion builds. It checks the image source commit and builds nothing.
ROLLBACK_GATE = "daemon_rollback"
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

WORKER_NOTICE_ACTION = Path(".github/actions/worker-notice-sources/action.yml")
DATA_INPUTS = (".github/release-version-args.json", ".github/go-release-targets.json", ".github/envoy-infra-targets.json")
SCHEDULE = {"branches": ["main"]}
UPLOAD_PATH = re.compile(r"\$\{\{ runner\.temp \}\}/release-notes/([\w-]+)/release-notes\.md")
EXPRESSION = re.compile(r"\$\{\{(.*?)\}\}", re.S)
IDENTIFIER = r"[A-Za-z_][A-Za-z0-9_-]*"
STEP_OUTPUT = re.compile(rf"\bsteps\.({IDENTIFIER})\.outputs\.({IDENTIFIER})")
JOB_READ = re.compile(rf"\b(needs|fromJSON\(inputs\.builds\))\.({IDENTIFIER})\.(?:outputs\.({IDENTIFIER})|result)")
CONTEXT_INDEX = re.compile(r"\b(?:steps|needs|jobs)\s*\[")
CONTEXT_REFERENCE = re.compile(r"\b(?:steps|needs|jobs)\.[\w.-]*")
PLAIN_REFERENCE = re.compile(
    rf"steps\.{IDENTIFIER}\.(?:outputs\.{IDENTIFIER}|outcome|conclusion)"
    rf"|needs\.{IDENTIFIER}\.(?:outputs\.{IDENTIFIER}|result)|jobs\.{IDENTIFIER}\.outputs\.{IDENTIFIER}"
)
WHOLE_OBJECT = re.compile(r"toJSON\(|(?<!fromJSON\()\binputs\.builds\b")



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
    for job_name, workflow, dependencies, active in (
        ("publish", PUBLISHER_WORKFLOWS[0],
         ["legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build", "worker_image", "dist_build"],
         "(needs.plan_and_reserve.outputs.worker_any_reserved == 'true' || needs.worker_image.result == 'success')"),
        ("envoy_publish", PUBLISHER_WORKFLOWS[1],
         ["envoy_image_build", "merge_window_docker", "merge_proofs_docker", "intake_receiver_docker", "envoy_archive_build"],
         "needs.envoy_image_build.result == 'success' && needs.merge_window_docker.result == 'success' && "
         "needs.merge_proofs_docker.result == 'success' && needs.intake_receiver_docker.result == 'success' && "
         "(needs.plan_and_reserve.outputs.legion_envoy_state == 'skipped' || "
         "(needs.plan_and_reserve.outputs.legion_envoy_state == 'reserved' && needs.envoy_archive_build.result == 'success'))"),
        ("infra_publish", PUBLISHER_WORKFLOWS[2], ["infra_check", "infra_build", "nats_hub_build", "postgres_fixture_build"],
         f"(needs.nats_hub_build.result == 'success' || needs.postgres_fixture_build.result == 'success' || ({INFRA_READY}))"),
    ):
        job = jobs.get(job_name, {})
        detail = f"{RELEASE_WORKFLOW}:{job_name}: release caller {job_name}"
        when(job, f"{CALLER_SUCCESS} && {active}", f"{detail} has the wrong publication condition")
        needs(job, ["plan_and_reserve", *dependencies], f"{detail} has disconnected build or plan dependencies")
        require(job.get("uses") == "./.github/workflows/" + workflow, f"{detail} has the wrong reusable workflow")
        forwarding = CALLER_INPUTS[job_name, workflow]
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
    rollback = f"needs.{ROLLBACK_GATE}.result == 'success'"
    legion_active = f"({legion} == 'reserved' || {legion} == 'skipped')"
    return {
        "image_source": (plan, f"{RUN_IF}({MANUAL} || ({PUSH} && {plan_ok}))"),
        **{job: (plan, f"{CALLER_SUCCESS} && {reserved}{family}_state == 'reserved'")
           for job, family in (
               ("pi_envoy_build", "pi_envoy"), ("pi_legion_build", "pi_legion"), ("pi_dispatch_build", "pi_dispatch"),
               ("claude_envoy_build", "claude_envoy"), ("envoy_archive_build", "legion_envoy"),
               ("infra_check", "envoy_infra"), ("infra_build", "envoy_infra"),
           )},
        ROLLBACK_GATE: (source, f"{with_source} && ({MANUAL} || ({PUSH} && {plan_ok} && {legion_active} && {embed}))"),
        "legion_build": ([*plan, ROLLBACK_GATE],
                         f"{RUN_IF}{PUSH} && {rollback} && {plan_ok} && {legion} == 'reserved' && {embed}"),
        "worker_image": ([*source, ROLLBACK_GATE], f"{RUN_IF}{PUSH} && {IMAGE_SOURCE} && {plan_ok} && {rollback} && "
                         f"{legion_active} && {embed}"),
        "worker_image_test": (["image_source", ROLLBACK_GATE], f"{RUN_IF}{MANUAL} && {IMAGE_SOURCE} && {rollback}"),
        "dist_build": ([*source, "worker_image_test", ROLLBACK_GATE],
                       f"{with_source} && {rollback} && (({MANUAL} && needs.worker_image_test.result == 'success') || "
                       f"({PUSH} && {plan_ok} && {legion} == 'reserved' && {embed}))"),
        "envoy_image_build": (source, f"{RUN_IF}{PUSH} && {IMAGE_SOURCE} && {plan_ok} && {listener_active}"),
        "merge_window_docker": (source, f"{image_build} && {listener_active}))"),
        "merge_proofs_docker": (source, f"{RUN_IF}{PUSH} && {IMAGE_SOURCE} && {plan_ok} && {listener_active}"),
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
    (RELEASE_WORKFLOW, "infra_check"): {"provider_version": "steps.provider.outputs.version"},
    (RELEASE_WORKFLOW, "nats_hub_build"): {"digest": "steps.archive.outputs.digest"},
    (RELEASE_WORKFLOW, "postgres_fixture_build"): {"digest": "steps.archive.outputs.digest"},
    (WORKER_WORKFLOW, "publish"): {"worker": "steps.worker_ready.outputs.ready"},
    (LISTENER_WORKFLOW, "publish_indexes"): {
        "digest": "steps.listener.outputs.digest", "image": "steps.image.outputs.name",
    },
    (RELEASE_WORKFLOW, "worker_image_test"): {
        "version": "steps.image.outputs.label", "pi_envoy": "steps.image.outputs.pi_envoy",
        "pi_legion": "steps.image.outputs.pi_legion",
    },
}

CALLER_INPUTS = {
    ("publish", WORKER_WORKFLOW): {"builds": "toJSON(needs)"},
    ("envoy_publish", LISTENER_WORKFLOW): {
        "version": MAIN_PLAN + ".legion_envoy.version",
        "release_plan": f"toJSON({MAIN_PLAN}.legion_envoy)",
    },
    ("infra_publish", INFRA_WORKFLOW): {
        "infra_version": f"{INFRA_READY} && {MAIN_PLAN}.envoy_infra.version || ''",
        "release_plan": f"{INFRA_READY} && toJSON({MAIN_PLAN}.envoy_infra) || '{{}}'",
        "provider_version": "needs.infra_check.outputs.provider_version",
        "nats_digest": "needs.nats_hub_build.result == 'success' && needs.nats_hub_build.outputs.digest || ''",
        "postgres_digest": "needs.postgres_fixture_build.result == 'success' && needs.postgres_fixture_build.outputs.digest || ''",
    },
}
REUSABLE_INPUT_TYPES = {
    WORKER_WORKFLOW: {"builds": ("string", True, None)},
    LISTENER_WORKFLOW: {"version": ("string", True, None), "release_plan": ("string", None, "{}")},
    INFRA_WORKFLOW: {
        "infra_version": ("string", None, ""),
        "release_plan": ("string", None, "{}"),
        "provider_version": ("string", None, ""),
        "provider_identity": ("string", None, ""),
        "nats_digest": ("string", None, ""),
        "postgres_digest": ("string", None, ""),
    },
}
PLAN_OUTPUTS = {"plan", "worker_any_reserved", *(family + "_state" for family in PUBLISHERS)}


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
    (RELEASE_WORKFLOW, "infra_check", "provider", "version"): r'''printf 'version=%s\n' "$version" >> "$GITHUB_OUTPUT"''',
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


def check_reachability(workflows, roots, checked_conditions, forwarded, visited=None):
    build_conditions = release_build_conditions()
    step_conditions = publication_step_conditions()
    pending = [(*root, None) for root in roots]
    seen = set()
    while pending:
        filename, job_id, step, output = pending.pop()
        key = (filename, job_id, id(step), output)
        if key in seen:
            continue
        seen.add(key)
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
                if visited is not None:
                    visited.append(item)
                when(item, condition, f"{detail}: wrong publication dependency condition")
            expressions = [condition or ""]
            if step is None:
                pending.extend((filename, dependency, None, None) for dependency in dependencies)
                if filename == RELEASE_WORKFLOW:
                    expressions.extend(forwarded.get(job_id, ()))
                    if job_id == "plan_and_reserve":
                        pending.append((PLAN_WORKFLOW, "reserve_releases", None, None))
            expected = publication_bindings(filename, job_id, step_id)
            if step is None and filename == RELEASE_WORKFLOW and "image_source" in dependencies and job_id != ROLLBACK_GATE:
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


def one_step(job, match, detail):
    found = [item for item in job["steps"] if match(item)]
    require(len(found) == 1, f"{detail}: expected one step")
    return found[0]


def check_archive_chain(job, detail, when, *entries):
    positions = []
    for match, condition, name in entries:
        step_detail = f"{detail}:{name}"
        step = one_step(job, match, step_detail)
        when(step, condition, f"{step_detail}: wrong archive condition")
        positions.append(job["steps"].index(step))
    return positions


def check_matrix_archives(release, infra, when):
    def named(name):
        return lambda step: step.get("name") == name

    def upload(step):
        return uses(step, "actions/upload-artifact")

    amd64 = "matrix.target == 'linux/amd64'"
    jobs = release["jobs"]
    for job_id, steps in (
        ("legion_build", (
            (named("Build legion"), None, "build"),
            (named("Smoke test"), amd64, "smoke"),
        )),
        ("infra_build", (
            (lambda step: step.get("uses") == "./.github/actions/install-pulumi", amd64, "install-pulumi"),
            (named("Build the infrastructure archives"), None, "build"),
            (named("Smoke test"), amd64, "smoke"),
        )),
    ):
        detail = f"{RELEASE_WORKFLOW}:{job_id}"
        order = check_archive_chain(
            jobs[job_id], detail, when, *steps, (upload, None, "upload"),
            (named("Check this job holds no credential (tripwire)"), None, "tripwire"),
        )
        require(order == sorted(set(order)) and order[-1] == len(jobs[job_id]["steps"]) - 1,
                f"{detail}: build, checks and upload are out of order")

    checks = jobs["infra_check"]
    detail = f"{RELEASE_WORKFLOW}:infra_check"
    provider = by_id(checks, "provider", f"{detail}: expected one provider pin")
    order = [checks["steps"].index(provider), *check_archive_chain(
        checks, detail, when,
        (named("Vet envoy-infra, its live-test tags included"), None, "vet"),
        (named("Unit test envoy-infra"), None, "test"),
        (named("Check this job holds no credential (tripwire)"), None, "tripwire"),
    )]
    require(order == sorted(set(order)), f"{detail}: provider, tests and tripwire are out of order")

    publish = infra["jobs"]["publish"]
    detail = f"{INFRA_WORKFLOW}:publish"
    active = "inputs.infra_version != ''"
    current = f"{active} && {CURRENT_SOURCE}"
    order = [publish["steps"].index(by_id(publish, "source", f"{detail}: expected one source check")),
             *check_archive_chain(
                 publish, detail, when,
                 (named("Check that the pinned AWS provider was published"), active, "provider"),
                 (lambda step: uses(step, "actions/download-artifact") and
                  step.get("with", {}).get("path") == "infra-artifacts", active, "download"),
                 (named("Require exactly both archives of every envoy-infra target"), current, "archive check"),
                 (lambda step: uses(step, "actions/attest-build-provenance") and
                  step.get("with", {}).get("subject-path") == "infra-assets/*.tar.gz", current, "attest"),
             ),
             *(publish["steps"].index(by_id(publish, step, f"{detail}: expected one {step}"))
               for step in ("download_envoy_infra_notes", "infra_release_files", "infra_release"))]
    require(order == sorted(set(order)), f"{detail}: source, archives, attestation and publication are out of order")


def check_listener_merge_proofs(release, listener, when):
    build = release["jobs"]["merge_proofs_docker"]
    publish = listener["jobs"]["publish_indexes"]
    prefix = f"{LISTENER_WORKFLOW}:publish_indexes:merge proofs"
    rule = f"inputs.version == '' || ({CURRENT_SOURCE})"

    archive = one_step(build, lambda item: item.get("name") == "Export the merge proofs image with provenance",
                       f"{RELEASE_WORKFLOW}:merge_proofs_docker:export")
    upload = one_step(build, lambda item: uses(item, "actions/upload-artifact"),
                      f"{RELEASE_WORKFLOW}:merge_proofs_docker:upload")
    for boundary in (archive, upload):
        when(boundary, None, f"{RELEASE_WORKFLOW}:merge_proofs_docker: wrong archive condition")
    require(build["steps"].index(archive) < build["steps"].index(upload),
            f"{RELEASE_WORKFLOW}:merge_proofs_docker: upload must follow export")

    required = one_step(publish, lambda item: item.get("name") == "Require the merge proofs archive", f"{prefix}: archive")
    index = by_id(publish, "merge_proofs", f"{prefix}: expected one index step")
    attest = one_step(publish, lambda item: uses(item, "actions/attest-build-provenance") and
                      item.get("with", {}).get("subject-digest") == "${{ steps.merge_proofs.outputs.digest }}",
                      f"{prefix}: attestation")
    tag = one_step(publish, lambda item: item.get("name") == "Tag the attested commit indexes", f"{prefix}: tag")
    order = [publish["steps"].index(item) for item in (required, index, attest, tag)]
    require(order == sorted(set(order)), f"{prefix}: archive, index, attestation and tag are out of order")
    for boundary in (required, index, tag):
        when(boundary, rule, f"{prefix}: wrong publication condition")
    when(attest, f"({rule}) && steps.merge_proofs.outputs.signed != 'true'",
         f"{prefix}: wrong attestation condition")


def check_artifacts(workflow, inventory, release, publishers, visited=None):
    checked_conditions = {}

    def check_condition(item, expected, detail):
        if visited is not None:
            visited.append(item)
        when(item, expected, detail)
        checked_conditions[id(item)] = expected

    plan, plan_step = check_planning(workflow, inventory, check_condition)
    jobs, forwarded = check_callers(release, publishers, check_condition)
    check_listener_merge_proofs(release, publishers[1], check_condition)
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
    check_reachability(workflows, roots, checked_conditions, forwarded, visited=visited)
    check_matrix_archives(release, publishers[2], check_condition)
    return artifacts


def load_workflows(*paths):
    result = subprocess.run(["yq", "eval-all", "-o=json", ". as $workflow ireduce ([]; . + [$workflow])", *paths],
                            check=True, stdout=subprocess.PIPE, text=True)
    return json.loads(result.stdout)


PRODUCER_RECORDS = {'dispatch-grant-backfill.yaml:ref:ref': {'kind': 'run',
                                          'pin': 'literal',
                                          'program': 'main=false\n'
                                                     'if [ "$GITHUB_REF" = refs/heads/main ] &&\n'
                                                     '  [ "$GITHUB_WORKFLOW_REF" = '
                                                     '"$GITHUB_REPOSITORY/.github/workflows/dispatch-grant-backfill.yaml@refs/heads/main" '
                                                     ']; then\n'
                                                     '  main=true\n'
                                                     'fi\n'
                                                     'echo "main=$main" >> "$GITHUB_OUTPUT"\n',
                                          'allowed_outputs': ('main',),
                                          'own': {'continue_on_error': None,
                                                  'defaults_run_shell': None,
                                                  'effective_shell': None,
                                                  'effective_working_directory': None,
                                                  'env.job': {},
                                                  'env.step': {},
                                                  'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                  'if': None,
                                                  'job_container': None,
                                                  'job_continue_on_error': None,
                                                  'job_defaults': None,
                                                  'job_if': "github.event_name == 'workflow_dispatch'",
                                                  'job_needs': None,
                                                  'job_outputs': {'main': '${{ steps.ref.outputs.main }}'},
                                                  'job_services': None,
                                                  'job_strategy': None,
                                                  'kind': 'run',
                                                  'shell': None,
                                                  'uses': None,
                                                  'with': {},
                                                  'workflow_defaults': None,
                                                  'working_directory': None},
                                          'context': ()},
 'dispatch-grant-backfill.yaml:render:list': {'kind': 'run',
                                              'pin': 'digest+anchor',
                                              'program_sha256': '8553f84aeea7800df10c35f78bedd3776c1da30c0650a4db2e92618825406568',
                                              'allowed_outputs': ('count',),
                                              'own': {'continue_on_error': None,
                                                      'defaults_run_shell': None,
                                                      'effective_shell': None,
                                                      'effective_working_directory': None,
                                                      'env.job': {},
                                                      'env.step': {'FIRST': '${{ inputs.first }}',
                                                                   'GH_TOKEN': '${{ github.token }}'},
                                                      'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                      'if': None,
                                                      'job_container': None,
                                                      'job_continue_on_error': None,
                                                      'job_defaults': None,
                                                      'job_if': 'always() && !cancelled() && '
                                                                "github.event_name == 'workflow_dispatch' && "
                                                                "needs.ref.result == 'success' && "
                                                                "needs.ref.outputs.main == 'true'",
                                                      'job_needs': 'ref',
                                                      'job_outputs': {'count': '${{ steps.list.outputs.count '
                                                                               '}}'},
                                                      'job_services': None,
                                                      'job_strategy': None,
                                                      'kind': 'run',
                                                      'shell': None,
                                                      'uses': None,
                                                      'with': {},
                                                      'workflow_defaults': None,
                                                      'working_directory': None},
                                              'context': (29,)},
 'dispatch-grant-backfill.yaml:plan_releases:plan': {'kind': 'run',
                                                     'pin': 'literal',
                                                     'program': '"$GITHUB_WORKSPACE/.github/scripts/release-plan-publications.sh"',
                                                     'allowed_outputs': ('claude_envoy_notes',
                                                                         'envoy_infra_notes',
                                                                         'legion_envoy_notes',
                                                                         'legion_notes',
                                                                         'pi_dispatch_notes',
                                                                         'pi_envoy_notes',
                                                                         'pi_legion_notes',
                                                                         'plan'),
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {},
                                                             'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                          'CONTRACT_ORDER': '${{ '
                                                                                            'steps.contract_order.outputs.stamp '
                                                                                            '}}'},
                                                             'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                             'if': None,
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': "github.event_name == 'push' && "
                                                                       "github.ref == 'refs/heads/main'",
                                                             'job_needs': None,
                                                             'job_outputs': {'plan': '${{ '
                                                                                     'steps.plan.outputs.plan '
                                                                                     '}}',
                                                                             'legion_notes': '${{ '
                                                                                             'steps.plan.outputs.legion_notes '
                                                                                             '}}',
                                                                             'legion_envoy_notes': '${{ '
                                                                                                   'steps.plan.outputs.legion_envoy_notes '
                                                                                                   '}}',
                                                                             'pi_envoy_notes': '${{ '
                                                                                               'steps.plan.outputs.pi_envoy_notes '
                                                                                               '}}',
                                                                             'pi_legion_notes': '${{ '
                                                                                                'steps.plan.outputs.pi_legion_notes '
                                                                                                '}}',
                                                                             'pi_dispatch_notes': '${{ '
                                                                                                  'steps.plan.outputs.pi_dispatch_notes '
                                                                                                  '}}',
                                                                             'claude_envoy_notes': '${{ '
                                                                                                   'steps.plan.outputs.claude_envoy_notes '
                                                                                                   '}}',
                                                                             'envoy_infra_notes': '${{ '
                                                                                                  'steps.plan.outputs.envoy_infra_notes '
                                                                                                  '}}'},
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'run',
                                                             'shell': None,
                                                             'uses': None,
                                                             'with': {},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (105, 73, 123, 94, 68)},
 'dispatch-grant-backfill.yaml:reserve_releases:reserve': {'kind': 'run',
                                                           'pin': 'literal',
                                                           'program': '"$GITHUB_WORKSPACE/.github/scripts/release-reserve-plan.sh"',
                                                           'allowed_outputs': ('claude_envoy_state',
                                                                               'envoy_infra_state',
                                                                               'legion_envoy_state',
                                                                               'legion_state',
                                                                               'pi_dispatch_state',
                                                                               'pi_envoy_state',
                                                                               'pi_legion_state',
                                                                               'plan',
                                                                               'worker_any_reserved'),
                                                           'own': {'continue_on_error': None,
                                                                   'defaults_run_shell': None,
                                                                   'effective_shell': None,
                                                                   'effective_working_directory': None,
                                                                   'env.job': {},
                                                                   'env.step': {'GH_TOKEN': '${{ '
                                                                                            'github.token }}',
                                                                                'PLAN': '${{ '
                                                                                        'needs.plan_releases.outputs.plan '
                                                                                        '}}'},
                                                                   'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                   'if': None,
                                                                   'job_container': None,
                                                                   'job_continue_on_error': None,
                                                                   'job_defaults': None,
                                                                   'job_if': 'always() && !cancelled() && '
                                                                             'needs.plan_releases.result == '
                                                                             "'success'",
                                                                   'job_needs': 'plan_releases',
                                                                   'job_outputs': {'plan': '${{ '
                                                                                           'steps.reserve.outputs.plan '
                                                                                           '}}',
                                                                                   'legion_state': '${{ '
                                                                                                   'steps.reserve.outputs.legion_state '
                                                                                                   '}}',
                                                                                   'legion_envoy_state': '${{ '
                                                                                                         'steps.reserve.outputs.legion_envoy_state '
                                                                                                         '}}',
                                                                                   'pi_envoy_state': '${{ '
                                                                                                     'steps.reserve.outputs.pi_envoy_state '
                                                                                                     '}}',
                                                                                   'pi_legion_state': '${{ '
                                                                                                      'steps.reserve.outputs.pi_legion_state '
                                                                                                      '}}',
                                                                                   'pi_dispatch_state': '${{ '
                                                                                                        'steps.reserve.outputs.pi_dispatch_state '
                                                                                                        '}}',
                                                                                   'claude_envoy_state': '${{ '
                                                                                                         'steps.reserve.outputs.claude_envoy_state '
                                                                                                         '}}',
                                                                                   'envoy_infra_state': '${{ '
                                                                                                        'steps.reserve.outputs.envoy_infra_state '
                                                                                                        '}}',
                                                                                   'worker_any_reserved': '${{ '
                                                                                                          'steps.reserve.outputs.worker_any_reserved '
                                                                                                          '}}'},
                                                                   'job_services': None,
                                                                   'job_strategy': None,
                                                                   'kind': 'run',
                                                                   'shell': None,
                                                                   'uses': None,
                                                                   'with': {},
                                                                   'workflow_defaults': None,
                                                                   'working_directory': None},
                                                           'context': (75, 26)},
 'release.yaml:image_source:source': {'kind': 'run',
                                      'pin': 'literal',
                                      'program': '# GitHub expression equality is case-insensitive; this '
                                                 'check is not.\n'
                                                 'if [[ $GITHUB_WORKFLOW_REF != '
                                                 '"$GITHUB_REPOSITORY/.github/workflows/release.yaml@refs/heads/main" '
                                                 ']]; then\n'
                                                 '  echo "::error::Run Release Packages from main, and '
                                                 'select the source with source_commit."\n'
                                                 '  exit 1\n'
                                                 'fi\n'
                                                 'if [[ $GITHUB_EVENT_NAME == push ]]; then\n'
                                                 '  SOURCE_COMMIT=$GITHUB_SHA\n'
                                                 'fi\n'
                                                 'if [[ ! $SOURCE_COMMIT =~ ^[0-9a-f]{40}$ ]]; then\n'
                                                 '  echo "::error::source_commit must be a full lowercase '
                                                 'commit SHA."\n'
                                                 '  exit 1\n'
                                                 'fi\n'
                                                 'printf \'commit=%s\\n\' "$SOURCE_COMMIT" >> '
                                                 '"$GITHUB_OUTPUT"\n'
                                                 'printf "Workflow revision: \\`%s\\`\\n\\nImage source: '
                                                 '\\`%s\\`\\n" "$GITHUB_WORKFLOW_SHA" "$SOURCE_COMMIT" >> '
                                                 '"$GITHUB_STEP_SUMMARY"\n',
                                      'allowed_outputs': ('commit',),
                                      'own': {'continue_on_error': None,
                                              'defaults_run_shell': None,
                                              'effective_shell': 'bash',
                                              'effective_working_directory': None,
                                              'env.job': {},
                                              'env.step': {'SOURCE_COMMIT': '${{ inputs.source_commit }}'},
                                              'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                               'GOPROXY': 'https://proxy.golang.org|direct'},
                                              'if': None,
                                              'job_container': None,
                                              'job_continue_on_error': None,
                                              'job_defaults': None,
                                              'job_if': 'always() && !cancelled() && (github.event_name == '
                                                        "'workflow_dispatch' || (github.event_name == 'push' "
                                                        "&& needs.plan_and_reserve.result == 'success'))",
                                              'job_needs': 'plan_and_reserve',
                                              'job_outputs': {'commit': '${{ steps.source.outputs.commit }}'},
                                              'job_services': None,
                                              'job_strategy': None,
                                              'kind': 'run',
                                              'shell': 'bash',
                                              'uses': None,
                                              'with': {},
                                              'workflow_defaults': None,
                                              'working_directory': None},
                                      'context': ()},
 'dispatch-grant-backfill.yaml:plan_releases:contract_order': {'kind': 'run',
                                                               'pin': 'literal',
                                                               'program': 'stamp=$(bash '
                                                                          'scripts/daemon-contract-order.sh '
                                                                          '--stamp HEAD)\n'
                                                                          'echo "stamp=$stamp" >> '
                                                                          '"$GITHUB_OUTPUT"\n',
                                                               'allowed_outputs': ('stamp',),
                                                               'own': {'continue_on_error': None,
                                                                       'defaults_run_shell': None,
                                                                       'effective_shell': None,
                                                                       'effective_working_directory': None,
                                                                       'env.job': {},
                                                                       'env.step': {},
                                                                       'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                       'if': None,
                                                                       'job_container': None,
                                                                       'job_continue_on_error': None,
                                                                       'job_defaults': None,
                                                                       'job_if': 'github.event_name == '
                                                                                 "'push' && github.ref == "
                                                                                 "'refs/heads/main'",
                                                                       'job_needs': None,
                                                                       'job_outputs': {'plan': '${{ '
                                                                                               'steps.plan.outputs.plan '
                                                                                               '}}',
                                                                                       'legion_notes': '${{ '
                                                                                                       'steps.plan.outputs.legion_notes '
                                                                                                       '}}',
                                                                                       'legion_envoy_notes': '${{ '
                                                                                                             'steps.plan.outputs.legion_envoy_notes '
                                                                                                             '}}',
                                                                                       'pi_envoy_notes': '${{ '
                                                                                                         'steps.plan.outputs.pi_envoy_notes '
                                                                                                         '}}',
                                                                                       'pi_legion_notes': '${{ '
                                                                                                          'steps.plan.outputs.pi_legion_notes '
                                                                                                          '}}',
                                                                                       'pi_dispatch_notes': '${{ '
                                                                                                            'steps.plan.outputs.pi_dispatch_notes '
                                                                                                            '}}',
                                                                                       'claude_envoy_notes': '${{ '
                                                                                                             'steps.plan.outputs.claude_envoy_notes '
                                                                                                             '}}',
                                                                                       'envoy_infra_notes': '${{ '
                                                                                                            'steps.plan.outputs.envoy_infra_notes '
                                                                                                            '}}'},
                                                                       'job_services': None,
                                                                       'job_strategy': None,
                                                                       'kind': 'run',
                                                                       'shell': None,
                                                                       'uses': None,
                                                                       'with': {},
                                                                       'workflow_defaults': None,
                                                                       'working_directory': None},
                                                               'context': (105, 73)},
 'release.yaml:worker_image:image': {'kind': 'run',
                                     'pin': 'literal',
                                     'program': 'image=$(.github/scripts/repo-paths.sh worker_image)\n'
                                                'omp_pin=$(<.omp-pin)\n'
                                                'printf \'omp_version=%s\\n\' "${omp_pin##*@}" >> '
                                                '"$GITHUB_OUTPUT"\n'
                                                'printf \'name=%s\\nlabel=%s\\n\' "$image" '
                                                '"${VERSION:-sha-${RELEASE_SHA::12}}" >> "$GITHUB_OUTPUT"\n'
                                                'printf \'pi_legion=%s\\npi_envoy=%s\\n\' "$PI_LEGION" '
                                                '"$PI_ENVOY" >> "$GITHUB_OUTPUT"\n',
                                     'allowed_outputs': ('label',
                                                         'name',
                                                         'omp_version',
                                                         'pi_envoy',
                                                         'pi_legion'),
                                     'own': {'continue_on_error': None,
                                             'defaults_run_shell': None,
                                             'effective_shell': None,
                                             'effective_working_directory': '.release-source',
                                             'env.job': {'RELEASE_SHA': '${{ '
                                                                        'needs.image_source.outputs.commit '
                                                                        '}}',
                                                         'RELEASE_PLAN': '${{ '
                                                                         'needs.plan_and_reserve.outputs.plan '
                                                                         '}}'},
                                             'env.step': {'VERSION': "${{ github.event_name == 'push' && "
                                                                     'fromJSON(env.RELEASE_PLAN).legion.version '
                                                                     '|| steps.version.outputs.version }}',
                                                          'PI_LEGION': "${{ github.event_name == 'push' && "
                                                                       'fromJSON(env.RELEASE_PLAN).pi_legion.resolved_version '
                                                                       '|| steps.plugins.outputs.pi_legion '
                                                                       '}}',
                                                          'PI_ENVOY': "${{ github.event_name == 'push' && "
                                                                      'fromJSON(env.RELEASE_PLAN).pi_envoy.resolved_version '
                                                                      '|| steps.plugins.outputs.pi_envoy }}'},
                                             'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                              'GOPROXY': 'https://proxy.golang.org|direct'},
                                             'if': None,
                                             'job_container': None,
                                             'job_continue_on_error': None,
                                             'job_defaults': {'run': {'working-directory': '.release-source'}},
                                             'job_if': 'always() && !cancelled() && github.event_name == '
                                                       "'push' && needs.image_source.result == 'success' && "
                                                       "needs.plan_and_reserve.result == 'success' && "
                                                       "needs.daemon_rollback.result == 'success' && "
                                                       '(needs.plan_and_reserve.outputs.legion_state == '
                                                       "'reserved' || "
                                                       'needs.plan_and_reserve.outputs.legion_state == '
                                                       "'skipped') && "
                                                       'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                             'job_needs': ['plan_and_reserve',
                                                           'image_source',
                                                           'daemon_rollback'],
                                             'job_outputs': {'image': '${{ steps.image.outputs.name }}',
                                                             'digest': '${{ steps.archive.outputs.digest }}'},
                                             'job_services': None,
                                             'job_strategy': None,
                                             'kind': 'run',
                                             'shell': None,
                                             'uses': None,
                                             'with': {},
                                             'workflow_defaults': None,
                                             'working_directory': None},
                                     'context': (54, 122, 97, 5, 84, 60)},
 'release.yaml:worker_image:archive': {'kind': 'run',
                                       'pin': 'literal',
                                       'program': 'digest=$(tar -xOf "$RUNNER_TEMP/worker.oci.tar" '
                                                  'index.json |\n'
                                                  "  jq -er '.manifests | select(length == 1) | .[0].digest "
                                                  '| select(test("^sha256:[0-9a-f]{64}$"))\')\n'
                                                  'printf \'digest=%s\\n\' "$digest" >> "$GITHUB_OUTPUT"\n',
                                       'allowed_outputs': ('digest',),
                                       'own': {'continue_on_error': None,
                                               'defaults_run_shell': None,
                                               'effective_shell': None,
                                               'effective_working_directory': '.release-source',
                                               'env.job': {'RELEASE_SHA': '${{ '
                                                                          'needs.image_source.outputs.commit '
                                                                          '}}',
                                                           'RELEASE_PLAN': '${{ '
                                                                           'needs.plan_and_reserve.outputs.plan '
                                                                           '}}'},
                                               'env.step': {},
                                               'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                'GOPROXY': 'https://proxy.golang.org|direct'},
                                               'if': None,
                                               'job_container': None,
                                               'job_continue_on_error': None,
                                               'job_defaults': {'run': {'working-directory': '.release-source'}},
                                               'job_if': 'always() && !cancelled() && github.event_name == '
                                                         "'push' && needs.image_source.result == 'success' "
                                                         "&& needs.plan_and_reserve.result == 'success' && "
                                                         "needs.daemon_rollback.result == 'success' && "
                                                         '(needs.plan_and_reserve.outputs.legion_state == '
                                                         "'reserved' || "
                                                         'needs.plan_and_reserve.outputs.legion_state == '
                                                         "'skipped') && "
                                                         'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                               'job_needs': ['plan_and_reserve',
                                                             'image_source',
                                                             'daemon_rollback'],
                                               'job_outputs': {'image': '${{ steps.image.outputs.name }}',
                                                               'digest': '${{ steps.archive.outputs.digest '
                                                                         '}}'},
                                               'job_services': None,
                                               'job_strategy': None,
                                               'kind': 'run',
                                               'shell': None,
                                               'uses': None,
                                               'with': {},
                                               'workflow_defaults': None,
                                               'working_directory': None},
                                       'context': (54, 122, 97, 5, 84, 60, 106, 131, 116, 39)},
 'release.yaml:worker_image:version': {'kind': 'run',
                                       'pin': 'literal',
                                       'program': 'raw=$(jq -er --arg family legion -f '
                                                  '"$GITHUB_WORKSPACE/.github/scripts/release-version-args.jq" '
                                                  '"$GITHUB_WORKSPACE/.github/release-version-args.json")\n'
                                                  'mapfile -t args <<< "$raw"\n'
                                                  '"$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" '
                                                  'legion-v packages/daemon "$RUNNER_TEMP/release-notes.md" '
                                                  '"${args[@]}" >> "$GITHUB_OUTPUT"\n',
                                       'allowed_outputs': ('notes',
                                                           'previous',
                                                           'resolved_version',
                                                           'skip',
                                                           'superseded',
                                                           'tag',
                                                           'version'),
                                       'own': {'continue_on_error': None,
                                               'defaults_run_shell': None,
                                               'effective_shell': None,
                                               'effective_working_directory': '.release-source',
                                               'env.job': {'RELEASE_SHA': '${{ '
                                                                          'needs.image_source.outputs.commit '
                                                                          '}}',
                                                           'RELEASE_PLAN': '${{ '
                                                                           'needs.plan_and_reserve.outputs.plan '
                                                                           '}}'},
                                               'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                               'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                'GOPROXY': 'https://proxy.golang.org|direct'},
                                               'if': "github.event_name == 'workflow_dispatch'",
                                               'job_container': None,
                                               'job_continue_on_error': None,
                                               'job_defaults': {'run': {'working-directory': '.release-source'}},
                                               'job_if': 'always() && !cancelled() && github.event_name == '
                                                         "'push' && needs.image_source.result == 'success' "
                                                         "&& needs.plan_and_reserve.result == 'success' && "
                                                         "needs.daemon_rollback.result == 'success' && "
                                                         '(needs.plan_and_reserve.outputs.legion_state == '
                                                         "'reserved' || "
                                                         'needs.plan_and_reserve.outputs.legion_state == '
                                                         "'skipped') && "
                                                         'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                               'job_needs': ['plan_and_reserve',
                                                             'image_source',
                                                             'daemon_rollback'],
                                               'job_outputs': {'image': '${{ steps.image.outputs.name }}',
                                                               'digest': '${{ steps.archive.outputs.digest '
                                                                         '}}'},
                                               'job_services': None,
                                               'job_strategy': None,
                                               'kind': 'run',
                                               'shell': None,
                                               'uses': None,
                                               'with': {},
                                               'workflow_defaults': None,
                                               'working_directory': None},
                                       'context': (54, 122, 97, 5)},
 'release.yaml:worker_image:plugins': {'kind': 'run',
                                       'pin': 'literal',
                                       'program': 'resolved() {\n'
                                                  '  local family=$1 prefix=$2 package=$3 raw plan\n'
                                                  '  local -a args=()\n'
                                                  '  raw=$(jq -er --arg family "$family" -f '
                                                  '"$GITHUB_WORKSPACE/.github/scripts/release-version-args.jq" '
                                                  '"$GITHUB_WORKSPACE/.github/release-version-args.json") || '
                                                  'return 1\n'
                                                  '  mapfile -t args <<< "$raw" || return 1\n'
                                                  '  '
                                                  'plan=$("$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" '
                                                  '"$prefix" "$package" /dev/null "${args[@]}") || return 1\n'
                                                  '  awk -F= \'$1=="version" {v=$2} $1=="previous" {p=$2} '
                                                  'END {print v != "" ? v : p}\' <<< "$plan"\n'
                                                  '}\n'
                                                  'pi_envoy=$(resolved pi_envoy pi-envoy-v '
                                                  'packages/pi-envoy)\n'
                                                  'pi_legion=$(resolved pi_legion pi-legion-v '
                                                  'packages/pi-legion)\n'
                                                  'printf \'pi_envoy=%s\\npi_legion=%s\\n\' "$pi_envoy" '
                                                  '"$pi_legion" >> "$GITHUB_OUTPUT"\n',
                                       'allowed_outputs': ('notes',
                                                           'pi_envoy',
                                                           'pi_legion',
                                                           'previous',
                                                           'resolved_version',
                                                           'skip',
                                                           'superseded',
                                                           'tag',
                                                           'version'),
                                       'own': {'continue_on_error': None,
                                               'defaults_run_shell': None,
                                               'effective_shell': None,
                                               'effective_working_directory': '.release-source',
                                               'env.job': {'RELEASE_SHA': '${{ '
                                                                          'needs.image_source.outputs.commit '
                                                                          '}}',
                                                           'RELEASE_PLAN': '${{ '
                                                                           'needs.plan_and_reserve.outputs.plan '
                                                                           '}}'},
                                               'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                               'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                'GOPROXY': 'https://proxy.golang.org|direct'},
                                               'if': "github.event_name == 'workflow_dispatch'",
                                               'job_container': None,
                                               'job_continue_on_error': None,
                                               'job_defaults': {'run': {'working-directory': '.release-source'}},
                                               'job_if': 'always() && !cancelled() && github.event_name == '
                                                         "'push' && needs.image_source.result == 'success' "
                                                         "&& needs.plan_and_reserve.result == 'success' && "
                                                         "needs.daemon_rollback.result == 'success' && "
                                                         '(needs.plan_and_reserve.outputs.legion_state == '
                                                         "'reserved' || "
                                                         'needs.plan_and_reserve.outputs.legion_state == '
                                                         "'skipped') && "
                                                         'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                               'job_needs': ['plan_and_reserve',
                                                             'image_source',
                                                             'daemon_rollback'],
                                               'job_outputs': {'image': '${{ steps.image.outputs.name }}',
                                                               'digest': '${{ steps.archive.outputs.digest '
                                                                         '}}'},
                                               'job_services': None,
                                               'job_strategy': None,
                                               'kind': 'run',
                                               'shell': None,
                                               'uses': None,
                                               'with': {},
                                               'workflow_defaults': None,
                                               'working_directory': None},
                                       'context': (54, 122, 97, 5, 84)},
 'release.yaml:worker_image:worker_notices': {'kind': 'uses',
                                              'pin': None,
                                              'allowed_outputs': ('build-contexts',),
                                              'own': {'continue_on_error': None,
                                                      'defaults_run_shell': None,
                                                      'effective_shell': None,
                                                      'effective_working_directory': '.release-source',
                                                      'env.job': {'RELEASE_SHA': '${{ '
                                                                                 'needs.image_source.outputs.commit '
                                                                                 '}}',
                                                                  'RELEASE_PLAN': '${{ '
                                                                                  'needs.plan_and_reserve.outputs.plan '
                                                                                  '}}'},
                                                      'env.step': {},
                                                      'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                       'GOPROXY': 'https://proxy.golang.org|direct'},
                                                      'if': None,
                                                      'job_container': None,
                                                      'job_continue_on_error': None,
                                                      'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                      'job_if': 'always() && !cancelled() && '
                                                                "github.event_name == 'push' && "
                                                                "needs.image_source.result == 'success' && "
                                                                "needs.plan_and_reserve.result == 'success' "
                                                                '&& needs.daemon_rollback.result == '
                                                                "'success' && "
                                                                '(needs.plan_and_reserve.outputs.legion_state '
                                                                "== 'reserved' || "
                                                                'needs.plan_and_reserve.outputs.legion_state '
                                                                "== 'skipped') && "
                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                                      'job_needs': ['plan_and_reserve',
                                                                    'image_source',
                                                                    'daemon_rollback'],
                                                      'job_outputs': {'image': '${{ steps.image.outputs.name '
                                                                               '}}',
                                                                      'digest': '${{ '
                                                                                'steps.archive.outputs.digest '
                                                                                '}}'},
                                                      'job_services': None,
                                                      'job_strategy': None,
                                                      'kind': 'uses',
                                                      'shell': None,
                                                      'uses': './.github/actions/worker-notice-sources',
                                                      'with': {'source-directory': '.release-source'},
                                                      'workflow_defaults': None,
                                                      'working_directory': None},
                                              'context': (54, 122, 97)},
 'release.yaml:worker_image:contract_order': {'kind': 'run',
                                              'pin': 'literal',
                                              'program': 'stamp=$(bash scripts/daemon-contract-order.sh '
                                                         '--stamp "$RELEASE_SHA")\n'
                                                         'printf \'stamp=%s\\n\' "$stamp" >> '
                                                         '"$GITHUB_OUTPUT"\n',
                                              'allowed_outputs': ('stamp',),
                                              'own': {'continue_on_error': None,
                                                      'defaults_run_shell': None,
                                                      'effective_shell': None,
                                                      'effective_working_directory': '.release-source',
                                                      'env.job': {'RELEASE_SHA': '${{ '
                                                                                 'needs.image_source.outputs.commit '
                                                                                 '}}',
                                                                  'RELEASE_PLAN': '${{ '
                                                                                  'needs.plan_and_reserve.outputs.plan '
                                                                                  '}}'},
                                                      'env.step': {},
                                                      'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                       'GOPROXY': 'https://proxy.golang.org|direct'},
                                                      'if': "github.event_name == 'workflow_dispatch'",
                                                      'job_container': None,
                                                      'job_continue_on_error': None,
                                                      'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                      'job_if': 'always() && !cancelled() && '
                                                                "github.event_name == 'push' && "
                                                                "needs.image_source.result == 'success' && "
                                                                "needs.plan_and_reserve.result == 'success' "
                                                                '&& needs.daemon_rollback.result == '
                                                                "'success' && "
                                                                '(needs.plan_and_reserve.outputs.legion_state '
                                                                "== 'reserved' || "
                                                                'needs.plan_and_reserve.outputs.legion_state '
                                                                "== 'skipped') && "
                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                                      'job_needs': ['plan_and_reserve',
                                                                    'image_source',
                                                                    'daemon_rollback'],
                                                      'job_outputs': {'image': '${{ steps.image.outputs.name '
                                                                               '}}',
                                                                      'digest': '${{ '
                                                                                'steps.archive.outputs.digest '
                                                                                '}}'},
                                                      'job_services': None,
                                                      'job_strategy': None,
                                                      'kind': 'run',
                                                      'shell': None,
                                                      'uses': None,
                                                      'with': {},
                                                      'workflow_defaults': None,
                                                      'working_directory': None},
                                              'context': (54, 122, 97, 5, 84, 60, 106)},
 'release.yaml:worker_image_test:image': {'kind': 'run',
                                          'pin': 'literal',
                                          'program': 'image=$(.github/scripts/repo-paths.sh worker_image)\n'
                                                     'omp_pin=$(<.omp-pin)\n'
                                                     'printf \'omp_version=%s\\n\' "${omp_pin##*@}" >> '
                                                     '"$GITHUB_OUTPUT"\n'
                                                     'printf \'name=%s\\nlabel=%s\\n\' "$image" '
                                                     '"${VERSION:-sha-${RELEASE_SHA::12}}" >> '
                                                     '"$GITHUB_OUTPUT"\n'
                                                     'printf \'pi_legion=%s\\npi_envoy=%s\\n\' "$PI_LEGION" '
                                                     '"$PI_ENVOY" >> "$GITHUB_OUTPUT"\n',
                                          'allowed_outputs': ('label',
                                                              'name',
                                                              'omp_version',
                                                              'pi_envoy',
                                                              'pi_legion'),
                                          'own': {'continue_on_error': None,
                                                  'defaults_run_shell': None,
                                                  'effective_shell': None,
                                                  'effective_working_directory': '.release-source',
                                                  'env.job': {'RELEASE_SHA': '${{ '
                                                                             'needs.image_source.outputs.commit '
                                                                             '}}',
                                                              'RELEASE_PLAN': '{}'},
                                                  'env.step': {'VERSION': "${{ github.event_name == 'push' "
                                                                          '&& '
                                                                          'fromJSON(env.RELEASE_PLAN).legion.version '
                                                                          '|| steps.version.outputs.version '
                                                                          '}}',
                                                               'PI_LEGION': "${{ github.event_name == 'push' "
                                                                            '&& '
                                                                            'fromJSON(env.RELEASE_PLAN).pi_legion.resolved_version '
                                                                            '|| '
                                                                            'steps.plugins.outputs.pi_legion '
                                                                            '}}',
                                                               'PI_ENVOY': "${{ github.event_name == 'push' "
                                                                           '&& '
                                                                           'fromJSON(env.RELEASE_PLAN).pi_envoy.resolved_version '
                                                                           '|| '
                                                                           'steps.plugins.outputs.pi_envoy '
                                                                           '}}'},
                                                  'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                   'GOPROXY': 'https://proxy.golang.org|direct'},
                                                  'if': None,
                                                  'job_container': None,
                                                  'job_continue_on_error': None,
                                                  'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                  'job_if': 'always() && !cancelled() && github.event_name '
                                                            "== 'workflow_dispatch' && "
                                                            "needs.image_source.result == 'success' && "
                                                            "needs.daemon_rollback.result == 'success'",
                                                  'job_needs': ['image_source', 'daemon_rollback'],
                                                  'job_outputs': {'version': '${{ steps.image.outputs.label '
                                                                             '}}',
                                                                  'pi_legion': '${{ '
                                                                               'steps.image.outputs.pi_legion '
                                                                               '}}',
                                                                  'pi_envoy': '${{ '
                                                                              'steps.image.outputs.pi_envoy '
                                                                              '}}'},
                                                  'job_services': None,
                                                  'job_strategy': None,
                                                  'kind': 'run',
                                                  'shell': None,
                                                  'uses': None,
                                                  'with': {},
                                                  'workflow_defaults': None,
                                                  'working_directory': None},
                                          'context': (54, 122, 97, 5, 84, 60)},
 'release.yaml:worker_image_test:version': {'kind': 'run',
                                            'pin': 'literal',
                                            'program': 'raw=$(jq -er --arg family legion -f '
                                                       '"$GITHUB_WORKSPACE/.github/scripts/release-version-args.jq" '
                                                       '"$GITHUB_WORKSPACE/.github/release-version-args.json")\n'
                                                       'mapfile -t args <<< "$raw"\n'
                                                       '"$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" '
                                                       'legion-v packages/daemon '
                                                       '"$RUNNER_TEMP/release-notes.md" "${args[@]}" >> '
                                                       '"$GITHUB_OUTPUT"\n',
                                            'allowed_outputs': ('notes',
                                                                'previous',
                                                                'resolved_version',
                                                                'skip',
                                                                'superseded',
                                                                'tag',
                                                                'version'),
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': '.release-source',
                                                    'env.job': {'RELEASE_SHA': '${{ '
                                                                               'needs.image_source.outputs.commit '
                                                                               '}}',
                                                                'RELEASE_PLAN': '{}'},
                                                    'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                                    'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                     'GOPROXY': 'https://proxy.golang.org|direct'},
                                                    'if': "github.event_name == 'workflow_dispatch'",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                    'job_if': 'always() && !cancelled() && github.event_name '
                                                              "== 'workflow_dispatch' && "
                                                              "needs.image_source.result == 'success' && "
                                                              "needs.daemon_rollback.result == 'success'",
                                                    'job_needs': ['image_source', 'daemon_rollback'],
                                                    'job_outputs': {'version': '${{ '
                                                                               'steps.image.outputs.label }}',
                                                                    'pi_legion': '${{ '
                                                                                 'steps.image.outputs.pi_legion '
                                                                                 '}}',
                                                                    'pi_envoy': '${{ '
                                                                                'steps.image.outputs.pi_envoy '
                                                                                '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'run',
                                                    'shell': None,
                                                    'uses': None,
                                                    'with': {},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (54, 122, 97, 5)},
 'release.yaml:worker_image_test:plugins': {'kind': 'run',
                                            'pin': 'literal',
                                            'program': 'resolved() {\n'
                                                       '  local family=$1 prefix=$2 package=$3 raw plan\n'
                                                       '  local -a args=()\n'
                                                       '  raw=$(jq -er --arg family "$family" -f '
                                                       '"$GITHUB_WORKSPACE/.github/scripts/release-version-args.jq" '
                                                       '"$GITHUB_WORKSPACE/.github/release-version-args.json") '
                                                       '|| return 1\n'
                                                       '  mapfile -t args <<< "$raw" || return 1\n'
                                                       '  '
                                                       'plan=$("$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" '
                                                       '"$prefix" "$package" /dev/null "${args[@]}") || '
                                                       'return 1\n'
                                                       '  awk -F= \'$1=="version" {v=$2} $1=="previous" '
                                                       '{p=$2} END {print v != "" ? v : p}\' <<< "$plan"\n'
                                                       '}\n'
                                                       'pi_envoy=$(resolved pi_envoy pi-envoy-v '
                                                       'packages/pi-envoy)\n'
                                                       'pi_legion=$(resolved pi_legion pi-legion-v '
                                                       'packages/pi-legion)\n'
                                                       'printf \'pi_envoy=%s\\npi_legion=%s\\n\' "$pi_envoy" '
                                                       '"$pi_legion" >> "$GITHUB_OUTPUT"\n',
                                            'allowed_outputs': ('notes',
                                                                'pi_envoy',
                                                                'pi_legion',
                                                                'previous',
                                                                'resolved_version',
                                                                'skip',
                                                                'superseded',
                                                                'tag',
                                                                'version'),
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': '.release-source',
                                                    'env.job': {'RELEASE_SHA': '${{ '
                                                                               'needs.image_source.outputs.commit '
                                                                               '}}',
                                                                'RELEASE_PLAN': '{}'},
                                                    'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                                    'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                     'GOPROXY': 'https://proxy.golang.org|direct'},
                                                    'if': "github.event_name == 'workflow_dispatch'",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                    'job_if': 'always() && !cancelled() && github.event_name '
                                                              "== 'workflow_dispatch' && "
                                                              "needs.image_source.result == 'success' && "
                                                              "needs.daemon_rollback.result == 'success'",
                                                    'job_needs': ['image_source', 'daemon_rollback'],
                                                    'job_outputs': {'version': '${{ '
                                                                               'steps.image.outputs.label }}',
                                                                    'pi_legion': '${{ '
                                                                                 'steps.image.outputs.pi_legion '
                                                                                 '}}',
                                                                    'pi_envoy': '${{ '
                                                                                'steps.image.outputs.pi_envoy '
                                                                                '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'run',
                                                    'shell': None,
                                                    'uses': None,
                                                    'with': {},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (54, 122, 97, 5, 84)},
 'release.yaml:worker_image_test:worker_notices': {'kind': 'uses',
                                                   'pin': None,
                                                   'allowed_outputs': ('build-contexts',),
                                                   'own': {'continue_on_error': None,
                                                           'defaults_run_shell': None,
                                                           'effective_shell': None,
                                                           'effective_working_directory': '.release-source',
                                                           'env.job': {'RELEASE_SHA': '${{ '
                                                                                      'needs.image_source.outputs.commit '
                                                                                      '}}',
                                                                       'RELEASE_PLAN': '{}'},
                                                           'env.step': {},
                                                           'env.workflow': {'RELEASE_SHA': '${{ github.sha '
                                                                                           '}}',
                                                                            'GOPROXY': 'https://proxy.golang.org|direct'},
                                                           'if': None,
                                                           'job_container': None,
                                                           'job_continue_on_error': None,
                                                           'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                           'job_if': 'always() && !cancelled() && '
                                                                     'github.event_name == '
                                                                     "'workflow_dispatch' && "
                                                                     "needs.image_source.result == 'success' "
                                                                     '&& needs.daemon_rollback.result == '
                                                                     "'success'",
                                                           'job_needs': ['image_source', 'daemon_rollback'],
                                                           'job_outputs': {'version': '${{ '
                                                                                      'steps.image.outputs.label '
                                                                                      '}}',
                                                                           'pi_legion': '${{ '
                                                                                        'steps.image.outputs.pi_legion '
                                                                                        '}}',
                                                                           'pi_envoy': '${{ '
                                                                                       'steps.image.outputs.pi_envoy '
                                                                                       '}}'},
                                                           'job_services': None,
                                                           'job_strategy': None,
                                                           'kind': 'uses',
                                                           'shell': None,
                                                           'uses': './.github/actions/worker-notice-sources',
                                                           'with': {'source-directory': '.release-source'},
                                                           'workflow_defaults': None,
                                                           'working_directory': None},
                                                   'context': (54, 122, 97)},
 'release.yaml:worker_image_test:contract_order': {'kind': 'run',
                                                   'pin': 'literal',
                                                   'program': 'stamp=$(bash scripts/daemon-contract-order.sh '
                                                              '--stamp "$RELEASE_SHA")\n'
                                                              'printf \'stamp=%s\\n\' "$stamp" >> '
                                                              '"$GITHUB_OUTPUT"\n',
                                                   'allowed_outputs': ('stamp',),
                                                   'own': {'continue_on_error': None,
                                                           'defaults_run_shell': None,
                                                           'effective_shell': None,
                                                           'effective_working_directory': '.release-source',
                                                           'env.job': {'RELEASE_SHA': '${{ '
                                                                                      'needs.image_source.outputs.commit '
                                                                                      '}}',
                                                                       'RELEASE_PLAN': '{}'},
                                                           'env.step': {},
                                                           'env.workflow': {'RELEASE_SHA': '${{ github.sha '
                                                                                           '}}',
                                                                            'GOPROXY': 'https://proxy.golang.org|direct'},
                                                           'if': "github.event_name == 'workflow_dispatch'",
                                                           'job_container': None,
                                                           'job_continue_on_error': None,
                                                           'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                           'job_if': 'always() && !cancelled() && '
                                                                     'github.event_name == '
                                                                     "'workflow_dispatch' && "
                                                                     "needs.image_source.result == 'success' "
                                                                     '&& needs.daemon_rollback.result == '
                                                                     "'success'",
                                                           'job_needs': ['image_source', 'daemon_rollback'],
                                                           'job_outputs': {'version': '${{ '
                                                                                      'steps.image.outputs.label '
                                                                                      '}}',
                                                                           'pi_legion': '${{ '
                                                                                        'steps.image.outputs.pi_legion '
                                                                                        '}}',
                                                                           'pi_envoy': '${{ '
                                                                                       'steps.image.outputs.pi_envoy '
                                                                                       '}}'},
                                                           'job_services': None,
                                                           'job_strategy': None,
                                                           'kind': 'run',
                                                           'shell': None,
                                                           'uses': None,
                                                           'with': {},
                                                           'workflow_defaults': None,
                                                           'working_directory': None},
                                                   'context': (54, 122, 97, 5, 84, 60, 106)},
 'release.yaml:dist_build:archive': {'kind': 'run',
                                     'pin': 'literal',
                                     'program': 'test "$RELEASE_SHA" = "$(git rev-parse HEAD)"\n'
                                                'if [ "$GITHUB_EVENT_NAME" = push ]; then\n'
                                                '  test "$RELEASE_SHA" = "$GITHUB_SHA"\n'
                                                'fi\n'
                                                'GITHUB_SHA="$RELEASE_SHA" bash '
                                                'bazel/images/legion-dist/archive.sh '
                                                '"$RUNNER_TEMP/dist-input" "$RUNNER_TEMP" "$VERSION"\n'
                                                'digest=$(tar -xOf "$RUNNER_TEMP/dist.oci.tar" ./index.json '
                                                '|\n'
                                                "  jq -er '.manifests | select(length == 1) | .[0].digest | "
                                                'select(test("^sha256:[0-9a-f]{64}$"))\')\n'
                                                'image=$(.github/scripts/repo-paths.sh dist_image)\n'
                                                'printf \'image=%s\\ndigest=%s\\n\' "$image" "$digest" >> '
                                                '"$GITHUB_OUTPUT"\n',
                                     'allowed_outputs': ('digest', 'image'),
                                     'own': {'continue_on_error': None,
                                             'defaults_run_shell': None,
                                             'effective_shell': None,
                                             'effective_working_directory': '.release-source',
                                             'env.job': {'RELEASE_SHA': '${{ '
                                                                        'needs.image_source.outputs.commit '
                                                                        '}}',
                                                         'RELEASE_PLAN': '${{ '
                                                                         'needs.plan_and_reserve.outputs.plan '
                                                                         "|| '{}' }}",
                                                         'VERSION': "${{ github.event_name == 'push' && "
                                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                    '|| '
                                                                    'needs.worker_image_test.outputs.version '
                                                                    '}}'},
                                             'env.step': {},
                                             'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                              'GOPROXY': 'https://proxy.golang.org|direct'},
                                             'if': "steps.dist_recipe.outputs.present == 'true'",
                                             'job_container': None,
                                             'job_continue_on_error': None,
                                             'job_defaults': {'run': {'working-directory': '.release-source'}},
                                             'job_if': 'always() && !cancelled() && '
                                                       "needs.image_source.result == 'success' && "
                                                       "needs.daemon_rollback.result == 'success' && "
                                                       "((github.event_name == 'workflow_dispatch' && "
                                                       "needs.worker_image_test.result == 'success') || "
                                                       "(github.event_name == 'push' && "
                                                       "needs.plan_and_reserve.result == 'success' && "
                                                       'needs.plan_and_reserve.outputs.legion_state == '
                                                       "'reserved' && "
                                                       'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready))',
                                             'job_needs': ['plan_and_reserve',
                                                           'image_source',
                                                           'worker_image_test',
                                                           'daemon_rollback'],
                                             'job_outputs': {'image': '${{ steps.archive.outputs.image }}',
                                                             'digest': '${{ steps.archive.outputs.digest }}'},
                                             'job_services': None,
                                             'job_strategy': None,
                                             'kind': 'run',
                                             'shell': None,
                                             'uses': None,
                                             'with': {},
                                             'workflow_defaults': None,
                                             'working_directory': None},
                                     'context': (54, 122, 107, 90, 70, 80, 128)},
 'release.yaml:dist_build:dist_recipe': {'kind': 'run',
                                         'pin': 'literal',
                                         'program': 'recipe=bazel/images/legion-dist/BUILD.bazel\n'
                                                    'if [[ $GITHUB_EVENT_NAME == push || -e $recipe || -L '
                                                    '$recipe ]]; then\n'
                                                    '  echo \'present=true\' >> "$GITHUB_OUTPUT"\n'
                                                    'else\n'
                                                    '  echo \'present=false\' >> "$GITHUB_OUTPUT"\n'
                                                    "  echo 'The selected commit predates the distribution "
                                                    "image.'\n"
                                                    'fi\n',
                                         'allowed_outputs': ('present',),
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': 'bash',
                                                 'effective_working_directory': '.release-source',
                                                 'env.job': {'RELEASE_SHA': '${{ '
                                                                            'needs.image_source.outputs.commit '
                                                                            '}}',
                                                             'RELEASE_PLAN': '${{ '
                                                                             'needs.plan_and_reserve.outputs.plan '
                                                                             "|| '{}' }}",
                                                             'VERSION': "${{ github.event_name == 'push' && "
                                                                        'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                        '|| '
                                                                        'needs.worker_image_test.outputs.version '
                                                                        '}}'},
                                                 'env.step': {},
                                                 'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                  'GOPROXY': 'https://proxy.golang.org|direct'},
                                                 'if': None,
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                 'job_if': 'always() && !cancelled() && '
                                                           "needs.image_source.result == 'success' && "
                                                           "needs.daemon_rollback.result == 'success' && "
                                                           "((github.event_name == 'workflow_dispatch' && "
                                                           "needs.worker_image_test.result == 'success') || "
                                                           "(github.event_name == 'push' && "
                                                           "needs.plan_and_reserve.result == 'success' && "
                                                           'needs.plan_and_reserve.outputs.legion_state == '
                                                           "'reserved' && "
                                                           'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready))',
                                                 'job_needs': ['plan_and_reserve',
                                                               'image_source',
                                                               'worker_image_test',
                                                               'daemon_rollback'],
                                                 'job_outputs': {'image': '${{ steps.archive.outputs.image '
                                                                          '}}',
                                                                 'digest': '${{ steps.archive.outputs.digest '
                                                                           '}}'},
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'run',
                                                 'shell': 'bash',
                                                 'uses': None,
                                                 'with': {},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (54, 122)},
 'release.yaml:dist_build:notices': {'kind': 'uses',
                                     'pin': None,
                                     'allowed_outputs': ('build-contexts',),
                                     'own': {'continue_on_error': None,
                                             'defaults_run_shell': None,
                                             'effective_shell': None,
                                             'effective_working_directory': '.release-source',
                                             'env.job': {'RELEASE_SHA': '${{ '
                                                                        'needs.image_source.outputs.commit '
                                                                        '}}',
                                                         'RELEASE_PLAN': '${{ '
                                                                         'needs.plan_and_reserve.outputs.plan '
                                                                         "|| '{}' }}",
                                                         'VERSION': "${{ github.event_name == 'push' && "
                                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                    '|| '
                                                                    'needs.worker_image_test.outputs.version '
                                                                    '}}'},
                                             'env.step': {},
                                             'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                              'GOPROXY': 'https://proxy.golang.org|direct'},
                                             'if': "steps.dist_recipe.outputs.present == 'true'",
                                             'job_container': None,
                                             'job_continue_on_error': None,
                                             'job_defaults': {'run': {'working-directory': '.release-source'}},
                                             'job_if': 'always() && !cancelled() && '
                                                       "needs.image_source.result == 'success' && "
                                                       "needs.daemon_rollback.result == 'success' && "
                                                       "((github.event_name == 'workflow_dispatch' && "
                                                       "needs.worker_image_test.result == 'success') || "
                                                       "(github.event_name == 'push' && "
                                                       "needs.plan_and_reserve.result == 'success' && "
                                                       'needs.plan_and_reserve.outputs.legion_state == '
                                                       "'reserved' && "
                                                       'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready))',
                                             'job_needs': ['plan_and_reserve',
                                                           'image_source',
                                                           'worker_image_test',
                                                           'daemon_rollback'],
                                             'job_outputs': {'image': '${{ steps.archive.outputs.image }}',
                                                             'digest': '${{ steps.archive.outputs.digest }}'},
                                             'job_services': None,
                                             'job_strategy': None,
                                             'kind': 'uses',
                                             'shell': None,
                                             'uses': './.github/actions/worker-notice-sources',
                                             'with': {'source-directory': '.release-source',
                                                      'save-repository-cache': 'false'},
                                             'workflow_defaults': None,
                                             'working_directory': None},
                                     'context': (54, 122, 107)},
 'release.yaml:dist_build:contract_order': {'kind': 'run',
                                            'pin': 'literal',
                                            'program': 'stamp=$(bash scripts/daemon-contract-order.sh '
                                                       '--stamp "$RELEASE_SHA")\n'
                                                       'printf \'stamp=%s\\n\' "$stamp" >> '
                                                       '"$GITHUB_OUTPUT"\n',
                                            'allowed_outputs': ('stamp',),
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': '.release-source',
                                                    'env.job': {'RELEASE_SHA': '${{ '
                                                                               'needs.image_source.outputs.commit '
                                                                               '}}',
                                                                'RELEASE_PLAN': '${{ '
                                                                                'needs.plan_and_reserve.outputs.plan '
                                                                                "|| '{}' }}",
                                                                'VERSION': "${{ github.event_name == 'push' "
                                                                           '&& '
                                                                           'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                           '|| '
                                                                           'needs.worker_image_test.outputs.version '
                                                                           '}}'},
                                                    'env.step': {},
                                                    'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                     'GOPROXY': 'https://proxy.golang.org|direct'},
                                                    'if': "github.event_name == 'workflow_dispatch' && "
                                                          "steps.dist_recipe.outputs.present == 'true'",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': {'run': {'working-directory': '.release-source'}},
                                                    'job_if': 'always() && !cancelled() && '
                                                              "needs.image_source.result == 'success' && "
                                                              "needs.daemon_rollback.result == 'success' && "
                                                              "((github.event_name == 'workflow_dispatch' && "
                                                              "needs.worker_image_test.result == 'success') "
                                                              "|| (github.event_name == 'push' && "
                                                              "needs.plan_and_reserve.result == 'success' && "
                                                              'needs.plan_and_reserve.outputs.legion_state '
                                                              "== 'reserved' && "
                                                              'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready))',
                                                    'job_needs': ['plan_and_reserve',
                                                                  'image_source',
                                                                  'worker_image_test',
                                                                  'daemon_rollback'],
                                                    'job_outputs': {'image': '${{ '
                                                                             'steps.archive.outputs.image }}',
                                                                    'digest': '${{ '
                                                                              'steps.archive.outputs.digest '
                                                                              '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'run',
                                                    'shell': None,
                                                    'uses': None,
                                                    'with': {},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (54, 122, 107, 90)},
 'release.yaml:infra_check:provider': {'kind': 'run',
                                       'pin': 'literal',
                                       'program': 'version=$(jq -er .version '
                                                  'packages/envoy/infra/aws-provider/pins.json)\n'
                                                  'printf \'version=%s\\n\' "$version" >> "$GITHUB_OUTPUT"\n',
                                       'allowed_outputs': ('version',),
                                       'own': {'continue_on_error': None,
                                               'defaults_run_shell': None,
                                               'effective_shell': None,
                                               'effective_working_directory': None,
                                               'env.job': {},
                                               'env.step': {},
                                               'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                'GOPROXY': 'https://proxy.golang.org|direct'},
                                               'if': None,
                                               'job_container': None,
                                               'job_continue_on_error': None,
                                               'job_defaults': None,
                                               'job_if': 'always() && !cancelled() && github.event_name == '
                                                         "'push' && needs.plan_and_reserve.result == "
                                                         "'success' && "
                                                         'needs.plan_and_reserve.outputs.envoy_infra_state '
                                                         "== 'reserved'",
                                               'job_needs': 'plan_and_reserve',
                                               'job_outputs': {'provider_version': '${{ '
                                                                                   'steps.provider.outputs.version '
                                                                                   '}}'},
                                               'job_services': None,
                                               'job_strategy': None,
                                               'kind': 'run',
                                               'shell': None,
                                               'uses': None,
                                               'with': {},
                                               'workflow_defaults': None,
                                               'working_directory': None},
                                       'context': (44,)},
 'release.yaml:nats_hub_build:archive': {'kind': 'run',
                                         'pin': 'literal',
                                         'program': 'bazel build --config=ci //bazel/images/nats-hub:index\n'
                                                    'layout="$(bazel info --config=ci '
                                                    'execution_root)/$(bazel cquery --config=ci '
                                                    '--output=files //bazel/images/nats-hub:index)"\n'
                                                    "digest=$(jq -r '.manifests[0].digest' "
                                                    '"$layout/index.json")\n'
                                                    'if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then\n'
                                                    '  echo "::error::$layout/index.json names no sha256 '
                                                    'digest: $digest"\n'
                                                    '  exit 1\n'
                                                    'fi\n'
                                                    "# Bazel's layout is read-only; skopeo creates children "
                                                    "after applying each directory's mode.\n"
                                                    'tar -C "$layout" --dereference --mode=u+w -cf '
                                                    '"$RUNNER_TEMP/nats-hub.oci.tar" .\n'
                                                    'echo "digest=$digest" >> "$GITHUB_OUTPUT"\n'
                                                    'echo "nats-hub image index: $digest"\n',
                                         'allowed_outputs': ('digest',),
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'RELEASE_SHA': '${{ '
                                                                            'needs.image_source.outputs.commit '
                                                                            '}}'},
                                                 'env.step': {},
                                                 'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                  'GOPROXY': 'https://proxy.golang.org|direct'},
                                                 'if': None,
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': 'always() && !cancelled() && '
                                                           "needs.image_source.result == 'success' && "
                                                           "(github.event_name == 'workflow_dispatch' || "
                                                           "(github.event_name == 'push' && "
                                                           "needs.plan_and_reserve.result == 'success'))",
                                                 'job_needs': ['plan_and_reserve', 'image_source'],
                                                 'job_outputs': {'digest': '${{ steps.archive.outputs.digest '
                                                                           '}}'},
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'run',
                                                 'shell': None,
                                                 'uses': None,
                                                 'with': {},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (44, 41, 7)},
 'release.yaml:postgres_fixture_test:postgres_recipe': {'kind': 'run',
                                                        'pin': 'literal',
                                                        'program': 'recipe=bazel/images/postgres/BUILD.bazel\n'
                                                                   'if [[ -e $recipe || -L $recipe ]]; then\n'
                                                                   "  echo 'present=true' >> "
                                                                   '"$GITHUB_OUTPUT"\n'
                                                                   'else\n'
                                                                   "  echo 'present=false' >> "
                                                                   '"$GITHUB_OUTPUT"\n'
                                                                   "  echo 'The selected commit predates the "
                                                                   "PostgreSQL fixture.'\n"
                                                                   'fi\n',
                                                        'allowed_outputs': ('present',),
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': 'bash',
                                                                'effective_working_directory': None,
                                                                'env.job': {'RELEASE_SHA': '${{ '
                                                                                           'needs.image_source.outputs.commit '
                                                                                           '}}'},
                                                                'env.step': {},
                                                                'env.workflow': {'RELEASE_SHA': '${{ '
                                                                                                'github.sha '
                                                                                                '}}',
                                                                                 'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                'if': None,
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': 'always() && !cancelled() && '
                                                                          'github.event_name == '
                                                                          "'workflow_dispatch' && "
                                                                          'needs.image_source.result == '
                                                                          "'success'",
                                                                'job_needs': 'image_source',
                                                                'job_outputs': None,
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'run',
                                                                'shell': 'bash',
                                                                'uses': None,
                                                                'with': {},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (44,)},
 'release.yaml:loadtest_image_build:loadtest_recipe': {'kind': 'run',
                                                       'pin': 'literal',
                                                       'program': 'if [[ -e $LOADTEST_DOCKERFILE || -L '
                                                                  '$LOADTEST_DOCKERFILE ]]; then\n'
                                                                  "  echo 'present=true' >> "
                                                                  '"$GITHUB_OUTPUT"\n'
                                                                  'else\n'
                                                                  "  echo 'present=false' >> "
                                                                  '"$GITHUB_OUTPUT"\n'
                                                                  "  echo 'Skipping loadtest: the selected "
                                                                  "commit has no loadtest Dockerfile.'\n"
                                                                  'fi\n',
                                                       'allowed_outputs': ('present',),
                                                       'own': {'continue_on_error': None,
                                                               'defaults_run_shell': None,
                                                               'effective_shell': 'bash',
                                                               'effective_working_directory': None,
                                                               'env.job': {'RELEASE_SHA': '${{ '
                                                                                          'needs.image_source.outputs.commit '
                                                                                          '}}',
                                                                           'OCI_ARCHIVE': 'loadtest',
                                                                           'OCI_ARTIFACT': 'loadtest-oci',
                                                                           'LOADTEST_DOCKERFILE': 'packages/envoy/docker/loadtest.Dockerfile',
                                                                           'LOADTEST_SMOKE_IMAGE': 'legion-loadtest:smoke'},
                                                               'env.step': {},
                                                               'env.workflow': {'RELEASE_SHA': '${{ '
                                                                                               'github.sha '
                                                                                               '}}',
                                                                                'GOPROXY': 'https://proxy.golang.org|direct'},
                                                               'if': None,
                                                               'job_container': None,
                                                               'job_continue_on_error': None,
                                                               'job_defaults': None,
                                                               'job_if': 'always() && !cancelled() && '
                                                                         'github.event_name == '
                                                                         "'workflow_dispatch' && "
                                                                         'needs.image_source.result == '
                                                                         "'success'",
                                                               'job_needs': 'image_source',
                                                               'job_outputs': None,
                                                               'job_services': None,
                                                               'job_strategy': {'fail-fast': True,
                                                                                'matrix': {'include': [{'arch': 'amd64',
                                                                                                        'runner': 'ubuntu-24.04'},
                                                                                                       {'arch': 'arm64',
                                                                                                        'runner': 'ubuntu-24.04-arm'}]}},
                                                               'kind': 'run',
                                                               'shell': 'bash',
                                                               'uses': None,
                                                               'with': {},
                                                               'workflow_defaults': None,
                                                               'working_directory': None},
                                                       'context': (44,)},
 'release.yaml:postgres_fixture_build:archive': {'kind': 'run',
                                                 'pin': 'literal',
                                                 'program': 'target=//bazel/images/postgres:index\n'
                                                            'bazel test --config=ci '
                                                            '//bazel/images/postgres:postgres_index_test\n'
                                                            'layout="$(bazel info --config=ci '
                                                            'execution_root)/$(bazel cquery --config=ci '
                                                            '--output=files "$target")"\n'
                                                            "digest=$(jq -er '.manifests[0].digest | "
                                                            'select(test("^sha256:[0-9a-f]{64}$"))\' '
                                                            '"$layout/index.json")\n'
                                                            'tar -C "$layout" --dereference --mode=u+w -cf '
                                                            '"$RUNNER_TEMP/postgres-fixture.oci.tar" .\n'
                                                            'printf \'digest=%s\\n\' "$digest" >> '
                                                            '"$GITHUB_OUTPUT"\n',
                                                 'allowed_outputs': ('digest',),
                                                 'own': {'continue_on_error': None,
                                                         'defaults_run_shell': None,
                                                         'effective_shell': None,
                                                         'effective_working_directory': None,
                                                         'env.job': {'RELEASE_SHA': '${{ '
                                                                                    'needs.image_source.outputs.commit '
                                                                                    '}}'},
                                                         'env.step': {},
                                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                                         'if': None,
                                                         'job_container': None,
                                                         'job_continue_on_error': None,
                                                         'job_defaults': None,
                                                         'job_if': 'always() && !cancelled() && '
                                                                   "github.event_name == 'push' && "
                                                                   'needs.plan_and_reserve.result == '
                                                                   "'success' && needs.image_source.result "
                                                                   "== 'success'",
                                                         'job_needs': ['plan_and_reserve', 'image_source'],
                                                         'job_outputs': {'digest': '${{ '
                                                                                   'steps.archive.outputs.digest '
                                                                                   '}}'},
                                                         'job_services': None,
                                                         'job_strategy': None,
                                                         'kind': 'run',
                                                         'shell': None,
                                                         'uses': None,
                                                         'with': {},
                                                         'workflow_defaults': None,
                                                         'working_directory': None},
                                                 'context': (42, 44, 112, 19)},
 'worker-image.yaml:publish:worker_ready': {'kind': 'run',
                                            'pin': 'literal',
                                            'program': 'echo \'ready=true\' >> "$GITHUB_OUTPUT"',
                                            'allowed_outputs': ('ready',),
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': None,
                                                    'env.job': {'PI_ENVOY': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                            '}}',
                                                                'PI_LEGION': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                             '}}',
                                                                'PI_DISPATCH': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                               '}}',
                                                                'CLAUDE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                          '}}',
                                                                'PI_ENVOY_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                  '}}',
                                                                'PI_LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                   '}}',
                                                                'PI_DISPATCH_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                     '}}',
                                                                'CLAUDE_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                '}}',
                                                                'LEGION_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                '}}'},
                                                    'env.step': {},
                                                    'env.workflow': {},
                                                    'if': '!cancelled() && steps.validated.outcome == '
                                                          "'success' && steps.source.outcome == 'success' && "
                                                          "steps.source.outputs.current == 'true' && "
                                                          "steps.source.outputs.pi_envoy == 'true' && "
                                                          "steps.source.outputs.pi_legion == 'true' && "
                                                          "steps.source.outputs.claude == 'true' && "
                                                          'fromJSON(inputs.builds).worker_image.result == '
                                                          "'success' && "
                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion_embed_ready '
                                                          "&& (env.LEGION_STATE == 'reserved' || "
                                                          "env.LEGION_STATE == 'skipped') && "
                                                          "(env.PI_ENVOY_STATE == 'skipped' || "
                                                          "(env.PI_ENVOY_STATE == 'reserved' && "
                                                          "steps.pi_envoy_release.outcome == 'success')) && "
                                                          "(env.PI_LEGION_STATE == 'skipped' || "
                                                          "(env.PI_LEGION_STATE == 'reserved' && "
                                                          "steps.pi_legion_release.outcome == 'success')) && "
                                                          "(env.CLAUDE_STATE == 'skipped' || "
                                                          "(env.CLAUDE_STATE == 'reserved' && "
                                                          "steps.claude_names.outcome == 'success'))",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': None,
                                                    'job_if': None,
                                                    'job_needs': None,
                                                    'job_outputs': {'worker': '${{ '
                                                                              'steps.worker_ready.outputs.ready '
                                                                              '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'run',
                                                    'shell': None,
                                                    'uses': None,
                                                    'with': {},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (69,
                                                        45,
                                                        104,
                                                        100,
                                                        82,
                                                        8,
                                                        55,
                                                        32,
                                                        64,
                                                        33,
                                                        4,
                                                        52,
                                                        15,
                                                        6,
                                                        48,
                                                        1,
                                                        108,
                                                        71,
                                                        92,
                                                        13,
                                                        40,
                                                        98,
                                                        78,
                                                        27,
                                                        35,
                                                        20,
                                                        43,
                                                        101,
                                                        0,
                                                        66,
                                                        49)},
 'worker-image.yaml:publish:source': {'kind': 'run',
                                      'pin': 'digest+anchor',
                                      'program_sha256': '2186a9f4406f5bd52650e9df66f6392622511a9e2b3ccfaf26e92cb58cbaf140',
                                      'allowed_outputs': ('claude',
                                                          'current',
                                                          'pi_dispatch',
                                                          'pi_envoy',
                                                          'pi_legion'),
                                      'own': {'continue_on_error': None,
                                              'defaults_run_shell': None,
                                              'effective_shell': None,
                                              'effective_working_directory': None,
                                              'env.job': {'PI_ENVOY': '${{ '
                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                      '}}',
                                                          'PI_LEGION': '${{ '
                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                       '}}',
                                                          'PI_DISPATCH': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                         '}}',
                                                          'CLAUDE': '${{ '
                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                    '}}',
                                                          'PI_ENVOY_STATE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                            '}}',
                                                          'PI_LEGION_STATE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                             '}}',
                                                          'PI_DISPATCH_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                               '}}',
                                                          'CLAUDE_STATE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                          '}}',
                                                          'LEGION_STATE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                          '}}'},
                                              'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                           'PLAN': '${{ '
                                                                   'fromJSON(inputs.builds).plan_and_reserve.outputs.plan '
                                                                   '}}',
                                                           'LEGION_TAG_PREFIX': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag_prefix '
                                                                                '}}',
                                                           'PI_ENVOY_TAG_PREFIX': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.tag_prefix '
                                                                                  '}}',
                                                           'PI_LEGION_TAG_PREFIX': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.tag_prefix '
                                                                                   '}}',
                                                           'PI_DISPATCH_TAG_PREFIX': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.tag_prefix '
                                                                                     '}}',
                                                           'CLAUDE_TAG_PREFIX': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.tag_prefix '
                                                                                '}}'},
                                              'env.workflow': {},
                                              'if': None,
                                              'job_container': None,
                                              'job_continue_on_error': None,
                                              'job_defaults': None,
                                              'job_if': None,
                                              'job_needs': None,
                                              'job_outputs': {'worker': '${{ '
                                                                        'steps.worker_ready.outputs.ready '
                                                                        '}}'},
                                              'job_services': None,
                                              'job_strategy': None,
                                              'kind': 'run',
                                              'shell': None,
                                              'uses': None,
                                              'with': {},
                                              'workflow_defaults': None,
                                              'working_directory': None},
                                      'context': (69, 45, 104)},
 'worker-image.yaml:publish:pi_dispatch_exists': {'kind': 'run',
                                                  'pin': 'literal',
                                                  'program': 'exists=$("$GITHUB_WORKSPACE/.github/scripts/release-npm-package-exists.sh" '
                                                             '@sjawhar/pi-dispatch)\n'
                                                             'if [ "$exists" = true ]; then\n'
                                                             "  printf 'eligible=true\\n' >> "
                                                             '"$GITHUB_OUTPUT"\n'
                                                             'else\n'
                                                             '  echo "::notice::@sjawhar/pi-dispatch is not '
                                                             'on npm: its first version is published by '
                                                             'hand, so this release publishes nothing (it '
                                                             'planned $PI_DISPATCH)"\n'
                                                             'fi\n',
                                                  'allowed_outputs': ('eligible',),
                                                  'own': {'continue_on_error': None,
                                                          'defaults_run_shell': None,
                                                          'effective_shell': None,
                                                          'effective_working_directory': None,
                                                          'env.job': {'PI_ENVOY': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                  '}}',
                                                                      'PI_LEGION': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                   '}}',
                                                                      'PI_DISPATCH': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                     '}}',
                                                                      'CLAUDE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                '}}',
                                                                      'PI_ENVOY_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                        '}}',
                                                                      'PI_LEGION_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                         '}}',
                                                                      'PI_DISPATCH_STATE': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                           '}}',
                                                                      'CLAUDE_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                      '}}',
                                                                      'LEGION_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                      '}}'},
                                                          'env.step': {},
                                                          'env.workflow': {},
                                                          'if': '!cancelled() && steps.source.outcome == '
                                                                "'success' && "
                                                                "steps.source.outputs.pi_dispatch == 'true' "
                                                                "&& steps.npm.outcome == 'success' && "
                                                                'steps.pi_dispatch_names.outcome == '
                                                                "'success' && "
                                                                'steps.download_pi_dispatch_notes.outcome == '
                                                                "'success' && "
                                                                '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes '
                                                                "== 'false' || "
                                                                'steps.pi_dispatch_notes.outcome == '
                                                                "'success')",
                                                          'job_container': None,
                                                          'job_continue_on_error': None,
                                                          'job_defaults': None,
                                                          'job_if': None,
                                                          'job_needs': None,
                                                          'job_outputs': {'worker': '${{ '
                                                                                    'steps.worker_ready.outputs.ready '
                                                                                    '}}'},
                                                          'job_services': None,
                                                          'job_strategy': None,
                                                          'kind': 'run',
                                                          'shell': None,
                                                          'uses': None,
                                                          'with': {},
                                                          'workflow_defaults': None,
                                                          'working_directory': None},
                                                  'context': (69,
                                                              45,
                                                              104,
                                                              100,
                                                              82,
                                                              8,
                                                              55,
                                                              32,
                                                              64,
                                                              33,
                                                              4,
                                                              52,
                                                              15,
                                                              6,
                                                              48,
                                                              1,
                                                              108,
                                                              71,
                                                              92,
                                                              13,
                                                              40,
                                                              98)},
 'worker-image.yaml:publish_worker:source': {'kind': 'run',
                                             'pin': 'digest+anchor',
                                             'program_sha256': '4145cad97895801990c7fb20fe2cf37ad04f7bab5d1743cfd90389dfad40ef45',
                                             'allowed_outputs': ('current',),
                                             'own': {'continue_on_error': None,
                                                     'defaults_run_shell': None,
                                                     'effective_shell': None,
                                                     'effective_working_directory': None,
                                                     'env.job': {'LEGION': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                           '}}',
                                                                 'LEGION_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                 '}}',
                                                                 'WORKER_IMAGE': '${{ '
                                                                                 'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                 '}}',
                                                                 'WORKER_DIGEST': '${{ '
                                                                                  'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                  '}}',
                                                                 'DIST_IMAGE': '${{ '
                                                                               'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                               '}}',
                                                                 'DIST_DIGEST': '${{ '
                                                                                'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                '}}'},
                                                     'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                  'PLAN': '${{ '
                                                                          'fromJSON(inputs.builds).plan_and_reserve.outputs.plan '
                                                                          '}}',
                                                                  'LEGION_TAG_PREFIX': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag_prefix '
                                                                                       '}}'},
                                                     'env.workflow': {},
                                                     'if': None,
                                                     'job_container': None,
                                                     'job_continue_on_error': None,
                                                     'job_defaults': None,
                                                     'job_if': '${{ !cancelled() && '
                                                               "needs.publish.outputs.worker == 'true' }}",
                                                     'job_needs': 'publish',
                                                     'job_outputs': None,
                                                     'job_services': None,
                                                     'job_strategy': None,
                                                     'kind': 'run',
                                                     'shell': None,
                                                     'uses': None,
                                                     'with': {},
                                                     'workflow_defaults': None,
                                                     'working_directory': None},
                                             'context': (69, 89)},
 'worker-image.yaml:publish_worker:held': {'kind': 'run',
                                           'pin': 'literal',
                                           'program': 'held=$("$GITHUB_WORKSPACE/.github/scripts/release-registry-image.sh" '
                                                      '"$WORKER_IMAGE:sha-${GITHUB_SHA::12}" '
                                                      'worker-image.yaml "$WORKER_DIGEST")\n'
                                                      'if [ -n "$held" ]; then\n'
                                                      '  echo \'present=true\' >> "$GITHUB_OUTPUT"\n'
                                                      'fi\n',
                                           'allowed_outputs': ('present',),
                                           'own': {'continue_on_error': None,
                                                   'defaults_run_shell': None,
                                                   'effective_shell': None,
                                                   'effective_working_directory': None,
                                                   'env.job': {'LEGION': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                         '}}',
                                                               'LEGION_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                               '}}',
                                                               'WORKER_IMAGE': '${{ '
                                                                               'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                               '}}',
                                                               'WORKER_DIGEST': '${{ '
                                                                                'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                '}}',
                                                               'DIST_IMAGE': '${{ '
                                                                             'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                             '}}',
                                                               'DIST_DIGEST': '${{ '
                                                                              'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                              '}}'},
                                                   'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                                   'env.workflow': {},
                                                   'if': '${{ !cancelled() && steps.worker_registry.outcome '
                                                         "== 'success' }}",
                                                   'job_container': None,
                                                   'job_continue_on_error': None,
                                                   'job_defaults': None,
                                                   'job_if': '${{ !cancelled() && '
                                                             "needs.publish.outputs.worker == 'true' }}",
                                                   'job_needs': 'publish',
                                                   'job_outputs': None,
                                                   'job_services': None,
                                                   'job_strategy': None,
                                                   'kind': 'run',
                                                   'shell': None,
                                                   'uses': None,
                                                   'with': {},
                                                   'workflow_defaults': None,
                                                   'working_directory': None},
                                           'context': (69, 89, 46, 28)},
 'worker-image.yaml:publish_worker:legion_source': {'kind': 'run',
                                                    'pin': 'literal',
                                                    'program': 'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" '
                                                               '"$RELEASE_TAG_PREFIX" --tag "$RELEASE_TAG")\n'
                                                               'case "$result" in\n'
                                                               "  current=true|current=false) printf '%s\\n' "
                                                               '"$result" >> "$GITHUB_OUTPUT" ;;\n'
                                                               '  *) exit 1 ;;\n'
                                                               'esac\n',
                                                    'allowed_outputs': ('current',),
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                  '}}',
                                                                        'LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                        '}}',
                                                                        'WORKER_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                        '}}',
                                                                        'WORKER_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                         '}}',
                                                                        'DIST_IMAGE': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                      '}}',
                                                                        'DIST_DIGEST': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                       '}}'},
                                                            'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                         'RELEASE_TAG_PREFIX': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag_prefix '
                                                                                               '}}',
                                                                         'RELEASE_TAG': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag '
                                                                                        '}}'},
                                                            'env.workflow': {},
                                                            'if': '${{ !cancelled() && '
                                                                  "steps.legion_assets.outcome == 'success' "
                                                                  '}}',
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': '${{ !cancelled() && '
                                                                      'needs.publish.outputs.worker == '
                                                                      "'true' }}",
                                                            'job_needs': 'publish',
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'run',
                                                            'shell': None,
                                                            'uses': None,
                                                            'with': {},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69,
                                                                89,
                                                                46,
                                                                28,
                                                                95,
                                                                25,
                                                                47,
                                                                85,
                                                                14,
                                                                58,
                                                                79,
                                                                136,
                                                                135)},
 'worker-image.yaml:publish_worker:dist_held': {'kind': 'run',
                                                'pin': 'literal',
                                                'program': 'gh api '
                                                           '"repos/$GITHUB_REPOSITORY/releases/tags/$RELEASE_TAG" '
                                                           '\\\n'
                                                           "  --jq '.draft == false and .prerelease == "
                                                           "false' | grep -Fx true\n"
                                                           'held=$("$GITHUB_WORKSPACE/.github/scripts/release-registry-image.sh" '
                                                           '"$DIST_IMAGE:$LEGION" worker-image.yaml '
                                                           '"$DIST_DIGEST")\n'
                                                           'if [ -n "$held" ]; then\n'
                                                           '  echo \'present=true\' >> "$GITHUB_OUTPUT"\n'
                                                           'fi\n',
                                                'allowed_outputs': ('present',),
                                                'own': {'continue_on_error': None,
                                                        'defaults_run_shell': None,
                                                        'effective_shell': None,
                                                        'effective_working_directory': None,
                                                        'env.job': {'LEGION': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                              '}}',
                                                                    'LEGION_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                    '}}',
                                                                    'WORKER_IMAGE': '${{ '
                                                                                    'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                    '}}',
                                                                    'WORKER_DIGEST': '${{ '
                                                                                     'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                     '}}',
                                                                    'DIST_IMAGE': '${{ '
                                                                                  'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                  '}}',
                                                                    'DIST_DIGEST': '${{ '
                                                                                   'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                   '}}'},
                                                        'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                     'RELEASE_TAG': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag '
                                                                                    '}}'},
                                                        'env.workflow': {},
                                                        'if': '!cancelled() && steps.source.outcome == '
                                                              "'success' && steps.source.outputs.current == "
                                                              "'true' && steps.legion_source.outputs.current "
                                                              "== 'true' && steps.legion_release.outcome == "
                                                              "'success' && "
                                                              'fromJSON(inputs.builds).dist_build.result == '
                                                              "'success'",
                                                        'job_container': None,
                                                        'job_continue_on_error': None,
                                                        'job_defaults': None,
                                                        'job_if': '${{ !cancelled() && '
                                                                  "needs.publish.outputs.worker == 'true' }}",
                                                        'job_needs': 'publish',
                                                        'job_outputs': None,
                                                        'job_services': None,
                                                        'job_strategy': None,
                                                        'kind': 'run',
                                                        'shell': None,
                                                        'uses': None,
                                                        'with': {},
                                                        'workflow_defaults': None,
                                                        'working_directory': None},
                                                'context': (69,
                                                            89,
                                                            46,
                                                            28,
                                                            95,
                                                            25,
                                                            47,
                                                            85,
                                                            14,
                                                            58,
                                                            79,
                                                            136,
                                                            135,
                                                            111,
                                                            16,
                                                            21,
                                                            51,
                                                            50)},
 'release-envoy-listener.yaml:publish_indexes:image': {'kind': 'run',
                                                       'pin': 'literal',
                                                       'program': 'image=$("$GITHUB_WORKSPACE/.github/scripts/repo-paths.sh" '
                                                                  'envoy_image)\n'
                                                                  'printf \'name=%s\\n\' "$image" >> '
                                                                  '"$GITHUB_OUTPUT"\n',
                                                       'allowed_outputs': ('name',),
                                                       'own': {'continue_on_error': None,
                                                               'defaults_run_shell': None,
                                                               'effective_shell': None,
                                                               'effective_working_directory': None,
                                                               'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                               'env.step': {},
                                                               'env.workflow': {},
                                                               'if': None,
                                                               'job_container': None,
                                                               'job_continue_on_error': None,
                                                               'job_defaults': None,
                                                               'job_if': "github.event_name == 'push'",
                                                               'job_needs': None,
                                                               'job_outputs': {'image': '${{ '
                                                                                        'steps.image.outputs.name '
                                                                                        '}}',
                                                                               'digest': '${{ '
                                                                                         'steps.listener.outputs.digest '
                                                                                         '}}'},
                                                               'job_services': None,
                                                               'job_strategy': None,
                                                               'kind': 'run',
                                                               'shell': None,
                                                               'uses': None,
                                                               'with': {},
                                                               'workflow_defaults': None,
                                                               'working_directory': None},
                                                       'context': (69, 11, 76, 99, 113, 62)},
 'release-envoy-listener.yaml:publish_indexes:listener': {'kind': 'run',
                                                          'pin': 'literal',
                                                          'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" '
                                                                     '"$IMAGE" '
                                                                     '"$RUNNER_TEMP"/oci/envoy-{amd64,arm64}.oci.tar '
                                                                     '>> "$GITHUB_OUTPUT"',
                                                          'allowed_outputs': ('digest', 'signed'),
                                                          'own': {'continue_on_error': None,
                                                                  'defaults_run_shell': None,
                                                                  'effective_shell': None,
                                                                  'effective_working_directory': None,
                                                                  'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                                  'env.step': {'GH_TOKEN': '${{ github.token '
                                                                                           '}}',
                                                                               'IMAGE': '${{ '
                                                                                        'steps.image.outputs.name '
                                                                                        '}}'},
                                                                  'env.workflow': {},
                                                                  'if': "inputs.version == '' || "
                                                                        "(steps.source.outcome == 'success' "
                                                                        '&& steps.source.outputs.current == '
                                                                        "'true')",
                                                                  'job_container': None,
                                                                  'job_continue_on_error': None,
                                                                  'job_defaults': None,
                                                                  'job_if': "github.event_name == 'push'",
                                                                  'job_needs': None,
                                                                  'job_outputs': {'image': '${{ '
                                                                                           'steps.image.outputs.name '
                                                                                           '}}',
                                                                                  'digest': '${{ '
                                                                                            'steps.listener.outputs.digest '
                                                                                            '}}'},
                                                                  'job_services': None,
                                                                  'job_strategy': None,
                                                                  'kind': 'run',
                                                                  'shell': None,
                                                                  'uses': None,
                                                                  'with': {},
                                                                  'workflow_defaults': None,
                                                                  'working_directory': None},
                                                          'context': (69, 11, 76, 99, 113, 62, 67)},
 'release-envoy-listener.yaml:publish_indexes:source': {'kind': 'run',
                                                        'pin': 'literal',
                                                        'program': 'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" '
                                                                   '"$RELEASE_TAG_PREFIX" --tag '
                                                                   '"$RELEASE_TAG")\n'
                                                                   'case "$result" in\n'
                                                                   '  current=true|current=false) printf '
                                                                   '\'%s\\n\' "$result" >> "$GITHUB_OUTPUT" '
                                                                   ';;\n'
                                                                   '  *) exit 1 ;;\n'
                                                                   'esac\n',
                                                        'allowed_outputs': ('current',),
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': None,
                                                                'effective_working_directory': None,
                                                                'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                                'env.step': {'GH_TOKEN': '${{ github.token '
                                                                                         '}}',
                                                                             'RELEASE_TAG_PREFIX': '${{ '
                                                                                                   'fromJSON(inputs.release_plan).tag_prefix '
                                                                                                   '}}',
                                                                             'RELEASE_TAG': '${{ '
                                                                                            'fromJSON(inputs.release_plan).tag '
                                                                                            '}}'},
                                                                'env.workflow': {},
                                                                'if': "inputs.version != ''",
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': "github.event_name == 'push'",
                                                                'job_needs': None,
                                                                'job_outputs': {'image': '${{ '
                                                                                         'steps.image.outputs.name '
                                                                                         '}}',
                                                                                'digest': '${{ '
                                                                                          'steps.listener.outputs.digest '
                                                                                          '}}'},
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'run',
                                                                'shell': None,
                                                                'uses': None,
                                                                'with': {},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (69, 11)},
 'release-envoy-listener.yaml:publish_indexes:merge_window': {'kind': 'run',
                                                              'pin': 'literal',
                                                              'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" '
                                                                         '"$IMAGE-merge-window" '
                                                                         '"$RUNNER_TEMP"/oci/envoy-merge-window-{amd64,arm64}.oci.tar '
                                                                         '>> "$GITHUB_OUTPUT"',
                                                              'allowed_outputs': ('digest', 'signed'),
                                                              'own': {'continue_on_error': None,
                                                                      'defaults_run_shell': None,
                                                                      'effective_shell': None,
                                                                      'effective_working_directory': None,
                                                                      'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                                      'env.step': {'GH_TOKEN': '${{ '
                                                                                               'github.token '
                                                                                               '}}',
                                                                                   'IMAGE': '${{ '
                                                                                            'steps.image.outputs.name '
                                                                                            '}}'},
                                                                      'env.workflow': {},
                                                                      'if': "inputs.version == '' || "
                                                                            '(steps.source.outcome == '
                                                                            "'success' && "
                                                                            'steps.source.outputs.current == '
                                                                            "'true')",
                                                                      'job_container': None,
                                                                      'job_continue_on_error': None,
                                                                      'job_defaults': None,
                                                                      'job_if': "github.event_name == 'push'",
                                                                      'job_needs': None,
                                                                      'job_outputs': {'image': '${{ '
                                                                                               'steps.image.outputs.name '
                                                                                               '}}',
                                                                                      'digest': '${{ '
                                                                                                'steps.listener.outputs.digest '
                                                                                                '}}'},
                                                                      'job_services': None,
                                                                      'job_strategy': None,
                                                                      'kind': 'run',
                                                                      'shell': None,
                                                                      'uses': None,
                                                                      'with': {},
                                                                      'workflow_defaults': None,
                                                                      'working_directory': None},
                                                              'context': (69, 11, 76, 99, 113, 62, 67, 87)},
 'release-envoy-listener.yaml:publish_indexes:intake': {'kind': 'run',
                                                        'pin': 'literal',
                                                        'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" '
                                                                   '"$IMAGE-intake-receiver" '
                                                                   '"$RUNNER_TEMP"/oci/envoy-intake-receiver-{amd64,arm64}.oci.tar '
                                                                   '>> "$GITHUB_OUTPUT"',
                                                        'allowed_outputs': ('digest', 'signed'),
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': None,
                                                                'effective_working_directory': None,
                                                                'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                                'env.step': {'GH_TOKEN': '${{ github.token '
                                                                                         '}}',
                                                                             'IMAGE': '${{ '
                                                                                      'steps.image.outputs.name '
                                                                                      '}}'},
                                                                'env.workflow': {},
                                                                'if': "inputs.version == '' || "
                                                                      "(steps.source.outcome == 'success' && "
                                                                      'steps.source.outputs.current == '
                                                                      "'true')",
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': "github.event_name == 'push'",
                                                                'job_needs': None,
                                                                'job_outputs': {'image': '${{ '
                                                                                         'steps.image.outputs.name '
                                                                                         '}}',
                                                                                'digest': '${{ '
                                                                                          'steps.listener.outputs.digest '
                                                                                          '}}'},
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'run',
                                                                'shell': None,
                                                                'uses': None,
                                                                'with': {},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (69, 11, 76, 99, 113, 62, 67, 87, 10)},
 'release-envoy-listener.yaml:publish:source': {'kind': 'run',
                                                'pin': 'literal',
                                                'program': 'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" '
                                                           '"$RELEASE_TAG_PREFIX" --tag "$RELEASE_TAG")\n'
                                                           'case "$result" in\n'
                                                           "  current=true|current=false) printf '%s\\n' "
                                                           '"$result" >> "$GITHUB_OUTPUT" ;;\n'
                                                           '  *) exit 1 ;;\n'
                                                           'esac\n',
                                                'allowed_outputs': ('current',),
                                                'own': {'continue_on_error': None,
                                                        'defaults_run_shell': None,
                                                        'effective_shell': None,
                                                        'effective_working_directory': None,
                                                        'env.job': {'VERSION': '${{ inputs.version }}'},
                                                        'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                     'RELEASE_TAG_PREFIX': '${{ '
                                                                                           'fromJSON(inputs.release_plan).tag_prefix '
                                                                                           '}}',
                                                                     'RELEASE_TAG': '${{ '
                                                                                    'fromJSON(inputs.release_plan).tag '
                                                                                    '}}'},
                                                        'env.workflow': {},
                                                        'if': None,
                                                        'job_container': None,
                                                        'job_continue_on_error': None,
                                                        'job_defaults': None,
                                                        'job_if': 'always() && !cancelled() && '
                                                                  "github.event_name == 'push' && "
                                                                  "inputs.version != '' && "
                                                                  "needs.publish_indexes.result == 'success' "
                                                                  '&& needs.publish_indexes.outputs.digest '
                                                                  "!= ''",
                                                        'job_needs': 'publish_indexes',
                                                        'job_outputs': None,
                                                        'job_services': None,
                                                        'job_strategy': None,
                                                        'kind': 'run',
                                                        'shell': None,
                                                        'uses': None,
                                                        'with': {},
                                                        'workflow_defaults': None,
                                                        'working_directory': None},
                                                'context': (69, 11)},
 'release-envoy-listener.yaml:publish_test_images:source': {'kind': 'run',
                                                            'pin': 'literal',
                                                            'program': "title_pattern='^Test images · "
                                                                       "([0-9a-f]{40})( · .*)?$'\n"
                                                                       'if [[ $BUILD_BRANCH != main || ! '
                                                                       '$BUILD_TITLE =~ $title_pattern ]]; '
                                                                       'then\n'
                                                                       '  echo "::error::The build run does '
                                                                       'not identify a test image source '
                                                                       'selected on main."\n'
                                                                       '  exit 1\n'
                                                                       'fi\n'
                                                                       "printf 'commit=%s\\n' "
                                                                       '"${BASH_REMATCH[1]}" >> '
                                                                       '"$GITHUB_OUTPUT"\n'
                                                                       'printf "[Image build](%s) selected '
                                                                       '\\`%s\\`.\\n\\n" "$BUILD_URL" '
                                                                       '"${BASH_REMATCH[1]}" >> '
                                                                       '"$GITHUB_STEP_SUMMARY"\n'
                                                                       "target_pattern=' · checked against "
                                                                       "(legion-v[0-9]+\\.[0-9]+\\.[0-9]+)$'\n"
                                                                       'if [[ $BUILD_TITLE =~ '
                                                                       '$target_pattern ]]; then\n'
                                                                       '  printf "The daemon rollback check '
                                                                       'ran against \\`%s\\`, the release '
                                                                       "that the build's "
                                                                       '\\`rollback_target\\` names.\\n\\n" '
                                                                       '"${BASH_REMATCH[1]}" >> '
                                                                       '"$GITHUB_STEP_SUMMARY"\n'
                                                                       'fi\n',
                                                            'allowed_outputs': ('commit',),
                                                            'own': {'continue_on_error': None,
                                                                    'defaults_run_shell': None,
                                                                    'effective_shell': 'bash',
                                                                    'effective_working_directory': None,
                                                                    'env.job': {},
                                                                    'env.step': {'BUILD_BRANCH': '${{ '
                                                                                                 'github.event.workflow_run.head_branch '
                                                                                                 '}}',
                                                                                 'BUILD_TITLE': '${{ '
                                                                                                'github.event.workflow_run.display_title '
                                                                                                '}}',
                                                                                 'BUILD_URL': '${{ '
                                                                                              'github.event.workflow_run.html_url '
                                                                                              '}}'},
                                                                    'env.workflow': {},
                                                                    'if': None,
                                                                    'job_container': None,
                                                                    'job_continue_on_error': None,
                                                                    'job_defaults': None,
                                                                    'job_if': 'github.event_name == '
                                                                              "'workflow_run' && "
                                                                              'github.event.workflow_run.path '
                                                                              '== '
                                                                              "'.github/workflows/release.yaml' "
                                                                              '&& '
                                                                              'github.event.workflow_run.conclusion '
                                                                              "== 'success' && "
                                                                              'github.event.workflow_run.head_repository.full_name '
                                                                              '== github.repository && '
                                                                              'github.event.workflow_run.head_branch '
                                                                              "== 'main' && "
                                                                              'github.event.workflow_run.event '
                                                                              "== 'workflow_dispatch'",
                                                                    'job_needs': None,
                                                                    'job_outputs': None,
                                                                    'job_services': None,
                                                                    'job_strategy': None,
                                                                    'kind': 'run',
                                                                    'shell': 'bash',
                                                                    'uses': None,
                                                                    'with': {},
                                                                    'workflow_defaults': None,
                                                                    'working_directory': None},
                                                            'context': (132,)},
 'release-envoy-listener.yaml:publish_test_images:recipes': {'kind': 'run',
                                                             'pin': 'digest+anchor',
                                                             'program_sha256': '3f05a593d5290a4ab8ad8dfc37c2664a0defdc79c9840439906e6129d53262cb',
                                                             'allowed_outputs': ('dist',
                                                                                 'loadtest',
                                                                                 'postgres'),
                                                             'own': {'continue_on_error': None,
                                                                     'defaults_run_shell': None,
                                                                     'effective_shell': 'bash',
                                                                     'effective_working_directory': None,
                                                                     'env.job': {},
                                                                     'env.step': {'RELEASE_SHA': '${{ '
                                                                                                 'steps.source.outputs.commit '
                                                                                                 '}}'},
                                                                     'env.workflow': {},
                                                                     'if': None,
                                                                     'job_container': None,
                                                                     'job_continue_on_error': None,
                                                                     'job_defaults': None,
                                                                     'job_if': 'github.event_name == '
                                                                               "'workflow_run' && "
                                                                               'github.event.workflow_run.path '
                                                                               '== '
                                                                               "'.github/workflows/release.yaml' "
                                                                               '&& '
                                                                               'github.event.workflow_run.conclusion '
                                                                               "== 'success' && "
                                                                               'github.event.workflow_run.head_repository.full_name '
                                                                               '== github.repository && '
                                                                               'github.event.workflow_run.head_branch '
                                                                               "== 'main' && "
                                                                               'github.event.workflow_run.event '
                                                                               "== 'workflow_dispatch'",
                                                                     'job_needs': None,
                                                                     'job_outputs': None,
                                                                     'job_services': None,
                                                                     'job_strategy': None,
                                                                     'kind': 'run',
                                                                     'shell': 'bash',
                                                                     'uses': None,
                                                                     'with': {},
                                                                     'workflow_defaults': None,
                                                                     'working_directory': None},
                                                             'context': (132, 141)},
 'release-envoy-infra.yaml:publish:nats': {'kind': 'run',
                                           'pin': 'literal',
                                           'program': 'held=$("$GITHUB_WORKSPACE/.github/scripts/release-registry-image.sh" '
                                                      '\\\n'
                                                      '  "$NATS_IMAGE:nats-hub-sha-$GITHUB_SHA" '
                                                      'release-envoy-infra.yaml "$NATS_DIGEST" '
                                                      '--allow-unsigned)\n'
                                                      'if [ -n "$held" ]; then\n'
                                                      '  echo \'held=true\' >> "$GITHUB_OUTPUT"\n'
                                                      'fi\n'
                                                      '# A prior release may have attested the digest before '
                                                      'this source tag exists.\n'
                                                      'if grep -qx \'signed=true\' <<< "$held" ||\n'
                                                      '  gh attestation verify '
                                                      '"oci://$NATS_IMAGE@$NATS_DIGEST" --repo '
                                                      '"$GITHUB_REPOSITORY" \\\n'
                                                      '    --cert-identity '
                                                      '"$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/release-envoy-infra.yaml@refs/heads/main" '
                                                      '\\\n'
                                                      '    --source-ref refs/heads/main '
                                                      '--deny-self-hosted-runners; then\n'
                                                      '  echo \'signed=true\' >> "$GITHUB_OUTPUT"\n'
                                                      'fi\n',
                                           'allowed_outputs': ('held', 'signed'),
                                           'own': {'continue_on_error': None,
                                                   'defaults_run_shell': None,
                                                   'effective_shell': None,
                                                   'effective_working_directory': None,
                                                   'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                               'AWS_VERSION': '${{ inputs.provider_version '
                                                                              '}}',
                                                               'AWS_IDENTITY': '${{ inputs.provider_identity '
                                                                               '}}',
                                                               'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                               'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                   'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                                   'env.workflow': {},
                                                   'if': "inputs.nats_digest != ''",
                                                   'job_container': None,
                                                   'job_continue_on_error': None,
                                                   'job_defaults': None,
                                                   'job_if': "inputs.nats_digest != '' || "
                                                             "inputs.infra_version != '' || "
                                                             "inputs.provider_identity != ''",
                                                   'job_needs': None,
                                                   'job_outputs': None,
                                                   'job_services': None,
                                                   'job_strategy': None,
                                                   'kind': 'run',
                                                   'shell': None,
                                                   'uses': None,
                                                   'with': {},
                                                   'workflow_defaults': None,
                                                   'working_directory': None},
                                           'context': (30, 89, 110)},
 'release-envoy-infra.yaml:publish:source': {'kind': 'run',
                                             'pin': 'literal',
                                             'program': 'if [ -n "$VERSION" ]; then\n'
                                                        '  '
                                                        'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" '
                                                        '"$RELEASE_TAG_PREFIX" --tag "$RELEASE_TAG")\n'
                                                        'else\n'
                                                        '  '
                                                        'result=$("$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" '
                                                        'envoy-infra-aws-v --tag '
                                                        '"envoy-infra-aws-v$AWS_VERSION")\n'
                                                        'fi\n'
                                                        'case "$result" in\n'
                                                        "  current=true|current=false) printf '%s\\n' "
                                                        '"$result" >> "$GITHUB_OUTPUT" ;;\n'
                                                        '  *) exit 1 ;;\n'
                                                        'esac\n',
                                             'allowed_outputs': ('current',),
                                             'own': {'continue_on_error': None,
                                                     'defaults_run_shell': None,
                                                     'effective_shell': None,
                                                     'effective_working_directory': None,
                                                     'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                                 'AWS_VERSION': '${{ inputs.provider_version '
                                                                                '}}',
                                                                 'AWS_IDENTITY': '${{ '
                                                                                 'inputs.provider_identity '
                                                                                 '}}',
                                                                 'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                                 'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                     'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                  'RELEASE_TAG_PREFIX': '${{ '
                                                                                        'fromJSON(inputs.release_plan).tag_prefix '
                                                                                        '}}',
                                                                  'RELEASE_TAG': '${{ '
                                                                                 'fromJSON(inputs.release_plan).tag '
                                                                                 '}}'},
                                                     'env.workflow': {},
                                                     'if': "inputs.infra_version != '' || "
                                                           "inputs.provider_identity != ''",
                                                     'job_container': None,
                                                     'job_continue_on_error': None,
                                                     'job_defaults': None,
                                                     'job_if': "inputs.nats_digest != '' || "
                                                               "inputs.infra_version != '' || "
                                                               "inputs.provider_identity != ''",
                                                     'job_needs': None,
                                                     'job_outputs': None,
                                                     'job_services': None,
                                                     'job_strategy': None,
                                                     'kind': 'run',
                                                     'shell': None,
                                                     'uses': None,
                                                     'with': {},
                                                     'workflow_defaults': None,
                                                     'working_directory': None},
                                             'context': (30, 89, 110, 22, 34, 37, 63)},
 'release-envoy-infra.yaml:publish_postgres:postgres': {'kind': 'run',
                                                        'pin': 'literal',
                                                        'program': 'held=$("$GITHUB_WORKSPACE/.github/scripts/release-registry-image.sh" '
                                                                   '\\\n'
                                                                   '  '
                                                                   '"$POSTGRES_IMAGE:postgres-fixture-sha-$GITHUB_SHA" '
                                                                   'release-envoy-infra.yaml '
                                                                   '"$POSTGRES_DIGEST" --allow-unsigned)\n'
                                                                   'if [ -n "$held" ]; then\n'
                                                                   "  echo 'held=true' >> "
                                                                   '"$GITHUB_OUTPUT"\n'
                                                                   'fi\n'
                                                                   '# A prior release may already have '
                                                                   'attested these bytes, even when this tag '
                                                                   'is absent.\n'
                                                                   'if grep -qx \'signed=true\' <<< "$held" '
                                                                   '||\n'
                                                                   '  gh attestation verify '
                                                                   '"oci://$POSTGRES_IMAGE@$POSTGRES_DIGEST" '
                                                                   '--repo "$GITHUB_REPOSITORY" \\\n'
                                                                   '    --cert-identity '
                                                                   '"$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/release-envoy-infra.yaml@refs/heads/main" '
                                                                   '\\\n'
                                                                   '    --source-ref refs/heads/main '
                                                                   '--deny-self-hosted-runners; then\n'
                                                                   "  echo 'signed=true' >> "
                                                                   '"$GITHUB_OUTPUT"\n'
                                                                   'fi\n',
                                                        'allowed_outputs': ('held', 'signed'),
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': None,
                                                                'effective_working_directory': None,
                                                                'env.job': {'POSTGRES_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                                            'POSTGRES_DIGEST': '${{ '
                                                                                               'inputs.postgres_digest '
                                                                                               '}}'},
                                                                'env.step': {'GH_TOKEN': '${{ github.token '
                                                                                         '}}'},
                                                                'env.workflow': {},
                                                                'if': "inputs.postgres_digest != ''",
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': "github.event_name == 'push' && "
                                                                          "github.ref == 'refs/heads/main' "
                                                                          "&& inputs.postgres_digest != ''",
                                                                'job_needs': None,
                                                                'job_outputs': None,
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'run',
                                                                'shell': None,
                                                                'uses': None,
                                                                'with': {},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (3, 89, 31)},
 '.github/actions/worker-notice-sources/action.yml:runs:recipe': {'kind': 'run',
                                                                  'pin': 'digest+anchor',
                                                                  'program_sha256': '549f375af50fae7b9d9b062de52bf85d43eaeb701bc9c4730d0a82b72e2a18e6',
                                                                  'allowed_outputs': ('mode',),
                                                                  'own': {'continue_on_error': None,
                                                                          'defaults_run_shell': None,
                                                                          'effective_shell': 'bash',
                                                                          'effective_working_directory': '${{ '
                                                                                                         'inputs.source-directory '
                                                                                                         '}}',
                                                                          'env.job': {},
                                                                          'env.step': {},
                                                                          'env.workflow': None,
                                                                          'if': None,
                                                                          'job_container': None,
                                                                          'job_continue_on_error': None,
                                                                          'job_defaults': None,
                                                                          'job_if': None,
                                                                          'job_needs': None,
                                                                          'job_outputs': None,
                                                                          'job_services': None,
                                                                          'job_strategy': None,
                                                                          'kind': 'run',
                                                                          'shell': 'bash',
                                                                          'uses': None,
                                                                          'with': {},
                                                                          'workflow_defaults': None,
                                                                          'working_directory': '${{ '
                                                                                               'inputs.source-directory '
                                                                                               '}}'},
                                                                  'context': ()},
 '.github/actions/worker-notice-sources/action.yml:runs:notice-cache': {'kind': 'uses',
                                                                        'pin': None,
                                                                        'allowed_outputs': ('cache-hit',
                                                                                            'cache-primary-key'),
                                                                        'own': {'continue_on_error': None,
                                                                                'defaults_run_shell': None,
                                                                                'effective_shell': None,
                                                                                'effective_working_directory': None,
                                                                                'env.job': {},
                                                                                'env.step': {},
                                                                                'env.workflow': None,
                                                                                'if': 'steps.recipe.outputs.mode '
                                                                                      "== 'staged'",
                                                                                'job_container': None,
                                                                                'job_continue_on_error': None,
                                                                                'job_defaults': None,
                                                                                'job_if': None,
                                                                                'job_needs': None,
                                                                                'job_outputs': None,
                                                                                'job_services': None,
                                                                                'job_strategy': None,
                                                                                'kind': 'uses',
                                                                                'shell': None,
                                                                                'uses': 'actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9',
                                                                                'with': {'path': '${{ '
                                                                                                 'runner.temp '
                                                                                                 '}}/worker-notice-repository-cache',
                                                                                         'key': 'worker-notice-repository-${{ '
                                                                                                'runner.os '
                                                                                                '}}-${{ '
                                                                                                'runner.arch '
                                                                                                '}}-${{ '
                                                                                                "hashFiles(format('{0}/bazel/images/worker_notice_sources.bzl', "
                                                                                                'inputs.source-directory), '
                                                                                                "format('{0}/.omp-pin', "
                                                                                                'inputs.source-directory), '
                                                                                                "format('{0}/packages/daemon/docker/codegraph/package.json', "
                                                                                                'inputs.source-directory), '
                                                                                                "format('{0}/packages/daemon/docker/codegraph/bun.lock', "
                                                                                                'inputs.source-directory)) '
                                                                                                '}}',
                                                                                         'restore-keys': 'worker-notice-repository-${{ '
                                                                                                         'runner.os '
                                                                                                         '}}-${{ '
                                                                                                         'runner.arch '
                                                                                                         '}}-'},
                                                                                'workflow_defaults': None,
                                                                                'working_directory': None},
                                                                        'context': (23, 96)},
 '.github/actions/worker-notice-sources/action.yml:runs:stage': {'kind': 'run',
                                                                 'pin': 'digest+anchor',
                                                                 'program_sha256': '44ca5b952da1c672cb2da9e083279439b847843236d134c2b7aefefb60626945',
                                                                 'allowed_outputs': ('build-contexts',),
                                                                 'own': {'continue_on_error': None,
                                                                         'defaults_run_shell': None,
                                                                         'effective_shell': 'bash',
                                                                         'effective_working_directory': '${{ '
                                                                                                        'inputs.source-directory '
                                                                                                        '}}',
                                                                         'env.job': {},
                                                                         'env.step': {},
                                                                         'env.workflow': None,
                                                                         'if': 'steps.recipe.outputs.mode == '
                                                                               "'staged'",
                                                                         'job_container': None,
                                                                         'job_continue_on_error': None,
                                                                         'job_defaults': None,
                                                                         'job_if': None,
                                                                         'job_needs': None,
                                                                         'job_outputs': None,
                                                                         'job_services': None,
                                                                         'job_strategy': None,
                                                                         'kind': 'run',
                                                                         'shell': 'bash',
                                                                         'uses': None,
                                                                         'with': {},
                                                                         'workflow_defaults': None,
                                                                         'working_directory': '${{ '
                                                                                              'inputs.source-directory '
                                                                                              '}}'},
                                                                 'context': (23, 96, 59)},
 'release-envoy-listener.yaml:publish_indexes:merge_proofs': {'kind': 'run',
                                                              'pin': 'literal',
                                                              'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" '
                                                                         '"$IMAGE-merge-proofs" '
                                                                         '"$RUNNER_TEMP/oci/$MERGE_PROOFS_ARCHIVE" '
                                                                         '>> "$GITHUB_OUTPUT"',
                                                              'allowed_outputs': ('digest', 'signed'),
                                                              'own': {'continue_on_error': None,
                                                                      'defaults_run_shell': None,
                                                                      'effective_shell': None,
                                                                      'effective_working_directory': None,
                                                                      'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                                      'env.step': {'GH_TOKEN': '${{ '
                                                                                               'github.token '
                                                                                               '}}',
                                                                                   'IMAGE': '${{ '
                                                                                            'steps.image.outputs.name '
                                                                                            '}}'},
                                                                      'env.workflow': {},
                                                                      'if': "inputs.version == '' || "
                                                                            '(steps.source.outcome == '
                                                                            "'success' && "
                                                                            'steps.source.outputs.current == '
                                                                            "'true')",
                                                                      'job_container': None,
                                                                      'job_continue_on_error': None,
                                                                      'job_defaults': None,
                                                                      'job_if': "github.event_name == 'push'",
                                                                      'job_needs': None,
                                                                      'job_outputs': {'image': '${{ '
                                                                                               'steps.image.outputs.name '
                                                                                               '}}',
                                                                                      'digest': '${{ '
                                                                                                'steps.listener.outputs.digest '
                                                                                                '}}'},
                                                                      'job_services': None,
                                                                      'job_strategy': None,
                                                                      'kind': 'run',
                                                                      'shell': None,
                                                                      'uses': None,
                                                                      'with': {},
                                                                      'workflow_defaults': None,
                                                                      'working_directory': None},
                                                              'context': (69,
                                                                          11,
                                                                          76,
                                                                          99,
                                                                          113,
                                                                          62,
                                                                          67,
                                                                          87,
                                                                          10,
                                                                          120)},
 'release.yaml:daemon_rollback:previous': {'kind': 'run',
                                           'pin': 'literal',
                                           'program': '.github/scripts/release-rollback-target.sh legion-v '
                                                      '.rollback-source "$ROLLBACK_TARGET"',
                                           'allowed_outputs': ('version',),
                                           'own': {'continue_on_error': None,
                                                   'defaults_run_shell': None,
                                                   'effective_shell': None,
                                                   'effective_working_directory': None,
                                                   'env.job': {},
                                                   'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                'ROLLBACK_TARGET': '${{ '
                                                                                   'inputs.rollback_target '
                                                                                   '}}'},
                                                   'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                    'GOPROXY': 'https://proxy.golang.org|direct'},
                                                   'if': "github.event_name == 'workflow_dispatch'",
                                                   'job_container': None,
                                                   'job_continue_on_error': None,
                                                   'job_defaults': None,
                                                   'job_if': 'always() && !cancelled() && '
                                                             "needs.image_source.result == 'success' && "
                                                             "(github.event_name == 'workflow_dispatch' || "
                                                             "(github.event_name == 'push' && "
                                                             "needs.plan_and_reserve.result == 'success' && "
                                                             '(needs.plan_and_reserve.outputs.legion_state '
                                                             "== 'reserved' || "
                                                             'needs.plan_and_reserve.outputs.legion_state == '
                                                             "'skipped') && "
                                                             'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready))',
                                                   'job_needs': ['plan_and_reserve', 'image_source'],
                                                   'job_outputs': None,
                                                   'job_services': None,
                                                   'job_strategy': None,
                                                   'kind': 'run',
                                                   'shell': None,
                                                   'uses': None,
                                                   'with': {},
                                                   'workflow_defaults': None,
                                                   'working_directory': None},
                                           'context': (138, 142)}}

PUBLICATION_BOUNDARIES = {'dispatch-grant-backfill.yaml:plan_releases:upload[legion]': {'kind': 'uses',
                                                               'pin': None,
                                                               'own': {'continue_on_error': None,
                                                                       'defaults_run_shell': None,
                                                                       'effective_shell': None,
                                                                       'effective_working_directory': None,
                                                                       'env.job': {},
                                                                       'env.step': {},
                                                                       'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                       'if': 'fromJSON(steps.plan.outputs.plan).legion.skip '
                                                                             "== 'false' && "
                                                                             'fromJSON(steps.plan.outputs.plan).legion.superseded '
                                                                             "== 'false'",
                                                                       'job_container': None,
                                                                       'job_continue_on_error': None,
                                                                       'job_defaults': None,
                                                                       'job_if': 'github.event_name == '
                                                                                 "'push' && github.ref == "
                                                                                 "'refs/heads/main'",
                                                                       'job_needs': None,
                                                                       'job_outputs': {'plan': '${{ '
                                                                                               'steps.plan.outputs.plan '
                                                                                               '}}',
                                                                                       'legion_notes': '${{ '
                                                                                                       'steps.plan.outputs.legion_notes '
                                                                                                       '}}',
                                                                                       'legion_envoy_notes': '${{ '
                                                                                                             'steps.plan.outputs.legion_envoy_notes '
                                                                                                             '}}',
                                                                                       'pi_envoy_notes': '${{ '
                                                                                                         'steps.plan.outputs.pi_envoy_notes '
                                                                                                         '}}',
                                                                                       'pi_legion_notes': '${{ '
                                                                                                          'steps.plan.outputs.pi_legion_notes '
                                                                                                          '}}',
                                                                                       'pi_dispatch_notes': '${{ '
                                                                                                            'steps.plan.outputs.pi_dispatch_notes '
                                                                                                            '}}',
                                                                                       'claude_envoy_notes': '${{ '
                                                                                                             'steps.plan.outputs.claude_envoy_notes '
                                                                                                             '}}',
                                                                                       'envoy_infra_notes': '${{ '
                                                                                                            'steps.plan.outputs.envoy_infra_notes '
                                                                                                            '}}'},
                                                                       'job_services': None,
                                                                       'job_strategy': None,
                                                                       'kind': 'uses',
                                                                       'shell': None,
                                                                       'step_sha256': '3557c8d7bea8816f5bcf907515d7d32849fa772458ec47bec042cf082cb3ba65',
                                                                       'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                       'with': {'name': '${{ '
                                                                                        'fromJSON(steps.plan.outputs.plan).legion.notes_artifact '
                                                                                        '}}',
                                                                                'path': '${{ runner.temp '
                                                                                        '}}/release-notes/legion/release-notes.md',
                                                                                'if-no-files-found': 'error'},
                                                                       'workflow_defaults': None,
                                                                       'working_directory': None},
                                                               'context': (105, 73, 123, 94, 68, 65)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]': {'kind': 'uses',
                                                                     'pin': None,
                                                                     'own': {'continue_on_error': None,
                                                                             'defaults_run_shell': None,
                                                                             'effective_shell': None,
                                                                             'effective_working_directory': None,
                                                                             'env.job': {},
                                                                             'env.step': {},
                                                                             'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                             'if': 'fromJSON(steps.plan.outputs.plan).legion_envoy.skip '
                                                                                   "== 'false' && "
                                                                                   'fromJSON(steps.plan.outputs.plan).legion_envoy.superseded '
                                                                                   "== 'false'",
                                                                             'job_container': None,
                                                                             'job_continue_on_error': None,
                                                                             'job_defaults': None,
                                                                             'job_if': 'github.event_name == '
                                                                                       "'push' && github.ref "
                                                                                       "== 'refs/heads/main'",
                                                                             'job_needs': None,
                                                                             'job_outputs': {'plan': '${{ '
                                                                                                     'steps.plan.outputs.plan '
                                                                                                     '}}',
                                                                                             'legion_notes': '${{ '
                                                                                                             'steps.plan.outputs.legion_notes '
                                                                                                             '}}',
                                                                                             'legion_envoy_notes': '${{ '
                                                                                                                   'steps.plan.outputs.legion_envoy_notes '
                                                                                                                   '}}',
                                                                                             'pi_envoy_notes': '${{ '
                                                                                                               'steps.plan.outputs.pi_envoy_notes '
                                                                                                               '}}',
                                                                                             'pi_legion_notes': '${{ '
                                                                                                                'steps.plan.outputs.pi_legion_notes '
                                                                                                                '}}',
                                                                                             'pi_dispatch_notes': '${{ '
                                                                                                                  'steps.plan.outputs.pi_dispatch_notes '
                                                                                                                  '}}',
                                                                                             'claude_envoy_notes': '${{ '
                                                                                                                   'steps.plan.outputs.claude_envoy_notes '
                                                                                                                   '}}',
                                                                                             'envoy_infra_notes': '${{ '
                                                                                                                  'steps.plan.outputs.envoy_infra_notes '
                                                                                                                  '}}'},
                                                                             'job_services': None,
                                                                             'job_strategy': None,
                                                                             'kind': 'uses',
                                                                             'shell': None,
                                                                             'step_sha256': 'cc40c9e02b2c7de893eadea1e91bb50705a028d14f89452ff9fa6fa0fba35c38',
                                                                             'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                             'with': {'name': '${{ '
                                                                                              'fromJSON(steps.plan.outputs.plan).legion_envoy.notes_artifact '
                                                                                              '}}',
                                                                                      'path': '${{ '
                                                                                              'runner.temp '
                                                                                              '}}/release-notes/legion_envoy/release-notes.md',
                                                                                      'if-no-files-found': 'error'},
                                                                             'workflow_defaults': None,
                                                                             'working_directory': None},
                                                                     'context': (105,
                                                                                 73,
                                                                                 123,
                                                                                 94,
                                                                                 68,
                                                                                 65,
                                                                                 24)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]': {'kind': 'uses',
                                                                 'pin': None,
                                                                 'own': {'continue_on_error': None,
                                                                         'defaults_run_shell': None,
                                                                         'effective_shell': None,
                                                                         'effective_working_directory': None,
                                                                         'env.job': {},
                                                                         'env.step': {},
                                                                         'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                         'if': 'fromJSON(steps.plan.outputs.plan).pi_envoy.skip '
                                                                               "== 'false' && "
                                                                               'fromJSON(steps.plan.outputs.plan).pi_envoy.superseded '
                                                                               "== 'false'",
                                                                         'job_container': None,
                                                                         'job_continue_on_error': None,
                                                                         'job_defaults': None,
                                                                         'job_if': 'github.event_name == '
                                                                                   "'push' && github.ref == "
                                                                                   "'refs/heads/main'",
                                                                         'job_needs': None,
                                                                         'job_outputs': {'plan': '${{ '
                                                                                                 'steps.plan.outputs.plan '
                                                                                                 '}}',
                                                                                         'legion_notes': '${{ '
                                                                                                         'steps.plan.outputs.legion_notes '
                                                                                                         '}}',
                                                                                         'legion_envoy_notes': '${{ '
                                                                                                               'steps.plan.outputs.legion_envoy_notes '
                                                                                                               '}}',
                                                                                         'pi_envoy_notes': '${{ '
                                                                                                           'steps.plan.outputs.pi_envoy_notes '
                                                                                                           '}}',
                                                                                         'pi_legion_notes': '${{ '
                                                                                                            'steps.plan.outputs.pi_legion_notes '
                                                                                                            '}}',
                                                                                         'pi_dispatch_notes': '${{ '
                                                                                                              'steps.plan.outputs.pi_dispatch_notes '
                                                                                                              '}}',
                                                                                         'claude_envoy_notes': '${{ '
                                                                                                               'steps.plan.outputs.claude_envoy_notes '
                                                                                                               '}}',
                                                                                         'envoy_infra_notes': '${{ '
                                                                                                              'steps.plan.outputs.envoy_infra_notes '
                                                                                                              '}}'},
                                                                         'job_services': None,
                                                                         'job_strategy': None,
                                                                         'kind': 'uses',
                                                                         'shell': None,
                                                                         'step_sha256': 'a8944bfb33860f3afe4ac0ad371da57c19e1e699ecd48e534eadf1a23fb1da9e',
                                                                         'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                         'with': {'name': '${{ '
                                                                                          'fromJSON(steps.plan.outputs.plan).pi_envoy.notes_artifact '
                                                                                          '}}',
                                                                                  'path': '${{ runner.temp '
                                                                                          '}}/release-notes/pi_envoy/release-notes.md',
                                                                                  'if-no-files-found': 'error'},
                                                                         'workflow_defaults': None,
                                                                         'working_directory': None},
                                                                 'context': (105,
                                                                             73,
                                                                             123,
                                                                             94,
                                                                             68,
                                                                             65,
                                                                             24,
                                                                             88)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]': {'kind': 'uses',
                                                                  'pin': None,
                                                                  'own': {'continue_on_error': None,
                                                                          'defaults_run_shell': None,
                                                                          'effective_shell': None,
                                                                          'effective_working_directory': None,
                                                                          'env.job': {},
                                                                          'env.step': {},
                                                                          'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                          'if': 'fromJSON(steps.plan.outputs.plan).pi_legion.skip '
                                                                                "== 'false' && "
                                                                                'fromJSON(steps.plan.outputs.plan).pi_legion.superseded '
                                                                                "== 'false'",
                                                                          'job_container': None,
                                                                          'job_continue_on_error': None,
                                                                          'job_defaults': None,
                                                                          'job_if': 'github.event_name == '
                                                                                    "'push' && github.ref == "
                                                                                    "'refs/heads/main'",
                                                                          'job_needs': None,
                                                                          'job_outputs': {'plan': '${{ '
                                                                                                  'steps.plan.outputs.plan '
                                                                                                  '}}',
                                                                                          'legion_notes': '${{ '
                                                                                                          'steps.plan.outputs.legion_notes '
                                                                                                          '}}',
                                                                                          'legion_envoy_notes': '${{ '
                                                                                                                'steps.plan.outputs.legion_envoy_notes '
                                                                                                                '}}',
                                                                                          'pi_envoy_notes': '${{ '
                                                                                                            'steps.plan.outputs.pi_envoy_notes '
                                                                                                            '}}',
                                                                                          'pi_legion_notes': '${{ '
                                                                                                             'steps.plan.outputs.pi_legion_notes '
                                                                                                             '}}',
                                                                                          'pi_dispatch_notes': '${{ '
                                                                                                               'steps.plan.outputs.pi_dispatch_notes '
                                                                                                               '}}',
                                                                                          'claude_envoy_notes': '${{ '
                                                                                                                'steps.plan.outputs.claude_envoy_notes '
                                                                                                                '}}',
                                                                                          'envoy_infra_notes': '${{ '
                                                                                                               'steps.plan.outputs.envoy_infra_notes '
                                                                                                               '}}'},
                                                                          'job_services': None,
                                                                          'job_strategy': None,
                                                                          'kind': 'uses',
                                                                          'shell': None,
                                                                          'step_sha256': 'ece4518e7552632361e5cbc2ef5b4ddb61adc894cfec547b36b7cae43ce19bad',
                                                                          'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                          'with': {'name': '${{ '
                                                                                           'fromJSON(steps.plan.outputs.plan).pi_legion.notes_artifact '
                                                                                           '}}',
                                                                                   'path': '${{ runner.temp '
                                                                                           '}}/release-notes/pi_legion/release-notes.md',
                                                                                   'if-no-files-found': 'error'},
                                                                          'workflow_defaults': None,
                                                                          'working_directory': None},
                                                                  'context': (105,
                                                                              73,
                                                                              123,
                                                                              94,
                                                                              68,
                                                                              65,
                                                                              24,
                                                                              88,
                                                                              74)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]': {'kind': 'uses',
                                                                    'pin': None,
                                                                    'own': {'continue_on_error': None,
                                                                            'defaults_run_shell': None,
                                                                            'effective_shell': None,
                                                                            'effective_working_directory': None,
                                                                            'env.job': {},
                                                                            'env.step': {},
                                                                            'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                            'if': 'fromJSON(steps.plan.outputs.plan).pi_dispatch.skip '
                                                                                  "== 'false' && "
                                                                                  'fromJSON(steps.plan.outputs.plan).pi_dispatch.superseded '
                                                                                  "== 'false'",
                                                                            'job_container': None,
                                                                            'job_continue_on_error': None,
                                                                            'job_defaults': None,
                                                                            'job_if': 'github.event_name == '
                                                                                      "'push' && github.ref "
                                                                                      "== 'refs/heads/main'",
                                                                            'job_needs': None,
                                                                            'job_outputs': {'plan': '${{ '
                                                                                                    'steps.plan.outputs.plan '
                                                                                                    '}}',
                                                                                            'legion_notes': '${{ '
                                                                                                            'steps.plan.outputs.legion_notes '
                                                                                                            '}}',
                                                                                            'legion_envoy_notes': '${{ '
                                                                                                                  'steps.plan.outputs.legion_envoy_notes '
                                                                                                                  '}}',
                                                                                            'pi_envoy_notes': '${{ '
                                                                                                              'steps.plan.outputs.pi_envoy_notes '
                                                                                                              '}}',
                                                                                            'pi_legion_notes': '${{ '
                                                                                                               'steps.plan.outputs.pi_legion_notes '
                                                                                                               '}}',
                                                                                            'pi_dispatch_notes': '${{ '
                                                                                                                 'steps.plan.outputs.pi_dispatch_notes '
                                                                                                                 '}}',
                                                                                            'claude_envoy_notes': '${{ '
                                                                                                                  'steps.plan.outputs.claude_envoy_notes '
                                                                                                                  '}}',
                                                                                            'envoy_infra_notes': '${{ '
                                                                                                                 'steps.plan.outputs.envoy_infra_notes '
                                                                                                                 '}}'},
                                                                            'job_services': None,
                                                                            'job_strategy': None,
                                                                            'kind': 'uses',
                                                                            'shell': None,
                                                                            'step_sha256': 'a27c7cb1499eb7a83f1170d479ab8ddbec40b42faaa5c3092ac65a4af1b85d25',
                                                                            'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                            'with': {'name': '${{ '
                                                                                             'fromJSON(steps.plan.outputs.plan).pi_dispatch.notes_artifact '
                                                                                             '}}',
                                                                                     'path': '${{ '
                                                                                             'runner.temp '
                                                                                             '}}/release-notes/pi_dispatch/release-notes.md',
                                                                                     'if-no-files-found': 'error'},
                                                                            'workflow_defaults': None,
                                                                            'working_directory': None},
                                                                    'context': (105,
                                                                                73,
                                                                                123,
                                                                                94,
                                                                                68,
                                                                                65,
                                                                                24,
                                                                                88,
                                                                                74,
                                                                                102)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]': {'kind': 'uses',
                                                                     'pin': None,
                                                                     'own': {'continue_on_error': None,
                                                                             'defaults_run_shell': None,
                                                                             'effective_shell': None,
                                                                             'effective_working_directory': None,
                                                                             'env.job': {},
                                                                             'env.step': {},
                                                                             'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                             'if': 'fromJSON(steps.plan.outputs.plan).claude_envoy.skip '
                                                                                   "== 'false' && "
                                                                                   'fromJSON(steps.plan.outputs.plan).claude_envoy.superseded '
                                                                                   "== 'false'",
                                                                             'job_container': None,
                                                                             'job_continue_on_error': None,
                                                                             'job_defaults': None,
                                                                             'job_if': 'github.event_name == '
                                                                                       "'push' && github.ref "
                                                                                       "== 'refs/heads/main'",
                                                                             'job_needs': None,
                                                                             'job_outputs': {'plan': '${{ '
                                                                                                     'steps.plan.outputs.plan '
                                                                                                     '}}',
                                                                                             'legion_notes': '${{ '
                                                                                                             'steps.plan.outputs.legion_notes '
                                                                                                             '}}',
                                                                                             'legion_envoy_notes': '${{ '
                                                                                                                   'steps.plan.outputs.legion_envoy_notes '
                                                                                                                   '}}',
                                                                                             'pi_envoy_notes': '${{ '
                                                                                                               'steps.plan.outputs.pi_envoy_notes '
                                                                                                               '}}',
                                                                                             'pi_legion_notes': '${{ '
                                                                                                                'steps.plan.outputs.pi_legion_notes '
                                                                                                                '}}',
                                                                                             'pi_dispatch_notes': '${{ '
                                                                                                                  'steps.plan.outputs.pi_dispatch_notes '
                                                                                                                  '}}',
                                                                                             'claude_envoy_notes': '${{ '
                                                                                                                   'steps.plan.outputs.claude_envoy_notes '
                                                                                                                   '}}',
                                                                                             'envoy_infra_notes': '${{ '
                                                                                                                  'steps.plan.outputs.envoy_infra_notes '
                                                                                                                  '}}'},
                                                                             'job_services': None,
                                                                             'job_strategy': None,
                                                                             'kind': 'uses',
                                                                             'shell': None,
                                                                             'step_sha256': 'b544830e0983d6b466a2e140071f67c0652f30b94d8b91f13897e022282cb20e',
                                                                             'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                             'with': {'name': '${{ '
                                                                                              'fromJSON(steps.plan.outputs.plan).claude_envoy.notes_artifact '
                                                                                              '}}',
                                                                                      'path': '${{ '
                                                                                              'runner.temp '
                                                                                              '}}/release-notes/claude_envoy/release-notes.md',
                                                                                      'if-no-files-found': 'error'},
                                                                             'workflow_defaults': None,
                                                                             'working_directory': None},
                                                                     'context': (105,
                                                                                 73,
                                                                                 123,
                                                                                 94,
                                                                                 68,
                                                                                 65,
                                                                                 24,
                                                                                 88,
                                                                                 74,
                                                                                 102,
                                                                                 72)},
 'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]': {'kind': 'uses',
                                                                    'pin': None,
                                                                    'own': {'continue_on_error': None,
                                                                            'defaults_run_shell': None,
                                                                            'effective_shell': None,
                                                                            'effective_working_directory': None,
                                                                            'env.job': {},
                                                                            'env.step': {},
                                                                            'env.workflow': {'GOPROXY': 'https://proxy.golang.org|direct'},
                                                                            'if': 'fromJSON(steps.plan.outputs.plan).envoy_infra.skip '
                                                                                  "== 'false' && "
                                                                                  'fromJSON(steps.plan.outputs.plan).envoy_infra.superseded '
                                                                                  "== 'false'",
                                                                            'job_container': None,
                                                                            'job_continue_on_error': None,
                                                                            'job_defaults': None,
                                                                            'job_if': 'github.event_name == '
                                                                                      "'push' && github.ref "
                                                                                      "== 'refs/heads/main'",
                                                                            'job_needs': None,
                                                                            'job_outputs': {'plan': '${{ '
                                                                                                    'steps.plan.outputs.plan '
                                                                                                    '}}',
                                                                                            'legion_notes': '${{ '
                                                                                                            'steps.plan.outputs.legion_notes '
                                                                                                            '}}',
                                                                                            'legion_envoy_notes': '${{ '
                                                                                                                  'steps.plan.outputs.legion_envoy_notes '
                                                                                                                  '}}',
                                                                                            'pi_envoy_notes': '${{ '
                                                                                                              'steps.plan.outputs.pi_envoy_notes '
                                                                                                              '}}',
                                                                                            'pi_legion_notes': '${{ '
                                                                                                               'steps.plan.outputs.pi_legion_notes '
                                                                                                               '}}',
                                                                                            'pi_dispatch_notes': '${{ '
                                                                                                                 'steps.plan.outputs.pi_dispatch_notes '
                                                                                                                 '}}',
                                                                                            'claude_envoy_notes': '${{ '
                                                                                                                  'steps.plan.outputs.claude_envoy_notes '
                                                                                                                  '}}',
                                                                                            'envoy_infra_notes': '${{ '
                                                                                                                 'steps.plan.outputs.envoy_infra_notes '
                                                                                                                 '}}'},
                                                                            'job_services': None,
                                                                            'job_strategy': None,
                                                                            'kind': 'uses',
                                                                            'shell': None,
                                                                            'step_sha256': 'a021d5b674d9bb7a9237acb3f4babf4e5a7a5cdfac64d565fe02880cb7030b5e',
                                                                            'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                                            'with': {'name': '${{ '
                                                                                             'fromJSON(steps.plan.outputs.plan).envoy_infra.notes_artifact '
                                                                                             '}}',
                                                                                     'path': '${{ '
                                                                                             'runner.temp '
                                                                                             '}}/release-notes/envoy_infra/release-notes.md',
                                                                                     'if-no-files-found': 'error'},
                                                                            'workflow_defaults': None,
                                                                            'working_directory': None},
                                                                    'context': (105,
                                                                                73,
                                                                                123,
                                                                                94,
                                                                                68,
                                                                                65,
                                                                                24,
                                                                                88,
                                                                                74,
                                                                                102,
                                                                                72,
                                                                                81)},
 'worker-image.yaml:publish:validated': {'kind': 'run',
                                         'pin': 'digest+anchor',
                                         'program_sha256': '437f89a91398bfd1f84f08ffbc0306fc73ce84aa728f2c35da46283ec4af7c87',
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'PI_ENVOY': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                         '}}',
                                                             'PI_LEGION': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                          '}}',
                                                             'PI_DISPATCH': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                            '}}',
                                                             'CLAUDE': '${{ '
                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                       '}}',
                                                             'PI_ENVOY_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                               '}}',
                                                             'PI_LEGION_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                '}}',
                                                             'PI_DISPATCH_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                  '}}',
                                                             'CLAUDE_STATE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                             '}}',
                                                             'LEGION_STATE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                             '}}'},
                                                 'env.step': {'BUILDS': '${{ inputs.builds }}',
                                                              'PLAN': '${{ '
                                                                      'fromJSON(inputs.builds).plan_and_reserve.outputs.plan '
                                                                      '}}'},
                                                 'env.workflow': {},
                                                 'if': None,
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': None,
                                                 'job_needs': None,
                                                 'job_outputs': {'worker': '${{ '
                                                                           'steps.worker_ready.outputs.ready '
                                                                           '}}'},
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'run',
                                                 'shell': None,
                                                 'step_sha256': '6423c940ec4081a75395e08818b4d56f174f559a5c3e89f428476f0708e13576',
                                                 'uses': None,
                                                 'with': {},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (69,)},
 'worker-image.yaml:publish:npm': {'kind': 'uses',
                                   'pin': None,
                                   'own': {'continue_on_error': None,
                                           'defaults_run_shell': None,
                                           'effective_shell': None,
                                           'effective_working_directory': None,
                                           'env.job': {'PI_ENVOY': '${{ '
                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                   '}}',
                                                       'PI_LEGION': '${{ '
                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                    '}}',
                                                       'PI_DISPATCH': '${{ '
                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                      '}}',
                                                       'CLAUDE': '${{ '
                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                 '}}',
                                                       'PI_ENVOY_STATE': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                         '}}',
                                                       'PI_LEGION_STATE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                          '}}',
                                                       'PI_DISPATCH_STATE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                            '}}',
                                                       'CLAUDE_STATE': '${{ '
                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                       '}}',
                                                       'LEGION_STATE': '${{ '
                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                       '}}'},
                                           'env.step': {},
                                           'env.workflow': {},
                                           'if': "!cancelled() && steps.validated.outcome == 'success' && "
                                                 "steps.source.outcome == 'success' && ((env.PI_ENVOY_STATE "
                                                 "== 'reserved' && steps.source.outputs.pi_envoy == 'true') "
                                                 '||\n'
                                                 " (env.PI_LEGION_STATE == 'reserved' && "
                                                 "steps.source.outputs.pi_legion == 'true') ||\n"
                                                 " (env.PI_DISPATCH_STATE == 'reserved' && "
                                                 "steps.source.outputs.pi_dispatch == 'true') ||\n"
                                                 " (env.CLAUDE_STATE == 'reserved' && "
                                                 "steps.source.outputs.claude == 'true'))",
                                           'job_container': None,
                                           'job_continue_on_error': None,
                                           'job_defaults': None,
                                           'job_if': None,
                                           'job_needs': None,
                                           'job_outputs': {'worker': '${{ steps.worker_ready.outputs.ready '
                                                                     '}}'},
                                           'job_services': None,
                                           'job_strategy': None,
                                           'kind': 'uses',
                                           'shell': None,
                                           'step_sha256': 'b98f81088b05a9dd36e16c2fc1d22fb8091f85c608f311cf38368741cd1275e9',
                                           'uses': 'actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce',
                                           'with': {'node-version': '24',
                                                    'registry-url': 'https://registry.npmjs.org',
                                                    'package-manager-cache': False},
                                           'workflow_defaults': None,
                                           'working_directory': None},
                                   'context': (69, 45, 104, 100)},
 'worker-image.yaml:publish:pi_envoy_package': {'kind': 'uses',
                                                'pin': None,
                                                'own': {'continue_on_error': None,
                                                        'defaults_run_shell': None,
                                                        'effective_shell': None,
                                                        'effective_working_directory': None,
                                                        'env.job': {'PI_ENVOY': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                '}}',
                                                                    'PI_LEGION': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                 '}}',
                                                                    'PI_DISPATCH': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                   '}}',
                                                                    'CLAUDE': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                              '}}',
                                                                    'PI_ENVOY_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                      '}}',
                                                                    'PI_LEGION_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                       '}}',
                                                                    'PI_DISPATCH_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                         '}}',
                                                                    'CLAUDE_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                    '}}',
                                                                    'LEGION_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                    '}}'},
                                                        'env.step': {},
                                                        'env.workflow': {},
                                                        'if': '${{ !cancelled() && steps.validated.outcome '
                                                              "== 'success' && steps.source.outcome == "
                                                              "'success' && steps.source.outputs.pi_envoy == "
                                                              "'true' && "
                                                              'fromJSON(inputs.builds).pi_envoy_build.result '
                                                              "== 'success' && env.PI_ENVOY_STATE == "
                                                              "'reserved' }}",
                                                        'job_container': None,
                                                        'job_continue_on_error': None,
                                                        'job_defaults': None,
                                                        'job_if': None,
                                                        'job_needs': None,
                                                        'job_outputs': {'worker': '${{ '
                                                                                  'steps.worker_ready.outputs.ready '
                                                                                  '}}'},
                                                        'job_services': None,
                                                        'job_strategy': None,
                                                        'kind': 'uses',
                                                        'shell': None,
                                                        'step_sha256': '0cda871d60a4cf4aee1e536c0aab61e0e4d062d290212f43f12869d21afb7664',
                                                        'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                        'with': {'name': 'pi-envoy-tarball',
                                                                 'path': '${{ runner.temp '
                                                                         '}}/packages/pi-envoy-tarball'},
                                                        'workflow_defaults': None,
                                                        'working_directory': None},
                                                'context': (69, 45, 104, 100, 82)},
 'worker-image.yaml:publish:pi_legion_package': {'kind': 'uses',
                                                 'pin': None,
                                                 'own': {'continue_on_error': None,
                                                         'defaults_run_shell': None,
                                                         'effective_shell': None,
                                                         'effective_working_directory': None,
                                                         'env.job': {'PI_ENVOY': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                 '}}',
                                                                     'PI_LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                  '}}',
                                                                     'PI_DISPATCH': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                    '}}',
                                                                     'CLAUDE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                               '}}',
                                                                     'PI_ENVOY_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                       '}}',
                                                                     'PI_LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                        '}}',
                                                                     'PI_DISPATCH_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                          '}}',
                                                                     'CLAUDE_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                     '}}',
                                                                     'LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                     '}}'},
                                                         'env.step': {},
                                                         'env.workflow': {},
                                                         'if': '${{ !cancelled() && steps.validated.outcome '
                                                               "== 'success' && steps.source.outcome == "
                                                               "'success' && steps.source.outputs.pi_legion "
                                                               "== 'true' && "
                                                               'fromJSON(inputs.builds).pi_legion_build.result '
                                                               "== 'success' && env.PI_LEGION_STATE == "
                                                               "'reserved' }}",
                                                         'job_container': None,
                                                         'job_continue_on_error': None,
                                                         'job_defaults': None,
                                                         'job_if': None,
                                                         'job_needs': None,
                                                         'job_outputs': {'worker': '${{ '
                                                                                   'steps.worker_ready.outputs.ready '
                                                                                   '}}'},
                                                         'job_services': None,
                                                         'job_strategy': None,
                                                         'kind': 'uses',
                                                         'shell': None,
                                                         'step_sha256': '704fda175dc6c264d9f303f0536b15dedd2668b3b29c3693eae28cd6ad986327',
                                                         'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                         'with': {'name': 'pi-legion-tarball',
                                                                  'path': '${{ runner.temp '
                                                                          '}}/packages/pi-legion-tarball'},
                                                         'workflow_defaults': None,
                                                         'working_directory': None},
                                                 'context': (69, 45, 104, 100, 82, 8)},
 'worker-image.yaml:publish:pi_dispatch_package': {'kind': 'uses',
                                                   'pin': None,
                                                   'own': {'continue_on_error': None,
                                                           'defaults_run_shell': None,
                                                           'effective_shell': None,
                                                           'effective_working_directory': None,
                                                           'env.job': {'PI_ENVOY': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                   '}}',
                                                                       'PI_LEGION': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                    '}}',
                                                                       'PI_DISPATCH': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                      '}}',
                                                                       'CLAUDE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                 '}}',
                                                                       'PI_ENVOY_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                         '}}',
                                                                       'PI_LEGION_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                          '}}',
                                                                       'PI_DISPATCH_STATE': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                            '}}',
                                                                       'CLAUDE_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                       '}}',
                                                                       'LEGION_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                       '}}'},
                                                           'env.step': {},
                                                           'env.workflow': {},
                                                           'if': '${{ !cancelled() && '
                                                                 "steps.validated.outcome == 'success' && "
                                                                 "steps.source.outcome == 'success' && "
                                                                 "steps.source.outputs.pi_dispatch == 'true' "
                                                                 '&& '
                                                                 'fromJSON(inputs.builds).pi_dispatch_build.result '
                                                                 "== 'success' && env.PI_DISPATCH_STATE == "
                                                                 "'reserved' }}",
                                                           'job_container': None,
                                                           'job_continue_on_error': None,
                                                           'job_defaults': None,
                                                           'job_if': None,
                                                           'job_needs': None,
                                                           'job_outputs': {'worker': '${{ '
                                                                                     'steps.worker_ready.outputs.ready '
                                                                                     '}}'},
                                                           'job_services': None,
                                                           'job_strategy': None,
                                                           'kind': 'uses',
                                                           'shell': None,
                                                           'step_sha256': '4be45b0c626d95ef247fa58e4f5aaa16395354bb89b080f092fad2ead4a67ce2',
                                                           'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                           'with': {'name': 'pi-dispatch-tarball',
                                                                    'path': '${{ runner.temp '
                                                                            '}}/packages/pi-dispatch-tarball'},
                                                           'workflow_defaults': None,
                                                           'working_directory': None},
                                                   'context': (69, 45, 104, 100, 82, 8, 55)},
 'worker-image.yaml:publish:claude_package': {'kind': 'uses',
                                              'pin': None,
                                              'own': {'continue_on_error': None,
                                                      'defaults_run_shell': None,
                                                      'effective_shell': None,
                                                      'effective_working_directory': None,
                                                      'env.job': {'PI_ENVOY': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                              '}}',
                                                                  'PI_LEGION': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                               '}}',
                                                                  'PI_DISPATCH': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                 '}}',
                                                                  'CLAUDE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                            '}}',
                                                                  'PI_ENVOY_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                    '}}',
                                                                  'PI_LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                     '}}',
                                                                  'PI_DISPATCH_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                       '}}',
                                                                  'CLAUDE_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                  '}}',
                                                                  'LEGION_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                  '}}'},
                                                      'env.step': {},
                                                      'env.workflow': {},
                                                      'if': '${{ !cancelled() && steps.validated.outcome == '
                                                            "'success' && steps.source.outcome == 'success' "
                                                            "&& steps.source.outputs.claude == 'true' && "
                                                            'fromJSON(inputs.builds).claude_envoy_build.result '
                                                            "== 'success' && env.CLAUDE_STATE == 'reserved' "
                                                            '}}',
                                                      'job_container': None,
                                                      'job_continue_on_error': None,
                                                      'job_defaults': None,
                                                      'job_if': None,
                                                      'job_needs': None,
                                                      'job_outputs': {'worker': '${{ '
                                                                                'steps.worker_ready.outputs.ready '
                                                                                '}}'},
                                                      'job_services': None,
                                                      'job_strategy': None,
                                                      'kind': 'uses',
                                                      'shell': None,
                                                      'step_sha256': '8e8fea09e0022ee76236e93fdd32173cd7992879b4b8ddcd7e7b6514e6165e71',
                                                      'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                      'with': {'name': 'claude-envoy-tarball',
                                                               'path': '${{ runner.temp '
                                                                       '}}/packages/claude-envoy-tarball'},
                                                      'workflow_defaults': None,
                                                      'working_directory': None},
                                              'context': (69, 45, 104, 100, 82, 8, 55, 32)},
 'worker-image.yaml:publish:codex_package': {'kind': 'uses',
                                             'pin': None,
                                             'own': {'continue_on_error': None,
                                                     'defaults_run_shell': None,
                                                     'effective_shell': None,
                                                     'effective_working_directory': None,
                                                     'env.job': {'PI_ENVOY': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                             '}}',
                                                                 'PI_LEGION': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                              '}}',
                                                                 'PI_DISPATCH': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                '}}',
                                                                 'CLAUDE': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                           '}}',
                                                                 'PI_ENVOY_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                   '}}',
                                                                 'PI_LEGION_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                    '}}',
                                                                 'PI_DISPATCH_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                      '}}',
                                                                 'CLAUDE_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                 '}}',
                                                                 'LEGION_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                 '}}'},
                                                     'env.step': {},
                                                     'env.workflow': {},
                                                     'if': '${{ !cancelled() && steps.validated.outcome == '
                                                           "'success' && steps.source.outcome == 'success' "
                                                           "&& steps.source.outputs.claude == 'true' && "
                                                           'fromJSON(inputs.builds).claude_envoy_build.result '
                                                           "== 'success' && env.CLAUDE_STATE == 'reserved' "
                                                           '}}',
                                                     'job_container': None,
                                                     'job_continue_on_error': None,
                                                     'job_defaults': None,
                                                     'job_if': None,
                                                     'job_needs': None,
                                                     'job_outputs': {'worker': '${{ '
                                                                               'steps.worker_ready.outputs.ready '
                                                                               '}}'},
                                                     'job_services': None,
                                                     'job_strategy': None,
                                                     'kind': 'uses',
                                                     'shell': None,
                                                     'step_sha256': '4c2a0ebbd645f4c876993bdb1c418a3701077b6ec6eba053cba716272ba2ff22',
                                                     'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                     'with': {'name': 'codex-envoy-tarball',
                                                              'path': '${{ runner.temp '
                                                                      '}}/packages/codex-envoy-tarball'},
                                                     'workflow_defaults': None,
                                                     'working_directory': None},
                                             'context': (69, 45, 104, 100, 82, 8, 55, 32, 64)},
 'worker-image.yaml:publish:download_pi_envoy_notes': {'kind': 'uses',
                                                       'pin': None,
                                                       'own': {'continue_on_error': None,
                                                               'defaults_run_shell': None,
                                                               'effective_shell': None,
                                                               'effective_working_directory': None,
                                                               'env.job': {'PI_ENVOY': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                       '}}',
                                                                           'PI_LEGION': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                        '}}',
                                                                           'PI_DISPATCH': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                          '}}',
                                                                           'CLAUDE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                     '}}',
                                                                           'PI_ENVOY_STATE': '${{ '
                                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                             '}}',
                                                                           'PI_LEGION_STATE': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                              '}}',
                                                                           'PI_DISPATCH_STATE': '${{ '
                                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                                '}}',
                                                                           'CLAUDE_STATE': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                           '}}',
                                                                           'LEGION_STATE': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                           '}}'},
                                                               'env.step': {},
                                                               'env.workflow': {},
                                                               'if': '${{ !cancelled() && '
                                                                     'steps.pi_envoy_package.outcome == '
                                                                     "'success' }}",
                                                               'job_container': None,
                                                               'job_continue_on_error': None,
                                                               'job_defaults': None,
                                                               'job_if': None,
                                                               'job_needs': None,
                                                               'job_outputs': {'worker': '${{ '
                                                                                         'steps.worker_ready.outputs.ready '
                                                                                         '}}'},
                                                               'job_services': None,
                                                               'job_strategy': None,
                                                               'kind': 'uses',
                                                               'shell': None,
                                                               'step_sha256': '07ee9dbae52a3306914782667a0d438b04a3066a88a873ffd7e06b6a2e2319be',
                                                               'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                               'with': {'name': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.notes_artifact '
                                                                                '}}',
                                                                        'path': '${{ runner.temp '
                                                                                '}}/notes/pi_envoy'},
                                                               'workflow_defaults': None,
                                                               'working_directory': None},
                                                       'context': (69, 45, 104, 100, 82, 8, 55, 32, 64, 33)},
 'worker-image.yaml:publish:download_pi_legion_notes': {'kind': 'uses',
                                                        'pin': None,
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': None,
                                                                'effective_working_directory': None,
                                                                'env.job': {'PI_ENVOY': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                        '}}',
                                                                            'PI_LEGION': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                         '}}',
                                                                            'PI_DISPATCH': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                           '}}',
                                                                            'CLAUDE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                      '}}',
                                                                            'PI_ENVOY_STATE': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                              '}}',
                                                                            'PI_LEGION_STATE': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                               '}}',
                                                                            'PI_DISPATCH_STATE': '${{ '
                                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                                 '}}',
                                                                            'CLAUDE_STATE': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                            '}}',
                                                                            'LEGION_STATE': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                            '}}'},
                                                                'env.step': {},
                                                                'env.workflow': {},
                                                                'if': '${{ !cancelled() && '
                                                                      'steps.pi_legion_package.outcome == '
                                                                      "'success' }}",
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': None,
                                                                'job_needs': None,
                                                                'job_outputs': {'worker': '${{ '
                                                                                          'steps.worker_ready.outputs.ready '
                                                                                          '}}'},
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'uses',
                                                                'shell': None,
                                                                'step_sha256': '6e5ca3767e27707a29a7bc71ce774c4ae07090973a8f5753d47d7c06f4b796a6',
                                                                'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                'with': {'name': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes_artifact '
                                                                                 '}}',
                                                                         'path': '${{ runner.temp '
                                                                                 '}}/notes/pi_legion'},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (69,
                                                                    45,
                                                                    104,
                                                                    100,
                                                                    82,
                                                                    8,
                                                                    55,
                                                                    32,
                                                                    64,
                                                                    33,
                                                                    4)},
 'worker-image.yaml:publish:download_pi_dispatch_notes': {'kind': 'uses',
                                                          'pin': None,
                                                          'own': {'continue_on_error': None,
                                                                  'defaults_run_shell': None,
                                                                  'effective_shell': None,
                                                                  'effective_working_directory': None,
                                                                  'env.job': {'PI_ENVOY': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                          '}}',
                                                                              'PI_LEGION': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                           '}}',
                                                                              'PI_DISPATCH': '${{ '
                                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                             '}}',
                                                                              'CLAUDE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                        '}}',
                                                                              'PI_ENVOY_STATE': '${{ '
                                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                                '}}',
                                                                              'PI_LEGION_STATE': '${{ '
                                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                                 '}}',
                                                                              'PI_DISPATCH_STATE': '${{ '
                                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                                   '}}',
                                                                              'CLAUDE_STATE': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                              '}}',
                                                                              'LEGION_STATE': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                              '}}'},
                                                                  'env.step': {},
                                                                  'env.workflow': {},
                                                                  'if': '${{ !cancelled() && '
                                                                        'steps.pi_dispatch_package.outcome '
                                                                        "== 'success' }}",
                                                                  'job_container': None,
                                                                  'job_continue_on_error': None,
                                                                  'job_defaults': None,
                                                                  'job_if': None,
                                                                  'job_needs': None,
                                                                  'job_outputs': {'worker': '${{ '
                                                                                            'steps.worker_ready.outputs.ready '
                                                                                            '}}'},
                                                                  'job_services': None,
                                                                  'job_strategy': None,
                                                                  'kind': 'uses',
                                                                  'shell': None,
                                                                  'step_sha256': '225cd4aa83de27fc9b69f8bdbd443b1a121ac2127b5f67356947536fc7ddf93d',
                                                                  'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                  'with': {'name': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes_artifact '
                                                                                   '}}',
                                                                           'path': '${{ runner.temp '
                                                                                   '}}/notes/pi_dispatch'},
                                                                  'workflow_defaults': None,
                                                                  'working_directory': None},
                                                          'context': (69,
                                                                      45,
                                                                      104,
                                                                      100,
                                                                      82,
                                                                      8,
                                                                      55,
                                                                      32,
                                                                      64,
                                                                      33,
                                                                      4,
                                                                      52)},
 'worker-image.yaml:publish:download_claude_envoy_notes': {'kind': 'uses',
                                                           'pin': None,
                                                           'own': {'continue_on_error': None,
                                                                   'defaults_run_shell': None,
                                                                   'effective_shell': None,
                                                                   'effective_working_directory': None,
                                                                   'env.job': {'PI_ENVOY': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                           '}}',
                                                                               'PI_LEGION': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                            '}}',
                                                                               'PI_DISPATCH': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                              '}}',
                                                                               'CLAUDE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                         '}}',
                                                                               'PI_ENVOY_STATE': '${{ '
                                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                                 '}}',
                                                                               'PI_LEGION_STATE': '${{ '
                                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                                  '}}',
                                                                               'PI_DISPATCH_STATE': '${{ '
                                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                                    '}}',
                                                                               'CLAUDE_STATE': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                               '}}',
                                                                               'LEGION_STATE': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                               '}}'},
                                                                   'env.step': {},
                                                                   'env.workflow': {},
                                                                   'if': '${{ !cancelled() && '
                                                                         '(steps.claude_package.outcome == '
                                                                         "'success' || "
                                                                         'steps.codex_package.outcome == '
                                                                         "'success') }}",
                                                                   'job_container': None,
                                                                   'job_continue_on_error': None,
                                                                   'job_defaults': None,
                                                                   'job_if': None,
                                                                   'job_needs': None,
                                                                   'job_outputs': {'worker': '${{ '
                                                                                             'steps.worker_ready.outputs.ready '
                                                                                             '}}'},
                                                                   'job_services': None,
                                                                   'job_strategy': None,
                                                                   'kind': 'uses',
                                                                   'shell': None,
                                                                   'step_sha256': '09bcb628b91330136a276dd84704a46929767cb120096c9c9de0be643ae8b7d3',
                                                                   'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                   'with': {'name': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes_artifact '
                                                                                    '}}',
                                                                            'path': '${{ runner.temp '
                                                                                    '}}/notes/claude_envoy'},
                                                                   'workflow_defaults': None,
                                                                   'working_directory': None},
                                                           'context': (69,
                                                                       45,
                                                                       104,
                                                                       100,
                                                                       82,
                                                                       8,
                                                                       55,
                                                                       32,
                                                                       64,
                                                                       33,
                                                                       4,
                                                                       52,
                                                                       15)},
 'worker-image.yaml:publish:pi_envoy_npm': {'kind': 'run',
                                            'pin': 'literal',
                                            'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" '
                                                       '@sjawhar/pi-envoy "$PI_ENVOY" '
                                                       '"$RUNNER_TEMP"/packages/pi-envoy-tarball/*.tgz',
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': None,
                                                    'env.job': {'PI_ENVOY': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                            '}}',
                                                                'PI_LEGION': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                             '}}',
                                                                'PI_DISPATCH': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                               '}}',
                                                                'CLAUDE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                          '}}',
                                                                'PI_ENVOY_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                  '}}',
                                                                'PI_LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                   '}}',
                                                                'PI_DISPATCH_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                     '}}',
                                                                'CLAUDE_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                '}}',
                                                                'LEGION_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                '}}'},
                                                    'env.step': {},
                                                    'env.workflow': {},
                                                    'if': "!cancelled() && steps.source.outcome == 'success' "
                                                          "&& steps.source.outputs.pi_envoy == 'true' && "
                                                          "steps.npm.outcome == 'success' && "
                                                          'steps.download_pi_envoy_notes.outcome == '
                                                          "'success'",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': None,
                                                    'job_if': None,
                                                    'job_needs': None,
                                                    'job_outputs': {'worker': '${{ '
                                                                              'steps.worker_ready.outputs.ready '
                                                                              '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'run',
                                                    'shell': None,
                                                    'step_sha256': '6a98bebe77ebc8e5b2ad4beabdc084c52626ac1232bbcf05a4f42aeac0ab265e',
                                                    'uses': None,
                                                    'with': {},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (69,
                                                        45,
                                                        104,
                                                        100,
                                                        82,
                                                        8,
                                                        55,
                                                        32,
                                                        64,
                                                        33,
                                                        4,
                                                        52,
                                                        15,
                                                        6)},
 'worker-image.yaml:publish:pi_envoy_release': {'kind': 'run',
                                                'pin': 'literal',
                                                'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                           '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                           '"$RELEASE_NOTES_SHA256" "$RELEASE_NOTES_PRESENT" '
                                                           '"$RELEASE_TAG" "$RELEASE_NOTES_FILE" '
                                                           '"$RUNNER_TEMP"/packages/pi-envoy-tarball/*.tgz',
                                                'own': {'continue_on_error': None,
                                                        'defaults_run_shell': None,
                                                        'effective_shell': None,
                                                        'effective_working_directory': None,
                                                        'env.job': {'PI_ENVOY': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                '}}',
                                                                    'PI_LEGION': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                 '}}',
                                                                    'PI_DISPATCH': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                   '}}',
                                                                    'CLAUDE': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                              '}}',
                                                                    'PI_ENVOY_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                      '}}',
                                                                    'PI_LEGION_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                       '}}',
                                                                    'PI_DISPATCH_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                         '}}',
                                                                    'CLAUDE_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                    '}}',
                                                                    'LEGION_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                    '}}'},
                                                        'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                     'RELEASE_NOTES_FAMILY': '${{ '
                                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.family '
                                                                                             '}}',
                                                                     'RELEASE_NOTES_SHA256': '${{ '
                                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.notes_sha256 '
                                                                                             '}}',
                                                                     'RELEASE_NOTES_PRESENT': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.notes '
                                                                                              '}}',
                                                                     'RELEASE_TAG': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.tag '
                                                                                    '}}',
                                                                     'RELEASE_NOTES_FILE': '${{ runner.temp '
                                                                                           '}}/notes/pi_envoy/release-notes.md'},
                                                        'env.workflow': {},
                                                        'if': '!cancelled() && steps.source.outcome == '
                                                              "'success' && steps.source.outputs.pi_envoy == "
                                                              "'true' && "
                                                              'steps.download_pi_envoy_notes.outcome == '
                                                              "'success' && steps.pi_envoy_npm.outcome == "
                                                              "'success'",
                                                        'job_container': None,
                                                        'job_continue_on_error': None,
                                                        'job_defaults': None,
                                                        'job_if': None,
                                                        'job_needs': None,
                                                        'job_outputs': {'worker': '${{ '
                                                                                  'steps.worker_ready.outputs.ready '
                                                                                  '}}'},
                                                        'job_services': None,
                                                        'job_strategy': None,
                                                        'kind': 'run',
                                                        'shell': None,
                                                        'step_sha256': '020419f719dc4a92a0f20e0c8720edb0584e649a2c3b02164db181b86de1d19e',
                                                        'uses': None,
                                                        'with': {},
                                                        'workflow_defaults': None,
                                                        'working_directory': None},
                                                'context': (69,
                                                            45,
                                                            104,
                                                            100,
                                                            82,
                                                            8,
                                                            55,
                                                            32,
                                                            64,
                                                            33,
                                                            4,
                                                            52,
                                                            15,
                                                            6,
                                                            48)},
 'worker-image.yaml:publish:pi_legion_names': {'kind': 'uses',
                                               'pin': None,
                                               'own': {'continue_on_error': None,
                                                       'defaults_run_shell': None,
                                                       'effective_shell': None,
                                                       'effective_working_directory': None,
                                                       'env.job': {'PI_ENVOY': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                               '}}',
                                                                   'PI_LEGION': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                '}}',
                                                                   'PI_DISPATCH': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                  '}}',
                                                                   'CLAUDE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                             '}}',
                                                                   'PI_ENVOY_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                     '}}',
                                                                   'PI_LEGION_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                      '}}',
                                                                   'PI_DISPATCH_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                        '}}',
                                                                   'CLAUDE_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                   '}}',
                                                                   'LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                   '}}'},
                                                       'env.step': {},
                                                       'env.workflow': {},
                                                       'if': '${{ !cancelled() && '
                                                             "steps.pi_legion_package.outcome == 'success' "
                                                             '}}',
                                                       'job_container': None,
                                                       'job_continue_on_error': None,
                                                       'job_defaults': None,
                                                       'job_if': None,
                                                       'job_needs': None,
                                                       'job_outputs': {'worker': '${{ '
                                                                                 'steps.worker_ready.outputs.ready '
                                                                                 '}}'},
                                                       'job_services': None,
                                                       'job_strategy': None,
                                                       'kind': 'uses',
                                                       'shell': None,
                                                       'step_sha256': 'f97b23668bb2dae6eaf05503003b698bac22bea8e365a38e0ae82ba3e6ac640d',
                                                       'uses': './.github/actions/private-names-packed-plugin',
                                                       'with': {'package': 'pi-legion',
                                                                'directory': '${{ runner.temp '
                                                                             '}}/packages/pi-legion-tarball',
                                                                'private-name-terms': '${{ '
                                                                                      'secrets.PRIVATE_NAME_TERMS '
                                                                                      '}}'},
                                                       'workflow_defaults': None,
                                                       'working_directory': None},
                                               'context': (69,
                                                           45,
                                                           104,
                                                           100,
                                                           82,
                                                           8,
                                                           55,
                                                           32,
                                                           64,
                                                           33,
                                                           4,
                                                           52,
                                                           15,
                                                           6,
                                                           48,
                                                           1)},
 'worker-image.yaml:publish:pi_legion_notes': {'kind': 'uses',
                                               'pin': None,
                                               'own': {'continue_on_error': None,
                                                       'defaults_run_shell': None,
                                                       'effective_shell': None,
                                                       'effective_working_directory': None,
                                                       'env.job': {'PI_ENVOY': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                               '}}',
                                                                   'PI_LEGION': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                '}}',
                                                                   'PI_DISPATCH': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                  '}}',
                                                                   'CLAUDE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                             '}}',
                                                                   'PI_ENVOY_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                     '}}',
                                                                   'PI_LEGION_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                      '}}',
                                                                   'PI_DISPATCH_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                        '}}',
                                                                   'CLAUDE_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                   '}}',
                                                                   'LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                   '}}'},
                                                       'env.step': {},
                                                       'env.workflow': {},
                                                       'if': '!cancelled() && '
                                                             'steps.download_pi_legion_notes.outcome == '
                                                             "'success' && "
                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes '
                                                             "== 'true'",
                                                       'job_container': None,
                                                       'job_continue_on_error': None,
                                                       'job_defaults': None,
                                                       'job_if': None,
                                                       'job_needs': None,
                                                       'job_outputs': {'worker': '${{ '
                                                                                 'steps.worker_ready.outputs.ready '
                                                                                 '}}'},
                                                       'job_services': None,
                                                       'job_strategy': None,
                                                       'kind': 'uses',
                                                       'shell': None,
                                                       'step_sha256': 'a232f701c4239f04b8c828642a6a3e1d50e72ce04eda9a693f35525d7ff03f22',
                                                       'uses': './.github/actions/private-names-release-notes',
                                                       'with': {'artifact': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes_artifact '
                                                                            '}}',
                                                                'private-name-terms': '${{ '
                                                                                      'secrets.PRIVATE_NAME_TERMS '
                                                                                      '}}'},
                                                       'workflow_defaults': None,
                                                       'working_directory': None},
                                               'context': (69,
                                                           45,
                                                           104,
                                                           100,
                                                           82,
                                                           8,
                                                           55,
                                                           32,
                                                           64,
                                                           33,
                                                           4,
                                                           52,
                                                           15,
                                                           6,
                                                           48,
                                                           1,
                                                           108)},
 'worker-image.yaml:publish:pi_legion_npm': {'kind': 'run',
                                             'pin': 'literal',
                                             'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" '
                                                        '@sjawhar/pi-legion "$PI_LEGION" '
                                                        '"$RUNNER_TEMP"/packages/pi-legion-tarball/*.tgz',
                                             'own': {'continue_on_error': None,
                                                     'defaults_run_shell': None,
                                                     'effective_shell': None,
                                                     'effective_working_directory': None,
                                                     'env.job': {'PI_ENVOY': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                             '}}',
                                                                 'PI_LEGION': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                              '}}',
                                                                 'PI_DISPATCH': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                '}}',
                                                                 'CLAUDE': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                           '}}',
                                                                 'PI_ENVOY_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                   '}}',
                                                                 'PI_LEGION_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                    '}}',
                                                                 'PI_DISPATCH_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                      '}}',
                                                                 'CLAUDE_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                 '}}',
                                                                 'LEGION_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                 '}}'},
                                                     'env.step': {},
                                                     'env.workflow': {},
                                                     'if': '!cancelled() && steps.source.outcome == '
                                                           "'success' && steps.source.outputs.pi_legion == "
                                                           "'true' && steps.npm.outcome == 'success' && "
                                                           "steps.pi_legion_names.outcome == 'success' && "
                                                           'steps.download_pi_legion_notes.outcome == '
                                                           "'success' && "
                                                           '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes '
                                                           "== 'false' || steps.pi_legion_notes.outcome == "
                                                           "'success')",
                                                     'job_container': None,
                                                     'job_continue_on_error': None,
                                                     'job_defaults': None,
                                                     'job_if': None,
                                                     'job_needs': None,
                                                     'job_outputs': {'worker': '${{ '
                                                                               'steps.worker_ready.outputs.ready '
                                                                               '}}'},
                                                     'job_services': None,
                                                     'job_strategy': None,
                                                     'kind': 'run',
                                                     'shell': None,
                                                     'step_sha256': 'da34d286c012984bba10e2e2e90f0b00ab71d349d1c7f140f9dfdec489f931d3',
                                                     'uses': None,
                                                     'with': {},
                                                     'workflow_defaults': None,
                                                     'working_directory': None},
                                             'context': (69,
                                                         45,
                                                         104,
                                                         100,
                                                         82,
                                                         8,
                                                         55,
                                                         32,
                                                         64,
                                                         33,
                                                         4,
                                                         52,
                                                         15,
                                                         6,
                                                         48,
                                                         1,
                                                         108,
                                                         71)},
 'worker-image.yaml:publish:pi_legion_release': {'kind': 'run',
                                                 'pin': 'literal',
                                                 'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                            '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                            '"$RELEASE_NOTES_SHA256" '
                                                            '"$RELEASE_NOTES_PRESENT" "$RELEASE_TAG" '
                                                            '"$RELEASE_NOTES_FILE" '
                                                            '"$RUNNER_TEMP"/packages/pi-legion-tarball/*.tgz',
                                                 'own': {'continue_on_error': None,
                                                         'defaults_run_shell': None,
                                                         'effective_shell': None,
                                                         'effective_working_directory': None,
                                                         'env.job': {'PI_ENVOY': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                 '}}',
                                                                     'PI_LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                  '}}',
                                                                     'PI_DISPATCH': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                    '}}',
                                                                     'CLAUDE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                               '}}',
                                                                     'PI_ENVOY_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                       '}}',
                                                                     'PI_LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                        '}}',
                                                                     'PI_DISPATCH_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                          '}}',
                                                                     'CLAUDE_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                     '}}',
                                                                     'LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                     '}}'},
                                                         'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                      'RELEASE_NOTES_FAMILY': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.family '
                                                                                              '}}',
                                                                      'RELEASE_NOTES_SHA256': '${{ '
                                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes_sha256 '
                                                                                              '}}',
                                                                      'RELEASE_NOTES_PRESENT': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes '
                                                                                               '}}',
                                                                      'RELEASE_TAG': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.tag '
                                                                                     '}}',
                                                                      'RELEASE_NOTES_FILE': '${{ runner.temp '
                                                                                            '}}/notes/pi_legion/release-notes.md'},
                                                         'env.workflow': {},
                                                         'if': '!cancelled() && steps.source.outcome == '
                                                               "'success' && steps.source.outputs.pi_legion "
                                                               "== 'true' && "
                                                               'steps.download_pi_legion_notes.outcome == '
                                                               "'success' && steps.pi_legion_npm.outcome == "
                                                               "'success' && "
                                                               '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.notes '
                                                               "== 'false' || steps.pi_legion_notes.outcome "
                                                               "== 'success')",
                                                         'job_container': None,
                                                         'job_continue_on_error': None,
                                                         'job_defaults': None,
                                                         'job_if': None,
                                                         'job_needs': None,
                                                         'job_outputs': {'worker': '${{ '
                                                                                   'steps.worker_ready.outputs.ready '
                                                                                   '}}'},
                                                         'job_services': None,
                                                         'job_strategy': None,
                                                         'kind': 'run',
                                                         'shell': None,
                                                         'step_sha256': '1a91a627619f233b8b69595e5908aa997a833e2c63185ba4eae9a451d4d4531b',
                                                         'uses': None,
                                                         'with': {},
                                                         'workflow_defaults': None,
                                                         'working_directory': None},
                                                 'context': (69,
                                                             45,
                                                             104,
                                                             100,
                                                             82,
                                                             8,
                                                             55,
                                                             32,
                                                             64,
                                                             33,
                                                             4,
                                                             52,
                                                             15,
                                                             6,
                                                             48,
                                                             1,
                                                             108,
                                                             71,
                                                             92)},
 'worker-image.yaml:publish:pi_dispatch_names': {'kind': 'uses',
                                                 'pin': None,
                                                 'own': {'continue_on_error': None,
                                                         'defaults_run_shell': None,
                                                         'effective_shell': None,
                                                         'effective_working_directory': None,
                                                         'env.job': {'PI_ENVOY': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                 '}}',
                                                                     'PI_LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                  '}}',
                                                                     'PI_DISPATCH': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                    '}}',
                                                                     'CLAUDE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                               '}}',
                                                                     'PI_ENVOY_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                       '}}',
                                                                     'PI_LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                        '}}',
                                                                     'PI_DISPATCH_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                          '}}',
                                                                     'CLAUDE_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                     '}}',
                                                                     'LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                     '}}'},
                                                         'env.step': {},
                                                         'env.workflow': {},
                                                         'if': '${{ !cancelled() && '
                                                               'steps.pi_dispatch_package.outcome == '
                                                               "'success' }}",
                                                         'job_container': None,
                                                         'job_continue_on_error': None,
                                                         'job_defaults': None,
                                                         'job_if': None,
                                                         'job_needs': None,
                                                         'job_outputs': {'worker': '${{ '
                                                                                   'steps.worker_ready.outputs.ready '
                                                                                   '}}'},
                                                         'job_services': None,
                                                         'job_strategy': None,
                                                         'kind': 'uses',
                                                         'shell': None,
                                                         'step_sha256': '58f3645d92d7a9270f719d778c2a43d2553a37a748279b4bd370c4a9ad35dc34',
                                                         'uses': './.github/actions/private-names-packed-plugin',
                                                         'with': {'package': 'pi-dispatch',
                                                                  'directory': '${{ runner.temp '
                                                                               '}}/packages/pi-dispatch-tarball',
                                                                  'private-name-terms': '${{ '
                                                                                        'secrets.PRIVATE_NAME_TERMS '
                                                                                        '}}'},
                                                         'workflow_defaults': None,
                                                         'working_directory': None},
                                                 'context': (69,
                                                             45,
                                                             104,
                                                             100,
                                                             82,
                                                             8,
                                                             55,
                                                             32,
                                                             64,
                                                             33,
                                                             4,
                                                             52,
                                                             15,
                                                             6,
                                                             48,
                                                             1,
                                                             108,
                                                             71,
                                                             92,
                                                             13)},
 'worker-image.yaml:publish:pi_dispatch_notes': {'kind': 'uses',
                                                 'pin': None,
                                                 'own': {'continue_on_error': None,
                                                         'defaults_run_shell': None,
                                                         'effective_shell': None,
                                                         'effective_working_directory': None,
                                                         'env.job': {'PI_ENVOY': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                 '}}',
                                                                     'PI_LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                  '}}',
                                                                     'PI_DISPATCH': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                    '}}',
                                                                     'CLAUDE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                               '}}',
                                                                     'PI_ENVOY_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                       '}}',
                                                                     'PI_LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                        '}}',
                                                                     'PI_DISPATCH_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                          '}}',
                                                                     'CLAUDE_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                     '}}',
                                                                     'LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                     '}}'},
                                                         'env.step': {},
                                                         'env.workflow': {},
                                                         'if': '!cancelled() && '
                                                               'steps.download_pi_dispatch_notes.outcome == '
                                                               "'success' && "
                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes '
                                                               "== 'true'",
                                                         'job_container': None,
                                                         'job_continue_on_error': None,
                                                         'job_defaults': None,
                                                         'job_if': None,
                                                         'job_needs': None,
                                                         'job_outputs': {'worker': '${{ '
                                                                                   'steps.worker_ready.outputs.ready '
                                                                                   '}}'},
                                                         'job_services': None,
                                                         'job_strategy': None,
                                                         'kind': 'uses',
                                                         'shell': None,
                                                         'step_sha256': 'e4a6ac3fe0a4a8c0f967637b9aa574a5a288eb01fc2e50ccad0c81efa8754be7',
                                                         'uses': './.github/actions/private-names-release-notes',
                                                         'with': {'artifact': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes_artifact '
                                                                              '}}',
                                                                  'private-name-terms': '${{ '
                                                                                        'secrets.PRIVATE_NAME_TERMS '
                                                                                        '}}'},
                                                         'workflow_defaults': None,
                                                         'working_directory': None},
                                                 'context': (69,
                                                             45,
                                                             104,
                                                             100,
                                                             82,
                                                             8,
                                                             55,
                                                             32,
                                                             64,
                                                             33,
                                                             4,
                                                             52,
                                                             15,
                                                             6,
                                                             48,
                                                             1,
                                                             108,
                                                             71,
                                                             92,
                                                             13,
                                                             40)},
 'worker-image.yaml:publish:pi_dispatch_npm': {'kind': 'run',
                                               'pin': 'literal',
                                               'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" '
                                                          '@sjawhar/pi-dispatch "$PI_DISPATCH" '
                                                          '"$RUNNER_TEMP"/packages/pi-dispatch-tarball/*.tgz',
                                               'own': {'continue_on_error': None,
                                                       'defaults_run_shell': None,
                                                       'effective_shell': None,
                                                       'effective_working_directory': None,
                                                       'env.job': {'PI_ENVOY': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                               '}}',
                                                                   'PI_LEGION': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                '}}',
                                                                   'PI_DISPATCH': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                  '}}',
                                                                   'CLAUDE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                             '}}',
                                                                   'PI_ENVOY_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                     '}}',
                                                                   'PI_LEGION_STATE': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                      '}}',
                                                                   'PI_DISPATCH_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                        '}}',
                                                                   'CLAUDE_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                   '}}',
                                                                   'LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                   '}}'},
                                                       'env.step': {},
                                                       'env.workflow': {},
                                                       'if': '!cancelled() && steps.source.outcome == '
                                                             "'success' && steps.source.outputs.pi_dispatch "
                                                             "== 'true' && steps.pi_dispatch_exists.outcome "
                                                             "== 'success' && "
                                                             'steps.pi_dispatch_exists.outputs.eligible == '
                                                             "'true'",
                                                       'job_container': None,
                                                       'job_continue_on_error': None,
                                                       'job_defaults': None,
                                                       'job_if': None,
                                                       'job_needs': None,
                                                       'job_outputs': {'worker': '${{ '
                                                                                 'steps.worker_ready.outputs.ready '
                                                                                 '}}'},
                                                       'job_services': None,
                                                       'job_strategy': None,
                                                       'kind': 'run',
                                                       'shell': None,
                                                       'step_sha256': '3e349570e302890bab5b56d1e37d669b4234c32d27207d69f8173dbdc58e5152',
                                                       'uses': None,
                                                       'with': {},
                                                       'workflow_defaults': None,
                                                       'working_directory': None},
                                               'context': (69,
                                                           45,
                                                           104,
                                                           100,
                                                           82,
                                                           8,
                                                           55,
                                                           32,
                                                           64,
                                                           33,
                                                           4,
                                                           52,
                                                           15,
                                                           6,
                                                           48,
                                                           1,
                                                           108,
                                                           71,
                                                           92,
                                                           13,
                                                           40,
                                                           98,
                                                           78)},
 'worker-image.yaml:publish:pi_dispatch_release': {'kind': 'run',
                                                   'pin': 'literal',
                                                   'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                              '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                              '"$RELEASE_NOTES_SHA256" '
                                                              '"$RELEASE_NOTES_PRESENT" "$RELEASE_TAG" '
                                                              '"$RELEASE_NOTES_FILE" '
                                                              '"$RUNNER_TEMP"/packages/pi-dispatch-tarball/*.tgz',
                                                   'own': {'continue_on_error': None,
                                                           'defaults_run_shell': None,
                                                           'effective_shell': None,
                                                           'effective_working_directory': None,
                                                           'env.job': {'PI_ENVOY': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                                   '}}',
                                                                       'PI_LEGION': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                                    '}}',
                                                                       'PI_DISPATCH': '${{ '
                                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                      '}}',
                                                                       'CLAUDE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                                 '}}',
                                                                       'PI_ENVOY_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                         '}}',
                                                                       'PI_LEGION_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                          '}}',
                                                                       'PI_DISPATCH_STATE': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                            '}}',
                                                                       'CLAUDE_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                       '}}',
                                                                       'LEGION_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                       '}}'},
                                                           'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                        'RELEASE_NOTES_FAMILY': '${{ '
                                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.family '
                                                                                                '}}',
                                                                        'RELEASE_NOTES_SHA256': '${{ '
                                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes_sha256 '
                                                                                                '}}',
                                                                        'RELEASE_NOTES_PRESENT': '${{ '
                                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes '
                                                                                                 '}}',
                                                                        'RELEASE_TAG': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.tag '
                                                                                       '}}',
                                                                        'RELEASE_NOTES_FILE': '${{ '
                                                                                              'runner.temp '
                                                                                              '}}/notes/pi_dispatch/release-notes.md'},
                                                           'env.workflow': {},
                                                           'if': '!cancelled() && steps.source.outcome == '
                                                                 "'success' && "
                                                                 "steps.source.outputs.pi_dispatch == 'true' "
                                                                 '&& '
                                                                 'steps.download_pi_dispatch_notes.outcome '
                                                                 "== 'success' && "
                                                                 "steps.pi_dispatch_npm.outcome == 'success' "
                                                                 '&& steps.pi_dispatch_exists.outcome == '
                                                                 "'success' && "
                                                                 'steps.pi_dispatch_exists.outputs.eligible '
                                                                 "== 'true' && "
                                                                 '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes '
                                                                 "== 'false' || "
                                                                 'steps.pi_dispatch_notes.outcome == '
                                                                 "'success')",
                                                           'job_container': None,
                                                           'job_continue_on_error': None,
                                                           'job_defaults': None,
                                                           'job_if': None,
                                                           'job_needs': None,
                                                           'job_outputs': {'worker': '${{ '
                                                                                     'steps.worker_ready.outputs.ready '
                                                                                     '}}'},
                                                           'job_services': None,
                                                           'job_strategy': None,
                                                           'kind': 'run',
                                                           'shell': None,
                                                           'step_sha256': '4e659f641d2fd12820b4879431e4d0656031de1d2acb5e347be532d83e6e2b45',
                                                           'uses': None,
                                                           'with': {},
                                                           'workflow_defaults': None,
                                                           'working_directory': None},
                                                   'context': (69,
                                                               45,
                                                               104,
                                                               100,
                                                               82,
                                                               8,
                                                               55,
                                                               32,
                                                               64,
                                                               33,
                                                               4,
                                                               52,
                                                               15,
                                                               6,
                                                               48,
                                                               1,
                                                               108,
                                                               71,
                                                               92,
                                                               13,
                                                               40,
                                                               98,
                                                               78,
                                                               27)},
 'worker-image.yaml:publish:claude_names': {'kind': 'uses',
                                            'pin': None,
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': None,
                                                    'env.job': {'PI_ENVOY': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                            '}}',
                                                                'PI_LEGION': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                             '}}',
                                                                'PI_DISPATCH': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                               '}}',
                                                                'CLAUDE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                          '}}',
                                                                'PI_ENVOY_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                  '}}',
                                                                'PI_LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                   '}}',
                                                                'PI_DISPATCH_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                     '}}',
                                                                'CLAUDE_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                '}}',
                                                                'LEGION_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                '}}'},
                                                    'env.step': {},
                                                    'env.workflow': {},
                                                    'if': '${{ !cancelled() && steps.claude_package.outcome '
                                                          "== 'success' }}",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': None,
                                                    'job_if': None,
                                                    'job_needs': None,
                                                    'job_outputs': {'worker': '${{ '
                                                                              'steps.worker_ready.outputs.ready '
                                                                              '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'uses',
                                                    'shell': None,
                                                    'step_sha256': '31c3dcea3892c4035b7b0f0112c4f2fe397931b7585be7c9ae76e7915a7985cd',
                                                    'uses': './.github/actions/private-names-packed-plugin',
                                                    'with': {'directory': '${{ runner.temp '
                                                                          '}}/packages/claude-envoy-tarball',
                                                             'private-name-terms': '${{ '
                                                                                   'secrets.PRIVATE_NAME_TERMS '
                                                                                   '}}'},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (69,
                                                        45,
                                                        104,
                                                        100,
                                                        82,
                                                        8,
                                                        55,
                                                        32,
                                                        64,
                                                        33,
                                                        4,
                                                        52,
                                                        15,
                                                        6,
                                                        48,
                                                        1,
                                                        108,
                                                        71,
                                                        92,
                                                        13,
                                                        40,
                                                        98,
                                                        78,
                                                        27,
                                                        35)},
 'worker-image.yaml:publish:codex_names': {'kind': 'uses',
                                           'pin': None,
                                           'own': {'continue_on_error': None,
                                                   'defaults_run_shell': None,
                                                   'effective_shell': None,
                                                   'effective_working_directory': None,
                                                   'env.job': {'PI_ENVOY': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                           '}}',
                                                               'PI_LEGION': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                            '}}',
                                                               'PI_DISPATCH': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                              '}}',
                                                               'CLAUDE': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                         '}}',
                                                               'PI_ENVOY_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                 '}}',
                                                               'PI_LEGION_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                  '}}',
                                                               'PI_DISPATCH_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                    '}}',
                                                               'CLAUDE_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                               '}}',
                                                               'LEGION_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                               '}}'},
                                                   'env.step': {},
                                                   'env.workflow': {},
                                                   'if': '${{ !cancelled() && steps.codex_package.outcome == '
                                                         "'success' }}",
                                                   'job_container': None,
                                                   'job_continue_on_error': None,
                                                   'job_defaults': None,
                                                   'job_if': None,
                                                   'job_needs': None,
                                                   'job_outputs': {'worker': '${{ '
                                                                             'steps.worker_ready.outputs.ready '
                                                                             '}}'},
                                                   'job_services': None,
                                                   'job_strategy': None,
                                                   'kind': 'uses',
                                                   'shell': None,
                                                   'step_sha256': '5e6c841bdb9dbe1375a6422dab35de9ed121c4056fc95b7cdb95c78882cc53d1',
                                                   'uses': './.github/actions/private-names-packed-plugin',
                                                   'with': {'package': 'codex-envoy',
                                                            'directory': '${{ runner.temp '
                                                                         '}}/packages/codex-envoy-tarball',
                                                            'private-name-terms': '${{ '
                                                                                  'secrets.PRIVATE_NAME_TERMS '
                                                                                  '}}'},
                                                   'workflow_defaults': None,
                                                   'working_directory': None},
                                           'context': (69,
                                                       45,
                                                       104,
                                                       100,
                                                       82,
                                                       8,
                                                       55,
                                                       32,
                                                       64,
                                                       33,
                                                       4,
                                                       52,
                                                       15,
                                                       6,
                                                       48,
                                                       1,
                                                       108,
                                                       71,
                                                       92,
                                                       13,
                                                       40,
                                                       98,
                                                       78,
                                                       27,
                                                       35,
                                                       20)},
 'worker-image.yaml:publish:claude_notes': {'kind': 'uses',
                                            'pin': None,
                                            'own': {'continue_on_error': None,
                                                    'defaults_run_shell': None,
                                                    'effective_shell': None,
                                                    'effective_working_directory': None,
                                                    'env.job': {'PI_ENVOY': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                            '}}',
                                                                'PI_LEGION': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                             '}}',
                                                                'PI_DISPATCH': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                               '}}',
                                                                'CLAUDE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                          '}}',
                                                                'PI_ENVOY_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                  '}}',
                                                                'PI_LEGION_STATE': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                   '}}',
                                                                'PI_DISPATCH_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                     '}}',
                                                                'CLAUDE_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                '}}',
                                                                'LEGION_STATE': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                '}}'},
                                                    'env.step': {},
                                                    'env.workflow': {},
                                                    'if': '!cancelled() && '
                                                          'steps.download_claude_envoy_notes.outcome == '
                                                          "'success' && "
                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes '
                                                          "== 'true'",
                                                    'job_container': None,
                                                    'job_continue_on_error': None,
                                                    'job_defaults': None,
                                                    'job_if': None,
                                                    'job_needs': None,
                                                    'job_outputs': {'worker': '${{ '
                                                                              'steps.worker_ready.outputs.ready '
                                                                              '}}'},
                                                    'job_services': None,
                                                    'job_strategy': None,
                                                    'kind': 'uses',
                                                    'shell': None,
                                                    'step_sha256': 'e9e7790c6e1af5d5a12ea2a18794e2611495c6406b0dacedfcce2008d178a80c',
                                                    'uses': './.github/actions/private-names-release-notes',
                                                    'with': {'artifact': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes_artifact '
                                                                         '}}',
                                                             'private-name-terms': '${{ '
                                                                                   'secrets.PRIVATE_NAME_TERMS '
                                                                                   '}}'},
                                                    'workflow_defaults': None,
                                                    'working_directory': None},
                                            'context': (69,
                                                        45,
                                                        104,
                                                        100,
                                                        82,
                                                        8,
                                                        55,
                                                        32,
                                                        64,
                                                        33,
                                                        4,
                                                        52,
                                                        15,
                                                        6,
                                                        48,
                                                        1,
                                                        108,
                                                        71,
                                                        92,
                                                        13,
                                                        40,
                                                        98,
                                                        78,
                                                        27,
                                                        35,
                                                        20,
                                                        43)},
 'worker-image.yaml:publish:claude': {'kind': 'run',
                                      'pin': 'literal',
                                      'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" '
                                                 '@sjawhar/claude-envoy "$CLAUDE" '
                                                 '"$RUNNER_TEMP"/packages/claude-envoy-tarball/*.tgz',
                                      'own': {'continue_on_error': None,
                                              'defaults_run_shell': None,
                                              'effective_shell': None,
                                              'effective_working_directory': None,
                                              'env.job': {'PI_ENVOY': '${{ '
                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                      '}}',
                                                          'PI_LEGION': '${{ '
                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                       '}}',
                                                          'PI_DISPATCH': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                         '}}',
                                                          'CLAUDE': '${{ '
                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                    '}}',
                                                          'PI_ENVOY_STATE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                            '}}',
                                                          'PI_LEGION_STATE': '${{ '
                                                                             'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                             '}}',
                                                          'PI_DISPATCH_STATE': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                               '}}',
                                                          'CLAUDE_STATE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                          '}}',
                                                          'LEGION_STATE': '${{ '
                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                          '}}'},
                                              'env.step': {},
                                              'env.workflow': {},
                                              'if': "!cancelled() && steps.source.outcome == 'success' && "
                                                    "steps.source.outputs.claude == 'true' && "
                                                    "steps.npm.outcome == 'success' && "
                                                    "steps.claude_names.outcome == 'success' && "
                                                    "steps.download_claude_envoy_notes.outcome == 'success' "
                                                    '&& '
                                                    '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes '
                                                    "== 'false' || steps.claude_notes.outcome == 'success')",
                                              'job_container': None,
                                              'job_continue_on_error': None,
                                              'job_defaults': None,
                                              'job_if': None,
                                              'job_needs': None,
                                              'job_outputs': {'worker': '${{ '
                                                                        'steps.worker_ready.outputs.ready '
                                                                        '}}'},
                                              'job_services': None,
                                              'job_strategy': None,
                                              'kind': 'run',
                                              'shell': None,
                                              'step_sha256': '00f4d4ce84945c1d3386749a196695394b21056baa2eb5c7cfbf3bc87616d2d8',
                                              'uses': None,
                                              'with': {},
                                              'workflow_defaults': None,
                                              'working_directory': None},
                                      'context': (69,
                                                  45,
                                                  104,
                                                  100,
                                                  82,
                                                  8,
                                                  55,
                                                  32,
                                                  64,
                                                  33,
                                                  4,
                                                  52,
                                                  15,
                                                  6,
                                                  48,
                                                  1,
                                                  108,
                                                  71,
                                                  92,
                                                  13,
                                                  40,
                                                  98,
                                                  78,
                                                  27,
                                                  35,
                                                  20,
                                                  43,
                                                  101)},
 'worker-image.yaml:publish:codex': {'kind': 'run',
                                     'pin': 'literal',
                                     'program': '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" '
                                                '@sjawhar/codex-envoy "$CLAUDE" '
                                                '"$RUNNER_TEMP"/packages/codex-envoy-tarball/*.tgz',
                                     'own': {'continue_on_error': None,
                                             'defaults_run_shell': None,
                                             'effective_shell': None,
                                             'effective_working_directory': None,
                                             'env.job': {'PI_ENVOY': '${{ '
                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                     '}}',
                                                         'PI_LEGION': '${{ '
                                                                      'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                      '}}',
                                                         'PI_DISPATCH': '${{ '
                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                        '}}',
                                                         'CLAUDE': '${{ '
                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                   '}}',
                                                         'PI_ENVOY_STATE': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                           '}}',
                                                         'PI_LEGION_STATE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                            '}}',
                                                         'PI_DISPATCH_STATE': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                              '}}',
                                                         'CLAUDE_STATE': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                         '}}',
                                                         'LEGION_STATE': '${{ '
                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                         '}}'},
                                             'env.step': {},
                                             'env.workflow': {},
                                             'if': "!cancelled() && steps.source.outcome == 'success' && "
                                                   "steps.source.outputs.claude == 'true' && "
                                                   "steps.npm.outcome == 'success' && "
                                                   "steps.codex_names.outcome == 'success' && "
                                                   "steps.download_claude_envoy_notes.outcome == 'success' "
                                                   '&& '
                                                   '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes '
                                                   "== 'false' || steps.claude_notes.outcome == 'success')",
                                             'job_container': None,
                                             'job_continue_on_error': None,
                                             'job_defaults': None,
                                             'job_if': None,
                                             'job_needs': None,
                                             'job_outputs': {'worker': '${{ steps.worker_ready.outputs.ready '
                                                                       '}}'},
                                             'job_services': None,
                                             'job_strategy': None,
                                             'kind': 'run',
                                             'shell': None,
                                             'step_sha256': '9417ed07cde9b4f04a0207ebba5c2f5080f8fee4ccc3e84e8533a221ea683276',
                                             'uses': None,
                                             'with': {},
                                             'workflow_defaults': None,
                                             'working_directory': None},
                                     'context': (69,
                                                 45,
                                                 104,
                                                 100,
                                                 82,
                                                 8,
                                                 55,
                                                 32,
                                                 64,
                                                 33,
                                                 4,
                                                 52,
                                                 15,
                                                 6,
                                                 48,
                                                 1,
                                                 108,
                                                 71,
                                                 92,
                                                 13,
                                                 40,
                                                 98,
                                                 78,
                                                 27,
                                                 35,
                                                 20,
                                                 43,
                                                 101,
                                                 0)},
 'worker-image.yaml:publish:claude_release': {'kind': 'run',
                                              'pin': 'literal',
                                              'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                         '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                         '"$RELEASE_NOTES_SHA256" "$RELEASE_NOTES_PRESENT" '
                                                         '"$RELEASE_TAG" "$RELEASE_NOTES_FILE" '
                                                         '"$RUNNER_TEMP"/packages/claude-envoy-tarball/*.tgz',
                                              'own': {'continue_on_error': None,
                                                      'defaults_run_shell': None,
                                                      'effective_shell': None,
                                                      'effective_working_directory': None,
                                                      'env.job': {'PI_ENVOY': '${{ '
                                                                              'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.version '
                                                                              '}}',
                                                                  'PI_LEGION': '${{ '
                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.version '
                                                                               '}}',
                                                                  'PI_DISPATCH': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.version '
                                                                                 '}}',
                                                                  'CLAUDE': '${{ '
                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.version '
                                                                            '}}',
                                                                  'PI_ENVOY_STATE': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_envoy.state '
                                                                                    '}}',
                                                                  'PI_LEGION_STATE': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_legion.state '
                                                                                     '}}',
                                                                  'PI_DISPATCH_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.state '
                                                                                       '}}',
                                                                  'CLAUDE_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.state '
                                                                                  '}}',
                                                                  'LEGION_STATE': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                  '}}'},
                                                      'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                   'RELEASE_NOTES_FAMILY': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.family '
                                                                                           '}}',
                                                                   'RELEASE_NOTES_SHA256': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes_sha256 '
                                                                                           '}}',
                                                                   'RELEASE_NOTES_PRESENT': '${{ '
                                                                                            'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes '
                                                                                            '}}',
                                                                   'RELEASE_TAG': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.tag '
                                                                                  '}}',
                                                                   'RELEASE_NOTES_FILE': '${{ runner.temp '
                                                                                         '}}/notes/claude_envoy/release-notes.md'},
                                                      'env.workflow': {},
                                                      'if': '!cancelled() && steps.source.outcome == '
                                                            "'success' && steps.source.outputs.claude == "
                                                            "'true' && "
                                                            'steps.download_claude_envoy_notes.outcome == '
                                                            "'success' && steps.claude.outcome == 'success' "
                                                            "&& steps.codex.outcome == 'success' && "
                                                            '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).claude_envoy.notes '
                                                            "== 'false' || steps.claude_notes.outcome == "
                                                            "'success')",
                                                      'job_container': None,
                                                      'job_continue_on_error': None,
                                                      'job_defaults': None,
                                                      'job_if': None,
                                                      'job_needs': None,
                                                      'job_outputs': {'worker': '${{ '
                                                                                'steps.worker_ready.outputs.ready '
                                                                                '}}'},
                                                      'job_services': None,
                                                      'job_strategy': None,
                                                      'kind': 'run',
                                                      'shell': None,
                                                      'step_sha256': '6d04d45dbdf68493e1e21bf67b2800c78b7351aa8567efcc4af3870cb339ef8a',
                                                      'uses': None,
                                                      'with': {},
                                                      'workflow_defaults': None,
                                                      'working_directory': None},
                                              'context': (69,
                                                          45,
                                                          104,
                                                          100,
                                                          82,
                                                          8,
                                                          55,
                                                          32,
                                                          64,
                                                          33,
                                                          4,
                                                          52,
                                                          15,
                                                          6,
                                                          48,
                                                          1,
                                                          108,
                                                          71,
                                                          92,
                                                          13,
                                                          40,
                                                          98,
                                                          78,
                                                          27,
                                                          35,
                                                          20,
                                                          43,
                                                          101,
                                                          0,
                                                          66)},
 'worker-image.yaml:publish_worker:worker_registry': {'kind': 'uses',
                                                      'pin': None,
                                                      'own': {'continue_on_error': None,
                                                              'defaults_run_shell': None,
                                                              'effective_shell': None,
                                                              'effective_working_directory': None,
                                                              'env.job': {'LEGION': '${{ '
                                                                                    'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                    '}}',
                                                                          'LEGION_STATE': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                          '}}',
                                                                          'WORKER_IMAGE': '${{ '
                                                                                          'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                          '}}',
                                                                          'WORKER_DIGEST': '${{ '
                                                                                           'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                           '}}',
                                                                          'DIST_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                        '}}',
                                                                          'DIST_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                         '}}'},
                                                              'env.step': {},
                                                              'env.workflow': {},
                                                              'if': '${{ !cancelled() && '
                                                                    "steps.source.outcome == 'success' && "
                                                                    "steps.source.outputs.current == 'true' "
                                                                    '}}',
                                                              'job_container': None,
                                                              'job_continue_on_error': None,
                                                              'job_defaults': None,
                                                              'job_if': '${{ !cancelled() && '
                                                                        'needs.publish.outputs.worker == '
                                                                        "'true' }}",
                                                              'job_needs': 'publish',
                                                              'job_outputs': None,
                                                              'job_services': None,
                                                              'job_strategy': None,
                                                              'kind': 'uses',
                                                              'shell': None,
                                                              'step_sha256': '3ecc56120d6ef22a24c59404771530a91a3ce1a65d4cbee27b4fccb9846f4129',
                                                              'uses': 'docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550',
                                                              'with': {'registry': 'ghcr.io',
                                                                       'username': '${{ github.actor }}',
                                                                       'password': '${{ github.token }}'},
                                                              'workflow_defaults': None,
                                                              'working_directory': None},
                                                      'context': (69, 89, 46)},
 'worker-image.yaml:publish_worker:worker_archive': {'kind': 'uses',
                                                     'pin': None,
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {'LEGION': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                   '}}',
                                                                         'LEGION_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                         '}}',
                                                                         'WORKER_IMAGE': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                         '}}',
                                                                         'WORKER_DIGEST': '${{ '
                                                                                          'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                          '}}',
                                                                         'DIST_IMAGE': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                       '}}',
                                                                         'DIST_DIGEST': '${{ '
                                                                                        'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                        '}}'},
                                                             'env.step': {},
                                                             'env.workflow': {},
                                                             'if': '${{ !cancelled() && steps.held.outcome '
                                                                   "== 'success' && "
                                                                   "steps.held.outputs.present != 'true' }}",
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': '${{ !cancelled() && '
                                                                       'needs.publish.outputs.worker == '
                                                                       "'true' }}",
                                                             'job_needs': 'publish',
                                                             'job_outputs': None,
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'uses',
                                                             'shell': None,
                                                             'step_sha256': '390a91cb2333549d99934745885f8e8624eb3ca23f6b861d12ea505935d20aca',
                                                             'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                             'with': {'name': 'worker-oci',
                                                                      'path': '${{ runner.temp }}'},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (69, 89, 46, 28, 95)},
 'worker-image.yaml:publish_worker:worker_layout': {'kind': 'run',
                                                    'pin': 'literal',
                                                    'program': 'skopeo copy --all --preserve-digests '
                                                               '--digestfile "$RUNNER_TEMP/worker.digest" '
                                                               '\\\n'
                                                               '  "oci-archive:$RUNNER_TEMP/worker.oci.tar" '
                                                               '"oci:$RUNNER_TEMP/worker-oci"\n'
                                                               'digest=$(cat "$RUNNER_TEMP/worker.digest")\n'
                                                               'if [ "$digest" != "$WORKER_DIGEST" ]; then\n'
                                                               "  printf '::error::Worker archive has digest "
                                                               '%s; expected %s.\\n\' "$digest" '
                                                               '"$WORKER_DIGEST" >&2\n'
                                                               '  exit 1\n'
                                                               'fi\n',
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                  '}}',
                                                                        'LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                        '}}',
                                                                        'WORKER_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                        '}}',
                                                                        'WORKER_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                         '}}',
                                                                        'DIST_IMAGE': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                      '}}',
                                                                        'DIST_DIGEST': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                       '}}'},
                                                            'env.step': {},
                                                            'env.workflow': {},
                                                            'if': '${{ !cancelled() && '
                                                                  "steps.worker_archive.outcome == 'success' "
                                                                  '}}',
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': '${{ !cancelled() && '
                                                                      'needs.publish.outputs.worker == '
                                                                      "'true' }}",
                                                            'job_needs': 'publish',
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'run',
                                                            'shell': None,
                                                            'step_sha256': '6a6d6c9ce241044e01ec31f3bb70170a041449e795f8416a099a854282cfe36d',
                                                            'uses': None,
                                                            'with': {},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69, 89, 46, 28, 95, 25)},
 'worker-image.yaml:publish_worker:worker_attest': {'kind': 'uses',
                                                    'pin': None,
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                  '}}',
                                                                        'LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                        '}}',
                                                                        'WORKER_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                        '}}',
                                                                        'WORKER_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                         '}}',
                                                                        'DIST_IMAGE': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                      '}}',
                                                                        'DIST_DIGEST': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                       '}}'},
                                                            'env.step': {},
                                                            'env.workflow': {},
                                                            'if': '${{ !cancelled() && steps.source.outcome '
                                                                  "== 'success' && "
                                                                  "steps.source.outputs.current == 'true' && "
                                                                  "steps.worker_layout.outcome == 'success' "
                                                                  '}}',
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': '${{ !cancelled() && '
                                                                      'needs.publish.outputs.worker == '
                                                                      "'true' }}",
                                                            'job_needs': 'publish',
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'uses',
                                                            'shell': None,
                                                            'step_sha256': 'c00fcb113433043075d950952e9551e80349c41b88a91c32b7d8c857013b869f',
                                                            'uses': 'actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8',
                                                            'with': {'subject-name': '${{ env.WORKER_IMAGE '
                                                                                     '}}',
                                                                     'subject-digest': '${{ '
                                                                                       'env.WORKER_DIGEST '
                                                                                       '}}'},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69, 89, 46, 28, 95, 25, 47)},
 'worker-image.yaml:publish_worker:worker': {'kind': 'run',
                                             'pin': 'literal',
                                             'program': 'if [ "$PRESENT" != true ]; then\n'
                                                        '  skopeo copy --all --preserve-digests '
                                                        '"oci:$RUNNER_TEMP/worker-oci" '
                                                        '"docker://$WORKER_IMAGE:sha-${GITHUB_SHA::12}"\n'
                                                        'fi\n',
                                             'own': {'continue_on_error': None,
                                                     'defaults_run_shell': None,
                                                     'effective_shell': None,
                                                     'effective_working_directory': None,
                                                     'env.job': {'LEGION': '${{ '
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                           '}}',
                                                                 'LEGION_STATE': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                 '}}',
                                                                 'WORKER_IMAGE': '${{ '
                                                                                 'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                 '}}',
                                                                 'WORKER_DIGEST': '${{ '
                                                                                  'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                  '}}',
                                                                 'DIST_IMAGE': '${{ '
                                                                               'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                               '}}',
                                                                 'DIST_DIGEST': '${{ '
                                                                                'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                '}}'},
                                                     'env.step': {'PRESENT': '${{ steps.held.outputs.present '
                                                                             '}}'},
                                                     'env.workflow': {},
                                                     'if': '!cancelled() && steps.source.outcome == '
                                                           "'success' && steps.source.outputs.current == "
                                                           "'true' && steps.held.outcome == 'success' && "
                                                           "(steps.held.outputs.present == 'true' || "
                                                           "steps.worker_attest.outcome == 'success')",
                                                     'job_container': None,
                                                     'job_continue_on_error': None,
                                                     'job_defaults': None,
                                                     'job_if': '${{ !cancelled() && '
                                                               "needs.publish.outputs.worker == 'true' }}",
                                                     'job_needs': 'publish',
                                                     'job_outputs': None,
                                                     'job_services': None,
                                                     'job_strategy': None,
                                                     'kind': 'run',
                                                     'shell': None,
                                                     'step_sha256': '2157ca601c8867eb784f910c0f97c6a380857fcae1e18590e965e3606b2e778b',
                                                     'uses': None,
                                                     'with': {},
                                                     'workflow_defaults': None,
                                                     'working_directory': None},
                                             'context': (69, 89, 46, 28, 95, 25, 47, 85)},
 'worker-image.yaml:publish_worker:download_legion_notes': {'kind': 'uses',
                                                            'pin': None,
                                                            'own': {'continue_on_error': None,
                                                                    'defaults_run_shell': None,
                                                                    'effective_shell': None,
                                                                    'effective_working_directory': None,
                                                                    'env.job': {'LEGION': '${{ '
                                                                                          'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                          '}}',
                                                                                'LEGION_STATE': '${{ '
                                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                                '}}',
                                                                                'WORKER_IMAGE': '${{ '
                                                                                                'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                                '}}',
                                                                                'WORKER_DIGEST': '${{ '
                                                                                                 'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                                 '}}',
                                                                                'DIST_IMAGE': '${{ '
                                                                                              'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                              '}}',
                                                                                'DIST_DIGEST': '${{ '
                                                                                               'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                               '}}'},
                                                                    'env.step': {},
                                                                    'env.workflow': {},
                                                                    'if': '${{ !cancelled() && '
                                                                          "steps.worker.outcome == 'success' "
                                                                          '&& '
                                                                          'fromJSON(inputs.builds).legion_build.result '
                                                                          "== 'success' && env.LEGION_STATE "
                                                                          "== 'reserved' }}",
                                                                    'job_container': None,
                                                                    'job_continue_on_error': None,
                                                                    'job_defaults': None,
                                                                    'job_if': '${{ !cancelled() && '
                                                                              'needs.publish.outputs.worker '
                                                                              "== 'true' }}",
                                                                    'job_needs': 'publish',
                                                                    'job_outputs': None,
                                                                    'job_services': None,
                                                                    'job_strategy': None,
                                                                    'kind': 'uses',
                                                                    'shell': None,
                                                                    'step_sha256': '7b4b08a4ed857abb78977b4bbc2e922f29601c9201e51a9b26b96f2324176239',
                                                                    'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                    'with': {'name': '${{ '
                                                                                     'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes_artifact '
                                                                                     '}}',
                                                                             'path': '${{ runner.temp '
                                                                                     '}}/notes/legion'},
                                                                    'workflow_defaults': None,
                                                                    'working_directory': None},
                                                            'context': (69, 89, 46, 28, 95, 25, 47, 85, 14)},
 'worker-image.yaml:publish_worker:legion_notes': {'kind': 'uses',
                                                   'pin': None,
                                                   'own': {'continue_on_error': None,
                                                           'defaults_run_shell': None,
                                                           'effective_shell': None,
                                                           'effective_working_directory': None,
                                                           'env.job': {'LEGION': '${{ '
                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                 '}}',
                                                                       'LEGION_STATE': '${{ '
                                                                                       'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                       '}}',
                                                                       'WORKER_IMAGE': '${{ '
                                                                                       'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                       '}}',
                                                                       'WORKER_DIGEST': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                        '}}',
                                                                       'DIST_IMAGE': '${{ '
                                                                                     'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                     '}}',
                                                                       'DIST_DIGEST': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                      '}}'},
                                                           'env.step': {},
                                                           'env.workflow': {},
                                                           'if': '!cancelled() && '
                                                                 'steps.download_legion_notes.outcome == '
                                                                 "'success' && "
                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes '
                                                                 "== 'true'",
                                                           'job_container': None,
                                                           'job_continue_on_error': None,
                                                           'job_defaults': None,
                                                           'job_if': '${{ !cancelled() && '
                                                                     "needs.publish.outputs.worker == 'true' "
                                                                     '}}',
                                                           'job_needs': 'publish',
                                                           'job_outputs': None,
                                                           'job_services': None,
                                                           'job_strategy': None,
                                                           'kind': 'uses',
                                                           'shell': None,
                                                           'step_sha256': 'b3c6bc2c6b504db7af126f0c3df394b68d9bd190174601a80f6d77bb8d756d31',
                                                           'uses': './.github/actions/private-names-release-notes',
                                                           'with': {'artifact': '${{ '
                                                                                'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes_artifact '
                                                                                '}}',
                                                                    'private-name-terms': '${{ '
                                                                                          'secrets.PRIVATE_NAME_TERMS '
                                                                                          '}}'},
                                                           'workflow_defaults': None,
                                                           'working_directory': None},
                                                   'context': (69, 89, 46, 28, 95, 25, 47, 85, 14, 58)},
 'worker-image.yaml:publish_worker:download_legion_assets': {'kind': 'uses',
                                                             'pin': None,
                                                             'own': {'continue_on_error': None,
                                                                     'defaults_run_shell': None,
                                                                     'effective_shell': None,
                                                                     'effective_working_directory': None,
                                                                     'env.job': {'LEGION': '${{ '
                                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                           '}}',
                                                                                 'LEGION_STATE': '${{ '
                                                                                                 'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                                 '}}',
                                                                                 'WORKER_IMAGE': '${{ '
                                                                                                 'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                                 '}}',
                                                                                 'WORKER_DIGEST': '${{ '
                                                                                                  'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                                  '}}',
                                                                                 'DIST_IMAGE': '${{ '
                                                                                               'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                               '}}',
                                                                                 'DIST_DIGEST': '${{ '
                                                                                                'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                                '}}'},
                                                                     'env.step': {},
                                                                     'env.workflow': {},
                                                                     'if': '!cancelled() && '
                                                                           'steps.worker.outcome == '
                                                                           "'success' && "
                                                                           'fromJSON(inputs.builds).legion_build.result '
                                                                           "== 'success' && env.LEGION_STATE "
                                                                           "== 'reserved' && "
                                                                           'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion_embed_ready '
                                                                           '&& '
                                                                           'steps.download_legion_notes.outcome '
                                                                           "== 'success' && "
                                                                           '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes '
                                                                           "== 'false' || "
                                                                           'steps.legion_notes.outcome == '
                                                                           "'success')",
                                                                     'job_container': None,
                                                                     'job_continue_on_error': None,
                                                                     'job_defaults': None,
                                                                     'job_if': '${{ !cancelled() && '
                                                                               'needs.publish.outputs.worker '
                                                                               "== 'true' }}",
                                                                     'job_needs': 'publish',
                                                                     'job_outputs': None,
                                                                     'job_services': None,
                                                                     'job_strategy': None,
                                                                     'kind': 'uses',
                                                                     'shell': None,
                                                                     'step_sha256': '3558e544b44b9d9a31cd0f1763b0794f7592bc23fc7a717a5eea9c93985e8588',
                                                                     'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                     'with': {'pattern': 'legion-assets-*',
                                                                              'path': 'legion-artifacts'},
                                                                     'workflow_defaults': None,
                                                                     'working_directory': None},
                                                             'context': (69,
                                                                         89,
                                                                         46,
                                                                         28,
                                                                         95,
                                                                         25,
                                                                         47,
                                                                         85,
                                                                         14,
                                                                         58,
                                                                         79)},
 'worker-image.yaml:publish_worker:legion_assets': {'kind': 'run',
                                                    'pin': 'literal',
                                                    'program': "listed=$(jq -er '.legion_targets[]' <<< "
                                                               '"$PLAN")\n'
                                                               'mapfile -t targets <<< "$listed"\n'
                                                               'if ! '
                                                               '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" '
                                                               'gather-assets legion-artifacts assets '
                                                               'legion-assets- \\\n'
                                                               '  "legion-{}.tar.gz" -- "${targets[@]}"; '
                                                               'then\n'
                                                               '  echo "::error::The build\'s artifacts are '
                                                               'not exactly the archive of every planned '
                                                               'target, so legion $LEGION is not published." '
                                                               '>&2\n'
                                                               '  exit 1\n'
                                                               'fi\n',
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                  '}}',
                                                                        'LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                        '}}',
                                                                        'WORKER_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                        '}}',
                                                                        'WORKER_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                         '}}',
                                                                        'DIST_IMAGE': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                      '}}',
                                                                        'DIST_DIGEST': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                       '}}'},
                                                            'env.step': {'PLAN': '${{ '
                                                                                 'fromJSON(inputs.builds).plan_and_reserve.outputs.plan '
                                                                                 '}}'},
                                                            'env.workflow': {},
                                                            'if': '${{ !cancelled() && '
                                                                  'steps.download_legion_assets.outcome == '
                                                                  "'success' }}",
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': '${{ !cancelled() && '
                                                                      'needs.publish.outputs.worker == '
                                                                      "'true' }}",
                                                            'job_needs': 'publish',
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'run',
                                                            'shell': None,
                                                            'step_sha256': '2821dea489ea18d49cff13499b0cd64b7570817c9dce2f461305884c27241e51',
                                                            'uses': None,
                                                            'with': {},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69,
                                                                89,
                                                                46,
                                                                28,
                                                                95,
                                                                25,
                                                                47,
                                                                85,
                                                                14,
                                                                58,
                                                                79,
                                                                136)},
 'worker-image.yaml:publish_worker:worker_version': {'kind': 'run',
                                                     'pin': 'literal',
                                                     'program': 'held=$("$GITHUB_WORKSPACE/.github/scripts/release-registry-image.sh" '
                                                                '"$WORKER_IMAGE:$LEGION" worker-image.yaml '
                                                                '"$WORKER_DIGEST")\n'
                                                                'if [ -z "$held" ]; then\n'
                                                                '  source="oci:$RUNNER_TEMP/worker-oci"\n'
                                                                '  if [ "$PRESENT" = true ]; then\n'
                                                                '    '
                                                                'source="docker://$WORKER_IMAGE@$WORKER_DIGEST"\n'
                                                                '  fi\n'
                                                                '  skopeo copy --all --preserve-digests '
                                                                '"$source" "docker://$WORKER_IMAGE:$LEGION"\n'
                                                                'fi\n',
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {'LEGION': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                   '}}',
                                                                         'LEGION_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                         '}}',
                                                                         'WORKER_IMAGE': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                         '}}',
                                                                         'WORKER_DIGEST': '${{ '
                                                                                          'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                          '}}',
                                                                         'DIST_IMAGE': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                       '}}',
                                                                         'DIST_DIGEST': '${{ '
                                                                                        'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                        '}}'},
                                                             'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                          'PRESENT': '${{ '
                                                                                     'steps.held.outputs.present '
                                                                                     '}}'},
                                                             'env.workflow': {},
                                                             'if': '${{ !cancelled() && steps.source.outcome '
                                                                   "== 'success' && "
                                                                   "steps.source.outputs.current == 'true' "
                                                                   '&& steps.legion_assets.outcome == '
                                                                   "'success' && "
                                                                   'steps.legion_source.outputs.current == '
                                                                   "'true' }}",
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': '${{ !cancelled() && '
                                                                       'needs.publish.outputs.worker == '
                                                                       "'true' }}",
                                                             'job_needs': 'publish',
                                                             'job_outputs': None,
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'run',
                                                             'shell': None,
                                                             'step_sha256': '23ac43651ef6dccff24a48777655a9599fbc725375128f1814009f58aa3b93f3',
                                                             'uses': None,
                                                             'with': {},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (69,
                                                                 89,
                                                                 46,
                                                                 28,
                                                                 95,
                                                                 25,
                                                                 47,
                                                                 85,
                                                                 14,
                                                                 58,
                                                                 79,
                                                                 136,
                                                                 135,
                                                                 111)},
 'worker-image.yaml:publish_worker:legion_attest': {'kind': 'uses',
                                                    'pin': None,
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'LEGION': '${{ '
                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                  '}}',
                                                                        'LEGION_STATE': '${{ '
                                                                                        'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                        '}}',
                                                                        'WORKER_IMAGE': '${{ '
                                                                                        'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                        '}}',
                                                                        'WORKER_DIGEST': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                         '}}',
                                                                        'DIST_IMAGE': '${{ '
                                                                                      'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                      '}}',
                                                                        'DIST_DIGEST': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                       '}}'},
                                                            'env.step': {},
                                                            'env.workflow': {},
                                                            'if': '${{ !cancelled() && steps.source.outcome '
                                                                  "== 'success' && "
                                                                  "steps.source.outputs.current == 'true' && "
                                                                  "steps.worker_version.outcome == 'success' "
                                                                  '&& steps.legion_source.outputs.current == '
                                                                  "'true' }}",
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': '${{ !cancelled() && '
                                                                      'needs.publish.outputs.worker == '
                                                                      "'true' }}",
                                                            'job_needs': 'publish',
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'uses',
                                                            'shell': None,
                                                            'step_sha256': '3297283ce17425acc4181010c05b2faafda4f0767051f5b35fe9081663488c40',
                                                            'uses': 'actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8',
                                                            'with': {'subject-path': 'assets/*.tar.gz'},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69,
                                                                89,
                                                                46,
                                                                28,
                                                                95,
                                                                25,
                                                                47,
                                                                85,
                                                                14,
                                                                58,
                                                                79,
                                                                136,
                                                                135,
                                                                111,
                                                                16)},
 'worker-image.yaml:publish_worker:legion_release_files': {'kind': 'run',
                                                           'pin': 'literal',
                                                           'program': '(cd assets && sha256sum -- *.tar.gz > '
                                                                      'SHA256SUMS)\n'
                                                                      "printf '\\n## Worker "
                                                                      "image\\n\\n`%s@%s`\\n' "
                                                                      '"$WORKER_IMAGE" "$WORKER_DIGEST" > '
                                                                      '"$RELEASE_NOTES_AFTER"\n',
                                                           'own': {'continue_on_error': None,
                                                                   'defaults_run_shell': None,
                                                                   'effective_shell': None,
                                                                   'effective_working_directory': None,
                                                                   'env.job': {'LEGION': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                         '}}',
                                                                               'LEGION_STATE': '${{ '
                                                                                               'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                               '}}',
                                                                               'WORKER_IMAGE': '${{ '
                                                                                               'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                               '}}',
                                                                               'WORKER_DIGEST': '${{ '
                                                                                                'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                                '}}',
                                                                               'DIST_IMAGE': '${{ '
                                                                                             'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                             '}}',
                                                                               'DIST_DIGEST': '${{ '
                                                                                              'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                              '}}'},
                                                                   'env.step': {'RELEASE_NOTES_AFTER': '${{ '
                                                                                                       'runner.temp '
                                                                                                       '}}/legion-release-after.md'},
                                                                   'env.workflow': {},
                                                                   'if': '!cancelled() && '
                                                                         "steps.source.outcome == 'success' "
                                                                         '&& steps.source.outputs.current == '
                                                                         "'true' && "
                                                                         'steps.legion_attest.outcome == '
                                                                         "'success' && "
                                                                         'steps.legion_source.outputs.current '
                                                                         "== 'true'",
                                                                   'job_container': None,
                                                                   'job_continue_on_error': None,
                                                                   'job_defaults': None,
                                                                   'job_if': '${{ !cancelled() && '
                                                                             'needs.publish.outputs.worker '
                                                                             "== 'true' }}",
                                                                   'job_needs': 'publish',
                                                                   'job_outputs': None,
                                                                   'job_services': None,
                                                                   'job_strategy': None,
                                                                   'kind': 'run',
                                                                   'shell': None,
                                                                   'step_sha256': '6d9fce847aa85dea32183475b42045217655ad7ee82d358fa8a3d73ea805aaf7',
                                                                   'uses': None,
                                                                   'with': {},
                                                                   'workflow_defaults': None,
                                                                   'working_directory': None},
                                                           'context': (69,
                                                                       89,
                                                                       46,
                                                                       28,
                                                                       95,
                                                                       25,
                                                                       47,
                                                                       85,
                                                                       14,
                                                                       58,
                                                                       79,
                                                                       136,
                                                                       135,
                                                                       111,
                                                                       16,
                                                                       21)},
 'worker-image.yaml:publish_worker:legion_release': {'kind': 'run',
                                                     'pin': 'literal',
                                                     'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                                '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                                '"$RELEASE_NOTES_SHA256" '
                                                                '"$RELEASE_NOTES_PRESENT" "$RELEASE_TAG" '
                                                                '"$RELEASE_NOTES_FILE" --append-notes '
                                                                '"$RELEASE_NOTES_AFTER" assets/*',
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {'LEGION': '${{ '
                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.version '
                                                                                   '}}',
                                                                         'LEGION_STATE': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.state '
                                                                                         '}}',
                                                                         'WORKER_IMAGE': '${{ '
                                                                                         'fromJSON(inputs.builds).worker_image.outputs.image '
                                                                                         '}}',
                                                                         'WORKER_DIGEST': '${{ '
                                                                                          'fromJSON(inputs.builds).worker_image.outputs.digest '
                                                                                          '}}',
                                                                         'DIST_IMAGE': '${{ '
                                                                                       'fromJSON(inputs.builds).dist_build.outputs.image '
                                                                                       '}}',
                                                                         'DIST_DIGEST': '${{ '
                                                                                        'fromJSON(inputs.builds).dist_build.outputs.digest '
                                                                                        '}}'},
                                                             'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                          'RELEASE_NOTES_FAMILY': '${{ '
                                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.family '
                                                                                                  '}}',
                                                                          'RELEASE_NOTES_SHA256': '${{ '
                                                                                                  'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes_sha256 '
                                                                                                  '}}',
                                                                          'RELEASE_NOTES_PRESENT': '${{ '
                                                                                                   'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes '
                                                                                                   '}}',
                                                                          'RELEASE_TAG': '${{ '
                                                                                         'fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.tag '
                                                                                         '}}',
                                                                          'RELEASE_NOTES_FILE': '${{ '
                                                                                                'runner.temp '
                                                                                                '}}/notes/legion/release-notes.md',
                                                                          'RELEASE_NOTES_AFTER': '${{ '
                                                                                                 'runner.temp '
                                                                                                 '}}/legion-release-after.md'},
                                                             'env.workflow': {},
                                                             'if': '!cancelled() && steps.source.outcome == '
                                                                   "'success' && "
                                                                   "steps.source.outputs.current == 'true' "
                                                                   '&& steps.legion_attest.outcome == '
                                                                   "'success' && "
                                                                   'steps.legion_source.outputs.current == '
                                                                   "'true' && "
                                                                   'steps.download_legion_notes.outcome == '
                                                                   "'success' && "
                                                                   'steps.legion_release_files.outcome == '
                                                                   "'success' && "
                                                                   '(fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).legion.notes '
                                                                   "== 'false' || steps.legion_notes.outcome "
                                                                   "== 'success')",
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': '${{ !cancelled() && '
                                                                       'needs.publish.outputs.worker == '
                                                                       "'true' }}",
                                                             'job_needs': 'publish',
                                                             'job_outputs': None,
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'run',
                                                             'shell': None,
                                                             'step_sha256': '6d83d7fb782b668a91446602ccfd27baca631ad6da925a41f53c29ffb15b2771',
                                                             'uses': None,
                                                             'with': {},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (69,
                                                                 89,
                                                                 46,
                                                                 28,
                                                                 95,
                                                                 25,
                                                                 47,
                                                                 85,
                                                                 14,
                                                                 58,
                                                                 79,
                                                                 136,
                                                                 135,
                                                                 111,
                                                                 16,
                                                                 21,
                                                                 51)},
 'release-envoy-listener.yaml:publish:listener_notes': {'kind': 'uses',
                                                        'pin': None,
                                                        'own': {'continue_on_error': None,
                                                                'defaults_run_shell': None,
                                                                'effective_shell': None,
                                                                'effective_working_directory': None,
                                                                'env.job': {'VERSION': '${{ inputs.version '
                                                                                       '}}'},
                                                                'env.step': {},
                                                                'env.workflow': {},
                                                                'if': "inputs.version != '' && "
                                                                      "steps.source.outcome == 'success' && "
                                                                      'steps.source.outputs.current == '
                                                                      "'true' && "
                                                                      'fromJSON(inputs.release_plan).notes '
                                                                      "== 'true'",
                                                                'job_container': None,
                                                                'job_continue_on_error': None,
                                                                'job_defaults': None,
                                                                'job_if': 'always() && !cancelled() && '
                                                                          "github.event_name == 'push' && "
                                                                          "inputs.version != '' && "
                                                                          'needs.publish_indexes.result == '
                                                                          "'success' && "
                                                                          'needs.publish_indexes.outputs.digest '
                                                                          "!= ''",
                                                                'job_needs': 'publish_indexes',
                                                                'job_outputs': None,
                                                                'job_services': None,
                                                                'job_strategy': None,
                                                                'kind': 'uses',
                                                                'shell': None,
                                                                'step_sha256': 'c9758cf34a5e747efc60ae135529715731210d2015acf63828eb3cbee323b1b8',
                                                                'uses': './.github/actions/private-names-release-notes',
                                                                'with': {'artifact': '${{ '
                                                                                     'fromJSON(inputs.release_plan).notes_artifact '
                                                                                     '}}',
                                                                         'private-name-terms': '${{ '
                                                                                               'secrets.PRIVATE_NAME_TERMS '
                                                                                               '}}'},
                                                                'workflow_defaults': None,
                                                                'working_directory': None},
                                                        'context': (69, 11, 2, 62, 17)},
 'release-envoy-listener.yaml:publish:download_legion_envoy_notes': {'kind': 'uses',
                                                                     'pin': None,
                                                                     'own': {'continue_on_error': None,
                                                                             'defaults_run_shell': None,
                                                                             'effective_shell': None,
                                                                             'effective_working_directory': None,
                                                                             'env.job': {'VERSION': '${{ '
                                                                                                    'inputs.version '
                                                                                                    '}}'},
                                                                             'env.step': {},
                                                                             'env.workflow': {},
                                                                             'if': "inputs.version != '' && "
                                                                                   'steps.source.outcome == '
                                                                                   "'success' && "
                                                                                   'steps.source.outputs.current '
                                                                                   "== 'true'",
                                                                             'job_container': None,
                                                                             'job_continue_on_error': None,
                                                                             'job_defaults': None,
                                                                             'job_if': 'always() && '
                                                                                       '!cancelled() && '
                                                                                       'github.event_name == '
                                                                                       "'push' && "
                                                                                       "inputs.version != '' "
                                                                                       '&& '
                                                                                       'needs.publish_indexes.result '
                                                                                       "== 'success' && "
                                                                                       'needs.publish_indexes.outputs.digest '
                                                                                       "!= ''",
                                                                             'job_needs': 'publish_indexes',
                                                                             'job_outputs': None,
                                                                             'job_services': None,
                                                                             'job_strategy': None,
                                                                             'kind': 'uses',
                                                                             'shell': None,
                                                                             'step_sha256': '55e506513c71888f1c332ac6b8f6d43fe589d3349f42a7d1b32512a1abf9ad3f',
                                                                             'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                             'with': {'name': '${{ '
                                                                                              'fromJSON(inputs.release_plan).notes_artifact '
                                                                                              '}}',
                                                                                      'path': '${{ '
                                                                                              'runner.temp '
                                                                                              '}}/notes/legion_envoy'},
                                                                             'workflow_defaults': None,
                                                                             'working_directory': None},
                                                                     'context': (69,
                                                                                 11,
                                                                                 2,
                                                                                 62,
                                                                                 17,
                                                                                 86,
                                                                                 77,
                                                                                 91)},
 'release-envoy-listener.yaml:publish:listener_checksums': {'kind': 'run',
                                                            'pin': 'literal',
                                                            'program': '(cd assets && sha256sum -- *.tar.gz '
                                                                       'dispatch-grant.json > SHA256SUMS)',
                                                            'own': {'continue_on_error': None,
                                                                    'defaults_run_shell': None,
                                                                    'effective_shell': None,
                                                                    'effective_working_directory': None,
                                                                    'env.job': {'VERSION': '${{ '
                                                                                           'inputs.version '
                                                                                           '}}'},
                                                                    'env.step': {},
                                                                    'env.workflow': {},
                                                                    'if': "inputs.version != '' && "
                                                                          "steps.source.outcome == 'success' "
                                                                          '&& steps.source.outputs.current '
                                                                          "== 'true' && "
                                                                          'steps.download_legion_envoy_notes.outcome '
                                                                          "== 'success'",
                                                                    'job_container': None,
                                                                    'job_continue_on_error': None,
                                                                    'job_defaults': None,
                                                                    'job_if': 'always() && !cancelled() && '
                                                                              "github.event_name == 'push' "
                                                                              "&& inputs.version != '' && "
                                                                              'needs.publish_indexes.result '
                                                                              "== 'success' && "
                                                                              'needs.publish_indexes.outputs.digest '
                                                                              "!= ''",
                                                                    'job_needs': 'publish_indexes',
                                                                    'job_outputs': None,
                                                                    'job_services': None,
                                                                    'job_strategy': None,
                                                                    'kind': 'run',
                                                                    'shell': None,
                                                                    'step_sha256': '6f7264ab95c51022c362a6b4e6a3e4cee7ff0e55a27ad21f4c17a77b342bf1d4',
                                                                    'uses': None,
                                                                    'with': {},
                                                                    'workflow_defaults': None,
                                                                    'working_directory': None},
                                                            'context': (69,
                                                                        11,
                                                                        2,
                                                                        62,
                                                                        17,
                                                                        86,
                                                                        77,
                                                                        91,
                                                                        36,
                                                                        56)},
 'release-envoy-listener.yaml:publish:listener_release': {'kind': 'run',
                                                          'pin': 'literal',
                                                          'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                                     '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                                     '"$RELEASE_NOTES_SHA256" '
                                                                     '"$RELEASE_NOTES_PRESENT" '
                                                                     '"$RELEASE_TAG" "$RELEASE_NOTES_FILE" '
                                                                     'assets/*',
                                                          'own': {'continue_on_error': None,
                                                                  'defaults_run_shell': None,
                                                                  'effective_shell': None,
                                                                  'effective_working_directory': None,
                                                                  'env.job': {'VERSION': '${{ inputs.version '
                                                                                         '}}'},
                                                                  'env.step': {'GH_TOKEN': '${{ github.token '
                                                                                           '}}',
                                                                               'RELEASE_NOTES_FAMILY': '${{ '
                                                                                                       'fromJSON(inputs.release_plan).family '
                                                                                                       '}}',
                                                                               'RELEASE_NOTES_SHA256': '${{ '
                                                                                                       'fromJSON(inputs.release_plan).notes_sha256 '
                                                                                                       '}}',
                                                                               'RELEASE_NOTES_PRESENT': '${{ '
                                                                                                        'fromJSON(inputs.release_plan).notes '
                                                                                                        '}}',
                                                                               'RELEASE_TAG': '${{ '
                                                                                              'fromJSON(inputs.release_plan).tag '
                                                                                              '}}',
                                                                               'RELEASE_NOTES_FILE': '${{ '
                                                                                                     'runner.temp '
                                                                                                     '}}/notes/legion_envoy/release-notes.md'},
                                                                  'env.workflow': {},
                                                                  'if': "inputs.version != '' && "
                                                                        "steps.source.outcome == 'success' "
                                                                        '&& steps.source.outputs.current == '
                                                                        "'true' && "
                                                                        'steps.download_legion_envoy_notes.outcome '
                                                                        "== 'success' && "
                                                                        'steps.listener_checksums.outcome == '
                                                                        "'success' && "
                                                                        '(fromJSON(inputs.release_plan).notes '
                                                                        "== 'false' || "
                                                                        'steps.listener_notes.outcome == '
                                                                        "'success')",
                                                                  'job_container': None,
                                                                  'job_continue_on_error': None,
                                                                  'job_defaults': None,
                                                                  'job_if': 'always() && !cancelled() && '
                                                                            "github.event_name == 'push' && "
                                                                            "inputs.version != '' && "
                                                                            'needs.publish_indexes.result == '
                                                                            "'success' && "
                                                                            'needs.publish_indexes.outputs.digest '
                                                                            "!= ''",
                                                                  'job_needs': 'publish_indexes',
                                                                  'job_outputs': None,
                                                                  'job_services': None,
                                                                  'job_strategy': None,
                                                                  'kind': 'run',
                                                                  'shell': None,
                                                                  'step_sha256': '197ea9b329c769d5de1254ea74923ef48887f2e6729ec2e52503fda1e74d79df',
                                                                  'uses': None,
                                                                  'with': {},
                                                                  'workflow_defaults': None,
                                                                  'working_directory': None},
                                                          'context': (69,
                                                                      11,
                                                                      2,
                                                                      62,
                                                                      17,
                                                                      86,
                                                                      77,
                                                                      91,
                                                                      36,
                                                                      56,
                                                                      53)},
 'release-envoy-listener.yaml:publish:listener_latest': {'kind': 'run',
                                                         'pin': 'digest+anchor',
                                                         'program_sha256': 'ffff255323e8a668e99355a797142a2014d3da6dbb8e759482ddaeef11855883',
                                                         'own': {'continue_on_error': None,
                                                                 'defaults_run_shell': None,
                                                                 'effective_shell': None,
                                                                 'effective_working_directory': None,
                                                                 'env.job': {'VERSION': '${{ inputs.version '
                                                                                        '}}'},
                                                                 'env.step': {'IMAGE': '${{ '
                                                                                       'needs.publish_indexes.outputs.image '
                                                                                       '}}',
                                                                              'DIGEST': '${{ '
                                                                                        'needs.publish_indexes.outputs.digest '
                                                                                        '}}'},
                                                                 'env.workflow': {},
                                                                 'if': "inputs.version != '' && "
                                                                       "steps.source.outcome == 'success' && "
                                                                       'steps.source.outputs.current == '
                                                                       "'true' && "
                                                                       'steps.listener_release.outcome == '
                                                                       "'success'",
                                                                 'job_container': None,
                                                                 'job_continue_on_error': None,
                                                                 'job_defaults': None,
                                                                 'job_if': 'always() && !cancelled() && '
                                                                           "github.event_name == 'push' && "
                                                                           "inputs.version != '' && "
                                                                           'needs.publish_indexes.result == '
                                                                           "'success' && "
                                                                           'needs.publish_indexes.outputs.digest '
                                                                           "!= ''",
                                                                 'job_needs': 'publish_indexes',
                                                                 'job_outputs': None,
                                                                 'job_services': None,
                                                                 'job_strategy': None,
                                                                 'kind': 'run',
                                                                 'shell': None,
                                                                 'step_sha256': 'da722b63ed77ab16bfac76f4a12e047baaab5c6928fe40691dcef1837eb5926f',
                                                                 'uses': None,
                                                                 'with': {},
                                                                 'workflow_defaults': None,
                                                                 'working_directory': None},
                                                         'context': (69,
                                                                     11,
                                                                     2,
                                                                     62,
                                                                     17,
                                                                     86,
                                                                     77,
                                                                     91,
                                                                     36,
                                                                     56,
                                                                     53,
                                                                     12)},
 'release-envoy-listener.yaml:publish:listener_pin': {'kind': 'run',
                                                      'pin': 'literal',
                                                      'program': '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" '
                                                                 'push-pin "$RELEASE_TAG"',
                                                      'own': {'continue_on_error': None,
                                                              'defaults_run_shell': None,
                                                              'effective_shell': None,
                                                              'effective_working_directory': None,
                                                              'env.job': {'VERSION': '${{ inputs.version }}'},
                                                              'env.step': {'DEPLOY_KEY': '${{ '
                                                                                         'secrets.DEPLOY_KEY '
                                                                                         '}}',
                                                                           'RELEASE_TAG': '${{ '
                                                                                          'fromJSON(inputs.release_plan).tag '
                                                                                          '}}'},
                                                              'env.workflow': {},
                                                              'if': "inputs.version != '' && "
                                                                    "steps.source.outcome == 'success' && "
                                                                    "steps.source.outputs.current == 'true' "
                                                                    '&& steps.listener_release.outcome == '
                                                                    "'success'",
                                                              'job_container': None,
                                                              'job_continue_on_error': None,
                                                              'job_defaults': None,
                                                              'job_if': 'always() && !cancelled() && '
                                                                        "github.event_name == 'push' && "
                                                                        "inputs.version != '' && "
                                                                        'needs.publish_indexes.result == '
                                                                        "'success' && "
                                                                        'needs.publish_indexes.outputs.digest '
                                                                        "!= ''",
                                                              'job_needs': 'publish_indexes',
                                                              'job_outputs': None,
                                                              'job_services': None,
                                                              'job_strategy': None,
                                                              'kind': 'run',
                                                              'shell': None,
                                                              'step_sha256': '5b5a798c8a7f933a2c23a138849aa2652ef07304ff9ce311cae961679aae813c',
                                                              'uses': None,
                                                              'with': {},
                                                              'workflow_defaults': None,
                                                              'working_directory': None},
                                                      'context': (69,
                                                                  11,
                                                                  2,
                                                                  62,
                                                                  17,
                                                                  86,
                                                                  77,
                                                                  91,
                                                                  36,
                                                                  56,
                                                                  53,
                                                                  12,
                                                                  93)},
 'release-envoy-infra.yaml:publish:download_envoy_infra_notes': {'kind': 'uses',
                                                                 'pin': None,
                                                                 'own': {'continue_on_error': None,
                                                                         'defaults_run_shell': None,
                                                                         'effective_shell': None,
                                                                         'effective_working_directory': None,
                                                                         'env.job': {'VERSION': '${{ '
                                                                                                'inputs.infra_version '
                                                                                                '}}',
                                                                                     'AWS_VERSION': '${{ '
                                                                                                    'inputs.provider_version '
                                                                                                    '}}',
                                                                                     'AWS_IDENTITY': '${{ '
                                                                                                     'inputs.provider_identity '
                                                                                                     '}}',
                                                                                     'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                                                     'NATS_DIGEST': '${{ '
                                                                                                    'inputs.nats_digest '
                                                                                                    '}}'},
                                                                         'env.step': {},
                                                                         'env.workflow': {},
                                                                         'if': "inputs.infra_version != '' "
                                                                               '&& steps.source.outcome == '
                                                                               "'success' && "
                                                                               'steps.source.outputs.current '
                                                                               "== 'true'",
                                                                         'job_container': None,
                                                                         'job_continue_on_error': None,
                                                                         'job_defaults': None,
                                                                         'job_if': "inputs.nats_digest != '' "
                                                                                   '|| inputs.infra_version '
                                                                                   "!= '' || "
                                                                                   'inputs.provider_identity '
                                                                                   "!= ''",
                                                                         'job_needs': None,
                                                                         'job_outputs': None,
                                                                         'job_services': None,
                                                                         'job_strategy': None,
                                                                         'kind': 'uses',
                                                                         'shell': None,
                                                                         'step_sha256': '2992d22040de789a668607179765b184b2accf5be280a66adba32abb79017e66',
                                                                         'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                                         'with': {'name': '${{ '
                                                                                          'fromJSON(inputs.release_plan).notes_artifact '
                                                                                          '}}',
                                                                                  'path': '${{ runner.temp '
                                                                                          '}}/notes/envoy_infra'},
                                                                         'workflow_defaults': None,
                                                                         'working_directory': None},
                                                                 'context': (30,
                                                                             89,
                                                                             110,
                                                                             22,
                                                                             34,
                                                                             37,
                                                                             63,
                                                                             103,
                                                                             57,
                                                                             137,
                                                                             134,
                                                                             61)},
 'release-envoy-infra.yaml:publish:infra_release_files': {'kind': 'run',
                                                          'pin': 'digest+anchor',
                                                          'program_sha256': 'd160f5b034dfc669b84df617443d1349bdf2791349d5414eb1070fdf63424637',
                                                          'own': {'continue_on_error': None,
                                                                  'defaults_run_shell': None,
                                                                  'effective_shell': None,
                                                                  'effective_working_directory': None,
                                                                  'env.job': {'VERSION': '${{ '
                                                                                         'inputs.infra_version '
                                                                                         '}}',
                                                                              'AWS_VERSION': '${{ '
                                                                                             'inputs.provider_version '
                                                                                             '}}',
                                                                              'AWS_IDENTITY': '${{ '
                                                                                              'inputs.provider_identity '
                                                                                              '}}',
                                                                              'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                                              'NATS_DIGEST': '${{ '
                                                                                             'inputs.nats_digest '
                                                                                             '}}'},
                                                                  'env.step': {'RELEASE_NOTES_PRESENT': '${{ '
                                                                                                        'fromJSON(inputs.release_plan).notes '
                                                                                                        '}}',
                                                                               'RELEASE_NOTES_BEFORE': '${{ '
                                                                                                       'runner.temp '
                                                                                                       '}}/envoy-infra-release-before.md',
                                                                               'RELEASE_NOTES_AFTER': '${{ '
                                                                                                      'runner.temp '
                                                                                                      '}}/envoy-infra-release-after.md'},
                                                                  'env.workflow': {},
                                                                  'if': "inputs.infra_version != '' && "
                                                                        "steps.source.outcome == 'success' "
                                                                        '&& steps.source.outputs.current == '
                                                                        "'true' && "
                                                                        'steps.download_envoy_infra_notes.outcome '
                                                                        "== 'success'",
                                                                  'job_container': None,
                                                                  'job_continue_on_error': None,
                                                                  'job_defaults': None,
                                                                  'job_if': "inputs.nats_digest != '' || "
                                                                            "inputs.infra_version != '' || "
                                                                            "inputs.provider_identity != ''",
                                                                  'job_needs': None,
                                                                  'job_outputs': None,
                                                                  'job_services': None,
                                                                  'job_strategy': None,
                                                                  'kind': 'run',
                                                                  'shell': None,
                                                                  'step_sha256': '565083bead5b41c7d56f61276488855d13b002355f83b28f1b7a2f20ef78ffa3',
                                                                  'uses': None,
                                                                  'with': {},
                                                                  'workflow_defaults': None,
                                                                  'working_directory': None},
                                                          'context': (30,
                                                                      89,
                                                                      110,
                                                                      22,
                                                                      34,
                                                                      37,
                                                                      63,
                                                                      103,
                                                                      57,
                                                                      137,
                                                                      134,
                                                                      61,
                                                                      18)},
 'release-envoy-infra.yaml:publish:infra_release': {'kind': 'run',
                                                    'pin': 'literal',
                                                    'program': '"$GITHUB_WORKSPACE/.github/scripts/release-create.sh" '
                                                               '--notes-digest "$RELEASE_NOTES_FAMILY" '
                                                               '"$RELEASE_NOTES_SHA256" '
                                                               '"$RELEASE_NOTES_PRESENT" "$RELEASE_TAG" '
                                                               '"$RELEASE_NOTES_FILE" --prepend-notes '
                                                               '"$RELEASE_NOTES_BEFORE" --append-notes '
                                                               '"$RELEASE_NOTES_AFTER" infra-assets/*',
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'VERSION': '${{ inputs.infra_version '
                                                                                   '}}',
                                                                        'AWS_VERSION': '${{ '
                                                                                       'inputs.provider_version '
                                                                                       '}}',
                                                                        'AWS_IDENTITY': '${{ '
                                                                                        'inputs.provider_identity '
                                                                                        '}}',
                                                                        'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                                        'NATS_DIGEST': '${{ '
                                                                                       'inputs.nats_digest '
                                                                                       '}}'},
                                                            'env.step': {'GH_TOKEN': '${{ github.token }}',
                                                                         'RELEASE_NOTES_FAMILY': '${{ '
                                                                                                 'fromJSON(inputs.release_plan).family '
                                                                                                 '}}',
                                                                         'RELEASE_NOTES_SHA256': '${{ '
                                                                                                 'fromJSON(inputs.release_plan).notes_sha256 '
                                                                                                 '}}',
                                                                         'RELEASE_NOTES_PRESENT': '${{ '
                                                                                                  'fromJSON(inputs.release_plan).notes '
                                                                                                  '}}',
                                                                         'RELEASE_TAG': '${{ '
                                                                                        'fromJSON(inputs.release_plan).tag '
                                                                                        '}}',
                                                                         'RELEASE_NOTES_FILE': '${{ '
                                                                                               'runner.temp '
                                                                                               '}}/notes/envoy_infra/release-notes.md',
                                                                         'RELEASE_NOTES_BEFORE': '${{ '
                                                                                                 'runner.temp '
                                                                                                 '}}/envoy-infra-release-before.md',
                                                                         'RELEASE_NOTES_AFTER': '${{ '
                                                                                                'runner.temp '
                                                                                                '}}/envoy-infra-release-after.md'},
                                                            'env.workflow': {},
                                                            'if': "inputs.infra_version != '' && "
                                                                  "steps.source.outcome == 'success' && "
                                                                  "steps.source.outputs.current == 'true' && "
                                                                  'steps.download_envoy_infra_notes.outcome '
                                                                  "== 'success' && "
                                                                  'steps.infra_release_files.outcome == '
                                                                  "'success'",
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': "inputs.nats_digest != '' || "
                                                                      "inputs.infra_version != '' || "
                                                                      "inputs.provider_identity != ''",
                                                            'job_needs': None,
                                                            'job_outputs': None,
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'run',
                                                            'shell': None,
                                                            'step_sha256': '7af1adc716bf25c35ed2f5fe18e81f24f0a971c93ef3eb5b36386fc3f882896b',
                                                            'uses': None,
                                                            'with': {},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (30,
                                                                89,
                                                                110,
                                                                22,
                                                                34,
                                                                37,
                                                                63,
                                                                103,
                                                                57,
                                                                137,
                                                                134,
                                                                61,
                                                                18,
                                                                38)},
 'release-envoy-listener.yaml:publish_indexes:#14': {'kind': 'uses',
                                                     'pin': None,
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                             'env.step': {},
                                                             'env.workflow': {},
                                                             'if': "(inputs.version == '' || "
                                                                   "(steps.source.outcome == 'success' && "
                                                                   "steps.source.outputs.current == 'true')) "
                                                                   '&& steps.merge_proofs.outputs.signed != '
                                                                   "'true'",
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': "github.event_name == 'push'",
                                                             'job_needs': None,
                                                             'job_outputs': {'image': '${{ '
                                                                                      'steps.image.outputs.name '
                                                                                      '}}',
                                                                             'digest': '${{ '
                                                                                       'steps.listener.outputs.digest '
                                                                                       '}}'},
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'uses',
                                                             'shell': None,
                                                             'step_sha256': '54192485424e405262d4006655d926f6e277d18a3402c8acaf1c179a66f519cc',
                                                             'uses': 'actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8',
                                                             'with': {'subject-name': '${{ '
                                                                                      'steps.image.outputs.name '
                                                                                      '}}-merge-proofs',
                                                                      'subject-digest': '${{ '
                                                                                        'steps.merge_proofs.outputs.digest '
                                                                                        '}}'},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (69,
                                                                 11,
                                                                 76,
                                                                 99,
                                                                 113,
                                                                 62,
                                                                 67,
                                                                 87,
                                                                 10,
                                                                 120,
                                                                 121,
                                                                 114,
                                                                 119,
                                                                 117)},
 'release-envoy-listener.yaml:publish_indexes:#15': {'kind': 'run',
                                                     'pin': 'literal',
                                                     'program': 'tag_commit() {\n'
                                                                '  if [ "$3" != true ]; then\n'
                                                                '    docker buildx imagetools create --tag '
                                                                '"$1:$GITHUB_SHA" "$1@$2"\n'
                                                                '  fi\n'
                                                                '}\n'
                                                                'tag_commit "$IMAGE" "$LISTENER_DIGEST" '
                                                                '"$LISTENER_SIGNED"\n'
                                                                'tag_commit "$IMAGE-merge-window" '
                                                                '"$MERGE_WINDOW_DIGEST" '
                                                                '"$MERGE_WINDOW_SIGNED"\n'
                                                                'tag_commit "$IMAGE-intake-receiver" '
                                                                '"$INTAKE_DIGEST" "$INTAKE_SIGNED"\n'
                                                                'tag_commit "$IMAGE-merge-proofs" '
                                                                '"$MERGE_PROOFS_DIGEST" '
                                                                '"$MERGE_PROOFS_SIGNED"\n',
                                                     'own': {'continue_on_error': None,
                                                             'defaults_run_shell': None,
                                                             'effective_shell': None,
                                                             'effective_working_directory': None,
                                                             'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                             'env.step': {'IMAGE': '${{ '
                                                                                   'steps.image.outputs.name '
                                                                                   '}}',
                                                                          'LISTENER_DIGEST': '${{ '
                                                                                             'steps.listener.outputs.digest '
                                                                                             '}}',
                                                                          'LISTENER_SIGNED': '${{ '
                                                                                             'steps.listener.outputs.signed '
                                                                                             '}}',
                                                                          'MERGE_WINDOW_DIGEST': '${{ '
                                                                                                 'steps.merge_window.outputs.digest '
                                                                                                 '}}',
                                                                          'MERGE_WINDOW_SIGNED': '${{ '
                                                                                                 'steps.merge_window.outputs.signed '
                                                                                                 '}}',
                                                                          'INTAKE_DIGEST': '${{ '
                                                                                           'steps.intake.outputs.digest '
                                                                                           '}}',
                                                                          'INTAKE_SIGNED': '${{ '
                                                                                           'steps.intake.outputs.signed '
                                                                                           '}}',
                                                                          'MERGE_PROOFS_DIGEST': '${{ '
                                                                                                 'steps.merge_proofs.outputs.digest '
                                                                                                 '}}',
                                                                          'MERGE_PROOFS_SIGNED': '${{ '
                                                                                                 'steps.merge_proofs.outputs.signed '
                                                                                                 '}}'},
                                                             'env.workflow': {},
                                                             'if': "inputs.version == '' || "
                                                                   "(steps.source.outcome == 'success' && "
                                                                   "steps.source.outputs.current == 'true')",
                                                             'job_container': None,
                                                             'job_continue_on_error': None,
                                                             'job_defaults': None,
                                                             'job_if': "github.event_name == 'push'",
                                                             'job_needs': None,
                                                             'job_outputs': {'image': '${{ '
                                                                                      'steps.image.outputs.name '
                                                                                      '}}',
                                                                             'digest': '${{ '
                                                                                       'steps.listener.outputs.digest '
                                                                                       '}}'},
                                                             'job_services': None,
                                                             'job_strategy': None,
                                                             'kind': 'run',
                                                             'shell': None,
                                                             'step_sha256': 'fe857f2b136996622a665824b5ce9a35d08202e3b9dea26d7cb468ad5a8dd331',
                                                             'uses': None,
                                                             'with': {},
                                                             'workflow_defaults': None,
                                                             'working_directory': None},
                                                     'context': (69,
                                                                 11,
                                                                 76,
                                                                 99,
                                                                 113,
                                                                 62,
                                                                 67,
                                                                 87,
                                                                 10,
                                                                 120,
                                                                 121,
                                                                 114,
                                                                 119,
                                                                 117,
                                                                 115)},
 'release-envoy-listener.yaml:publish_indexes:#4': {'kind': 'run',
                                                    'pin': 'literal',
                                                    'program': 'if [ ! -f '
                                                               '"$RUNNER_TEMP/oci/$MERGE_PROOFS_ARCHIVE" ]; '
                                                               'then\n'
                                                               "  printf 'Missing required image archive: "
                                                               '%s\\n\' "$MERGE_PROOFS_ARCHIVE" >&2\n'
                                                               '  exit 1\n'
                                                               'fi\n',
                                                    'own': {'continue_on_error': None,
                                                            'defaults_run_shell': None,
                                                            'effective_shell': None,
                                                            'effective_working_directory': None,
                                                            'env.job': {'MERGE_PROOFS_ARCHIVE': 'envoy-merge-proofs-amd64.oci.tar'},
                                                            'env.step': {},
                                                            'env.workflow': {},
                                                            'if': "inputs.version == '' || "
                                                                  "(steps.source.outcome == 'success' && "
                                                                  "steps.source.outputs.current == 'true')",
                                                            'job_container': None,
                                                            'job_continue_on_error': None,
                                                            'job_defaults': None,
                                                            'job_if': "github.event_name == 'push'",
                                                            'job_needs': None,
                                                            'job_outputs': {'image': '${{ '
                                                                                     'steps.image.outputs.name '
                                                                                     '}}',
                                                                            'digest': '${{ '
                                                                                      'steps.listener.outputs.digest '
                                                                                      '}}'},
                                                            'job_services': None,
                                                            'job_strategy': None,
                                                            'kind': 'run',
                                                            'shell': None,
                                                            'step_sha256': '12810d2b332af0f3bb9272b49ee7c9e950c17e8297e4f96565e7b2f21bb00295',
                                                            'uses': None,
                                                            'with': {},
                                                            'workflow_defaults': None,
                                                            'working_directory': None},
                                                    'context': (69, 11, 76, 99)},
 'release.yaml:merge_proofs_docker:#2': {'kind': 'uses',
                                         'pin': None,
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'RELEASE_SHA': '${{ '
                                                                            'needs.image_source.outputs.commit '
                                                                            '}}',
                                                             'OCI_ARCHIVE': 'envoy-merge-proofs',
                                                             'OCI_ARTIFACT': 'merge-proofs-image-oci'},
                                                 'env.step': {'BUILDX_METADATA_PROVENANCE': 'disabled',
                                                              'DOCKER_BUILD_SUMMARY': 'false'},
                                                 'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                  'GOPROXY': 'https://proxy.golang.org|direct'},
                                                 'if': None,
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': 'always() && !cancelled() && github.event_name == '
                                                           "'push' && needs.image_source.result == 'success' "
                                                           "&& needs.plan_and_reserve.result == 'success' && "
                                                           '(needs.plan_and_reserve.outputs.legion_envoy_state '
                                                           "== 'reserved' || "
                                                           'needs.plan_and_reserve.outputs.legion_envoy_state '
                                                           "== 'skipped')",
                                                 'job_needs': ['plan_and_reserve', 'image_source'],
                                                 'job_outputs': None,
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'uses',
                                                 'shell': None,
                                                 'step_sha256': '9eb5e03664d87f6a0df4e09a8ef746c5d72adc449aacde56bb8fc96139f144cf',
                                                 'uses': 'docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc',
                                                 'with': {'context': '.',
                                                          'file': 'packages/envoy/docker/merge-proofs.Dockerfile',
                                                          'platforms': 'linux/amd64',
                                                          'provenance': 'mode=min',
                                                          'outputs': 'type=oci,dest=${{ runner.temp }}/${{ '
                                                                     'env.OCI_ARCHIVE }}-amd64.oci.tar',
                                                          'build-args': 'LEGION_COMMIT=${{ env.RELEASE_SHA '
                                                                        '}}'},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (44, 116)},
 'release.yaml:merge_proofs_docker:#3': {'kind': 'uses',
                                         'pin': None,
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'RELEASE_SHA': '${{ '
                                                                            'needs.image_source.outputs.commit '
                                                                            '}}',
                                                             'OCI_ARCHIVE': 'envoy-merge-proofs',
                                                             'OCI_ARTIFACT': 'merge-proofs-image-oci'},
                                                 'env.step': {},
                                                 'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                                  'GOPROXY': 'https://proxy.golang.org|direct'},
                                                 'if': None,
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': 'always() && !cancelled() && github.event_name == '
                                                           "'push' && needs.image_source.result == 'success' "
                                                           "&& needs.plan_and_reserve.result == 'success' && "
                                                           '(needs.plan_and_reserve.outputs.legion_envoy_state '
                                                           "== 'reserved' || "
                                                           'needs.plan_and_reserve.outputs.legion_envoy_state '
                                                           "== 'skipped')",
                                                 'job_needs': ['plan_and_reserve', 'image_source'],
                                                 'job_outputs': None,
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'uses',
                                                 'shell': None,
                                                 'step_sha256': 'ce011b42dc073f6584f4015bb06b4cdb49f6826ea5794b4fa2bd60f76375c843',
                                                 'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                                 'with': {'name': '${{ env.OCI_ARTIFACT }}-amd64',
                                                          'path': '${{ runner.temp }}/${{ env.OCI_ARCHIVE '
                                                                  '}}-amd64.oci.tar',
                                                          'if-no-files-found': 'error'},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (44, 116, 118)},
 'release-envoy-infra.yaml:publish:#10': {'kind': 'run',
                                          'pin': 'literal',
                                          'program': 'listed=$("$GITHUB_WORKSPACE/.github/scripts/release-push.sh" '
                                                     'infra-targets)\n'
                                                     'mapfile -t targets <<< "$listed"\n'
                                                     'if ! '
                                                     '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" '
                                                     'gather-assets infra-artifacts infra-assets '
                                                     'envoy-infra-assets- \\\n'
                                                     '  "pulumi-resource-envoy-infra-v$VERSION-{}.tar.gz" '
                                                     '"envoy-infra-{}.tar.gz" -- "${targets[@]}"; then\n'
                                                     '  echo "::error::The build\'s artifacts are not '
                                                     'exactly both archives of every target, so envoy-infra '
                                                     '$VERSION is not published." >&2\n'
                                                     '  exit 1\n'
                                                     'fi\n',
                                          'own': {'continue_on_error': None,
                                                  'defaults_run_shell': None,
                                                  'effective_shell': None,
                                                  'effective_working_directory': None,
                                                  'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                              'AWS_VERSION': '${{ inputs.provider_version }}',
                                                              'AWS_IDENTITY': '${{ inputs.provider_identity '
                                                                              '}}',
                                                              'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                              'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                  'env.step': {},
                                                  'env.workflow': {},
                                                  'if': "inputs.infra_version != '' && steps.source.outcome "
                                                        "== 'success' && steps.source.outputs.current == "
                                                        "'true'",
                                                  'job_container': None,
                                                  'job_continue_on_error': None,
                                                  'job_defaults': None,
                                                  'job_if': "inputs.nats_digest != '' || "
                                                            "inputs.infra_version != '' || "
                                                            "inputs.provider_identity != ''",
                                                  'job_needs': None,
                                                  'job_outputs': None,
                                                  'job_services': None,
                                                  'job_strategy': None,
                                                  'kind': 'run',
                                                  'shell': None,
                                                  'step_sha256': '1660891e3a6b644ef97f8aac993202d3d5c14a90f6535600678a24b48075ebda',
                                                  'uses': None,
                                                  'with': {},
                                                  'workflow_defaults': None,
                                                  'working_directory': None},
                                          'context': (30, 89, 110, 22, 34, 37, 63, 103, 57, 137)},
 'release-envoy-infra.yaml:publish:#11': {'kind': 'uses',
                                          'pin': None,
                                          'own': {'continue_on_error': None,
                                                  'defaults_run_shell': None,
                                                  'effective_shell': None,
                                                  'effective_working_directory': None,
                                                  'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                              'AWS_VERSION': '${{ inputs.provider_version }}',
                                                              'AWS_IDENTITY': '${{ inputs.provider_identity '
                                                                              '}}',
                                                              'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                              'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                  'env.step': {},
                                                  'env.workflow': {},
                                                  'if': "inputs.infra_version != '' && steps.source.outcome "
                                                        "== 'success' && steps.source.outputs.current == "
                                                        "'true'",
                                                  'job_container': None,
                                                  'job_continue_on_error': None,
                                                  'job_defaults': None,
                                                  'job_if': "inputs.nats_digest != '' || "
                                                            "inputs.infra_version != '' || "
                                                            "inputs.provider_identity != ''",
                                                  'job_needs': None,
                                                  'job_outputs': None,
                                                  'job_services': None,
                                                  'job_strategy': None,
                                                  'kind': 'uses',
                                                  'shell': None,
                                                  'step_sha256': '8439ad846e7fa10469055daf99795e1cd259461e7212c0cbb03a8de5d08b51d7',
                                                  'uses': 'actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8',
                                                  'with': {'subject-path': 'infra-assets/*.tar.gz'},
                                                  'workflow_defaults': None,
                                                  'working_directory': None},
                                          'context': (30, 89, 110, 22, 34, 37, 63, 103, 57, 137, 134)},
 'release-envoy-infra.yaml:publish:#8': {'kind': 'run',
                                         'pin': 'literal',
                                         'program': 'tag="envoy-infra-aws-v$AWS_VERSION"\n'
                                                    'if ! draft=$(gh api '
                                                    '"repos/$GITHUB_REPOSITORY/releases/tags/$tag" --jq '
                                                    '.draft) || [ "$draft" != false ]; then\n'
                                                    "  printf '%s is not published. Re-run this job after "
                                                    'aws-provider.yaml publishes it.\\n\' "$tag" >&2\n'
                                                    '  exit 1\n'
                                                    'fi\n',
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                             'AWS_VERSION': '${{ inputs.provider_version }}',
                                                             'AWS_IDENTITY': '${{ inputs.provider_identity '
                                                                             '}}',
                                                             'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                             'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                 'env.step': {'GH_TOKEN': '${{ github.token }}'},
                                                 'env.workflow': {},
                                                 'if': "inputs.infra_version != ''",
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': "inputs.nats_digest != '' || inputs.infra_version "
                                                           "!= '' || inputs.provider_identity != ''",
                                                 'job_needs': None,
                                                 'job_outputs': None,
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'run',
                                                 'shell': None,
                                                 'step_sha256': '76fffaeacfc884c9c2cdae9d88fca3609352f5d7abcc249ff2d0f93dd44b71c2',
                                                 'uses': None,
                                                 'with': {},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (30, 89, 110, 22, 34, 37, 63, 103)},
 'release-envoy-infra.yaml:publish:#9': {'kind': 'uses',
                                         'pin': None,
                                         'own': {'continue_on_error': None,
                                                 'defaults_run_shell': None,
                                                 'effective_shell': None,
                                                 'effective_working_directory': None,
                                                 'env.job': {'VERSION': '${{ inputs.infra_version }}',
                                                             'AWS_VERSION': '${{ inputs.provider_version }}',
                                                             'AWS_IDENTITY': '${{ inputs.provider_identity '
                                                                             '}}',
                                                             'NATS_IMAGE': 'ghcr.io/cybermonklabs/legion/ci',
                                                             'NATS_DIGEST': '${{ inputs.nats_digest }}'},
                                                 'env.step': {},
                                                 'env.workflow': {},
                                                 'if': "inputs.infra_version != ''",
                                                 'job_container': None,
                                                 'job_continue_on_error': None,
                                                 'job_defaults': None,
                                                 'job_if': "inputs.nats_digest != '' || inputs.infra_version "
                                                           "!= '' || inputs.provider_identity != ''",
                                                 'job_needs': None,
                                                 'job_outputs': None,
                                                 'job_services': None,
                                                 'job_strategy': None,
                                                 'kind': 'uses',
                                                 'shell': None,
                                                 'step_sha256': '38b17da89894138adae3bc3e6416b65817e7cad98e05813ea926dce9062a874d',
                                                 'uses': 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333',
                                                 'with': {'pattern': 'envoy-infra-assets-*',
                                                          'path': 'infra-artifacts'},
                                                 'workflow_defaults': None,
                                                 'working_directory': None},
                                         'context': (30, 89, 110, 22, 34, 37, 63, 103, 57)},
 'release.yaml:infra_build:#2': {'kind': 'uses',
                                 'pin': None,
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': "matrix.target == 'linux/amd64'",
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': None,
                                         'job_services': None,
                                         'job_strategy': {'fail-fast': True,
                                                          'matrix': {'target': '${{ '
                                                                               'fromJSON(needs.plan_and_reserve.outputs.plan).infra_targets '
                                                                               '}}'}},
                                         'kind': 'uses',
                                         'shell': None,
                                         'step_sha256': '1aba5de84ecb945b875bde0d47e524d1f888b4ce5e29c36dde676037ba43eda6',
                                         'uses': './.github/actions/install-pulumi',
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 68)},
 'release.yaml:infra_build:#3': {'kind': 'run',
                                 'pin': 'literal',
                                 'program': '.github/scripts/release-build-envoy-infra.sh "$TARGET"',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {'VERSION': '${{ '
                                                                 'fromJSON(needs.plan_and_reserve.outputs.plan).envoy_infra.version '
                                                                 '}}',
                                                      'TARGET': '${{ matrix.target }}'},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': None,
                                         'job_services': None,
                                         'job_strategy': {'fail-fast': True,
                                                          'matrix': {'target': '${{ '
                                                                               'fromJSON(needs.plan_and_reserve.outputs.plan).infra_targets '
                                                                               '}}'}},
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': '10fa5b62ce1f40bf9f1f7b7370f0399933d3cde804effe42cf1eff5f5f86bde4',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 68, 9)},
 'release.yaml:infra_build:#4': {'kind': 'run',
                                 'pin': 'literal',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {'VERSION': '${{ '
                                                                 'fromJSON(needs.plan_and_reserve.outputs.plan).envoy_infra.version '
                                                                 '}}'},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': "matrix.target == 'linux/amd64'",
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': None,
                                         'job_services': None,
                                         'job_strategy': {'fail-fast': True,
                                                          'matrix': {'target': '${{ '
                                                                               'fromJSON(needs.plan_and_reserve.outputs.plan).infra_targets '
                                                                               '}}'}},
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': '7f5f35f0167413bd6d7ff6bbd01a3b80f0ec526324aa24f2c0fbe746dcdbfab8',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 68, 9, 133),
                                 'program': '.github/scripts/release-smoke-envoy-infra.sh'},
 'release.yaml:infra_build:#5': {'kind': 'uses',
                                 'pin': None,
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': None,
                                         'job_services': None,
                                         'job_strategy': {'fail-fast': True,
                                                          'matrix': {'target': '${{ '
                                                                               'fromJSON(needs.plan_and_reserve.outputs.plan).infra_targets '
                                                                               '}}'}},
                                         'kind': 'uses',
                                         'shell': None,
                                         'step_sha256': '776ee3e11050588946cdfe073ae09e40289a086c53ca9ae4f20892aa52fa5d7c',
                                         'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                         'with': {'name': 'envoy-infra-assets-${{ strategy.job-index }}',
                                                  'path': 'assets/',
                                                  'if-no-files-found': 'error',
                                                  'compression-level': 0},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 68, 9, 133, 139)},
 'release.yaml:infra_check:#3': {'kind': 'run',
                                 'pin': 'literal',
                                 'program': 'go -C packages/envoy/infra vet -tags natslive ./...',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': {'provider_version': '${{ '
                                                                             'steps.provider.outputs.version '
                                                                             '}}'},
                                         'job_services': None,
                                         'job_strategy': None,
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': 'abbd9438c91a7a3229659b37c8be98c8094bee0cb26208b83025d04900da574b',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 125, 68)},
 'release.yaml:infra_check:#4': {'kind': 'run',
                                 'pin': 'literal',
                                 'program': '# shellcheck disable=SC2046\n'
                                            'go -C packages/envoy/infra test '
                                            '$(packages/envoy/scripts/nats-server-stamp.sh) ./...\n',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': {'provider_version': '${{ '
                                                                             'steps.provider.outputs.version '
                                                                             '}}'},
                                         'job_services': None,
                                         'job_strategy': None,
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': '168afef582a70a64c1bab45cbbfaee2bc5fd974d6994a81df428a22da87af3f4',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 125, 68, 124)},
 'release.yaml:infra_check:#5': {'kind': 'run',
                                 'pin': 'literal',
                                 'program': '.github/scripts/release-push.sh no-credential',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': {'provider_version': '${{ '
                                                                             'steps.provider.outputs.version '
                                                                             '}}'},
                                         'job_services': None,
                                         'job_strategy': None,
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': '3a31001b1a9ae0e53774a26f5d1d813ecd874d178c5d17ff1b7bc93a8c9b9601',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 125, 68, 124, 140)},
 'release.yaml:legion_build:#3': {'kind': 'run',
                                  'pin': 'literal',
                                  'program': '.github/scripts/release-build-legion.sh build "$TARGET"',
                                  'own': {'continue_on_error': None,
                                          'defaults_run_shell': None,
                                          'effective_shell': None,
                                          'effective_working_directory': None,
                                          'env.job': {},
                                          'env.step': {'VERSION': '${{ '
                                                                  'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                  '}}',
                                                       'PI_LEGION_VERSION': '${{ '
                                                                            'fromJSON(needs.plan_and_reserve.outputs.plan).pi_legion.resolved_version '
                                                                            '}}',
                                                       'PI_ENVOY_VERSION': '${{ '
                                                                           'fromJSON(needs.plan_and_reserve.outputs.plan).pi_envoy.resolved_version '
                                                                           '}}',
                                                       'LEGION_CONTRACT_ORDER': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).contract_order '
                                                                                '}}',
                                                       'TARGET': '${{ matrix.target }}'},
                                          'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                           'GOPROXY': 'https://proxy.golang.org|direct'},
                                          'if': None,
                                          'job_container': None,
                                          'job_continue_on_error': None,
                                          'job_defaults': None,
                                          'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                    "&& needs.daemon_rollback.result == 'success' && "
                                                    "needs.plan_and_reserve.result == 'success' && "
                                                    'needs.plan_and_reserve.outputs.legion_state == '
                                                    "'reserved' && "
                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                          'job_needs': ['plan_and_reserve', 'daemon_rollback'],
                                          'job_outputs': None,
                                          'job_services': None,
                                          'job_strategy': {'fail-fast': True,
                                                           'matrix': {'target': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_targets '
                                                                                '}}'}},
                                          'kind': 'run',
                                          'shell': None,
                                          'step_sha256': 'afda018cc9b7b2b21360391f9d34432a2085e02bd033a69adfd6edf8b2c25900',
                                          'uses': None,
                                          'with': {},
                                          'workflow_defaults': None,
                                          'working_directory': None},
                                  'context': (75, 126, 109)},
 'release.yaml:legion_build:#4': {'kind': 'run',
                                  'pin': 'literal',
                                  'program': '.github/scripts/release-smoke-legion.sh',
                                  'own': {'continue_on_error': None,
                                          'defaults_run_shell': None,
                                          'effective_shell': None,
                                          'effective_working_directory': None,
                                          'env.job': {},
                                          'env.step': {'VERSION': '${{ '
                                                                  'fromJSON(needs.plan_and_reserve.outputs.plan).legion.version '
                                                                  '}}',
                                                       'PI_LEGION_VERSION': '${{ '
                                                                            'fromJSON(needs.plan_and_reserve.outputs.plan).pi_legion.resolved_version '
                                                                            '}}',
                                                       'PI_ENVOY_VERSION': '${{ '
                                                                           'fromJSON(needs.plan_and_reserve.outputs.plan).pi_envoy.resolved_version '
                                                                           '}}',
                                                       'LEGION_CONTRACT_ORDER': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).contract_order '
                                                                                '}}'},
                                          'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                           'GOPROXY': 'https://proxy.golang.org|direct'},
                                          'if': "matrix.target == 'linux/amd64'",
                                          'job_container': None,
                                          'job_continue_on_error': None,
                                          'job_defaults': None,
                                          'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                    "&& needs.daemon_rollback.result == 'success' && "
                                                    "needs.plan_and_reserve.result == 'success' && "
                                                    'needs.plan_and_reserve.outputs.legion_state == '
                                                    "'reserved' && "
                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                          'job_needs': ['plan_and_reserve', 'daemon_rollback'],
                                          'job_outputs': None,
                                          'job_services': None,
                                          'job_strategy': {'fail-fast': True,
                                                           'matrix': {'target': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_targets '
                                                                                '}}'}},
                                          'kind': 'run',
                                          'shell': None,
                                          'step_sha256': 'd760aa2b6b65fd46be3e27e2add8baeedbc0b665b08d27c3bce2f3189f85033f',
                                          'uses': None,
                                          'with': {},
                                          'workflow_defaults': None,
                                          'working_directory': None},
                                  'context': (75, 126, 109, 127)},
 'release.yaml:legion_build:#5': {'kind': 'uses',
                                  'pin': None,
                                  'own': {'continue_on_error': None,
                                          'defaults_run_shell': None,
                                          'effective_shell': None,
                                          'effective_working_directory': None,
                                          'env.job': {},
                                          'env.step': {},
                                          'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                           'GOPROXY': 'https://proxy.golang.org|direct'},
                                          'if': None,
                                          'job_container': None,
                                          'job_continue_on_error': None,
                                          'job_defaults': None,
                                          'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                    "&& needs.daemon_rollback.result == 'success' && "
                                                    "needs.plan_and_reserve.result == 'success' && "
                                                    'needs.plan_and_reserve.outputs.legion_state == '
                                                    "'reserved' && "
                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                          'job_needs': ['plan_and_reserve', 'daemon_rollback'],
                                          'job_outputs': None,
                                          'job_services': None,
                                          'job_strategy': {'fail-fast': True,
                                                           'matrix': {'target': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_targets '
                                                                                '}}'}},
                                          'kind': 'uses',
                                          'shell': None,
                                          'step_sha256': 'f75e5c3c9d2dc31dc17ddea838ba92fde7bf31c9ae4efdec1741ceccb9c01acd',
                                          'uses': 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9',
                                          'with': {'name': 'legion-assets-${{ strategy.job-index }}',
                                                   'path': 'assets/',
                                                   'if-no-files-found': 'error'},
                                          'workflow_defaults': None,
                                          'working_directory': None},
                                  'context': (75, 126, 109, 127, 129)},
 'release.yaml:legion_build:#6': {'kind': 'run',
                                  'pin': 'literal',
                                  'program': '.github/scripts/release-push.sh no-credential',
                                  'own': {'continue_on_error': None,
                                          'defaults_run_shell': None,
                                          'effective_shell': None,
                                          'effective_working_directory': None,
                                          'env.job': {},
                                          'env.step': {},
                                          'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                           'GOPROXY': 'https://proxy.golang.org|direct'},
                                          'if': None,
                                          'job_container': None,
                                          'job_continue_on_error': None,
                                          'job_defaults': None,
                                          'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                    "&& needs.daemon_rollback.result == 'success' && "
                                                    "needs.plan_and_reserve.result == 'success' && "
                                                    'needs.plan_and_reserve.outputs.legion_state == '
                                                    "'reserved' && "
                                                    'fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready',
                                          'job_needs': ['plan_and_reserve', 'daemon_rollback'],
                                          'job_outputs': None,
                                          'job_services': None,
                                          'job_strategy': {'fail-fast': True,
                                                           'matrix': {'target': '${{ '
                                                                                'fromJSON(needs.plan_and_reserve.outputs.plan).legion_targets '
                                                                                '}}'}},
                                          'kind': 'run',
                                          'shell': None,
                                          'step_sha256': '3a31001b1a9ae0e53774a26f5d1d813ecd874d178c5d17ff1b7bc93a8c9b9601',
                                          'uses': None,
                                          'with': {},
                                          'workflow_defaults': None,
                                          'working_directory': None},
                                  'context': (75, 126, 109, 127, 129, 130)},
 'release.yaml:infra_build:#6': {'kind': 'run',
                                 'pin': 'literal',
                                 'program': '.github/scripts/release-push.sh no-credential',
                                 'own': {'continue_on_error': None,
                                         'defaults_run_shell': None,
                                         'effective_shell': None,
                                         'effective_working_directory': None,
                                         'env.job': {},
                                         'env.step': {},
                                         'env.workflow': {'RELEASE_SHA': '${{ github.sha }}',
                                                          'GOPROXY': 'https://proxy.golang.org|direct'},
                                         'if': None,
                                         'job_container': None,
                                         'job_continue_on_error': None,
                                         'job_defaults': None,
                                         'job_if': "always() && !cancelled() && github.event_name == 'push' "
                                                   "&& needs.plan_and_reserve.result == 'success' && "
                                                   'needs.plan_and_reserve.outputs.envoy_infra_state == '
                                                   "'reserved'",
                                         'job_needs': 'plan_and_reserve',
                                         'job_outputs': None,
                                         'job_services': None,
                                         'job_strategy': {'fail-fast': True,
                                                          'matrix': {'target': '${{ '
                                                                               'fromJSON(needs.plan_and_reserve.outputs.plan).infra_targets '
                                                                               '}}'}},
                                         'kind': 'run',
                                         'shell': None,
                                         'step_sha256': '3a31001b1a9ae0e53774a26f5d1d813ecd874d178c5d17ff1b7bc93a8c9b9601',
                                         'uses': None,
                                         'with': {},
                                         'workflow_defaults': None,
                                         'working_directory': None},
                                 'context': (44, 68, 9, 133, 139, 83)}}

CONTEXT_STEPS = ('00f4d4ce84945c1d3386749a196695394b21056baa2eb5c7cfbf3bc87616d2d8',
 '020419f719dc4a92a0f20e0c8720edb0584e649a2c3b02164db181b86de1d19e',
 '070411211b2df862174a7d05399315c275755c51abae0fb3e5f9e71af995b62a',
 '075aef1974a92d7834ccf18534e40228233706fce42caf4ac564dfe34f89cfc6',
 '07ee9dbae52a3306914782667a0d438b04a3066a88a873ffd7e06b6a2e2319be',
 '0908ed25f31febed7f79ee32bdfbe6f4adca16b6cac83bf37796f019d561a056',
 '09bcb628b91330136a276dd84704a46929767cb120096c9c9de0be643ae8b7d3',
 '0c3d82f791631ec98d4f221303067fde7efa86d8260c0653c0618c1e85386e77',
 '0cda871d60a4cf4aee1e536c0aab61e0e4d062d290212f43f12869d21afb7664',
 '1aba5de84ecb945b875bde0d47e524d1f888b4ce5e29c36dde676037ba43eda6',
 '172a693e89f24c94503cbca6fa54c0ada0f847a2ed61743935064f2e26441cd3',
 '17756ba9f4791dc3d5efff1a34a19976f3c034fbf7c6615df6e6f9f4dd9e9b2e',
 '197ea9b329c769d5de1254ea74923ef48887f2e6729ec2e52503fda1e74d79df',
 '1a91a627619f233b8b69595e5908aa997a833e2c63185ba4eae9a451d4d4531b',
 '2157ca601c8867eb784f910c0f97c6a380857fcae1e18590e965e3606b2e778b',
 '225cd4aa83de27fc9b69f8bdbd443b1a121ac2127b5f67356947536fc7ddf93d',
 '23ac43651ef6dccff24a48777655a9599fbc725375128f1814009f58aa3b93f3',
 '2632093d8fce5760519bcf35248820c842cbba15617e370c7ec67a918d81747d',
 '2992d22040de789a668607179765b184b2accf5be280a66adba32abb79017e66',
 '2d5bdf2c93ba6abcaa6b93329a851c66a56f35257381e7fcb79c724f90dd97ee',
 '31c3dcea3892c4035b7b0f0112c4f2fe397931b7585be7c9ae76e7915a7985cd',
 '3297283ce17425acc4181010c05b2faafda4f0767051f5b35fe9081663488c40',
 '33c9d5cc97b2de005d68264e52c9a0c3241ff1f08b9eb424137f57d9307d48db',
 '3510fda7e5b79d1a1e5314b029af496121390566503e562842497e58fce37aee',
 '3557c8d7bea8816f5bcf907515d7d32849fa772458ec47bec042cf082cb3ba65',
 '390a91cb2333549d99934745885f8e8624eb3ca23f6b861d12ea505935d20aca',
 '3d87e1d7df5933f5b27773b797aff670ad3498293ff86ff94cae66497ef764ec',
 '3e349570e302890bab5b56d1e37d669b4234c32d27207d69f8173dbdc58e5152',
 '3ecc56120d6ef22a24c59404771530a91a3ce1a65d4cbee27b4fccb9846f4129',
 '3facce523aa8a0e29a937485282e18e07e2907c45914b4ce7745b674c765f3b7',
 '4226879af6dc104a8785e05f0cdc845d98c4a343679a2921d51e26eeb9b73110',
 '460c886ef1dd8522bb7a049fe913753e36cac97ac6beb3c7ac5789faeaded6ae',
 '4be45b0c626d95ef247fa58e4f5aaa16395354bb89b080f092fad2ead4a67ce2',
 '4c2a0ebbd645f4c876993bdb1c418a3701077b6ec6eba053cba716272ba2ff22',
 '4da369874408a773714ca3a72148ac68fd78ff8b07e49d9735895945ac4f0f3a',
 '4e659f641d2fd12820b4879431e4d0656031de1d2acb5e347be532d83e6e2b45',
 '55e506513c71888f1c332ac6b8f6d43fe589d3349f42a7d1b32512a1abf9ad3f',
 '560bd987ea66df6567f6b0ff327ac224c08355e5145d77063213b3ba23051d2e',
 '565083bead5b41c7d56f61276488855d13b002355f83b28f1b7a2f20ef78ffa3',
 '30e4f2eaf51a1c01257525232dc37592b4b36efbe4b44f27f66c81da44207fb3',
 '58f3645d92d7a9270f719d778c2a43d2553a37a748279b4bd370c4a9ad35dc34',
 '5a74faf127901a7b2fd630cd1b52ee2e91e6c7ca00eeb4b606066b4d476d3cde',
 '5aee07717942601a1a57a481b4b49f3df376458f0d54afea1edfabeebe410508',
 '5e6c841bdb9dbe1375a6422dab35de9ed121c4056fc95b7cdb95c78882cc53d1',
 '5eeebfe113fdc784a60d866e227f2364a1451ddcad81b3c27d727ad76dc733a9',
 '6423c940ec4081a75395e08818b4d56f174f559a5c3e89f428476f0708e13576',
 '67819e47e3b196b1d2b566ad7e8cb9f5b23604de8dea3ab49576584dfffcd76e',
 '6a6d6c9ce241044e01ec31f3bb70170a041449e795f8416a099a854282cfe36d',
 '6a98bebe77ebc8e5b2ad4beabdc084c52626ac1232bbcf05a4f42aeac0ab265e',
 '6d04d45dbdf68493e1e21bf67b2800c78b7351aa8567efcc4af3870cb339ef8a',
 '6d83d7fb782b668a91446602ccfd27baca631ad6da925a41f53c29ffb15b2771',
 '6d9fce847aa85dea32183475b42045217655ad7ee82d358fa8a3d73ea805aaf7',
 '6e5ca3767e27707a29a7bc71ce774c4ae07090973a8f5753d47d7c06f4b796a6',
 '6f7264ab95c51022c362a6b4e6a3e4cee7ff0e55a27ad21f4c17a77b342bf1d4',
 '6ffe2829b26cac540977b8eec9d01f751f765538062d42bf392698728ab200da',
 '704fda175dc6c264d9f303f0536b15dedd2668b3b29c3693eae28cd6ad986327',
 '76b9ded87754892dc384cc411b10568b79edb731ec100b3d9a43db1da1f31470',
 '76fffaeacfc884c9c2cdae9d88fca3609352f5d7abcc249ff2d0f93dd44b71c2',
 '7b4b08a4ed857abb78977b4bbc2e922f29601c9201e51a9b26b96f2324176239',
 '7c45c3c65d70fb147e9275cb41325ac95e4075a36f026cf3d2aa4866d67232a3',
 '83c4bc6bf25758cfdd193e933505da78c4913bf892deb3088a1756c813fd9d59',
 '8439ad846e7fa10469055daf99795e1cd259461e7212c0cbb03a8de5d08b51d7',
 '870d8c1e75db7d580a782c8227813480e5efeeaba30eeabc726b26b96c37037f',
 '8774700ba5dc15b4ebad199721891a890c8b2d3926c18f06172b89e01de60270',
 '8e8fea09e0022ee76236e93fdd32173cd7992879b4b8ddcd7e7b6514e6165e71',
 '38b2cb4549971100a77b523fb281a5b00a41fa0f6e7401a190216595851c4e13',
 '9417ed07cde9b4f04a0207ebba5c2f5080f8fee4ccc3e84e8533a221ea683276',
 '9866d4ca35e94dbca28eb9e56223958d26b932e0f452ebba758f0fcb2b1d2df2',
 '9a4b769c1e3ee6f2e86972e5ed08f7932a8d2786784c1f55cb04c545afbfdb03',
 '9bc66c0a09cd79e7346d569c2b422204b7bc50818dd88ad2d2e82991c8914329',
 '3e8201dfd263ea0bc4015057abb3616fb8cde2b7f74b853d091456604c8d0c37',
 'a232f701c4239f04b8c828642a6a3e1d50e72ce04eda9a693f35525d7ff03f22',
 'a27c7cb1499eb7a83f1170d479ab8ddbec40b42faaa5c3092ac65a4af1b85d25',
 'a50196524fd3b736a76a8f21e234221f61dafa06a54a5ccf7c1321641b00d650',
 'a8944bfb33860f3afe4ac0ad371da57c19e1e699ecd48e534eadf1a23fb1da9e',
 'a93f32dbec11eede080a3934edde6e9e2a31dcfed2d4338a5a0032a044fbafcd',
 'a9ea0bbb2b0981ef321101f6180105e341570e25d95ea8438030b7ebe10192ba',
 'b083a378afb0688772f5f46d7753cbb04c3233deb6af0485c384f68f4f56dba8',
 'b23cbf2d2831d276069a128ce1317275a7ccea0eb5ee1a5cb40f9d601575258e',
 'b3c6bc2c6b504db7af126f0c3df394b68d9bd190174601a80f6d77bb8d756d31',
 'b49ad0ca12dd00bfcf1572ec1cf8a94fb33c574be590852a8e0a9cc62549084b',
 'b544830e0983d6b466a2e140071f67c0652f30b94d8b91f13897e022282cb20e',
 'b98f81088b05a9dd36e16c2fc1d22fb8091f85c608f311cf38368741cd1275e9',
 '776ee3e11050588946cdfe073ae09e40289a086c53ca9ae4f20892aa52fa5d7c',
 'bc6828f45c71e50fa2a725829b9b126febaa4418578f42e222e2ef609bedcaf6',
 'c00fcb113433043075d950952e9551e80349c41b88a91c32b7d8c857013b869f',
 'c9758cf34a5e747efc60ae135529715731210d2015acf63828eb3cbee323b1b8',
 'cc3fc80e38e4816ac2c4c5efb71119d58e317aa24006929faee5150c5bb655a9',
 'cc40c9e02b2c7de893eadea1e91bb50705a028d14f89452ff9fa6fa0fba35c38',
 'd07a31780d4bf3edcb9c6371db143af487b95d78aabc415fad10ca0923d9522b',
 'd73cef2bba49d2522a08b23b53f8b2dc1ad922bf815d00fccca40a6fc864e49a',
 'd9ed8a24939818c1ef5acc740a0124620a29d90b4e550035db3604ec00546c17',
 'da34d286c012984bba10e2e2e90f0b00ab71d349d1c7f140f9dfdec489f931d3',
 'da722b63ed77ab16bfac76f4a12e047baaab5c6928fe40691dcef1837eb5926f',
 'e0f3a5a5e3385577a839f135a9c7461276125dd55b7a47249de0f5a37c425b33',
 'e12af9c79735a59b58278ce223cf8275162df407e8cbb94971b0a3258b8a23f4',
 'e25a9c261859521dd33070f8799294075067c432d64dfb451a9759f4a0f84887',
 'e2c58629a45d163f45cc73696eccc1b1bc31083e100172da5100a59d765e2cc9',
 'e4a6ac3fe0a4a8c0f967637b9aa574a5a288eb01fc2e50ccad0c81efa8754be7',
 'e6d8d96c64da131a65058a00b3dfa52f1d96515aa51a0a7af6fc8eeb0766b9f2',
 'e8467046dc81ad0f627fa966ba2e8a0f15341744db12b96cdd17f6e492cecf78',
 'e9e7790c6e1af5d5a12ea2a18794e2611495c6406b0dacedfcce2008d178a80c',
 'ece4518e7552632361e5cbc2ef5b4ddb61adc894cfec547b36b7cae43ce19bad',
 'f0385a20d25925698f0f0bebf1a66c7393827df1e4a10c242607d69811fe1696',
 'f330829bd40f229c83a76d682fdb807003e7bd05c4fda0cf27f6471718339c41',
 'f4568cc688d4296c23a9aaaf08cfbc7c30eafffe04f03387830c33c4291a0389',
 'f5c079505308e0e70b03ffd7f507ea162cbc0dfb00a12d055453201177c8e5a0',
 'f8a7a251536227129a2d6b7dc5fd736919bbd2ea9d3ed1f922fe96908cc06479',
 'f97b23668bb2dae6eaf05503003b698bac22bea8e365a38e0ae82ba3e6ac640d',
 '8d293bb4a1d83caeea9342137e82fe1d8ca876900ae63acc41d3905ad12d8dc0',
 'fd01c6dce66147943554395c9e64bded710ede528beacb22f83aad2fa9d2456b',
 'feabc16109ce69c511c3df0efd75df2c3a2b33d85db105afdf35bfbdb2eb4f86',
 'ffca46311dca609e52d3ec9d0a63032ccf1b883c52931966c93598722939871b',
 '12810d2b332af0f3bb9272b49ee7c9e950c17e8297e4f96565e7b2f21bb00295',
 '3dc1a9a864df2664f49085ee10dfe6f4c8fcc19c579eaf5777fa2551fd18bd63',
 '54192485424e405262d4006655d926f6e277d18a3402c8acaf1c179a66f519cc',
 '64ed6ccb7e8f89b64f5fd37e532621025899b0f30ef7183d72a0e1eef1cf947a',
 '73b999a344fe74c27db70f246483762b2da88dbfc89d00129759297e8e223c77',
 '9eb5e03664d87f6a0df4e09a8ef746c5d72adc449aacde56bb8fc96139f144cf',
 'b3a5ecfc9f72dc9f0e5b548fd0966d9348251e30c6203303c12b8937cb85ad17',
 'ce796484ac07679b6de8977af65c0e6b14fbd719e5c121ce72bf54bdd59e28f0',
 'da687b0cdc0dc36e95cbcfbd0c486dfb68a816c7a91b64f44a194b79ab0c2419',
 '9034a6ffb3a9c2e04dc3a36d28e75188a37b929d86dec7164de20c40943e5a49',
 '9632228859f9cfdcbca92b9ec16f4fe402faa16d505ea673aa566211dd2a0d3b',
 'abbd9438c91a7a3229659b37c8be98c8094bee0cb26208b83025d04900da574b',
 'aca2b171f5b55609c234374f05ec6c282fe8c2b2eb3ec4d9168445f782c90673',
 'ade356ff2f3e81356737774c9e4787565cca2b8e7e9777ea55a5b20389ba3382',
 'afda018cc9b7b2b21360391f9d34432a2085e02bd033a69adfd6edf8b2c25900',
 'b30742314070888b66306e315a2c11048433001fd198a7b27418b5c899a4a900',
 'd760aa2b6b65fd46be3e27e2add8baeedbc0b665b08d27c3bce2f3189f85033f',
 'f75e5c3c9d2dc31dc17ddea838ba92fde7bf31c9ae4efdec1741ceccb9c01acd',
 'f878c55bba3b0f5228146213fad8fe80abb8e09cff219b166e40e5da52e81d22',
 '04c32916cb36f78b0250fa4208f94a5b5e8546a392cd4dc640a23aff192a800f',
 '10fa5b62ce1f40bf9f1f7b7370f0399933d3cde804effe42cf1eff5f5f86bde4',
 '1660891e3a6b644ef97f8aac993202d3d5c14a90f6535600678a24b48075ebda',
 '2821dea489ea18d49cff13499b0cd64b7570817c9dce2f461305884c27241e51',
 '3558e544b44b9d9a31cd0f1763b0794f7592bc23fc7a717a5eea9c93985e8588',
 '38b17da89894138adae3bc3e6416b65817e7cad98e05813ea926dce9062a874d',
 '3b952bf900e84a3ff94bf84966cdf7675f8ccffde6d26156ed234b4e7106d521',
 '7f5f35f0167413bd6d7ff6bbd01a3b80f0ec526324aa24f2c0fbe746dcdbfab8',
 '168afef582a70a64c1bab45cbbfaee2bc5fd974d6994a81df428a22da87af3f4',
 '48fa80fb11a906b6d286e995132039f0f3a692572abb603921bf5a746b4637fa',
 '52a94997c06cca0c0800eff0cdde89caea8468097c1a2c9fb4d98df5ed42f613')

PINNED_FILES = {'.github/actions/install-changie/action.yml': ('810cacb9482798f5e6e3b8577dfedb43469181230ab0275aab739e7f16470a93',
                                                ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                                 'release.yaml:worker_image_test:contract_order',
                                                 'release.yaml:worker_image_test:image',
                                                 'release.yaml:worker_image_test:plugins',
                                                 'release.yaml:worker_image_test:version',
                                                 'release.yaml:worker_image_test:worker_notices')),
 '.github/actions/private-names-packed-plugin/action.yml': ('6e3438d277c7d26e9138b0f0fb5b650c02b9999ddf51f9f307d1cdec0e93866d',
                                                            ('worker-image.yaml:publish:claude_names',
                                                             'worker-image.yaml:publish:codex_names',
                                                             'worker-image.yaml:publish:pi_dispatch_exists',
                                                             'worker-image.yaml:publish:pi_dispatch_names',
                                                             'worker-image.yaml:publish:pi_legion_names',
                                                             'worker-image.yaml:publish:worker_ready')),
 '.github/actions/private-names-release-notes/action.yml': ('ce7ee67ffbc5440788f59e78dd4b2054049a139062ae83a425b9b2d2de1c448a',
                                                            ('release-envoy-listener.yaml:publish:listener_notes',
                                                             'worker-image.yaml:publish:claude_notes',
                                                             'worker-image.yaml:publish:pi_dispatch_exists',
                                                             'worker-image.yaml:publish:pi_dispatch_notes',
                                                             'worker-image.yaml:publish:pi_legion_notes',
                                                             'worker-image.yaml:publish:worker_ready',
                                                             'worker-image.yaml:publish_worker:dist_held',
                                                             'worker-image.yaml:publish_worker:legion_notes',
                                                             'worker-image.yaml:publish_worker:legion_source')),
 '.github/actions/setup-bazel/action.yml': ('f2e8717d5ca874ea672a4afaba5074930c9c3a606739f7f87b8e483379f8b9b3',
                                            ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                             '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                             'release.yaml:dist_build:archive',
                                             'release.yaml:dist_build:contract_order',
                                             'release.yaml:nats_hub_build:archive',
                                             'release.yaml:postgres_fixture_build:archive',
                                             'release.yaml:worker_image:archive',
                                             'release.yaml:worker_image:contract_order',
                                             'release.yaml:worker_image:image',
                                             'release.yaml:worker_image:plugins',
                                             'release.yaml:worker_image:version',
                                             'release.yaml:worker_image_test:contract_order',
                                             'release.yaml:worker_image_test:image',
                                             'release.yaml:worker_image_test:plugins',
                                             'release.yaml:worker_image_test:version')),
 '.github/actions/setup-bazel/downloader.cfg': ('df2d7d7e53944495ac2fd934276504b97018f151c4d6586c071c312a2d221f54',
                                                ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                                 '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                                 'release.yaml:dist_build:archive',
                                                 'release.yaml:dist_build:contract_order',
                                                 'release.yaml:nats_hub_build:archive',
                                                 'release.yaml:postgres_fixture_build:archive',
                                                 'release.yaml:worker_image:archive',
                                                 'release.yaml:worker_image:contract_order',
                                                 'release.yaml:worker_image:image',
                                                 'release.yaml:worker_image:plugins',
                                                 'release.yaml:worker_image:version',
                                                 'release.yaml:worker_image_test:contract_order',
                                                 'release.yaml:worker_image_test:image',
                                                 'release.yaml:worker_image_test:plugins',
                                                 'release.yaml:worker_image_test:version')),
 '.github/actions/setup-bazel/home-rc.sh': ('e5d81eeb001f43eb40e8268e92f6ca9a408779f25d5361b209e3c2e449f6dce1',
                                            ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                             '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                             'release.yaml:dist_build:archive',
                                             'release.yaml:dist_build:contract_order',
                                             'release.yaml:nats_hub_build:archive',
                                             'release.yaml:postgres_fixture_build:archive',
                                             'release.yaml:worker_image:archive',
                                             'release.yaml:worker_image:contract_order',
                                             'release.yaml:worker_image:image',
                                             'release.yaml:worker_image:plugins',
                                             'release.yaml:worker_image:version',
                                             'release.yaml:worker_image_test:contract_order',
                                             'release.yaml:worker_image_test:image',
                                             'release.yaml:worker_image_test:plugins',
                                             'release.yaml:worker_image_test:version')),
 '.github/actions/setup-bazel/name-files/hosts': ('672f53473c9c6f189f2c658dcd4ab1eb0f2a42df241333787b8897cde4ed4fdf',
                                                  ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                                   '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                                   'release.yaml:dist_build:archive',
                                                   'release.yaml:dist_build:contract_order',
                                                   'release.yaml:nats_hub_build:archive',
                                                   'release.yaml:postgres_fixture_build:archive',
                                                   'release.yaml:worker_image:archive',
                                                   'release.yaml:worker_image:contract_order',
                                                   'release.yaml:worker_image:image',
                                                   'release.yaml:worker_image:plugins',
                                                   'release.yaml:worker_image:version',
                                                   'release.yaml:worker_image_test:contract_order',
                                                   'release.yaml:worker_image_test:image',
                                                   'release.yaml:worker_image_test:plugins',
                                                   'release.yaml:worker_image_test:version')),
 '.github/actions/setup-bazel/sandbox-rc.sh': ('c1c8ff3cef1173ded10347129d5a9cfa012de00af51aee4bb4d37461eee6e01c',
                                               ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                                '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                                'release.yaml:dist_build:archive',
                                                'release.yaml:dist_build:contract_order',
                                                'release.yaml:nats_hub_build:archive',
                                                'release.yaml:postgres_fixture_build:archive',
                                                'release.yaml:worker_image:archive',
                                                'release.yaml:worker_image:contract_order',
                                                'release.yaml:worker_image:image',
                                                'release.yaml:worker_image:plugins',
                                                'release.yaml:worker_image:version',
                                                'release.yaml:worker_image_test:contract_order',
                                                'release.yaml:worker_image_test:image',
                                                'release.yaml:worker_image_test:plugins',
                                                'release.yaml:worker_image_test:version')),
 '.github/actions/setup-bazel/sandbox.bazelrc': ('e2783e96142fd457754b2cc5be3b65243aca445936aa29474169720a09e6b5df',
                                                 ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                                  '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                                  'release.yaml:dist_build:archive',
                                                  'release.yaml:dist_build:contract_order',
                                                  'release.yaml:nats_hub_build:archive',
                                                  'release.yaml:postgres_fixture_build:archive',
                                                  'release.yaml:worker_image:archive',
                                                  'release.yaml:worker_image:contract_order',
                                                  'release.yaml:worker_image:image',
                                                  'release.yaml:worker_image:plugins',
                                                  'release.yaml:worker_image:version',
                                                  'release.yaml:worker_image_test:contract_order',
                                                  'release.yaml:worker_image_test:image',
                                                  'release.yaml:worker_image_test:plugins',
                                                  'release.yaml:worker_image_test:version')),
 '.github/actions/worker-notice-sources/action.yml': ('6fd70377edfc093841c29068b04a3fb565bb7197170f18069fe9d03b8e7b0bf2',
                                                      ('release.yaml:worker_image:worker_notices',
                                                       'release.yaml:worker_image_test:worker_notices',
                                                       'release.yaml:dist_build:notices',
                                                       '.github/actions/worker-notice-sources/action.yml:runs:recipe',
                                                       '.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                                       '.github/actions/worker-notice-sources/action.yml:runs:stage')),
 '.github/scripts/changelog-families.jq': ('dd03ecc21718849a6bf1387320311f2f30d0cc7eb20b14ccb9cc54a02d104f48',
                                           ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                            'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]')),
 '.github/scripts/check-private-names.sh': ('4be936d5863d68f33be4a4393daf5b5c7497a8fa0495223b39b8f78703cd0f6c',
                                            ('release-envoy-listener.yaml:publish:listener_notes',
                                             'worker-image.yaml:publish:claude_names',
                                             'worker-image.yaml:publish:claude_notes',
                                             'worker-image.yaml:publish:codex_names',
                                             'worker-image.yaml:publish:pi_dispatch_exists',
                                             'worker-image.yaml:publish:pi_dispatch_names',
                                             'worker-image.yaml:publish:pi_dispatch_notes',
                                             'worker-image.yaml:publish:pi_legion_names',
                                             'worker-image.yaml:publish:pi_legion_notes',
                                             'worker-image.yaml:publish:worker_ready',
                                             'worker-image.yaml:publish_worker:dist_held',
                                             'worker-image.yaml:publish_worker:legion_notes',
                                             'worker-image.yaml:publish_worker:legion_source')),
 '.github/scripts/ci-tools.sh': ('8fb23488b88a62383f6b9756b0f2e0ab7f1ce668b7ea56a30c24f9bb510d8f98',
                                 ('.github/actions/worker-notice-sources/action.yml:runs:notice-cache',
                                  '.github/actions/worker-notice-sources/action.yml:runs:stage',
                                  'dispatch-grant-backfill.yaml:plan_releases:plan',
                                  'release.yaml:dist_build:archive',
                                  'release.yaml:dist_build:contract_order',
                                  'release.yaml:nats_hub_build:archive',
                                  'release.yaml:postgres_fixture_build:archive',
                                  'release.yaml:worker_image:archive',
                                  'release.yaml:worker_image:contract_order',
                                  'release.yaml:worker_image:image',
                                  'release.yaml:worker_image:plugins',
                                  'release.yaml:worker_image:version',
                                  'release.yaml:worker_image_test:contract_order',
                                  'release.yaml:worker_image_test:image',
                                  'release.yaml:worker_image_test:plugins',
                                  'release.yaml:worker_image_test:version',
                                  'release.yaml:worker_image_test:worker_notices',
                                  'release.yaml:infra_build:#2',
                                  'release.yaml:infra_build:#3',
                                  'release.yaml:infra_build:#4',
                                  'release.yaml:infra_build:#5')),
 '.github/scripts/release-bump.sh': ('31169f8119cb6190aabc014dd5f34caeda8370ef88d5b105b1edf51a20d5a054',
                                     ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]',
                                      'release.yaml:worker_image:archive',
                                      'release.yaml:worker_image:contract_order',
                                      'release.yaml:worker_image:image',
                                      'release.yaml:worker_image:plugins',
                                      'release.yaml:worker_image:version',
                                      'release.yaml:worker_image_test:contract_order',
                                      'release.yaml:worker_image_test:image',
                                      'release.yaml:worker_image_test:plugins',
                                      'release.yaml:worker_image_test:version')),
 '.github/scripts/release-create.sh': ('e9fb41ee9434aad23fe827f3d9464d238722745fbc5eb4c59ca034056a18352f',
                                       ('dispatch-grant-backfill.yaml:reserve_releases:reserve',
                                        'release-envoy-infra.yaml:publish:infra_release',
                                        'release-envoy-listener.yaml:publish:listener_latest',
                                        'release-envoy-listener.yaml:publish:listener_pin',
                                        'release-envoy-listener.yaml:publish:listener_release',
                                        'worker-image.yaml:publish:claude',
                                        'worker-image.yaml:publish:claude_names',
                                        'worker-image.yaml:publish:claude_notes',
                                        'worker-image.yaml:publish:claude_release',
                                        'worker-image.yaml:publish:codex',
                                        'worker-image.yaml:publish:codex_names',
                                        'worker-image.yaml:publish:pi_dispatch_exists',
                                        'worker-image.yaml:publish:pi_dispatch_names',
                                        'worker-image.yaml:publish:pi_dispatch_notes',
                                        'worker-image.yaml:publish:pi_dispatch_npm',
                                        'worker-image.yaml:publish:pi_dispatch_release',
                                        'worker-image.yaml:publish:pi_envoy_release',
                                        'worker-image.yaml:publish:pi_legion_names',
                                        'worker-image.yaml:publish:pi_legion_notes',
                                        'worker-image.yaml:publish:pi_legion_npm',
                                        'worker-image.yaml:publish:pi_legion_release',
                                        'worker-image.yaml:publish:worker_ready',
                                        'worker-image.yaml:publish_worker:dist_held',
                                        'worker-image.yaml:publish_worker:legion_release')),
 '.github/scripts/release-current-source.sh': ('f0022ab21a6886b9d5f57b5513e7ea07672efb4e5d002bab28ad4d6b0cd4bdb9',
                                               ('release-envoy-infra.yaml:publish:download_envoy_infra_notes',
                                                'release-envoy-infra.yaml:publish:infra_release',
                                                'release-envoy-infra.yaml:publish:infra_release_files',
                                                'release-envoy-infra.yaml:publish:source',
                                                'release-envoy-listener.yaml:publish:download_legion_envoy_notes',
                                                'release-envoy-listener.yaml:publish:listener_checksums',
                                                'release-envoy-listener.yaml:publish:listener_latest',
                                                'release-envoy-listener.yaml:publish:listener_notes',
                                                'release-envoy-listener.yaml:publish:listener_pin',
                                                'release-envoy-listener.yaml:publish:listener_release',
                                                'release-envoy-listener.yaml:publish:source',
                                                'release-envoy-listener.yaml:publish_indexes:image',
                                                'release-envoy-listener.yaml:publish_indexes:intake',
                                                'release-envoy-listener.yaml:publish_indexes:listener',
                                                'release-envoy-listener.yaml:publish_indexes:merge_window',
                                                'release-envoy-listener.yaml:publish_indexes:source',
                                                'worker-image.yaml:publish:claude',
                                                'worker-image.yaml:publish:claude_names',
                                                'worker-image.yaml:publish:claude_notes',
                                                'worker-image.yaml:publish:claude_package',
                                                'worker-image.yaml:publish:claude_release',
                                                'worker-image.yaml:publish:codex',
                                                'worker-image.yaml:publish:codex_names',
                                                'worker-image.yaml:publish:codex_package',
                                                'worker-image.yaml:publish:download_claude_envoy_notes',
                                                'worker-image.yaml:publish:download_pi_dispatch_notes',
                                                'worker-image.yaml:publish:download_pi_envoy_notes',
                                                'worker-image.yaml:publish:download_pi_legion_notes',
                                                'worker-image.yaml:publish:npm',
                                                'worker-image.yaml:publish:pi_dispatch_exists',
                                                'worker-image.yaml:publish:pi_dispatch_names',
                                                'worker-image.yaml:publish:pi_dispatch_notes',
                                                'worker-image.yaml:publish:pi_dispatch_npm',
                                                'worker-image.yaml:publish:pi_dispatch_package',
                                                'worker-image.yaml:publish:pi_dispatch_release',
                                                'worker-image.yaml:publish:pi_envoy_npm',
                                                'worker-image.yaml:publish:pi_envoy_package',
                                                'worker-image.yaml:publish:pi_envoy_release',
                                                'worker-image.yaml:publish:pi_legion_names',
                                                'worker-image.yaml:publish:pi_legion_notes',
                                                'worker-image.yaml:publish:pi_legion_npm',
                                                'worker-image.yaml:publish:pi_legion_package',
                                                'worker-image.yaml:publish:pi_legion_release',
                                                'worker-image.yaml:publish:source',
                                                'worker-image.yaml:publish:worker_ready',
                                                'worker-image.yaml:publish_worker:dist_held',
                                                'worker-image.yaml:publish_worker:download_legion_assets',
                                                'worker-image.yaml:publish_worker:download_legion_notes',
                                                'worker-image.yaml:publish_worker:held',
                                                'worker-image.yaml:publish_worker:legion_assets',
                                                'worker-image.yaml:publish_worker:legion_attest',
                                                'worker-image.yaml:publish_worker:legion_notes',
                                                'worker-image.yaml:publish_worker:legion_release',
                                                'worker-image.yaml:publish_worker:legion_release_files',
                                                'worker-image.yaml:publish_worker:legion_source',
                                                'worker-image.yaml:publish_worker:source',
                                                'worker-image.yaml:publish_worker:worker',
                                                'worker-image.yaml:publish_worker:worker_archive',
                                                'worker-image.yaml:publish_worker:worker_attest',
                                                'worker-image.yaml:publish_worker:worker_layout',
                                                'worker-image.yaml:publish_worker:worker_registry',
                                                'worker-image.yaml:publish_worker:worker_version')),
 '.github/scripts/release-npm-package-exists.sh': ('29bca86290b1934f52c9af566632431038b7b98b56bed2ef8469cecf3a468d5a',
                                                   ('worker-image.yaml:publish:claude',
                                                    'worker-image.yaml:publish:claude_names',
                                                    'worker-image.yaml:publish:claude_notes',
                                                    'worker-image.yaml:publish:claude_release',
                                                    'worker-image.yaml:publish:codex',
                                                    'worker-image.yaml:publish:codex_names',
                                                    'worker-image.yaml:publish:pi_dispatch_exists',
                                                    'worker-image.yaml:publish:pi_dispatch_npm',
                                                    'worker-image.yaml:publish:pi_dispatch_release',
                                                    'worker-image.yaml:publish:worker_ready')),
 '.github/scripts/release-plan-envoy-infra.sh': ('99cf10a08ddeab6b3cfe0549c669ee347ea3ab69c410cb40ff0d038e40dd2dfb',
                                                 ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                                  'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]')),
 '.github/scripts/release-plan-publications.sh': ('f83ab77a36c114fde71225b7f273651afaa107529395ec2a7875d1d1bdc88972',
                                                  ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                                   'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]',
                                                   'release.yaml:infra_build:#3',
                                                   'release.yaml:infra_build:#4',
                                                   'release.yaml:legion_build:#3',
                                                   'release.yaml:legion_build:#4')),
 '.github/scripts/release-plan.sh': ('3a9e6522c990ffe6602239ce8b5b64cd928eb152330b40aac65d233c1f58b43f',
                                     ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]',
                                      'release.yaml:worker_image:archive',
                                      'release.yaml:worker_image:contract_order',
                                      'release.yaml:worker_image:image',
                                      'release.yaml:worker_image:plugins',
                                      'release.yaml:worker_image:version',
                                      'release.yaml:worker_image_test:contract_order',
                                      'release.yaml:worker_image_test:image',
                                      'release.yaml:worker_image_test:plugins',
                                      'release.yaml:worker_image_test:version',
                                      'release.yaml:daemon_rollback:previous')),
 '.github/scripts/release-publish-index.sh': ('26dc7e2e81a737a24371713d76a43e4f85191c37016cb4f1bdd5436b78b8c70d',
                                              ('release-envoy-listener.yaml:publish_indexes:intake',
                                               'release-envoy-listener.yaml:publish_indexes:listener',
                                               'release-envoy-listener.yaml:publish_indexes:merge_proofs',
                                               'release-envoy-listener.yaml:publish_indexes:merge_window')),
 '.github/scripts/release-publish-npm.sh': ('401fa8ba3b5753f483142a601eb284bbc2d7fab5cfaec84bc5c50c794955c25b',
                                            ('worker-image.yaml:publish:claude',
                                             'worker-image.yaml:publish:claude_names',
                                             'worker-image.yaml:publish:claude_notes',
                                             'worker-image.yaml:publish:claude_release',
                                             'worker-image.yaml:publish:codex',
                                             'worker-image.yaml:publish:codex_names',
                                             'worker-image.yaml:publish:pi_dispatch_exists',
                                             'worker-image.yaml:publish:pi_dispatch_names',
                                             'worker-image.yaml:publish:pi_dispatch_notes',
                                             'worker-image.yaml:publish:pi_dispatch_npm',
                                             'worker-image.yaml:publish:pi_dispatch_release',
                                             'worker-image.yaml:publish:pi_envoy_npm',
                                             'worker-image.yaml:publish:pi_envoy_release',
                                             'worker-image.yaml:publish:pi_legion_names',
                                             'worker-image.yaml:publish:pi_legion_notes',
                                             'worker-image.yaml:publish:pi_legion_npm',
                                             'worker-image.yaml:publish:pi_legion_release',
                                             'worker-image.yaml:publish:worker_ready')),
 '.github/scripts/release-push.sh': ('16306aea300f1313c8d8b15c4c4033f22fa374662148bc5aecac2fe29717b1ef',
                                     ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                      'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]',
                                      'release-envoy-infra.yaml:publish:infra_release',
                                      'release-envoy-listener.yaml:publish:listener_latest',
                                      'release-envoy-listener.yaml:publish:listener_pin',
                                      'release-envoy-listener.yaml:publish:listener_release',
                                      'worker-image.yaml:publish:claude',
                                      'worker-image.yaml:publish:claude_names',
                                      'worker-image.yaml:publish:claude_notes',
                                      'worker-image.yaml:publish:claude_release',
                                      'worker-image.yaml:publish:codex',
                                      'worker-image.yaml:publish:codex_names',
                                      'worker-image.yaml:publish:pi_dispatch_exists',
                                      'worker-image.yaml:publish:pi_dispatch_names',
                                      'worker-image.yaml:publish:pi_dispatch_notes',
                                      'worker-image.yaml:publish:pi_dispatch_npm',
                                      'worker-image.yaml:publish:pi_dispatch_release',
                                      'worker-image.yaml:publish:pi_envoy_release',
                                      'worker-image.yaml:publish:pi_legion_names',
                                      'worker-image.yaml:publish:pi_legion_notes',
                                      'worker-image.yaml:publish:pi_legion_npm',
                                      'worker-image.yaml:publish:pi_legion_release',
                                      'worker-image.yaml:publish:worker_ready',
                                      'worker-image.yaml:publish_worker:dist_held',
                                      'worker-image.yaml:publish_worker:legion_release',
                                      'release.yaml:infra_build:#3',
                                      'release.yaml:infra_build:#6',
                                      'release.yaml:infra_check:#5',
                                      'release.yaml:legion_build:#3',
                                      'release.yaml:legion_build:#6')),
 '.github/scripts/release-registry-image.sh': ('feda3e595d03856b6faeebcf5c6cc56d8a0c7926e2d3b4b1104cd6c67659a745',
                                               ('release-envoy-infra.yaml:publish:download_envoy_infra_notes',
                                                'release-envoy-infra.yaml:publish:infra_release',
                                                'release-envoy-infra.yaml:publish:infra_release_files',
                                                'release-envoy-infra.yaml:publish:nats',
                                                'release-envoy-infra.yaml:publish:source',
                                                'release-envoy-infra.yaml:publish_postgres:postgres',
                                                'release-envoy-listener.yaml:publish:download_legion_envoy_notes',
                                                'release-envoy-listener.yaml:publish:listener_checksums',
                                                'release-envoy-listener.yaml:publish:listener_latest',
                                                'release-envoy-listener.yaml:publish:listener_notes',
                                                'release-envoy-listener.yaml:publish:listener_pin',
                                                'release-envoy-listener.yaml:publish:listener_release',
                                                'release-envoy-listener.yaml:publish_indexes:intake',
                                                'release-envoy-listener.yaml:publish_indexes:listener',
                                                'release-envoy-listener.yaml:publish_indexes:merge_window',
                                                'worker-image.yaml:publish_worker:dist_held',
                                                'worker-image.yaml:publish_worker:download_legion_assets',
                                                'worker-image.yaml:publish_worker:download_legion_notes',
                                                'worker-image.yaml:publish_worker:held',
                                                'worker-image.yaml:publish_worker:legion_assets',
                                                'worker-image.yaml:publish_worker:legion_attest',
                                                'worker-image.yaml:publish_worker:legion_notes',
                                                'worker-image.yaml:publish_worker:legion_release',
                                                'worker-image.yaml:publish_worker:legion_release_files',
                                                'worker-image.yaml:publish_worker:legion_source',
                                                'worker-image.yaml:publish_worker:worker',
                                                'worker-image.yaml:publish_worker:worker_archive',
                                                'worker-image.yaml:publish_worker:worker_attest',
                                                'worker-image.yaml:publish_worker:worker_layout',
                                                'worker-image.yaml:publish_worker:worker_version')),
 '.github/scripts/release-reserve-plan.sh': ('77e32f3591925fcde8841cb0b59735ae7ef12acfe87eeea9d0d248ad53285ae7',
                                             ('dispatch-grant-backfill.yaml:reserve_releases:reserve',)),
 '.github/scripts/release-version-args.jq': ('15c71f0ce932d63938df4fb920176b778efeea8d2a06ed20f16fdfd147e57d93',
                                             ('dispatch-grant-backfill.yaml:plan_releases:plan',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[claude_envoy]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[envoy_infra]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[legion]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[legion_envoy]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[pi_dispatch]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[pi_envoy]',
                                              'dispatch-grant-backfill.yaml:plan_releases:upload[pi_legion]',
                                              'release.yaml:worker_image:archive',
                                              'release.yaml:worker_image:contract_order',
                                              'release.yaml:worker_image:image',
                                              'release.yaml:worker_image:plugins',
                                              'release.yaml:worker_image:version',
                                              'release.yaml:worker_image_test:contract_order',
                                              'release.yaml:worker_image_test:image',
                                              'release.yaml:worker_image_test:plugins',
                                              'release.yaml:worker_image_test:version')),
 '.github/scripts/repo-paths.sh': ('c64f94139ce83bf62ddbf6ce911a99c8cf727199dddcdd7b52f4f6673ad807c2',
                                   ('release-envoy-listener.yaml:publish_indexes:image',
                                    'release-envoy-listener.yaml:publish_indexes:intake',
                                    'release-envoy-listener.yaml:publish_indexes:listener',
                                    'release-envoy-listener.yaml:publish_indexes:merge_window',
                                    'release.yaml:dist_build:archive',
                                    'release.yaml:worker_image:archive',
                                    'release.yaml:worker_image:contract_order',
                                    'release.yaml:worker_image:image',
                                    'release.yaml:worker_image_test:contract_order',
                                    'release.yaml:worker_image_test:image',
                                    'release.yaml:infra_build:#3',
                                    'release.yaml:infra_build:#4',
                                    'release.yaml:infra_build:#5')),
 'bazel/images/legion-dist/archive.sh': ('54e906f38b1f427672db6d2fece26a8b7a8591385375a1e8c21f446f53d42974',
                                         ('release.yaml:dist_build:archive',)),
 'bazel/images/legion-dist/inventory.py': ('609596121f83dabcd2a13787d7ba2c797be826cd8bc087182e39474b81668b9c',
                                           ('release.yaml:dist_build:archive',)),
 'scripts/daemon-contract-order.sh': ('c40a64b1d94ac737dda079df5a7c0c852f5840ec3e195fc9115f573d003e3d6a',
                                      ('release.yaml:dist_build:archive',
                                       'release.yaml:dist_build:contract_order',
                                       'dispatch-grant-backfill.yaml:plan_releases:contract_order',
                                       'release.yaml:worker_image:archive',
                                       'release.yaml:worker_image:contract_order',
                                       'release.yaml:worker_image_test:contract_order',
                                       'dispatch-grant-backfill.yaml:plan_releases:plan',
                                       'release.yaml:legion_build:#3',
                                       'release.yaml:legion_build:#4')),
 '.github/actions/install-pulumi/action.yml': ('3b028e31a5014cf85a93a8bf022bc069f27bc2b6176a834aa0ae91c81bb6deb9',
                                               ('release.yaml:infra_build:#2',
                                                'release.yaml:infra_build:#3',
                                                'release.yaml:infra_build:#4',
                                                'release.yaml:infra_build:#5')),
 '.github/scripts/release-build-envoy-infra.sh': ('88e4a84bddc5e56e780c8922d1ad18fc491004e8e80d869c76157780cf420ab8',
                                                  ('release.yaml:infra_build:#3',
                                                   'release.yaml:infra_build:#4',
                                                   'release.yaml:infra_build:#5')),
 '.github/scripts/release-build-legion.sh': ('506204d6591f87fd4e9c920629cdae6af93b74dc4280333c1153606928549ec7',
                                             ('release.yaml:legion_build:#3',
                                              'release.yaml:legion_build:#4',
                                              'release.yaml:legion_build:#5')),
 '.github/scripts/release-smoke-legion.sh': ('3b160c59c6eba075e419be7ec699573baf90f8d0a8b1935ed743124e0e40845a',
                                             ('release.yaml:legion_build:#4',
                                              'release.yaml:legion_build:#5')),
 'scripts/go-third-party-notices.sh': ('39ca9e058971baf2deda764d4aeba499a6a82d15032e4113dad26c0b549b2744',
                                       ('release.yaml:infra_build:#3',
                                        'release.yaml:infra_build:#5',
                                        'release.yaml:legion_build:#3',
                                        'release.yaml:legion_build:#5')),
 '.github/scripts/release-smoke-envoy-infra.sh': ('6a0ed7a88dbced93f5a53e45551f34c387d136c2cbe64b4aca03f194d0df051a',
                                                  ('release.yaml:infra_build:#4',
                                                   'release.yaml:infra_build:#5')),
 '.github/scripts/release-rollback-target.sh': ('de5ccf6439dc4cdae223259718a33d13dfd314f68e24a995a3043d90ee156334',
                                                ('release.yaml:daemon_rollback:previous',))}

WHOLE_OBJECT_SITES = {('release.yaml', 'jobs.envoy_publish.with.release_plan'): 'toJSON(fromJSON(needs.plan_and_reserve.outputs.plan).legion_envoy)',
 ('release.yaml', 'jobs.infra_publish.with.release_plan'): f"{INFRA_READY} && toJSON({MAIN_PLAN}.envoy_infra) || '{{}}'",
 ('release.yaml', 'jobs.publish.with.builds'): 'toJSON(needs)',
 ('worker-image.yaml', 'jobs.publish.steps[id=validated].env.BUILDS'): 'inputs.builds'}


def canonical(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(",", ":"))


def digest(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def guard_inputs():
    workflows = (PLAN_WORKFLOW, RELEASE_WORKFLOW, *PUBLISHER_WORKFLOWS)
    return sorted({str(WORKFLOW_DIRECTORY / name) for name in workflows} | set(DATA_INPUTS) | set(PINNED_FILES))


def check_pinned_files(root):
    for path, (expected, binds) in sorted(PINNED_FILES.items()):
        file = root / path
        require(file.is_file(), f"pinned file {path} is missing; it binds {', '.join(binds)}")
        require(hashlib.sha256(file.read_bytes()).hexdigest() == expected,
                f"pinned file {path} differs from its sha256; it binds {', '.join(binds)}")


def check_schedule(release):
    triggers = release.get("on", release.get(True))
    require(isinstance(triggers, dict) and canonical(triggers.get("push")) == canonical(SCHEDULE),
            f"{RELEASE_WORKFLOW}:on.push: the release schedule differs from the main push filter")


def step_key(name, job_id, index, step):
    if step.get("id"):
        return f"{name}:{job_id}:{step['id']}"
    match = UPLOAD_PATH.fullmatch(str(step.get("with", {}).get("path", "")))
    if match and uses(step, "actions/upload-artifact"):
        return f"{name}:{job_id}:upload[{match[1]}]"
    return f"{name}:{job_id}:#{index}"


def step_locations(workflows, action=None):
    for name, workflow in workflows.items():
        for job_id, job in workflow.get("jobs", {}).items():
            steps = job.get("steps", [])
            for index, step in enumerate(steps):
                yield step_key(name, job_id, index, step), (workflow, job_id, steps, index)
    if action is not None:
        steps = action.get("runs", {}).get("steps", [])
        for index, step in enumerate(steps):
            yield step_key(str(WORKER_NOTICE_ACTION), "runs", index, step), (action, None, steps, index)


def walk_strings(node, path=()):
    if isinstance(node, dict):
        for key, value in node.items():
            yield from walk_strings(value, (*path, key))
    elif isinstance(node, list):
        for index, value in enumerate(node):
            label = {"id": value["id"]} if isinstance(value, dict) and value.get("id") else index
            yield from walk_strings(value, (*path, label))
    elif isinstance(node, str):
        yield path, node


def expressions(path, text):
    yield from EXPRESSION.findall(text)
    if path and path[-1] == "if" and "${{" not in text:
        yield text


def output_reads(workflows, action):
    reads = {}
    scopes = ((name, job_id, job) for name, workflow in workflows.items() for job_id, job in workflow.get("jobs", {}).items())
    for name, job_id, node in (*scopes, (str(WORKER_NOTICE_ACTION), "runs", action)):
        for path, text in walk_strings(node):
            for expression in expressions(path, text):
                for step, output in STEP_OUTPUT.findall(expression):
                    reads.setdefault(f"{name}:{job_id}:{step}", set()).add(output)
    return reads


def check_census(workflows, action, records=None):
    records = PRODUCER_RECORDS if records is None else records
    reads = output_reads(workflows, action)
    require(reads, "census enumerated nothing")
    for key in sorted(reads.keys() - records.keys()):
        raise ValueError(f"unpinned publication output writer {key}")
    for key in sorted(records.keys() - reads.keys()):
        raise ValueError(f"stale producer record {key}")
    return reads


def check_boundary_census(workflows, visited, records=None, boundaries=None):
    records = PRODUCER_RECORDS if records is None else records
    boundaries = PUBLICATION_BOUNDARIES if boundaries is None else boundaries
    for key in sorted(records.keys() & boundaries.keys()):
        raise ValueError(f"publication boundary record {key} is also a producer record")
    observed = {id(step) for step in visited}
    checked = {key for key, (_, _, steps, index) in step_locations(workflows) if id(steps[index]) in observed}
    checked -= records.keys()
    require(checked, "publication boundary census enumerated nothing")
    for key in sorted(checked - boundaries.keys()):
        raise ValueError(f"unpinned publication boundary step {key}")
    for key in sorted(boundaries.keys() - checked):
        raise ValueError(f"stale publication boundary record {key}")


def own_fields(workflow, job_id, step, boundary):
    job = workflow["jobs"][job_id] if job_id is not None else {}
    defaults = (job.get("defaults") or {}).get("run") or {}
    workflow_defaults = ((workflow.get("defaults") or {}).get("run") or {}) if job_id is not None else {}
    fields = {
        "kind": "run" if "run" in step else "uses",
        "run": step.get("run"),
        "uses": step.get("uses"),
        "with": step.get("with", {}),
        "shell": step.get("shell"),
        "effective_shell": step.get("shell", defaults.get("shell", workflow_defaults.get("shell"))),
        "working_directory": step.get("working-directory"),
        "effective_working_directory": step.get("working-directory", defaults.get(
            "working-directory", workflow_defaults.get("working-directory"))),
        "defaults_run_shell": defaults.get("shell"),
        "workflow_defaults": workflow.get("defaults") if job_id is not None else None,
        "env.workflow": (workflow.get("env") or {}) if job_id is not None else None,
        "env.job": job.get("env") or {},
        "env.step": step.get("env") or {},
        "if": step.get("if"),
        "continue_on_error": step.get("continue-on-error"),
        "job_if": job.get("if"),
        "job_needs": job.get("needs"),
        "job_continue_on_error": job.get("continue-on-error"),
        "job_container": job.get("container"),
        "job_services": job.get("services"),
        "job_defaults": job.get("defaults"),
        "job_strategy": job.get("strategy"),
        "job_outputs": job.get("outputs"),
    }
    if boundary:
        fields["step_sha256"] = digest(canonical(step))
    return fields


def check_own(key, where, record, label):
    workflow, job_id, steps, index = where
    for field, value in own_fields(workflow, job_id, steps[index], label == "publication boundary record").items():
        if field == "run" and record["pin"] == "digest+anchor":
            matches = isinstance(value, str) and digest(value) == record["program_sha256"]
        else:
            expected = record.get("program") if field == "run" else record["own"][field]
            matches = canonical(value) == canonical(expected)
        require(matches, f"{key}: {field} differs from the {label}")


def check_context(key, where, record, label):
    _, _, steps, length = where
    expected = record["context"]
    for index in range(max(length, len(expected))):
        step = steps[index] if index < length else None
        if step is not None and index < len(expected) and digest(canonical(step)) == CONTEXT_STEPS[expected[index]]:
            continue
        name = step.get("id") or step.get("name") or step.get("uses") or "run" if step is not None else "end"
        raise ValueError(f"{key}: context differs at position {index} ({name}) from the {label}")


def render_coordinate(path):
    result = ""
    for part in path:
        if isinstance(part, dict):
            result += f"[id={part['id']}]"
        elif isinstance(part, int) and not isinstance(part, bool):
            result += f"[{part}]"
        else:
            result += ("." if result else "") + str(part)
    return result


def check_expressions(workflows, action):
    for name, doc in (*workflows.items(), (str(WORKER_NOTICE_ACTION), action)):
        for path, text in walk_strings(doc):
            coordinate = render_coordinate(path)
            for expression in expressions(path, text):
                detail = f"{name}:{coordinate}"
                require(not CONTEXT_INDEX.search(expression), f"{detail}: index syntax")
                for ref in CONTEXT_REFERENCE.finditer(expression):
                    require(PLAIN_REFERENCE.fullmatch(ref[0]), f"{detail}: malformed reference {ref[0]}")
                if WHOLE_OBJECT.search(expression):
                    expected = WHOLE_OBJECT_SITES.get((name, coordinate))
                    require(expected is not None, f"{detail}: whole-object read is not an approved site")
                    require(condition_text(text) == expected, f"{detail}: differs from its approved expression")
    for key, (_, _, steps, index) in step_locations(workflows):
        if key in PRODUCER_RECORDS:
            observed = {field: steps[index].get(field) for field in ("if", "env", "run", "with")}
            require("matrix." not in canonical(observed), f"{key}: matrix reference in a producer step")
    for name, workflow in workflows.items():
        for job_id, job in workflow.get("jobs", {}).items():
            if (job.get("strategy") or {}).get("matrix") is not None:
                for output in sorted(job.get("outputs") or {}):
                    raise ValueError(f"{name}:{job_id}: matrix job declares job output {output}")


def output_binding(filename, job_id, output):
    if filename == PLAN_WORKFLOW:
        if job_id == "ref" and output == "main":
            return "steps.ref.outputs.main"
        if job_id == "render" and output == "count":
            return "steps.list.outputs.count"
        if job_id == "plan_releases" and output in {"plan", *(family + "_notes" for family in PUBLISHERS)}:
            return f"steps.plan.outputs.{output}"
        if job_id == "reserve_releases" and output in PLAN_OUTPUTS:
            return f"steps.reserve.outputs.{output}"
    return JOB_OUTPUTS.get((filename, job_id), {}).get(output)


def check_reusable_bindings(workflows):
    caller = workflows[RELEASE_WORKFLOW]["jobs"]
    for (job_id, filename), expected in CALLER_INPUTS.items():
        detail = f"{RELEASE_WORKFLOW}:{job_id}"
        job = caller.get(job_id, {})
        require(job.get("uses") == "./.github/workflows/" + filename, f"{detail}: wrong reusable workflow")
        actual = {name: binding_text(value) for name, value in (job.get("with") or {}).items()}
        require(actual == expected, f"{detail}: disconnected reusable workflow inputs")
        definitions = workflow_call(workflows[filename]).get("inputs", {})
        actual_types = {name: tuple(value.get(field) for field in ("type", "required", "default"))
                        for name, value in definitions.items()}
        require(actual_types == REUSABLE_INPUT_TYPES[filename], f"{filename}:workflow_call: changed input definitions")
    require(caller.get("plan_and_reserve", {}).get("uses") == "./.github/workflows/" + PLAN_WORKFLOW,
            f"{RELEASE_WORKFLOW}:plan_and_reserve: wrong reusable workflow")
    exported = workflow_call(workflows[PLAN_WORKFLOW]).get("outputs", {})
    for output in sorted(PLAN_OUTPUTS):
        value = binding_text(exported.get(output, {}).get("value"))
        require(value == f"jobs.reserve_releases.outputs.{output}",
                f"{PLAN_WORKFLOW}:workflow_call: disconnected reusable output {output}")


def check_forwarding(workflows):
    check_reusable_bindings(workflows)
    release = workflows[RELEASE_WORKFLOW]["jobs"]
    for filename, workflow in workflows.items():
        for job_id, job in workflow["jobs"].items():
            detail = f"{filename}:{job_id}"
            for path, text in walk_strings(job):
                for expression in expressions(path, text):
                    for scope, producer, output in JOB_READ.findall(expression):
                        origin, consumer = filename, job
                        if scope != "needs":
                            callers = [source for source in release.values()
                                       if source.get("uses") == "./.github/workflows/" + filename
                                       and binding_text(source.get("with", {}).get("builds")) == "toJSON(needs)"]
                            require(len(callers) == 1, f"{detail}: disconnected inputs.builds caller")
                            origin, consumer = RELEASE_WORKFLOW, callers[0]
                        dependencies = consumer.get("needs") or []
                        if isinstance(dependencies, str):
                            dependencies = [dependencies]
                        require(producer in dependencies, f"{detail}: disconnected {scope} dependency {producer}")
                        if not output:
                            continue
                        if (origin, producer) == (RELEASE_WORKFLOW, "plan_and_reserve"):
                            exported = workflow_call(workflows[PLAN_WORKFLOW]).get("outputs", {})
                            expression = binding_text(exported.get(output, {}).get("value"))
                            require(output in PLAN_OUTPUTS and expression == f"jobs.reserve_releases.outputs.{output}",
                                    f"{PLAN_WORKFLOW}:workflow_call: disconnected reusable output {output}")
                            origin, producer = PLAN_WORKFLOW, expression.split(".")[1]
                        writer = workflows[origin]["jobs"].get(producer, {})
                        expected = output_binding(origin, producer, output)
                        actual = binding_text(writer.get("outputs", {}).get(output))
                        require(expected is not None and actual == expected,
                                f"{origin}:{producer}: disconnected job output {output}")


def check_contract(workflows, action, visited):
    reads = check_census(workflows, action)
    locations = dict(step_locations(workflows, action))
    populations = ((PRODUCER_RECORDS, "producer record"), (PUBLICATION_BOUNDARIES, "publication boundary record"))
    for records, label in populations:
        if records is PUBLICATION_BOUNDARIES:
            # A changed predecessor can move an anonymous boundary after a named producer.
            check_boundary_census(workflows, visited)
        for key, record in records.items():
            require(key in locations, f"{key}: missing {label} step")
            check_own(key, locations[key], record, label)
            if records is PRODUCER_RECORDS:
                for output in sorted(reads[key] - set(record["allowed_outputs"])):
                    raise ValueError(f"{key}: consumed output {output} is not in allowed_outputs")
        for key, record in records.items():
            check_context(key, locations[key], record, label)
    check_forwarding(workflows)
    check_expressions(workflows, action)


def check_checkout(root):
    workflow_directory = root / WORKFLOW_DIRECTORY
    inventory = publication_inventory(json.loads((root / ".github/release-version-args.json").read_text()))
    names = (PLAN_WORKFLOW, RELEASE_WORKFLOW, *PUBLISHER_WORKFLOWS)
    documents = load_workflows(*(workflow_directory / name for name in names))
    plan, release, *publishers = documents
    visited = []
    check_artifacts(plan, inventory, release, publishers, visited=visited)
    check_pinned_files(root)
    action, = load_workflows(root / WORKER_NOTICE_ACTION)
    check_schedule(release)
    check_contract(dict(zip(names, documents, strict=True)), action, visited)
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
    if sys.argv[1:] == ["--print-inputs"]:
        print("\n".join(guard_inputs()))
        sys.exit(0)
    try:
        check_checkout(Path(sys.argv[1]))
    except subprocess.CalledProcessError as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: release probe failed: {error.stderr or error}")
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: {error}")
