#!/usr/bin/env python3
"""Synthetic selector component evidence, not producer/capture/recovery acceptance.

Reuse the checked-out workflow evaluator. Expected work is a genuine merge group's all-true
filter selection, independently of the selector's flags/classes/graph helpers. Actual work
uses the captured output of the real selector after main has advanced in the fixture origin.
"""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

from ci_router_outputs import (
    Evaluator, PASSING, caller_step, called_workflow_and_inputs, dispatch_inputs,
    evaluated_env, filter_outputs_of, interpolate, jobs_started, load_yaml,
    parse_github_output, runs, steps_of, text_of,
)
from workflow_paths import router

workflow, output_path, base, event_base, snapshot, head, checkout = sys.argv[1:]
document = load_yaml(workflow)
reading = router(workflow)
raw_scope = Path(output_path).read_text()
scope = parse_github_output(raw_scope, "synthetic component real selector output")
assert list(scope)[:2] == ["replacement_base", "replacement_main"], list(scope)
print("PASS: component raw outputs record both choices before any marker or work flag")
flags = {name for name, expression in reading.outputs.items()
         if re.search(r"steps\.filter\.outputs\." + re.escape(name) + r"(?![A-Za-z0-9_-])", str(expression))}
exempt = set(json.loads(document["env"]["CI_OK_EXEMPT"]))


def context(event):
    return {
        "github": {"event_name": event, "sha": head, "ref": "refs/heads/gh-readonly-queue/main/component",
                   "run_id": "47600000200", "run_attempt": "1", "token": "component-token",
                   "repository": "cybermonklabs/legion", "repository_owner": "cybermonklabs",
                   "event": {"pull_request": {"draft": False, "number": None, "labels": [], "base": {"sha": None},
                                             "head": {"sha": None, "repo": {"full_name": ""}}},
                             "merge_group": {"base_sha": event_base if event == "merge_group" else None,
                                             "head_sha": head if event == "merge_group" else None,
                                             "head_ref": "queue-ref" if event == "merge_group" else None}}},
        "runner": {"temp": "component-temp"},
        "inputs": dispatch_inputs(document, event, [("job", "changes")] if event == "workflow_dispatch" else []),
    }


def values(event, selected):
    ctx = context(event)
    steps = {str(step["id"]): {"outputs": {}, "outcome": "success"}
             for step in reading.job.get("steps", []) if step.get("id")}
    steps["ref"]["outputs"] = {"is_main": "false"}
    steps["scope"]["outputs"] = selected
    steps["base"]["outputs"] = {"sha": base if event == "merge_group" else ""}
    steps["filter"]["outputs"] = filter_outputs_of({name: "true" for name in flags}) if event == "merge_group" else {}
    evaluator = Evaluator(dict(ctx, steps=steps), PASSING)
    return {name: text_of(interpolate(expression, evaluator)) for name, expression in reading.outputs.items()}


expected = values("merge_group", {})
# Full required merge-group work means every test-pool filter, not just the top-level job
# flags enumerated above. The independent expected policy is the specified all sentinel.
expected["matched_filters"] = "all"
actual = values("workflow_dispatch", scope)
expected_jobs = set(jobs_started(document, context("merge_group"), True, "success", expected)) - exempt
actual_jobs = set(jobs_started(document, context("workflow_dispatch"), True, "success", actual)) - exempt
assert actual_jobs == expected_jobs, f"full required jobs differ: missing={expected_jobs - actual_jobs}, extra={actual_jobs - expected_jobs}"
assert not {"dispatch-browser-pr", "dispatch-references"} & actual_jobs
assert actual["base"] == actual["merge_group_base"] == base
assert actual["merge_group_event_base"] == event_base
assert scope["replacement_main"] == snapshot
print(f"PASS: component full required merge-group work ({len(expected_jobs)} jobs), with request-only subsets excluded")

for job in ("test", "tooling-checks", "dispatch-two-builds"):
    expected_steps = steps_of(workflow, document, job, expected, context("merge_group"), "success")
    actual_steps = steps_of(workflow, document, job, actual, context("workflow_dispatch"), "success")
    assert actual_steps == expected_steps, f"{job} required step gates differ: {actual_steps!r} != {expected_steps!r}"
    assert any(ran for _, ran in actual_steps), f"{job} has no exercised step gate"
    print(f"PASS: component every required {job} step gate equals full merge-group selection")
# Removing the full-work gate must change real evaluated test steps, not just a source string.
broken = dict(actual, matched_filters="")
assert steps_of(workflow, document, "test", broken, context("workflow_dispatch"), "success") != steps_of(
    workflow, document, "test", expected, context("merge_group"), "success")
print("PASS: component negative control: losing matched_filters=all loses required test step gates")

