#!/usr/bin/env python3
"""Run the wait-in-place workflow inventory and the workflows' real download steps.

Usage: python3 wait-in-place-workflow.test.py <repository> [job_id ...]
No ids selects all seven jobs, the producer map and S45. Targeted ids never read
that map. --self-test [guard-script] exercises the driver without production waits;
an optional guard source is copied only into the self-test's scratch tree.
Only the Actions download action is modelled: its results-service protocol is not
REST. Script downloads, packaging, placement and suite arguments use real steps.
"""
import ast
import copy
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import urllib.parse
import zipfile

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import yaml
from ci_router_outputs import Evaluator, Refused, interpolate, text_of, truthy
from workflow_paths import UniqueKeyLoader

SCRIPTS = ".github/scripts"
BROWSER = ".github/workflows/dispatch-browser.yaml"
CI = ".github/workflows/ci.yaml"
FALLBACKS = ("tool-fallback", "tool-fallback-arm")
BASE_BUDGET = {"shard": 59, "alone": 37, "multiprocess": 22, "embedder": 19,
               "visual": 15, "tool-fallback": 22, "tool-fallback-arm": 45}
JOBS = tuple(BASE_BUDGET)
PRODUCERS = {job: (("ci-images",) if job in FALLBACKS else
                   ("binaries", "dashboard") if job in ("shard", "alone") else ("dashboard",))
             for job in JOBS}
