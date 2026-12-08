"""ci-ok's class of a router's jobs, as ci-ok-classes.jq reads it off each job's `if:` (its header
says how), for the Python reader: check-workflow-files.sh (rule 16), which refuses each job the
program leaves unclassified.

One program, run by jq for every reader, so the ci-ok job, ci-ok-report.sh and this never read a
job's class two ways. It needs jq on PATH, as the shell readers do.
"""

import json
import re
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"


class Unreadable(Exception):
    """jq could not run the program over the document; the message is jq's own."""


def classes(document: dict, program: Path = PROGRAM) -> dict:
    """{always_run, deep_run, deep_only, not_deep, unclassified} of a workflow loaded with
    yaml.safe_load. A key YAML 1.1 reads as a boolean (`on:`) is written as JSON's "true", which
    the program never reads."""
    try:
        done = subprocess.run(["jq", "-c", "-f", str(program)], input=json.dumps(document, default=str),
                              capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"jq could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"jq exited {done.returncode}")
    return json.loads(done.stdout)


def native_fallbacks(document: dict, classified: dict | None = None) -> dict:
    """Jobs selected by policy rather than their own graph output, mapped to that output.

    A reference to another output can suppress a native call when a modelled lane replaces it.
    Only the selector's answer for this job's own output makes the admission graph-backed.
    This classifies callers, not every execution unit of a reusable workflow they call.
    """
    selected = (classified if classified is not None else classes(document))["selected_by"]
    outputs = (document.get("jobs", {}).get("changes") or {}).get("outputs") or {}
    return {
        job: output
        for job, output in selected.items()
        if output in outputs and not re.search(
            rf"\bsteps\.select\.outputs\.{re.escape(output)}\b", str(outputs[output]), re.I
        )
    }
