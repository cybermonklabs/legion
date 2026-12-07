"""ci-ok's class of a router's jobs, as ci-ok-classes.jq reads it off each job's `if:` (its header
says how), for the Python readers: check-workflow-files.sh (rule 16), which refuses each job the
program leaves unclassified, and bazel/coverage-list.py, which lists the jobs every merge group runs,
the planned ones, whose start gate a merge group's whole plan sets, among them.

One program, run by jq for every reader, so the ci-ok job, ci-ok-report.sh and this never read a
job's class two ways. It needs jq on PATH, as the shell readers do.
"""

import json
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"


class Unreadable(Exception):
    """jq could not run the program over the document; the message is jq's own."""


def classes(document: dict, program: Path = PROGRAM) -> dict:
    """{planned, always_run, same_head, deep_run, deep_only, not_deep, unclassified} of a workflow loaded with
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