BINDINGS = {
    "WAIT_MERGE_GROUP_WORK": "${{ inputs.merge-group-base != '' && 'true' || '' }}",
    "BASE_SHA": "${{ github.event.merge_group.base_sha || inputs.merge-group-base }}",
    "HEAD_SHA": "${{ github.event.merge_group.head_sha || github.sha }}",
    "HEAD_REF": "${{ github.event.merge_group.head_ref || github.ref }}",
}
FETCH = f"{SCRIPTS}/dispatch-browser-fetch-artifact.sh"
REPORT = "./.github/actions/ci-ok-report"
NEW_ID, OLD_ID = 14882677836, 14883160012
STATUS = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(", re.I)


class Failure(AssertionError):
    pass


def require(value, message):
    if not value:
        raise Failure(message)


class WorkflowEvaluator(Evaluator):
    """Reuse the router's grammar, operators and functions with step/status contexts."""
    def __init__(self, context, success=True, cancelled=False):
        super().__init__(context)
        self.success = success
        self.cancelled = cancelled

    def primary(self):
        if self.at >= len(self.items):
            raise Refused("expression ended before an operand")
        kind, value = self.items[self.at]
        if kind == "name" and value.lower() not in ("true", "false", "null"):
            self.take()
            return self.call(value) if self.peek() == "(" else self.lookup(value)
        return super().primary()

    def call(self, function):
        name = function.lower()
        if name in ("always", "success", "failure", "cancelled"):
            self.take("(")
            self.take(")")
            return {"always": True, "success": self.success,
                    "failure": not self.success and not self.cancelled,
                    "cancelled": self.cancelled}[name]
        return super().call(function)

    def lookup(self, path):
        value = self.context
        for part in path.split("."):
            require(isinstance(value, dict) or value in ("", None),
                    f"expression context {path} crosses a non-mapping")
            key = next((key for key in value if str(key).lower() == part.lower()), None) if isinstance(value, dict) else None
            if key is None:
                return ""  # GitHub reads a missing context property as the empty string.
            value = value[key]
        return value


def expression(value):
    text = str(value).strip()
    return text[3:-2].strip() if text.startswith("${{") and text.endswith("}}") else text


def condition(step, context, success=True, cancelled=False):
    text = expression(step.get("if", True))
    if isinstance(step.get("if", True), bool):
        return bool(step.get("if", True)) and success
    # GitHub prepends success() unless the condition contains a status function.
    if not STATUS.search(text) and not success:
        return False
    return truthy(WorkflowEvaluator(context, success, cancelled).evaluate(text))


def rendered(value, context):
    return text_of(interpolate(value, WorkflowEvaluator(context)))


def read_yaml(root, path):
    try:
        doc = yaml.load((root / path).read_text(), Loader=UniqueKeyLoader)
    except (OSError, yaml.YAMLError) as error:
        raise Failure(f"{path} cannot be read: {error}") from None
    require(isinstance(doc, dict), f"{path} must hold a YAML mapping")
    return doc


def workflow_path(job):
    return f".github/workflows/ci-job-{job}.yaml" if job in FALLBACKS else BROWSER


def steps_of(doc, job):
    steps = doc.get("jobs", {}).get(job, {}).get("steps", [])
    require(isinstance(steps, list), f"{job} has no step list")
    return steps


def one(steps, predicate, message):
    matches = [step for step in steps if predicate(step)]
    require(len(matches) == 1, f"{message}: expected one step, found {len(matches)}")
    return matches[0]


def wait_of(doc, job):
    return one(steps_of(doc, job), lambda s: s.get("id") == "wait", f"{job} wait (id: wait)")


def context():
    return {"inputs": {"job": "dispatch-browser", "lane": "full", "ci-ok-changes": "{}",
                       "merge-group-base": ""},
            "github": {"event_name": "pull_request", "event": {}, "sha": "dispatch-head",
                       "ref": "refs/heads/gh-readonly-queue/main/pr-1-head", "token": "test-token",
                       "run_attempt": "1"},
            "matrix": {"shard": 1, "project": "chromium-alone"}, "strategy": {"job-total": 6},
            "job": {"status": "success", "check_run_id": "123"}, "steps": {},
            "needs": {"binaries": {"outputs": {"connections": "7"}},
                      "changes": {"result": "failure", "outputs": {"tool_fallback": "true",
                                   "requested_jobs": "", "merge_group_base": "base-B", "ref_is_main": "false"}}}}


def listed_needs(job):
    value = job.get("needs", [])
    return [value] if isinstance(value, str) else value


def binding_problems(doc, ci, job):
    problems = []
    inputs = doc.get("on", doc.get(True, {})).get("workflow_call", {}).get("inputs", {})
    declaration = inputs.get("merge-group-base", {})
    if declaration.get("type") != "string" or declaration.get("default") != "" or declaration.get("required"):
        problems.append("merge-group-base must be an optional string input defaulting to empty")
    if {name for name in inputs if name.startswith("merge-group-")} != {"merge-group-base"}:
        problems.append("called workflow must expose only the single merge-group-base input")
    try:
        env = wait_of(doc, job).get("env", {})
        for name, value in BINDINGS.items():
            if env.get(name) != value:
                problems.append(f"{name} must bind {value}")
    except Failure as error:
        problems.append(str(error))
    callers = ("dispatch-browser", *FALLBACKS)
    router_jobs = ci.get("jobs", {})
    declared = "merge_group_base" in router_jobs.get("changes", {}).get("outputs", {})
    passed = any("merge-group-base" in router_jobs.get(caller, {}).get("with", {}) for caller in callers)
    if declared or passed:
        if not declared:
            problems.append("changes must declare merge_group_base before any caller passes merge-group-base")
        for caller in callers:
            if router_jobs.get(caller, {}).get("with", {}).get("merge-group-base") != "${{ needs.changes.outputs.merge_group_base }}":
                problems.append(f"{caller} must pass merge-group-base from needs.changes.outputs.merge_group_base")
    return problems


def inventory(root, docs, ci, job):
    doc = docs[workflow_path(job)]
    record = doc.get("jobs", {}).get(job, {})
    steps = steps_of(doc, job)
    problems = []

    def check(value, message):
        if not value:
            problems.append(message)

    check(not set(listed_needs(record)).intersection(("binaries", "dashboard", "ci-images")),
          "retained producer needs prevents starting beside the producer")
    limit = 50 if job in FALLBACKS else max(docs[BROWSER]["jobs"][p]["timeout-minutes"] for p in PRODUCERS[job]) + 25
    check(record.get("timeout-minutes") == BASE_BUDGET[job] + limit,
          f"job budget must grow once from {BASE_BUDGET[job]} by live producer wait {limit}")
    if "JOB_TIMEOUT_MINUTES" in record.get("env", {}):
        check(record["env"]["JOB_TIMEOUT_MINUTES"] == BASE_BUDGET[job] + limit,
              "JOB_TIMEOUT_MINUTES must equal the grown job budget")
    problems.extend(binding_problems(doc, ci, job))
    if job in FALLBACKS:
        caller = ci.get("jobs", {}).get(job, {})
        check(listed_needs(caller) == ["changes"], "fallback caller needs must contain changes alone, never ci-images")
        text = expression(caller.get("if", "false"))
        check("!cancelled()" in text, "fallback caller must retain !cancelled()")
        sibling = FALLBACKS[1] if job == FALLBACKS[0] else FALLBACKS[0]
        check(not re.search(r'[\'"]' + re.escape(sibling) + r'[\'"]', text), "fallback request condition names its sibling")
        check(condition(caller, context(), success=False), "scheduled changes failure must still start selected fallback")
        negative = dict(caller, **{"if": re.sub(r"!\s*cancelled\(\)\s*&&\s*", "", text)})
        check(not condition(negative, context(), success=False), "negative without !cancelled() must fail implicit success()")
        scheduled = context()
        scheduled["github"]["event_name"] = "schedule"
        check(condition(caller, scheduled, success=False), "schedule with changes failure and tool_fallback=true must run")
        scheduled["needs"]["changes"]["outputs"]["tool_fallback"] = "false"
        check(not condition(caller, scheduled, success=False), "unselected fallback must remain skipped")
        scheduled["needs"]["changes"]["outputs"]["tool_fallback"] = "true"
        scheduled["github"].update(event_name="merge_group", run_attempt="2")
        check(not condition(caller, scheduled), "fallback must retain first-attempt merge-group condition")
        if "requested_jobs" in text:
            for requested, expected in ((job, True), (sibling, False)):
                scheduled["github"].update(event_name="workflow_dispatch", run_attempt="1")
                scheduled["needs"]["changes"]["outputs"]["requested_jobs"] = json.dumps([requested])
                check(condition(caller, scheduled) == expected, "fallback must preserve its own requested_jobs selector")
        result = subprocess.run([str(root / SCRIPTS / "ci-ok-classes.sh"), str(root / CI)],
                                capture_output=True, text=True, timeout=20)
        check(result.returncode == 0, f"ci-ok-classes.sh failed: {result.stderr.strip()}")
        if result.returncode == 0:
            check(json.loads(result.stdout).get("selected_by", {}).get(job) == "tool_fallback",
                  "ci-ok selected_by must retain fallback under tool_fallback")
    reporters = [step for step in steps if step.get("uses") == REPORT]
    check(len(reporters) == 1 and steps[-1] is reporters[0], "each waiting job must retain exactly one final ci-ok-report")
    waits = [step for step in steps if step.get("id") == "wait"]
    check(len(waits) == 1, "exactly one wait step (id: wait) must run wait-in-place.sh")
    check(sum("wait-in-place.sh" in str(step.get("run", "")) for step in steps) == 1,
          "exactly one step must invoke wait-in-place.sh")
    if len(waits) != 1:
        return problems
    wait = waits[0]
    position = steps.index(wait)
    expected_name = "Wait in place for " + " and ".join(PRODUCERS[job])
    check(wait.get("name") == expected_name, f"wait must have literal name {expected_name!r}")
    check(sum(step.get("name") == wait.get("name") for step in steps) == 1, "wait display name must be unique")
    check("${{" not in str(wait.get("name", "")), "wait display name must not be an expression")
    check(wait.get("timeout-minutes") == limit and wait.get("env", {}).get("STEP_TIMEOUT_MINUTES") == limit,
          f"wait step limit and STEP_TIMEOUT_MINUTES must both be {limit}")
    check(not wait.get("continue-on-error"), "failed wait must fail the job")
    check(wait.get("env", {}).get("GH_TOKEN") == "${{ github.token }}", "wait must receive github.token")
    check(wait.get("env", {}).get("WAIT_CHECK_RUN_ID") == "${{ job.check_run_id }}", "wait must receive its check run id")
    command = shlex.split(rendered(wait.get("run", ""), context()).replace("\\\n", " "))
    check(any(token.endswith("/wait-in-place.sh") for token in command), "wait must invoke the real wait script")
    tools = command[command.index("--tools") + 1] if "--tools" in command else "gh"
    check(tools == ("gh yq" if job in ("shard", "alone") else "gh"), "S35 wait --tools must match runner tools")
    if job in FALLBACKS:
        check(wait.get("env", {}).get("WAIT_IN_PLACE_PRODUCERS") == "ci-images", "fallback must bind WAIT_IN_PLACE_PRODUCERS: ci-images")
        check("--step" in command and command[command.index("--step") + 1] == "Fill the copy of every tool asset the package does not hold",
              "fallback must wait for the tool-fill step, not producer completion")
        check(all("actions/checkout@" in str(step.get("uses", "")) for step in steps[:position]),
              "fallback must wait immediately after its independent checkouts")
        check(position == (2 if job == "tool-fallback" else 1), "fallback wait must follow every checkout and precede mirror reads/watch")
    else:
        check("WAIT_IN_PLACE_PRODUCERS" not in wait.get("env", {}), "internal browser waits must not set WAIT_IN_PLACE_PRODUCERS")
        check("--caller" in command and command[command.index("--caller") + 1] == "dispatch-browser", "browser wait must bind inputs.job as caller")
        for producer in PRODUCERS[job]:
            check(any(command[i:i + 2] == ["--producer", producer] for i in range(len(command) - 1)), f"wait omits producer job id {producer}")
            check(any(command[i:i + 2] == ["--artifact", f"dispatch-browser-{producer}"] for i in range(len(command) - 1)), f"wait omits {producer} artifact name")
        for at, step in enumerate(steps):
            run = str(step.get("run", ""))
            uses = str(step.get("uses", ""))
            independent = ("setup-" in uses or "cache/restore@" in uses or "checkout@" in uses or
                           any(term in run for term in ("bun install", "bun run build:", "go build", "go run", "docker pull", "playwright install", "dispatch-browser-postgres.sh")) or
                           step.get("id") == "file-store" or "Start an S3-compatible" in str(step.get("name", "")))
            if independent:
                check(at < position, f"independent setup {step.get('name', run or uses)!r} must precede wait")
            if "download-artifact@" in uses or FETCH in run:
                check(at > position, "dependent artifact read must follow wait")
        if job in ("shard", "alone"):
            volumes = record.get("container", {}).get("volumes", [])
            check(all(v in volumes for v in ("/usr/bin/gh:/usr/local/bin/gh:ro", "/usr/bin/yq:/usr/local/bin/yq:ro")), "container must preserve gh and yq read-only mounts")
    failed = context()
    failed["steps"] = {str(step["id"]): {"outcome": "success", "outputs": {"cut": "true"}} for step in steps if "id" in step}
    failed["steps"]["wait"] = {"outcome": "failure", "outputs": {}}
    for step in steps[position + 1:]:
        if step.get("uses") == REPORT:
            check(step is steps[-1], "ci-ok-report must remain the final step")
            check(condition(step, failed, success=False), "ci-ok-report must run after a failed wait")
            if "upstream" in read_yaml(root, ".github/actions/ci-ok-report/action.yml").get("inputs", {}):
                check(step.get("with", {}).get("upstream") == "${{ steps.wait.outputs.upstream }}", "ci-ok-report must bind wait upstream")
            continue
        text = expression(step.get("if", ""))
        if STATUS.search(text):
            check("steps.wait.outcome == 'success'" in text, f"S30 {step.get('name', step.get('uses', 'step'))} lacks wait-success guard")
        check(not condition(step, failed, success=False), f"S30 post-wait step {step.get('name', step.get('uses', 'step'))} runs after wait failure")
    return problems


def download_steps(doc, job, producer):
    steps = steps_of(doc, job)
    action = one(steps, lambda s: s.get("id") == producer, f"{job} {producer} action first read")
    script = one(steps, lambda s: s.get("id") == f"fetch-{producer}", f"{job} {producer} script first read")
    reads = [s for s in steps if FETCH in str(s.get("run", "")) and
             (f"/{producer}" in str(s.get("run")) or f"-{producer}" in str(s.get("run")) or f" / {producer}" in str(s.get("run")))]
    skipped = one(reads, lambda s: f"{producer}_artifact_id == ''" in str(s.get("if", "")), f"{producer} skipped-producer read")
    second = one(reads, lambda s: s is not script and s is not skipped, f"{producer} second read")
    place = one(steps, lambda s: s.get("name") == f"Place the {producer} of the attempt that completed", f"{producer} placement")
    guards = [s for s in steps if "first-try-cut.sh" in str(s.get("run", "")) and
              f"Download the {producer}" in str(s.get("run"))]
    return script, action, skipped, second, place, guards


def download_inventory(doc, job, guarded):
    for producer in PRODUCERS[job]:
        script, action, skipped, second, place, guards = download_steps(doc, job, producer)
        for step, name in ((script, f"Download the {producer} by its id, first read"),
                           (action, f"Download the {producer}, first read")):
            require(step.get("name") == name, f"{producer} first read must retain unique literal display name {name}")
            require(sum(s.get("name") == name for s in steps_of(doc, job)) == 1, f"{producer} first read name is duplicated")
            require(step.get("continue-on-error") is True and step.get("timeout-minutes") == 2,
                    f"{producer} first read must continue on error under two-minute limit")
            mode = "script" if step is script else "action"
            require(f"{producer}_first_read == '{mode}'" in str(step.get("if", "")), f"{producer} first-read gate must test wait output, not another read outcome")
        require("download-artifact@" in action.get("uses", ""), f"{producer} action first read must use download-artifact")
        require(action.get("with", {}).get("artifact-ids") == "${{ steps.wait.outputs." + producer + "_artifact_id }}" and "name" not in action.get("with", {}), f"{producer} action must download selected artifact-ids, never by name")
        for step in (script, second):
            run = step.get("run", "")
            require('--id "${{ steps.wait.outputs.' + producer + '_artifact_id }}"' in run or "--id '${{ steps.wait.outputs." + producer + "_artifact_id }}'" in run,
                    f"{producer} script read must pass selected --id")
            require("--producer" in run and "inputs.job" in run and f" / {producer}" in run,
                    f"{producer} script read must name its caller-qualified producer")
        require(not skipped.get("continue-on-error"), f"{producer} skipped producer must fail the leg")
        require(second.get("timeout-minutes") == 2 and not second.get("continue-on-error"),
                f"{producer} second read must fail the leg within two minutes")
        require(f"{producer}_artifact_id != ''" in str(second.get("if", "")), f"{producer} second read must exclude an empty artifact id")
        if guarded:
            require(len(guards) == 2, f"{producer} requires separate action and script timeout guards")
            for first in (script, action):
                guard = one(guards, lambda s: first["name"] in s.get("run", ""), f"{producer} guard for {first['id']}")
                require("id" in guard and f"steps.{first['id']}.outcome == 'failure'" in str(guard.get("if", "")), f"{producer} guard must test its first read failure")
                require(steps_of(doc, job).index(first) < steps_of(doc, job).index(guard) < steps_of(doc, job).index(second), f"{producer} timeout guard must run between first and second read")
                require(f"steps.{guard['id']}.outputs.cut == 'true'" in str(second.get("if", "")), f"{producer} second read must test both cut outputs")
            require(not any(f"steps.{first['id']}.outcome" in str(second.get("if", "")) for first in (script, action)),
                    f"{producer} guarded second read must not test first-read outcomes")
        else:
            for first in (script, action):
                require(f"steps.{first['id']}.outcome != 'success'" in str(second.get("if", "")), f"{producer} second read must require both first reads unsuccessful")
        for mode, first in (("script", script), ("action", action)):
            ctx = context()
            ctx["steps"] = {"wait": {"outcome": "success", "outputs": {f"{producer}_artifact_id": str(NEW_ID), f"{producer}_first_read": mode}},
                            script["id"]: {"outcome": "success" if mode == "script" else "skipped"},
                            action["id"]: {"outcome": "success" if mode == "action" else "skipped"}}
            require(condition(first, ctx), f"{producer} {mode} first read must run")
            require(not condition(action if mode == "script" else script, ctx), f"{producer} first reads must be exclusive")
            require(not condition(second, ctx), f"{producer} successful first read must skip second")
            text = rendered(place.get("env", {}).get("FIRST", ""), ctx) if producer == "binaries" else rendered(place.get("run", ""), ctx)
            require(text == "success" if producer == "binaries" else "dashboard-1" in text,
                    f"{producer} placement must select directory -1 after either first read succeeds")
        for wait_outcome, artifact_id, expected_skipped in (("failure", str(NEW_ID), False), ("success", "", True)):
            ctx = context()
            ctx["steps"] = {"wait": {"outcome": wait_outcome, "outputs": {
                f"{producer}_artifact_id": artifact_id, f"{producer}_first_read": ""}},
                script["id"]: {"outcome": "skipped"}, action["id"]: {"outcome": "skipped"}}
            require(condition(skipped, ctx) == expected_skipped, f"{producer} skipped-producer gate must test wait success and empty id")
            require(not condition(script, ctx) and not condition(action, ctx) and not condition(second, ctx),
                    f"{producer} empty id or failed wait must prohibit every other read")
        for first in (script, action):
            ctx = context()
            ctx["steps"] = {"wait": {"outcome": "success", "outputs": {f"{producer}_artifact_id": str(NEW_ID)}},
                            script["id"]: {"outcome": "failure"}, action["id"]: {"outcome": "skipped"}}
            if guarded:
                for guard in guards:
                    ctx["steps"][guard["id"]] = {"outputs": {"cut": "false"}}
                require(not condition(second, ctx), f"{producer} first-read failure alone must not bypass timeout guards")
                guard = one(guards, lambda s: first["name"] in s["run"], "first-read guard")
                ctx["steps"][guard["id"]]["outputs"]["cut"] = "true"
            require(condition(second, ctx), f"{producer} either failed/cut first read must enable its second read")


def copy_downloads(doc, job, guarded):
    """Build a future *test copy* from existing download/placement steps, never save it."""
    copied = copy.deepcopy(doc)
    steps = steps_of(copied, job)
    for producer in PRODUCERS[job]:
        action = one(steps, lambda s: s.get("id") == producer, "fixture action")
        place = one(steps, lambda s: s.get("name") == f"Place the {producer} of the attempt that completed", "fixture placement")
        old_second = one(steps, lambda s: FETCH in str(s.get("run", "")) and f"-{producer}-2" in str(s["run"]), "fixture second read")
        steps[:] = [step for step in steps if step.get("id") != f"fetch-{producer}" and
                    not (f"{producer}_artifact_id == ''" in str(step.get("if", ""))) and
                    not ("first-try-cut.sh" in str(step.get("run", "")) and f"Download the {producer}" in str(step["run"]))]
        directory = action["with"]["path"]
        id_expression = "${{ steps.wait.outputs." + producer + "_artifact_id }}"
        wait_success = "steps.wait.outcome == 'success'"
        script = {"id": f"fetch-{producer}", "name": f"Download the {producer} by its id, first read",
                  "continue-on-error": True, "timeout-minutes": 2,
                  "if": f"{wait_success} && steps.wait.outputs.{producer}_first_read == 'script'",
                  "env": {"GH_TOKEN": "${{ github.token }}"},
                  "run": f'{FETCH} --id "{id_expression}" --producer "${{{{ inputs.job }}}} / {producer}" {directory} "${{{{ inputs.job }}}}-{producer}"'}
        skipped = {"name": f"Refuse skipped {producer}", "if": f"{wait_success} && steps.wait.outputs.{producer}_artifact_id == ''",
                   "run": script["run"].replace(f'--id "{id_expression}"', "--id ''")}
        action["name"] = f"Download the {producer}, first read"
        action["if"] = f"{wait_success} && steps.wait.outputs.{producer}_first_read == 'action'"
        action["with"].pop("name", None)
        action["with"]["artifact-ids"] = id_expression
        old_second["run"] = script["run"].replace(directory, directory[:-1] + "2")
        old_second["if"] = (f"{wait_success} && steps.wait.outputs.{producer}_artifact_id != '' && "
                            f"steps.fetch-{producer}.outcome != 'success' && steps.{producer}.outcome != 'success'")
        at = steps.index(action)
        steps[at:at] = [skipped, script]
        if guarded:
            guards = [{"id": f"{first['id']}-cut", "name": f"Read {first['id']} timeout",
                       "if": f"{wait_success} && steps.{first['id']}.outcome == 'failure'",
                       "run": f".github/scripts/first-try-cut.sh {shlex.quote(first['name'])} 2"} for first in (script, action)]
            at = steps.index(old_second)
            steps[at:at] = guards
            old_second["if"] = (f"{wait_success} && steps.wait.outputs.{producer}_artifact_id != '' && "
                                f"(steps.{guards[0]['id']}.outputs.cut == 'true' || steps.{guards[1]['id']}.outputs.cut == 'true')")
        either = f"(steps.fetch-{producer}.outcome == 'success' || steps.{producer}.outcome == 'success')"
        if producer == "binaries":
            place.setdefault("env", {})["FIRST"] = "${{ " + either + " && 'success' || 'failure' }}"
        else:
            place["run"] = re.sub(r"(from=packages/dispatch/out/dispatch-e2e-dashboard-)\$\{\{.*?\}\}",
                                 lambda match: match[1] + "${{ " + either + " && '1' || '2' }}", place["run"])
    return copied


def download_mutations(doc, job):
    for guarded in (False, True):
        fixture = copy_downloads(doc, job, guarded)
        download_inventory(fixture, job, guarded)
        for change in ("first-read gate", "empty-id gate", "placement", "outcome instead of cut", "missing script guard"):
            if not guarded and change in ("outcome instead of cut", "missing script guard"):
                continue
            copied = copy.deepcopy(fixture)
            script, action, skipped, second, place, guards = download_steps(copied, job, PRODUCERS[job][0])
            if change == "first-read gate":
                script["if"] = "steps.wait.outcome == 'success'"
            elif change == "empty-id gate":
                second["if"] = second["if"].replace(f"steps.wait.outputs.{PRODUCERS[job][0]}_artifact_id != '' && ", "")
            elif change == "placement":
                if PRODUCERS[job][0] == "binaries":
                    place["env"]["FIRST"] = "${{ steps.binaries.outcome }}"
                else:
                    place["run"] = place["run"].replace("(steps.fetch-dashboard.outcome == 'success' || steps.dashboard.outcome == 'success')", "steps.dashboard.outcome == 'success'")
            elif change == "outcome instead of cut":
                second["if"] += " || steps.fetch-" + PRODUCERS[job][0] + ".outcome == 'failure'"
            else:
                steps_of(copied, job).remove(guards[0])
            refused(lambda: download_inventory(copied, job, guarded), f"{job} {change} in guarded={guarded} copy")


class ArtifactServer:
    """Serve two independently hashed zips with distinct old/new bytes on a held port."""
    def __init__(self, producer, mode="normal"):
        self.producer, self.mode = producer, mode
        self.requests = []
        self.stop = threading.Event()
        self.blobs = {}
        for id_, tag, connections in ((OLD_ID, "old", "7"), (NEW_ID, "new", "11")):
            data = io.BytesIO()
            with zipfile.ZipFile(data, "w", zipfile.ZIP_DEFLATED) as archive:
                files = ({"dispatch": f"{tag}-dispatch\n", "broker": f"{tag}-broker\n", "connections.txt": connections + "\n"}
                         if producer == "binaries" else {"index.html": f"{tag}-dashboard\n", "assets/app.js": f"{tag}-js\n"})
                for path, value in files.items():
                    archive.writestr(path, value)
            self.blobs[id_] = data.getvalue()
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_GET(self):
                owner.requests.append(self.path)
                path = urllib.parse.urlsplit(self.path).path
                records = owner.records()
                if path.endswith("/artifacts"):
                    return self.answer(200, json.dumps({"total_count": len(records), "artifacts": records}).encode())
                match = re.search(r"/artifacts/(\d+)(/zip)?$", path)
                if not match:
                    return self.answer(404, b"unexpected route")
                id_ = int(match[1])
                record = next((a for a in records if a["id"] == id_), None)
                if record is None:
                    return self.answer(404, b"unknown artifact")
                if not match[2]:
                    return self.answer(200, json.dumps(record).encode())
                if owner.mode == "refuse":
                    return self.answer(410, b"permanent refusal")
                if owner.mode == "stall" and id_ == NEW_ID:
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(owner.blobs[id_])))
                    self.end_headers()
                    self.wfile.flush()
                    owner.stop.wait()
                    return
                self.answer(200, owner.blobs[id_])

            def answer(self, status, body):
                self.send_response(status)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                try:
                    self.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def records(self):
        return [{"id": id_, "name": f"dispatch-browser-{self.producer}", "expired": False,
                 "created_at": "2026-12-01T02:14:39Z" if id_ == NEW_ID else "2026-12-01T02:03:33Z",
                 "digest": "sha256:" + hashlib.sha256(blob).hexdigest(), "size_in_bytes": len(blob),
                 "workflow_run": {"id": 7}, "archive_download_url": f"{self.url}/repos/o/r/actions/artifacts/{id_}/zip"}
                for id_, blob in self.blobs.items()]

    def close(self):
        self.stop.set()
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()


