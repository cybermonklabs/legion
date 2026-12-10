#!/usr/bin/env python3
"""Say, in the changes job's log, what decided each slow suite on this run.

The answer step (bazel/bazel-select.sh) writes, for every output of
`.github/workflows/ci.yaml#changes` job, whether the tool reached one of its job's targets, which
for a slow suite on a pull request without its label says the opposite of what the run does: the
suite's output is false and the suite does not run on this head. This step prints one line for
each output a pull request holds back unless it carries the output's lane label
(ci_router_outputs.held_back), every slow suite's but attempt_orders', which no label turns on.
Whether the line says the suite runs is the output's own expression, evaluated by
ci_router_outputs.Evaluator over what this step is handed; the reason beside it is a fact the step
is handed too: that the run
selects every job, that the tool reached the suite's targets (and, where the first job runs the
job whole, why it does), that the job retains complete native execution, or the label the pull
request carries. Native admission outputs do not require graph reach. Contradictions between a
graph-backed output and its tool answer, or between any output and its event/label policy,
are errors, as are unreadable expressions and ci-ok classes.
Otherwise it writes no annotation: ci-ok's notice names the suites a run held back
(.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite).

Why a job runs whole is read from the answer file bazel-select.sh writes beside its outputs
(answer.json: its `whole` names each job it runs whole and the reason, the plan's mode or a case
of the answer, each of which bazel-select.sh's header lists, or the first job's failure). A file that
cannot be read is an `::error::` and exit 1, and each line that would say the tool reached its
suite says instead that whether it runs whole is UNKNOWN.

ci-router-outputs.test.sh hands the script the env ci.yaml's step evaluates to, checks that its
SELECT is the answer step's outputs and its ANSWER_FILE the file that step writes, and holds each
line to the output it is about.

Its inputs, from the step's env: GITHUB_EVENT_NAME, as Actions sets it; EVERY_JOB, the scope step's
every_job; PULL_REQUEST and LABELS, the event step's pull_request and labels outputs, whether this
run selects as a pull request and with which labels (bazel/bazel-select.sh event-fields, which reads
a pull request's labels or a dispatch's as-pull-request-labels); SELECT,
`toJSON(steps.select.outputs)`; ANSWER_FILE, the answer step's answer.json. The job each output
selects is read off ci.yaml's own jobs (ci_ok_classes.py, the reading ci-ok makes).

Run from anywhere: .github/scripts/lane-verdicts.py"""
import json
import os
import sys
from pathlib import Path

import yaml

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from ci_ok_classes import Unreadable, classes, native_fallbacks  # noqa: E402
from ci_router_outputs import Evaluator, Refused, expression_of, held_back, text_of  # noqa: E402

WORKFLOW = Path(__file__).resolve().parent.parent / "workflows" / "ci.yaml"


def read_json(name, default):
    text = os.environ.get(name, "")
    value = json.loads(text) if text.strip() else None
    return default if value is None else value


def whole_jobs(path):
    """{job: why} of each job the first job runs whole, or None and why it is unknown."""
    if not path:
        return None, "ANSWER_FILE is not set, so whether a job runs whole is unknown"
    try:
        answer = json.loads(Path(path).read_text())
    except (OSError, ValueError) as error:
        return None, f"ANSWER_FILE {path} cannot be read ({error}), so whether a job runs whole is unknown"
    whole = answer.get("whole") if isinstance(answer, dict) else None
    if not isinstance(whole, dict):
        return None, f"ANSWER_FILE {path} holds no `whole` object, so whether a job runs whole is unknown"
    return whole, None


def reached_text(jobs, whole):
    """What the tool answered for the suite's jobs: reached, or run whole and why."""
    if whole is None:
        return "the tool reached its targets, and whether it runs whole is UNKNOWN (the error above says why)"
    for job in jobs:
        if job in whole:
            return f"it runs whole: {whole[job]}"
    return "the tool reached its targets"


