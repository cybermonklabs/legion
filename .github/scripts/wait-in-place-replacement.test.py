#!/usr/bin/env python3
"""W1's independent workflow walk. List every caller and concrete wait path, using the existing
caller/input reader and matrix expansion; evaluate no shell and create no second evaluator.
The shell cases evaluate each wait through ci_router_outputs.py --caller --step-env/--step-if.
"""
import json
from pathlib import Path
import sys

from ci_router_outputs import (Evaluator, PASSING, called_workflow_and_inputs, expand_matrix,
                               interpolate, load_yaml, runs, text_of)
from ci_ok_classes import classes

workflow = Path(sys.argv[1])
document = load_yaml(workflow)
outputs = {"merge_group_base": "1" * 40, "requested_jobs": '["changes"]'}
context = {"github": {"event_name": "workflow_dispatch", "sha": "2" * 40,
                      "ref": "refs/heads/gh-readonly-queue/main/pr-1-" + "2" * 40,
                      "event": {"merge_group": {"base_sha": None, "head_sha": None, "head_ref": None}}},
           "inputs": {}}
rows = []
callers = []
locations = set()
request_jobs = classes(document).get("request_only", {})
for caller_id, caller in document["jobs"].items():
    uses = str(caller.get("uses", ""))
    if not uses.startswith("./"):
        continue
    path = workflow.parent.parent.parent / uses[2:]
    called = load_yaml(path)
    waits = [(job_id, job, step) for job_id, job in called.get("jobs", {}).items()
             for step in job.get("steps", []) if "wait-in-place.sh" in str(step.get("run", ""))]
    if not waits:
        continue
    request_only = caller_id in request_jobs
    callers.append({"id": caller_id, "request_only": request_only,
                    "value": caller.get("with", {}).get("merge-group-base", "")})
    _, _, passed, _ = called_workflow_and_inputs(workflow, document, caller_id, outputs, context, "success")
    base = dict(context, inputs=passed)
    for job_id, job, step in waits:
        locations.add((uses, job_id))
        if request_only or not runs(job, Evaluator(base, PASSING), job_id):
            continue
        for matrix in expand_matrix(job.get("strategy"), job_id):
            at = dict(base, matrix=matrix)
            rows.append({"caller": caller_id, "job": job_id, "matrix": matrix, "step": step["name"],
                         "minutes": step["timeout-minutes"],
                         "command": text_of(interpolate(step["run"], Evaluator(at)))})
print(json.dumps({"callers": callers, "locations": sorted(locations), "paths": rows}))