class StepRunner:
    def __init__(self, root, work):
        self.work, self.ctx = work, context()
        self.temp = work / "runner-temp"
        self.temp.mkdir(parents=True)
        self.ctx["runner"] = {"temp": str(self.temp)}
        (work / "packages/dispatch/web").mkdir(parents=True)
        (work / "packages/envoy/out").mkdir(parents=True)
        (work / SCRIPTS).mkdir(parents=True)
        for name in ("dispatch-browser-fetch-artifact.sh", "dispatch-browser-place-binaries.sh", "first-try-cut.sh", "gh-read.sh"):
            source = root / SCRIPTS / name
            if source.exists():
                shutil.copy2(source, work / SCRIPTS / name)
        self.env = {**os.environ, "GITHUB_WORKSPACE": str(work), "RUNNER_TEMP": str(self.temp),
                    "TMPDIR": str(self.temp), "GH_TOKEN": "test-token", "GITHUB_REPOSITORY": "o/r",
                    "GITHUB_RUN_ID": "7", "GITHUB_SERVER_URL": "https://github.com",
                    "GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": self.ctx["github"]["ref"],
                    "DISPATCH_BROWSER_FETCH_SPEED_TIME": "30", "DISPATCH_BROWSER_FETCH_ATTEMPTS": "1"}
        self.guard_trace = self.temp / "runner-home/cached/test/_diag/Worker_20261204-163610-utc.log"
        self.guard_trace.parent.mkdir(parents=True)
        self.guard_trace.write_text(json.dumps("an unrelated runner issue") + "\n")
        proc = self.temp / "proc"
        proc.mkdir()
        self.env["FIRST_TRY_CUT_PROC"] = str(proc)
        self.env["FIRST_TRY_CUT_RUNNER_HOME"] = str(self.temp / "runner-home")
        self.logs = []

    def run(self, step, cap=None, action=None):
        success = self.ctx["job"]["status"] == "success"
        if not condition(step, self.ctx, success):
            if "id" in step:
                self.ctx["steps"][step["id"]] = {"outcome": "skipped", "conclusion": "skipped", "outputs": {}}
            return "skipped"
        outputs = self.temp / "output"
        outputs.write_text("")
        env = {**self.env, "GITHUB_OUTPUT": str(outputs)}
        env.update({name: rendered(value, self.ctx) for name, value in step.get("env", {}).items()})
        if action is not None:
            action(step, self.ctx)
            code, log = 0, "modelled Actions results-service extraction"
        else:
            require("run" in step, f"cannot execute non-run step {step.get('name', step.get('id'))}")
            command = ["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", rendered(step["run"], self.ctx)]
            if cap is not None:
                command = ["timeout", "--kill-after=1", str(cap), *command]
            cwd = self.work / rendered(step.get("working-directory", "."), self.ctx)
            result = subprocess.run(command, cwd=cwd, env=env, capture_output=True, text=True, timeout=20)
            code, log = result.returncode, result.stdout + result.stderr
        self.logs.append((step.get("id", step.get("name", "step")), code, log))
        written = dict(line.split("=", 1) for line in outputs.read_text().splitlines() if "=" in line)
        outcome = "success" if code == 0 else "failure"
        if "id" in step:
            self.ctx["steps"][step["id"]] = {"outcome": outcome, "conclusion": "success" if step.get("continue-on-error") else outcome, "outputs": written}
        if code and not step.get("continue-on-error"):
            self.ctx["job"]["status"] = "failure"
        return code


