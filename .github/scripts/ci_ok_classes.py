"""ci-ok's classes and caller-selection facts, through the one closed jq reader.
selected_by maps jobs to {key, hold, schedule}. selection_sources also retains each exact
caller/forwarded expression for ci_router_outputs and lane-verdicts; these helpers never evaluate it.

One program, run by jq for every reader, so the ci-ok job, ci-ok-report.sh and these never read a
job's class two ways. classes runs ci-ok-classes.sh itself over the workflow file, so the job-key
markers (exempt, release_comparison) have one reading, made before the YAML is converted to JSON.
It needs yq and jq on PATH, as the shell readers do. run_jq is the one way the Python readers run a
jq program: check-ci-filters.sh's rule 29 runs ci-job-graph.jq through it too.
"""

import json
from functools import lru_cache
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"
SCRIPT = PROGRAM.with_name("ci-ok-classes.sh")
GRAPH = PROGRAM.with_name("ci-job-graph.jq")


class Unreadable(Exception):
    """jq could not run the program over the document; the message is jq's own."""


def run_jq(args: list, document) -> object:
    """jq -c run with `args` over `document` written as JSON, its output read back. A key YAML 1.1
    reads as a boolean (`on:`) is written as JSON's "true", which no program here reads."""
    try:
        done = subprocess.run(["jq", "-c", *args], input=json.dumps(document, default=str),
                              capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"jq could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"jq exited {done.returncode}")
    return json.loads(done.stdout)


def classes(workflow, script: Path = SCRIPT) -> dict:
    """{selected_by, pull_request_only, always_run, unclassified, exempt, release_comparison} of
    the workflow file, as `script` (ci-ok-classes.sh, beside the program it runs) prints them."""
    try:
        done = subprocess.run([str(script), str(workflow)], capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"{script.name} could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"{script.name} exited {done.returncode}")
    return json.loads(done.stdout)


@lru_cache(maxsize=4096)
def selection_read(value: str, mode: str = "selection_condition") -> dict | None:
    """The same closed reader the classes and request graph use; never evaluate a condition."""
    if mode not in {"selection_condition", "selection_formula", "selection_test"}:
        raise ValueError(f"unknown selection reader {mode}")
    return run_jq(["-L", str(GRAPH.parent), f'include "ci-job-graph"; {mode}'], value)


def selection_sources(document: dict) -> list:
    """Every caller if/with selection, including exempt callers and forwarded step gates."""
    return run_jq(["-L", str(GRAPH.parent), 'include "ci-job-graph"; selection_sources'],
                  {"workflow": document})
