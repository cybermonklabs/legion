"""ci-ok's four classes of a router's jobs, as ci-ok-classes.jq reads them off each job's `if:`
(its header says how), for the Python readers: lane-verdicts.py, which names each gated output's
job, ci_router_outputs.py, whose held-back outputs leave out a job selected on a pull request only,
check-workflow-files.sh (rule 16), which refuses each job the program leaves unclassified, and
bazel/bazel-select.sh's answer, which answers each output for the jobs selected_by maps to it.

One program, run by jq for every reader, so the ci-ok job, ci-ok-report.sh and these never read a
job's class two ways. It needs jq on PATH, as the shell readers do.
"""

import json
import re
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"
SELECT_READ = re.compile(r"steps\.select\.outputs\.([A-Za-z0-9_-]+)", re.I)


class Unreadable(Exception):
    """jq could not run the program over the document; the message is jq's own."""


def classes(document: dict, program: Path = PROGRAM) -> dict:
    """{selected_by, pull_request_only, merge_group_only, always_run, unclassified} of a workflow
    loaded with yaml.safe_load. A key YAML 1.1 reads as a boolean (`on:`) is written as JSON's
    "true", which the program never reads."""
    try:
        done = subprocess.run(["jq", "-c", "-f", str(program)], input=json.dumps(document, default=str),
                              capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"jq could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"jq exited {done.returncode}")
    return json.loads(done.stdout)


def select_reads(expression: str) -> set[str]:
    """The selector outputs an expression reads, in canonical lowercase spelling."""
    return {name.lower() for name in SELECT_READ.findall(str(expression))}


def native_fallbacks(document: dict, classified: dict) -> dict:
    """Jobs selected by policy rather than their own graph output, mapped to that output.

    A reference to another output can suppress a native call when a modelled lane replaces it.
    Only the selector's answer for this job's own output makes the admission graph-backed.
    This classifies callers, not every execution unit of a reusable workflow they call.
    """
    selected = classified["selected_by"]
    outputs = (document.get("jobs", {}).get("changes") or {}).get("outputs") or {}

    def graph_reads(output):
        # The leading mask restricts dispatch/skip modes only. Classify ordinary admission
        # from the original fallback, not that mask.
        expression = str(outputs[output])
        expression = re.sub(r"^\$\{\{\s*steps\.select\.outputs\." + re.escape(output)
                            + r"\s*\|\|\s*", "${{ ", expression, count=1, flags=re.I)
        return select_reads(expression)

    return {
        job: output
        for job, output in selected.items()
        if output in outputs and output.lower() not in graph_reads(output)
    }