def downloads(root, doc, job, producer, mode="script", fault="normal"):
    script, action, skipped, second, place, guards = download_steps(doc, job, producer)
    stalled = fault.startswith("stall")
    server = ArtifactServer(producer, "stall" if stalled else fault)
    old_blob = server.blobs[OLD_ID]
    if mode == "action":
        del server.blobs[OLD_ID]
    try:
        with tempfile.TemporaryDirectory(prefix="wait-workflow-", dir=os.environ.get("TMPDIR")) as directory:
            runner = StepRunner(root, Path(directory))
            runner.env["GITHUB_API_URL"] = server.url
            runner.ctx["steps"]["wait"] = {"outcome": "success", "conclusion": "success", "outputs": {
                f"{producer}_artifact_id": "" if mode == "skipped" else str(NEW_ID),
                f"{producer}_first_read": "" if mode == "skipped" else mode}}
            if fault == "normal" and mode != "skipped":
                stale = action["with"]["path"][:-1] + "2"
                with zipfile.ZipFile(io.BytesIO(old_blob)) as archive:
                    archive.extractall(runner.work / stale)
            first_code = None
            second_start = None
            for step in steps_of(doc, job):
                if step is place:
                    if mode == "skipped" or fault == "refuse" or fault.startswith("stall-"):
                        break
                    require(runner.run(step) == 0, f"{producer} placement failed: {runner.logs[-1]}")
                    break
                if step not in (script, action, skipped, second, *guards):
                    continue
                if step is action:
                    def extract(selected, ctx):
                        inputs = {name: rendered(value, ctx) for name, value in selected.get("with", {}).items()}
                        require(inputs.get("artifact-ids") == str(NEW_ID) and "name" not in inputs,
                                "action must receive only the selected artifact id")
                        require(NEW_ID == max(server.blobs), "action cannot extract a lower id dropped by filterLatest")
                        with zipfile.ZipFile(io.BytesIO(server.blobs[NEW_ID])) as archive:
                            archive.extractall(runner.work / inputs["path"])
                    runner.run(step, action=extract)
                elif step is script:
                    first_code = runner.run(step, cap=1 if stalled else None)
                    if stalled and first_code == 124:
                        require(sum(path.endswith(f"/{NEW_ID}/zip") for path in server.requests) == 1,
                                "S4 cut must follow one real stalled zip request")
                        server.mode = "normal"
                        if fault != "stall-no-line":
                            name = script["name"] if fault != "stall-other-step" else "Another step"
                            limit = 1 if fault == "stall-other-limit" else script["timeout-minutes"]
                            runner.guard_trace.write_text(json.dumps(f"The action '{name}' has timed out after {limit} minutes.") + "\n")
                else:
                    if step is second:
                        second_start = len(server.requests)
                    runner.run(step)
            if mode == "skipped":
                require(not server.requests, "S4 skipped producer must make zero HTTP requests")
                failures = [row for row in runner.logs if row[1] != 0]
                require(len(failures) == 1 and "dispatch-browser / " + producer in failures[0][2], "S4 skipped producer must fail naming its producer")
                require(runner.ctx["steps"].get(script["id"], {}).get("outcome") == "skipped" and runner.ctx["steps"].get(action["id"], {}).get("outcome") == "skipped", "S4 skipped producer must skip both first reads")
                require(not any(row[0] == second.get("id", second.get("name", "step")) for row in runner.logs),
                        "S4 skipped producer must skip the second read")
                return
            if fault.startswith("stall-"):
                require(first_code == 124, "guard negative must first observe a real timeout")
                require(runner.ctx["job"]["status"] == "failure", "a missing/wrong timeout trace must fail the guard")
                require(sum(path.endswith(f"/{NEW_ID}/zip") for path in server.requests) == 1,
                        "a missing/wrong timeout trace must prohibit every second zip request")
                return
            if fault == "refuse":
                require(first_code not in (0, "skipped"), "S4 permanent refusal must fail script first read")
                require(any(row[1] not in (0, 124) for row in runner.logs), "S4 permanent refusal must fail the leg")
                if guards:
                    require(second_start is None or len(server.requests) == second_start, "permanent refusal guard must prevent second requests")
                else:
                    require(sum(path.endswith(f"/{NEW_ID}/zip") for path in server.requests) == 2, "pre-guard refusal must attempt exactly two reads of selected id")
                return
            if stalled:
                require(first_code == 124, f"S4 first read must be cut by outer step timeout, got {first_code}: {runner.logs}")
                require(sum(path.endswith(f"/{NEW_ID}/zip") for path in server.requests) == 2, "S4 cut must read same id once more")
            elif mode == "script":
                require(first_code == 0, f"S4 real script first read failed: {runner.logs}")
                require(second_start is not None and len(server.requests) == second_start, "successful script first read must skip second requests")
            else:
                require(not server.requests, "S43 action extraction must not be replaced by a passing REST second read")
            target = runner.work / ("packages/envoy/out/dispatch-e2e-broker" if producer == "binaries" else "packages/dispatch/web/dist")
            expected = "new-dispatch\n" if producer == "binaries" else "new-dashboard\n"
            require((target / ("dispatch" if producer == "binaries" else "index.html")).read_text() == expected,
                    f"S4 {producer} placement must hold selected attempt bytes, never older bytes")
            require(not any(f"/{OLD_ID}/zip" in path for path in server.requests), "S4 must never download old high-id artifact")
            if producer == "binaries":
                require(not (target / "connections.txt").exists(), "S43 placement must remove connections.txt before chmod")
                outputs = runner.ctx["steps"].get("place-binaries", {}).get("outputs", {})
                require(outputs.get("connections") == "11", "S43 place-binaries must output selected artifact's connections=11")
                require(any(f"placed connection limit 11 from artifact {NEW_ID}" in row[2] for row in runner.logs), "S43 placement must log selected connection limit and artifact id")
                chmod = one(steps_of(doc, job), lambda s: "chmod +x packages/envoy/out/dispatch-e2e-broker/" in str(s.get("run", "")), "binaries chmod")
                require(steps_of(doc, job).index(place) < steps_of(doc, job).index(chmod), "connections.txt must be removed by placement before chmod")
                require(runner.run(chmod) == 0, "real binaries chmod must succeed after removing connection metadata")
                suite = one(steps_of(doc, job), lambda s: f"dispatch-browser-{job}-suite.sh" in str(s.get("run", "")), f"{job} suite")
                suite_arguments(runner, suite, job)
    finally:
        server.close()


