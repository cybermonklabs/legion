#!/usr/bin/env python3
"""Restrict manual CI runs and same-head repeats without replacing the configured planner.

Scope reads the checked-out workflow's job classes and needs graph. Ordinary events leave
native masks absent, so their workflow expressions keep deciding admission. Log evaluates the
actual changes outputs with the shared workflow expression reader.
"""

import json
import os
from pathlib import Path
import sys

import yaml

from ci_ok_classes import classes
from workflow_expressions import Evaluator, interpolate, text_of

CI = Path(__file__).resolve().parent.parent / "workflows/ci.yaml"
MASKS = ("lint", "priority_conflicts", "pr_title", "test", "envoy_go", "envoy_go_race_docs")
# The owner's merge train is a dispatch of ci.yaml on a force-march/ branch whose first attempt one
# of these actors started (GITHUB_ACTOR, which stays that account on a re-run), on each attempt one
# of them starts (TRIGGERING_ACTOR). Another account's dispatch there is a manual run on every attempt.
TRAIN_ACTORS = ("sjawhar", "sjawhar-agent[bot]")


def needs_closure(jobs, job):
    found, pending = set(), [job]
    while pending:
        current = pending.pop()
        if current in found or current in {"changes", "ci-ok"}:
            continue
        if current not in jobs:
            raise ValueError(f"{job} needs unknown job {current}")
        found.add(current)
        needed = jobs[current].get("needs") or []
        pending.extend([needed] if isinstance(needed, str) else needed)
    return found


def scope_of(document):
    event, ref = os.environ["GITHUB_EVENT_NAME"], os.environ["GITHUB_REF"]
    dispatch = event == "workflow_dispatch"
    force_march = dispatch and ref.lower().startswith("refs/heads/force-march/")
    owner_run = force_march and os.environ.get("GITHUB_ACTOR", "").lower() in TRAIN_ACTORS
    train = owner_run and os.environ.get("TRIGGERING_ACTOR", "").lower() in TRAIN_ACTORS
    foreign_rerun = owner_run and not train
    main = os.environ.get("IS_MAIN") == "true"
    job = os.environ.get("JOB", "") if dispatch and not train else ""
    release = bool(os.environ.get("TWO_BUILDS_PREVIOUS")) and dispatch and not train
    deep = os.environ.get("FORMAL_MODELS_DEEP") == "true" and dispatch and not train
    refusal = ""
    classified = None
    if dispatch:
        if foreign_rerun:
            refusal = (f"attempt {os.environ['GITHUB_RUN_ATTEMPT']} of the owner's merge train, "
                       f"started by {os.environ['TRIGGERING_ACTOR']}, is refused")
        elif main and (job or release):
            refusal = "main dispatches accept neither job nor two-builds-previous"
        elif job and release:
            refusal = "job and two-builds-previous cannot be given together"
        elif deep and (not ref.startswith("refs/heads/") or release or (not main and job != "formal-models")):
            refusal = "formal-models-deep requires a branch, no two-builds-previous, and job=formal-models off main"
        elif not main and not job and not release and not train:
            refusal = "a dispatch off main must name job (except a two-builds-previous release comparison or the owner's merge train)"
        elif job:
            classified = classes(document)
            admitted = set(classified["selected_by"]) - set(classified["pull_request_only"]) - set(classified["merge_group_only"])
            if job not in admitted:
                refusal = f"job {json.dumps(job)} is unknown or does no dispatch work"
        if not refusal and main and not deep and not os.environ.get("MIGRATION_BASE"):
            raise ValueError("a dispatch of main must name migration-base, the commit main pointed at before the push it tests; main-bypass-check.yaml passes it")
    outputs = {
        "two_builds_alone": "true" if release and not refusal else "",
        "formal_models_deep": "true" if deep and not refusal else "",
    }
    if train:
        outputs["train"] = "true"
    same_head = event == "pull_request" and bool(os.environ.get("SAME_HEAD_RUN"))
    if refusal or same_head or job:
        wanted = needs_closure(document["jobs"], job) if job and not refusal and not same_head else set()
        outputs.update(job=job if wanted else "", jobs=json.dumps(sorted(wanted), separators=(",", ":")), refusal=refusal)
        selected = (classified or classes(document))["selected_by"]
        for output in MASKS:
            outputs[output] = "true" if any(name in wanted and gate == output for name, gate in selected.items()) else "false"
    return outputs


def scope(document):
    inputs = {name: os.environ.get(variable, "") for name, variable in (
        ("job", "JOB"), ("two-builds-previous", "TWO_BUILDS_PREVIOUS"),
        ("formal-models-deep", "FORMAL_MODELS_DEEP"), ("migration-base", "MIGRATION_BASE"))}
    print("inputs=" + json.dumps(inputs, separators=(",", ":")))
    outputs = scope_of(document)
    lines = "".join(f"{name}={value}\n" for name, value in outputs.items())
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as stream:
            stream.write(lines)
    else:
        print(lines, end="")
    if outputs.get("refusal"):
        print("dispatch refusal: " + outputs["refusal"])


def log_outputs(document):
    evaluator = Evaluator({"steps": json.loads(os.environ["STEPS"]),
                           "github": {"event_name": os.environ["GITHUB_EVENT_NAME"]}})
    for name, expression in document["jobs"]["changes"]["outputs"].items():
        print(f"{name}={text_of(interpolate(expression, evaluator))}")


def main():
    if len(sys.argv) != 2 or sys.argv[1] not in {"scope", "log"}:
        raise SystemExit("usage: ci-dispatch-scope.py scope|log")
    document = yaml.safe_load(CI.read_text())
    try:
        (scope if sys.argv[1] == "scope" else log_outputs)(document)
    except ValueError as error:
        print(f"::error::{error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
