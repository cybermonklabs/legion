#!/usr/bin/env python3
"""Run the checked-out base producer in the existing evaluator's real-history run root.

Only GitHub's artifact transport is a stand-in (the caller reuses wk_listed). No SHA is supplied
as a capture payload: the actual base step calculates it and writes the actual upload's file.
"""
from pathlib import Path
import shutil
import sys

from ci_router_outputs import (
    Evaluator, PASSING, RunRoot, called_workflow_and_inputs, dispatch_inputs, event_payload,
    evaluated_env, interpolate, load_yaml, run_step, runs, text_of,
)
from workflow_paths import router

workflow, history, head, event_base, stop, destination = sys.argv[1:]
document = load_yaml(workflow)
reading = router(workflow)
steps = reading.job["steps"]
base_at = next(i for i, step in enumerate(steps) if step.get("id") == "base")
capture_at = next(i for i, step in enumerate(steps) if (step.get("with") or {}).get("name") == "changes-base")
assert capture_at == base_at + 1, "capture must follow base immediately, before every base consumer"
base_step, capture_step = steps[base_at], steps[capture_at]
ctx = {
    "github": {"event_name": "merge_group", "ref": f"refs/heads/gh-readonly-queue/main/pr-1-{head}",
               "sha": head, "run_id": "47251097814", "run_attempt": "1", "token": "fixture-token",
               "repository": "cybermonklabs/legion", "repository_owner": "cybermonklabs",
               "event": {"inputs": None, "pull_request": {"number": None},
                         "merge_group": {"base_sha": event_base, "head_sha": head,
                                          "head_ref": f"refs/heads/gh-readonly-queue/main/pr-1-{head}"}}},
    "inputs": dispatch_inputs(document, "merge_group", []),
    "steps": {str(step["id"]): {"outputs": {}, "outcome": "success"} for step in steps if step.get("id")},
}
_, _, passed, _ = called_workflow_and_inputs(workflow, document, "changes", {}, ctx, "success")
ctx["inputs"] = passed
root = RunRoot(workflow, str(Path(workflow).parents[1] / "wait-in-place-producers.yaml"), head,
               {}, {}, event_payload(ctx), called=reading.path, history=history)
try:
    _, _, temporary = root.ensure()
    ctx["runner"] = {"temp": str(temporary)}
    if stop == "before-base":
        assert not (temporary / "changes-base.txt").exists()
        print("capture stop: before base calculation; nothing published")
    else:
        assert runs(base_step, Evaluator(ctx, PASSING), "real base producer")
        values = run_step(base_step, evaluated_env(base_step, Evaluator(ctx, PASSING)), ctx, root)
        ctx["steps"]["base"]["outputs"] = values
        assert runs(capture_step, Evaluator(ctx, PASSING), "real capture publication")
        payload = Path(text_of(interpolate(capture_step["with"]["path"], Evaluator(ctx, PASSING))))
        assert payload.read_text().strip() == values["sha"]
        shutil.copyfile(payload, destination)
        print(f"capture stop: {stop}; actual base step wrote {values['sha']}")
        # Publication is performed by the existing GitHub artifact stand-in, not by this helper.
        # before-publication deliberately leaves the produced file local and the artifact list empty.
finally:
    root.close()