def suite_arguments(runner, suite, job):
    stub = runner.work / SCRIPTS / f"dispatch-browser-{job}-suite.sh"
    stub.write_text("#!/usr/bin/env python3\nimport json, os, sys\nfrom pathlib import Path\nPath(os.environ['SUITE_ARGS']).write_text(json.dumps(sys.argv[1:]))\n")
    stub.chmod(0o755)
    runner.env["SUITE_ARGS"] = str(runner.temp / "suite-args")
    require(runner.run(suite) == 0, f"S43 suite invocation failed: {runner.logs[-1]}")
    args = json.loads((runner.temp / "suite-args").read_text())
    require(args[2 if job == "shard" else 1] == "11", f"S43 {job} suite must receive selected connections=11, got {args}")


def replace_values(value, old, new):
    if isinstance(value, dict):
        return {key: replace_values(item, old, new) for key, item in value.items()}
    if isinstance(value, list):
        return [replace_values(item, old, new) for item in value]
    return value.replace(old, new) if isinstance(value, str) else value


def connection_mutations(root, doc, job):
    for replacement in ("7", "${{ needs.binaries.outputs.connections }}"):
        copied = replace_values(doc, "${{ steps.place-binaries.outputs.connections }}", replacement)
        require(copied != doc, "S43 suite must name the placement output before running negative copies")
        refused(lambda: downloads(root, copied, job, "binaries", "action"), "suite uses literal or producer job output")
    copied = copy.deepcopy(doc)
    place = download_steps(copied, job, "binaries")[4]
    place.setdefault("env", {})["FIRST"] = "failure"
    refused(lambda: downloads(root, copied, job, "binaries", "action"), "placement keeps attempt-one bytes")
    copied = replace_values(doc, "${{ steps.connections.outputs.connections }}", "7")
    require(copied != doc, "S43 packaging must read the connections step output before its literal negative")
    refused(lambda: packaging(root, copied), "packaging writes a literal")