# caller_step intentionally models conditions, not shell-produced outputs. Run lint's real base
# step in the existing fixture checkout, after main advances; its explicit input must fetch B,
# not resolve main again. Feed that actual output to the contract step's existing evaluator.
_, lint, _, _ = called_workflow_and_inputs(workflow, document, "lint", actual, context("workflow_dispatch"), "success")
producer = next(step for step in lint["jobs"]["lint"]["steps"] if step.get("id") == "base")
producer, producer_ctx, producer_ran = caller_step(
    workflow, document, "lint", actual, context("workflow_dispatch"), "success", producer["name"])
assert producer_ran
with tempfile.TemporaryDirectory() as scratch:
    output = Path(scratch) / "output"
    env = dict(os.environ, GITHUB_OUTPUT=str(output), GITHUB_EVENT_NAME="workflow_dispatch",
               GITHUB_SHA=head, GITHUB_REF=context("workflow_dispatch")["github"]["ref"])
    env.update(evaluated_env(producer, Evaluator(producer_ctx, PASSING)))
    subprocess.run(["bash", "-e", "-c", producer["run"]], cwd=checkout, env=env, check=True)
    lint_base = parse_github_output(output.read_text(), "real lint base step")
assert lint_base["sha"] == base, lint_base
print("PASS: component real lint base-fetch step freezes B after main advances")

checks = (
    ("lint", "Check every shell file the change adds or edits with ShellCheck at error severity", "BASE", base),
    ("lint", "Check the daemon API contract: no numbered entry is added or renumbered, an entry and its fixture stay, and no file commits a number", "DAEMON_API_CONTRACT_BASE", base),
    ("envoy-go-build", "Check that no migration a database may have run is edited without its replaces line", "MIGRATION_BASE", base),
    ("text-checks", "Point origin/main at the commit this run's tree lands onto", "MIGRATION_BASE", base),
)
for caller, name, variable, want in checks:
    step, ctx, ran = caller_step(workflow, document, caller, actual, context("workflow_dispatch"), "success", name)
    if caller == "lint":
        ctx["steps"]["base"]["outputs"] = lint_base
    assert ran and evaluated_env(step, Evaluator(ctx, PASSING))[variable] == want, (caller, variable)
    print(f"PASS: component {caller} {variable} retains frozen change base after main advances")
step, ctx, ran = caller_step(workflow, document, "tool-fallback", actual, context("workflow_dispatch"), "success",
                             "Check out the merge base the negative control installs from")
assert ran and text_of(interpolate(step["with"]["ref"], Evaluator(ctx, PASSING))) == base
# Unequal event/change base negative: evaluate that same checkout through the real caller.
wrong = dict(actual, merge_group_base=event_base)
step, ctx, _ = caller_step(workflow, document, "tool-fallback", wrong, context("workflow_dispatch"), "success",
                           "Check out the merge base the negative control installs from")
assert text_of(interpolate(step["with"]["ref"], Evaluator(ctx, PASSING))) != base
print("PASS: component fallback actual checkout with.ref uses frozen base; swapped event-base control fails")
priority = document["jobs"]["priority-conflicts"]
ctx = dict(context("workflow_dispatch"), needs={"changes": {"result": "success", "outputs": actual}})
step = next(step for step in priority["steps"] if step.get("name") == "Check this change against every approved or queued priority pull request")
priority_env = evaluated_env(step, Evaluator(ctx, PASSING))
assert priority_env["MERGE_GROUP_BASE"] == event_base
assert priority_env["MERGE_GROUP_SELECTION_BASE"] == base
probe = "End this runner when the group adds the probe line"
step, ctx, _ = caller_step(workflow, document, "test", actual, context("workflow_dispatch"), "success", probe)
assert not runs(step, Evaluator(ctx, PASSING), "component replacement probe")
print("PASS: component priority-conflicts retains event base and runner-ending probe stays disabled")

# Evaluate the actual job's step limits with real captured scope output, but all fresh diff
# verdicts false. The explicit-none policy must bypass them. No install or workload is run.
with tempfile.TemporaryDirectory() as scratch:
    filters = Path(scratch) / "filters.yaml"
    filters.write_text("".join(f"{name}: ['never-matches']\n" for name in sorted(flags)))
    command = [sys.executable, str(Path(workflow).parents[1] / "scripts/ci_router_outputs.py"), workflow,
               "--filters", str(filters), "--event", "workflow_dispatch", "--sha", head,
               "--ref", "refs/heads/gh-readonly-queue/main/component", "--input", "job=changes",
               "--input", "replaces-run=47251097814", "--input", "attempt=1", "--verdicts", "false",
               "--step-outputs", f"scope={output_path}", "--step-limits"]
    limits = subprocess.check_output(command, text=True)
    assert "job changes: timeout-minutes=40 JOB_TIMEOUT_MINUTES=40" in limits
    assert "sum=42" in limits, limits
    assert "step filter:" not in limits and "step base:" not in limits
    print("PASS: component explicit-none actual step-limit sum=42; job/env ceiling=40; no diff filter or fresh base step")