def line(job, name, runs, event, pull_request, every_job, reached, why, carried):
    """The line for one suite, and whether it is an error: what the output decided, with the fact
    that decided it. `pull_request` says whether the run selects as a pull request, which a
    dispatch naming as-pull-request-labels does too."""
    what = "the pull request" if event == "pull_request" else "the pull request this run selects as"
    if runs:
        if every_job:
            return f"{job}: runs, since this run selects every job", False
        if reached is False:
            return f"::error::{job}: output {name} is true and the tool reached none of its targets", True
        if not pull_request:
            return f"{job}: runs on this {event} run: {why}", False
        if not carried:
            return f"::error::{job}: output {name} is true on this run, and {what} carries no label that runs it", True
        return f"{job}: runs on this head: {why}, and {what} carries {' and '.join(carried)}", False
    if every_job:
        return f"::error::{job}: this run selects every job and output {name} is false", True
    if reached is False:
        return f"{job}: not selected: the tool reached none of its targets", False
    if not pull_request or carried:
        held = f" and {what} carries {' and '.join(carried)}" if carried else ""
        return f"::error::{job}: {why}{held}, and output {name} is false on this {event} run", True
    queue = ("the merge queue runs this complete native suite" if reached is None else
             "the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection")
    return (f"{job}: does not run on this head: {why}, and {what} does not carry lane:{name}, so "
            f"changes holds it back; {queue}"), False


def main():
    event = os.environ.get("GITHUB_EVENT_NAME", "")
    pull_request = os.environ.get("PULL_REQUEST", "") == "true"
    labels = [str(label) for label in read_json("LABELS", [])]
    select_outputs = read_json("SELECT", {})
    every_job = os.environ.get("EVERY_JOB", "") == "true"
    whole, unknown = whole_jobs(os.environ.get("ANSWER_FILE", ""))
    if unknown:
        print(f"::error::lane-verdicts.py: {unknown}")
    document = yaml.safe_load(WORKFLOW.read_text())
    # One reading of ci-ok's classes, for both the suites held back (a pull-request-only job's
    # output holds nothing back) and the job each line names. Without it neither is known.
    try:
        read = classes(document)
    except Unreadable as refusal:
        print(f"::error::lane-verdicts.py cannot read ci-ok's classes off {WORKFLOW}, so it cannot say which "
              f"outputs hold a suite back or which job each selects: {refusal}")
        return 1
    jobs_of = {}
    for job, output in read["selected_by"].items():
        jobs_of.setdefault(output, []).append(job)
    outputs = document["jobs"]["changes"]["outputs"]
    native_outputs = set(native_fallbacks(document, read).values())
    context = {
        "github": {"event_name": event},
        "steps": {"scope": {"outputs": {"every_job": "true" if every_job else ""}},
                  "event": {"outputs": {"pull_request": "true" if pull_request else "", "labels": json.dumps(labels)}},
                  "select": {"outputs": select_outputs}},
    }
    decided = {}
    for name in held_back(read):
        try:
            decided[name] = text_of(Evaluator(context).evaluate(expression_of(outputs[name]))) == "true"
        except Refused as refusal:
            print(f"::error::lane-verdicts.py cannot read the output {name}: {refusal}")
            return 1
    lowered = {label.lower() for label in labels}
    print("What decided each slow suite on this run (the answer step's log above says only what the tool "
          "reached):")
    errors = 1 if unknown else 0
    if select_outputs.get("selector_failed") == "true":
        print("The first job could not answer which targets this change reaches, so it runs every job whole and "
              "ci-ok fails this run (selector_failed=true).")
    for name, runs in decided.items():
        jobs = jobs_of.get(name, [name])
        carried = [f"lane:{name}"] if f"lane:{name}" in lowered else []
        graph_backed = name not in native_outputs
        reached = select_outputs.get(name) == "true" if graph_backed else None
        why = reached_text(jobs, whole) if graph_backed else "it runs the complete native suite independently of graph reach"
        text, error = line(", ".join(jobs), name, runs, event, pull_request, every_job, reached, why, carried)
        print(text)
        errors += error
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