def packaging(root, doc):
    steps = steps_of(doc, "binaries")
    step = one(steps, lambda s: s.get("name") == "Write the connection limit into the binaries artifact", "S43 packaging")
    upload = one(steps, lambda s: "upload-artifact@" in s.get("uses", ""), "binaries artifact upload")
    with tempfile.TemporaryDirectory(prefix="wait-package-", dir=os.environ.get("TMPDIR")) as directory:
        runner = StepRunner(root, Path(directory))
        destination = Path(rendered(upload.get("with", {}).get("path", ""), runner.ctx))
        require(destination.is_relative_to(runner.work), "packaging upload path must remain inside scratch tree")
        destination.mkdir(parents=True, exist_ok=True)
        for limit in ("7", "11"):
            runner.ctx["steps"]["connections"] = {"outputs": {"connections": limit}}
            require(runner.run(step) == 0, f"S43 real packaging step failed: {runner.logs[-1]}")
            require((destination / "connections.txt").read_text() == limit + "\n", "S43 packaging must write changing output value into upload path")
            require(f"packaged connection limit {limit}" in runner.logs[-1][2], "S43 packaging must log its connection limit")


def producer_inventory(root, doc):
    for producer in ("binaries", "dashboard"):
        upload = one(steps_of(doc, producer), lambda s: "upload-artifact@" in s.get("uses", ""), f"{producer} upload")
        require(upload.get("with", {}).get("overwrite") is True, f"{producer} upload must set overwrite: true")
    require("connections" not in doc["jobs"]["binaries"].get("outputs", {}), "binaries must remove job outputs.connections")
    syntax = ast.parse((root / SCRIPTS / "ci_job_reads.py").read_text())
    pinned = next(ast.literal_eval(node.value) for node in syntax.body if isinstance(node, ast.Assign) and
                  any(isinstance(t, ast.Name) and t.id == "BROWSER_CONNECTIONS_SCRIPT" for t in node.targets))
    reading = one(steps_of(doc, "binaries"), lambda s: s.get("id") == "connections", "pinned connection reading")
    require(reading.get("run", "").rstrip() == pinned.rstrip(), "BROWSER_CONNECTIONS_SCRIPT must remain unchanged")


def producer_map(doc, ci, docs):
    expected = {job: ["ci-images"] for job in FALLBACKS}
    require(doc == expected, f"producers file must hold exactly {expected}, got {doc}")
    observed = {}
    for caller, record in ci.get("jobs", {}).items():
        called = str(record.get("uses", "")).removeprefix("./")
        jobs = docs.get(called, {}).get("jobs", {}) if called else {caller: record}
        producers = {p for job in jobs.values() for step in job.get("steps", [])
                     for p in str(step.get("env", {}).get("WAIT_IN_PLACE_PRODUCERS", "")).split()}
        if producers:
            observed[caller] = sorted(producers)
    require(observed == expected, f"producers file mismatches workflow wait bindings: observed {observed}")


def sha_bindings(docs, ci, selected=JOBS):
    for job in selected:
        doc = docs[workflow_path(job)]
        errors = binding_problems(doc, ci, job)
        require(not errors, f"S45 {job}: {'; '.join(errors)}")
        for event, supplied, expected in (
                ("workflow_dispatch", "base-B", ("true", "base-B", "dispatch-head", "queue-ref")),
                ("workflow_dispatch", "", ("", "", "dispatch-head", "queue-ref")),
                ("merge_group", "", ("", "event-base", "event-head", "event-ref"))):
            ctx = context()
            ctx["github"].update(event_name=event, ref="queue-ref")
            ctx["needs"]["changes"]["outputs"]["merge_group_base"] = supplied
            caller = "dispatch-browser" if job not in FALLBACKS else job
            values = ci["jobs"][caller].get("with", {})
            if "merge-group-base" in values:
                supplied = rendered(values["merge-group-base"], ctx)
            ctx["inputs"]["merge-group-base"] = supplied
            if event == "merge_group":
                ctx["github"]["event"]["merge_group"] = {"base_sha": "event-base", "head_sha": "event-head", "head_ref": "event-ref"}
            env = wait_of(doc, job).get("env", {})
            actual = tuple(rendered(env.get(name, ""), ctx) for name in BINDINGS)
            require(actual == expected, f"S45 {job} {event} input={supplied!r}: expected {expected}, got {actual}")


def binding_mutations(docs, ci, job):
    sha_bindings(docs, ci, [job])
    for name, value in (("BASE_SHA", "${{ github.event.merge_group.base_sha }}"),
                        ("HEAD_SHA", "${{ inputs.merge-group-head-sha }}"),
                        ("HEAD_REF", "${{ inputs.merge-group-head-ref }}"),
                        ("WAIT_MERGE_GROUP_WORK", "true")):
        copied = copy.deepcopy(docs)
        wait_of(copied[workflow_path(job)], job)["env"][name] = value
        refused(lambda: sha_bindings(copied, ci, [job]), f"S45 {name} wrong replacement binding")
    wired = copy.deepcopy(ci)
    wired["jobs"]["changes"].setdefault("outputs", {})["merge_group_base"] = "${{ steps.validate.outputs.base }}"
    for caller in ("dispatch-browser", *FALLBACKS):
        wired["jobs"][caller].setdefault("with", {})["merge-group-base"] = "${{ needs.changes.outputs.merge_group_base }}"
    sha_bindings(docs, wired, [job])
    for change in ("literal", "different output", "all wrong output", "all bindings absent", "declaration absent"):
        copied = copy.deepcopy(wired)
        if change == "declaration absent":
            del copied["jobs"]["changes"]["outputs"]["merge_group_base"]
        elif change == "all bindings absent":
            for caller in ("dispatch-browser", *FALLBACKS):
                del copied["jobs"][caller]["with"]["merge-group-base"]
        else:
            callers = ("dispatch-browser", *FALLBACKS) if change == "all wrong output" else ("tool-fallback",) if change == "literal" else ("dispatch-browser",)
            for caller in callers:
                copied["jobs"][caller]["with"]["merge-group-base"] = "true" if change == "literal" else "${{ needs.changes.outputs.ref_is_main }}"
        refused(lambda: sha_bindings(docs, copied, [job]), f"S45 caller {change}")


def refused(call, reason):
    try:
        call()
    except (Failure, Refused, OSError, subprocess.SubprocessError):
        return
    raise Failure(f"negative control was accepted: {reason}")


def mutations(root, docs, ci, job):
    """Mutate copies only. Each negative must violate the same passing checker."""
    path = workflow_path(job)
    for change in ("missing name", "expression name", "duplicate name", "missing producer", "wait flag empty", "wait flag literal", "wait flag absent", "input absent"):
        copied = copy.deepcopy(docs)
        doc = copied[path]
        wait = wait_of(doc, job)
        if change == "missing name":
            wait.pop("name", None)
        elif change == "expression name":
            wait["name"] = "${{ inputs.job }} wait"
        elif change == "duplicate name":
            steps_of(doc, job).append({"name": wait["name"], "run": "true"})
        elif change == "missing producer":
            producer = PRODUCERS[job][0]
            wait["run"] = re.sub(r"--producer\s+" + producer + r"\b", "", wait["run"])
            if job in FALLBACKS:
                wait["env"].pop("WAIT_IN_PLACE_PRODUCERS", None)
        elif change.startswith("wait flag"):
            if change.endswith("absent"):
                wait["env"].pop("WAIT_MERGE_GROUP_WORK", None)
            else:
                wait["env"]["WAIT_MERGE_GROUP_WORK"] = "true" if change.endswith("literal") else ""
        else:
            doc.get("on", doc.get(True))["workflow_call"]["inputs"].pop("merge-group-base")
        require(inventory(root, copied, ci, job), f"inventory negative accepted {change}")
    if job not in FALLBACKS:
        for producer in PRODUCERS[job]:
            copied = copy.deepcopy(docs[path])
            script, action, skipped, second, place, guards = download_steps(copied, job, producer)
            if producer == "binaries":
                place["env"]["FIRST"] = "${{ steps.binaries.outcome }}"
            else:
                place["run"] = "from=packages/dispatch/out/dispatch-e2e-dashboard-${{ steps.dashboard.outcome == 'success' && '1' || '2' }}"
            refused(lambda: download_inventory(copied, job, bool(guards)), "placement ignores script first read")
        if job in ("multiprocess", "embedder", "visual"):
            copied = copy.deepcopy(docs)
            copied[BROWSER]["jobs"]["dashboard"]["timeout-minutes"] += 1
            require(inventory(root, copied, ci, job), "live producer budget +1 must invalidate unchanged wait")


def self_test_steps(root, doc, guard_source):
    """Prove the driver on real base scripts; production --id checks remain red."""
    for producer in ("binaries", "dashboard"):
        server = ArtifactServer(producer)
        del server.blobs[OLD_ID]  # The base helper selects by name; this tests the driver, not --id.
        try:
            with tempfile.TemporaryDirectory(prefix="wait-driver-", dir=os.environ.get("TMPDIR")) as directory:
                runner = StepRunner(root, Path(directory))
                runner.env["GITHUB_API_URL"] = server.url
                download = {"run": f'{FETCH} packages/dispatch/out/probe-1 dispatch-browser-{producer}'}
                require(runner.run(download) == 0, f"real base fetch failed: {runner.logs[-1]}")
                first = runner.work / "packages/dispatch/out/probe-1"
                expected = "new-dispatch\n" if producer == "binaries" else "new-dashboard\n"
                marker = "dispatch" if producer == "binaries" else "index.html"
                require((first / marker).read_text() == expected, "driver must observe downloaded zip bytes")
                require(any(path.endswith(f"/{NEW_ID}/zip") for path in server.requests), "driver must make a real zip request")
                if producer == "dashboard":
                    place = copy.deepcopy(one(steps_of(doc, "visual"), lambda s: s.get("name") == "Place the dashboard of the attempt that completed", "driver placement"))
                    place["run"] = place["run"].replace("dispatch-e2e-dashboard-", "probe-")
                    place["run"] = re.sub(r"\$\{\{.*?\}\}", "${{ (steps.fetch-dashboard.outcome == 'success' || steps.dashboard.outcome == 'success') && '1' || '2' }}", place["run"])
                    runner.ctx["steps"].update({"fetch-dashboard": {"outcome": "success"}, "dashboard": {"outcome": "skipped"}})
                    require(runner.run(place) == 0, f"real placement body failed: {runner.logs[-1]}")
                    target = runner.work / "packages/dispatch/web/dist/index.html"
                    require(target.read_text() == expected, "directory -1 selected bytes must reach dist")
                    negative = replace_values(place, "(steps.fetch-dashboard.outcome == 'success' || steps.dashboard.outcome == 'success')", "steps.dashboard.outcome == 'success'")
                    shutil.rmtree(target.parent)
                    first.mkdir()
                    (first / "index.html").write_text(expected)
                    stale = runner.work / "packages/dispatch/out/probe-2"
                    stale.mkdir()
                    (stale / "index.html").write_text("old-dashboard\n")
                    require(runner.run(negative) == 0, "wrong-directory negative must execute placement, not fail for a missing directory")
                    require(target.read_text() == "old-dashboard\n", "wrong-directory negative must place the distinct stale bytes")
                    refused(lambda: require(target.read_text() == expected, "wrong artifact bytes"), "action-only placement chooses stale directory")
                else:
                    connections = (first / "connections.txt").read_text().strip()
                    require(connections == "11", "real zip must supply connection limit 11")
                    runner.ctx["steps"]["place-binaries"] = {"outputs": {"connections": connections}}
                    for job in ("shard", "alone"):
                        original = one(steps_of(doc, job), lambda s: f"dispatch-browser-{job}-suite.sh" in str(s.get("run", "")), "driver suite")
                        future = replace_values(original, "${{ needs.binaries.outputs.connections }}", "${{ steps.place-binaries.outputs.connections }}")
                        suite_arguments(runner, future, job)
                        for value in ("7", "${{ needs.binaries.outputs.connections }}"):
                            negative = replace_values(future, "${{ steps.place-binaries.outputs.connections }}", value)
                            refused(lambda: suite_arguments(runner, negative, job), "real suite invocation receives literal or producer output")
        finally:
            server.close()
    print("PASS: real base HTTP fetch, zip bytes, placement directories and shard/alone connection argument positives/negatives")
    future_docs = {BROWSER: copy.deepcopy(doc)}
    ci = read_yaml(root, CI)
    for job in FALLBACKS:
        future_docs[workflow_path(job)] = read_yaml(root, workflow_path(job))
    for job in JOBS:
        called = future_docs[workflow_path(job)]
        called.setdefault("on", called.pop(True, {})).setdefault("workflow_call", {}).setdefault("inputs", {})["merge-group-base"] = {"type": "string", "default": ""}
        waits = [step for step in steps_of(called, job) if step.get("id") == "wait"]
        if waits:
            waits[0]["env"] = copy.deepcopy(BINDINGS)
        else:
            steps_of(called, job).append({"id": "wait", "env": copy.deepcopy(BINDINGS)})
        binding_mutations(future_docs, ci, job)
    print("PASS: S45 seven called-workflow/caller binding positives and every specified negative copy")
    if guard_source is not None:
        self_test_guard(root, guard_source)


def self_test_guard(root, guard_source):
    """Run the real referenced guard in scratch, never install it in the repository."""
    for trace_mode in ("own", "absent", "other-step", "other-limit", "permanent"):
        server = ArtifactServer("dashboard", "refuse" if trace_mode == "permanent" else "stall")
        del server.blobs[OLD_ID]
        try:
            with tempfile.TemporaryDirectory(prefix="wait-guard-", dir=os.environ.get("TMPDIR")) as directory:
                runner = StepRunner(root, Path(directory))
                shutil.copy2(guard_source, runner.work / SCRIPTS / "first-try-cut.sh")
                runner.env["GITHUB_API_URL"] = server.url
                first = {"id": "fetch-dashboard", "name": "Download the dashboard by its id, first read",
                         "timeout-minutes": 2, "continue-on-error": True,
                         "run": f"{FETCH} packages/dispatch/out/probe-1 dispatch-browser-dashboard"}
                status = runner.run(first, cap=1)
                require(status != 0 if trace_mode == "permanent" else status == 124,
                        f"guard control must observe the real first-read refusal/cut, got {status}")
                require(sum(path.endswith(f"/{NEW_ID}/zip") for path in server.requests) == 1,
                        "guard control must send one real zip request before judging the trace")
                if trace_mode not in ("absent", "permanent"):
                    name = first["name"] if trace_mode != "other-step" else "Another first read"
                    limit = 1 if trace_mode == "other-limit" else 2
                    runner.guard_trace.write_text(json.dumps(f"The action '{name}' has timed out after {limit} minutes.") + "\n")
                guard = {"id": "fetch-dashboard-cut", "run": f".github/scripts/first-try-cut.sh {shlex.quote(first['name'])} 2"}
                result = runner.run(guard)
                require((result == 0) == (trace_mode == "own"), f"real guard accepted wrong trace mode {trace_mode}: {runner.logs[-1]}")
                second = {"if": "steps.fetch-dashboard-cut.outputs.cut == 'true'",
                          "run": f"{FETCH} packages/dispatch/out/probe-2 dispatch-browser-dashboard"}
                before = len(server.requests)
                server.mode = "normal"
                runner.run(second)
                if trace_mode == "own":
                    require((runner.work / "packages/dispatch/out/probe-2/index.html").read_text() == "new-dashboard\n",
                            "real guarded second read must extract the selected bytes into directory -2")
                else:
                    require(len(server.requests) == before, "wrong/no trace or permanent refusal must cause zero second requests")
        finally:
            server.close()
        print(f"PASS: real scratch guard {trace_mode}, first-read status {status}")


def main(argv):
    if argv and argv[0] == "--self-test" and len(argv) <= 2:
        self_test(Path(argv[1]).resolve() if len(argv) == 2 else None)
        return 0
    if not argv:
        print(__doc__, file=sys.stderr)
        return 2
    root = Path(argv[0]).resolve()
    selected = argv[1:] or list(JOBS)
    if any(job not in JOBS for job in selected):
        print(f"FAIL: unknown job id; choose from {', '.join(JOBS)}", file=sys.stderr)
        return 2
    docs = {path: read_yaml(root, path) for path in {BROWSER, *(workflow_path(job) for job in selected)}}
    ci = read_yaml(root, CI)
    failures = 0

    def case(name, call):
        nonlocal failures
        try:
            call()
            print(f"PASS: {name}")
        except (Failure, Refused, OSError, ValueError, KeyError, IndexError, subprocess.SubprocessError) as error:
            failures += 1
            print(f"FAIL: {name}: {error}")

    for job in selected:
        def check_inventory(job=job):
            errors = inventory(root, docs, ci, job)
            require(not errors, "; ".join(errors))
            mutations(root, docs, ci, job)
        case(f"inventory: {job} (S30 guards, S35 tools and negative copies)", check_inventory)
        if job not in FALLBACKS:
            doc = docs[BROWSER]
            case(f"download inventory: {job}", lambda job=job: download_inventory(doc, job, (root / SCRIPTS / "first-try-cut.sh").exists()))
            case(f"download negative copies: {job} (both merge orders)", lambda job=job: download_mutations(doc, job))
            for producer in PRODUCERS[job]:
                for mode in ("script", "action"):
                    case(f"S4 selected bytes / S43 connections: {job} {producer} {mode}", lambda job=job, producer=producer, mode=mode: downloads(root, doc, job, producer, mode))
            if job == "shard":
                for mode, fault, title in (("script", "stall", "cut first read"), ("script", "refuse", "permanent refusal"), ("skipped", "normal", "skipped producer")):
                    case(f"S4 {title}: shard", lambda mode=mode, fault=fault: downloads(root, doc, "shard", "binaries", mode, fault))
                if (root / SCRIPTS / "first-try-cut.sh").exists():
                    for fault in ("stall-no-line", "stall-other-step", "stall-other-limit"):
                        case(f"S4 guard rejects {fault}: shard", lambda fault=fault: downloads(root, doc, "shard", "binaries", "script", fault))
            if job in ("shard", "alone"):
                case(f"S43 negative copies: {job}", lambda job=job: connection_mutations(root, doc, job))
        case(f"S45 bindings and negative copies: {job}", lambda job=job: binding_mutations(docs, ci, job))
    if any(job not in FALLBACKS for job in selected):
        case("producer packaging inventory: binaries and dashboard uploads", lambda: producer_inventory(root, docs[BROWSER]))
    if any(job in ("shard", "alone") for job in selected):
        case("S43 packaging: the binaries job writes the connection limit into its artifact", lambda: packaging(root, docs[BROWSER]))
    if not argv[1:]:
        case("producers file", lambda: producer_map(read_yaml(root, ".github/wait-in-place-producers.yaml"), ci, docs))
        case("S45 validated replacement bindings: all seven jobs", lambda: sha_bindings(docs, ci))
    print(f"{failures} workflow case(s) failed")
    return 1 if failures else 0


def self_test(guard_source=None):
    ctx = context()
    assert rendered("${{ 'false' && 'yes' || 'no' }}", ctx) == "yes"
    assert rendered("${{ inputs.merge-group-base || github.sha }}", ctx) == "dispatch-head"
    assert rendered("${{ steps.missing.outputs.absent }}", ctx) == ""
    assert not condition({"if": "needs.changes.outputs.tool_fallback == 'true'"}, ctx, success=False)
    assert condition({"if": "!cancelled() && needs.changes.outputs.tool_fallback == 'true'"}, ctx, success=False)
    assert not condition({"if": "always() && steps.wait.outcome == 'success'"}, ctx, success=False)
    refused(lambda: WorkflowEvaluator(ctx).evaluate("unknownFunction()"), "unknown expression function")
    print("PASS: evaluator positive/negative status, operands and missing properties")
    server = ArtifactServer("binaries")
    try:
        with zipfile.ZipFile(io.BytesIO(server.blobs[NEW_ID])) as archive:
            assert archive.read("connections.txt") == b"11\n"
        with zipfile.ZipFile(io.BytesIO(server.blobs[OLD_ID])) as archive:
            assert archive.read("connections.txt") == b"7\n"
        assert hashlib.sha256(server.blobs[NEW_ID]).digest() != hashlib.sha256(server.blobs[OLD_ID]).digest()
    finally:
        server.close()
    print("PASS: distinct artifact zip bytes, connection limits and digests")
    expected = {job: ["ci-images"] for job in FALLBACKS}
    ci = {"jobs": {job: {"steps": [{"env": {"WAIT_IN_PLACE_PRODUCERS": "ci-images"}}]} for job in FALLBACKS}}
    producer_map(expected, ci, {})
    refused(lambda: producer_map({"tool-fallback": ["dashboard"]}, ci, {}), "producer map mismatch")
    ci["jobs"]["tool-fallback"]["steps"][0]["env"]["WAIT_IN_PLACE_PRODUCERS"] = "dashboard"
    refused(lambda: producer_map(expected, ci, {}), "observed producer mismatch")
    print("PASS: producer map positive and bidirectional mismatch negatives")
    root = Path(__file__).resolve().parents[2]
    doc = read_yaml(root, BROWSER)
    for job in JOBS:
        if job not in FALLBACKS:
            download_mutations(doc, job)
    print("PASS: every browser job's download inventory positives and negatives in both merge orders")
    self_test_steps(root, doc, guard_source)


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (Failure, Refused, OSError, yaml.YAMLError) as error:
        print(f"FAIL: workflow inputs: {error}", file=sys.stderr)
        sys.exit(1)
