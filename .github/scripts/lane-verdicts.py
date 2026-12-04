#!/usr/bin/env python3
"""Say, in the changes job's log, what decided each slow suite on this run.

The paths filter's own log prints `Filter <name> = true` for every filter whose paths matched,
which for a slow suite on a pull request without its label says the opposite of what the run does:
the suite's output is false and the suite does not run on this head. This step prints one line for
each output of `.github/workflows/ci.yaml#changes` that a pull request holds back without a label
(ci_router_outputs.held_back). Whether the line says the
suite runs is the output's own expression, evaluated by ci_router_outputs.Evaluator over what this step is handed; the reason
beside it is a fact the step is handed too: that the run selects every job, that the filter dorny
read was widened to every path, that the suite's paths matched, the label the pull request
carries, or the output's own term for this event. That term is one of the expression's `||`
terms, `<condition> && 'false'` with a condition that reads the event's name and no other context,
and it decides the output where it is the first of those terms to hold (held_by_event):
download_retry's holds it off on a merge group, a dispatch of a branch, an approval's run and a
scheduled run. The
line of a suite an unlabelled pull request holds back says the merge queue runs what it selects,
unless the same reading over a merge group's context finds the output's own term turning it off
there: then it says no merge group runs it. A line that would contradict the output (paths
matched and the label carried, or an event that reads no label, and the output false with no such
term to decide it) is written as an `::error::` naming both, as is an output the evaluator cannot
read.
Apart from those it writes no annotation: ci-ok's notice names the suites a run held back
(.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite).

Whether a filter was widened is read from the first line of the file the paths-filter step read,
which must be, as a whole line, one of the four ci-filters-generate.sh writes (FAIL_OPEN,
FORCED_ALL, FORCED_NAMES, and the computed filters' own header): the fail-open line and the
every-filter FORCED line (every filter), the FORCED line naming the filters that differ from the
base tree's (those), or the computed header (nothing widened). A file that cannot be read, a
first line in no such form, or a computed header that cannot be checked because
ci_filter_coverage does not import, is an `::error::` and exit 1, and each line that would say
its paths matched says instead that whether its filter was widened is UNKNOWN.

The computed header is the first line of ci_filter_coverage.GENERATED_HEAD, its owner's text, and
it is imported only when the first line is none of the other three forms, which need no import.
The fail-open file is what ci-filters-generate.sh writes when the filter engine fails, and on such
a run the engine may not import at all, while this script must still read the fail-open line. A
computed header is written only by an engine that ran, so its import is then safe; if it still
fails, that is the `::error::` above, never a header taken on trust.

ci-router-outputs.test.sh hands the script the env ci.yaml's step evaluates to, checks that its
FILTERS_FILE is the file the paths-filter step reads, feeds it files ci-filters-generate.sh itself
wrote, and holds each line to the output it is about.

Its inputs, from the step's env: GITHUB_EVENT_NAME, as Actions sets it; EVERY_JOB, the scope step's
every_job; FILTERS_FILE, the filters file the paths-filter step read; LABELS,
`toJSON(github.event.pull_request.labels.*.name)`; FILTER, `toJSON(steps.filter.outputs)`. The job
each output selects is read off ci.yaml's own jobs (ci_ok_classes.py, the reading ci-ok makes).

Given `--queue-off`, it prints instead, as one JSON array, the held-back outputs whose own term
turns them off on a merge group with the paths verdicts FILTER gives (queue_off), and reads no
other input: ci-ok.sh asks it which held-back suites no merge group runs.

Run from anywhere: .github/scripts/lane-verdicts.py [--queue-off]"""
import json
import os
import re
import sys
from pathlib import Path

import yaml

# No __pycache__ beside these modules: a later generate in this tree would list their .pyc, not
# their .py, in engine_inputs (`.github/scripts/check-ci-filters.sh#PYTHONDONTWRITEBYTECODE`).
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from ci_ok_classes import Unreadable, classes  # noqa: E402
from ci_router_outputs import Evaluator, Refused, expression_of, held_back, text_of, tokens, truthy  # noqa: E402

WORKFLOW = Path(__file__).resolve().parent.parent / "workflows" / "ci.yaml"


def read_json(name, default):
    text = os.environ.get(name, "")
    value = json.loads(text) if text.strip() else None
    return default if value is None else value


# The first lines ci-filters-generate.sh writes into the file the paths-filter step reads, and the
# filters each widens to `'**'`, each matched as the whole line: the fail-open file (its `$why`
# free), the base it cannot read or compute (its reason free), and the filters whose patterns
# differ from the base tree's. The fourth, the computed filters copied as they are, is the first
# line of ci_filter_coverage.GENERATED_HEAD, read in widened() after these three (the module
# docstring says why).
FAIL_OPEN = re.compile(r"# FAIL-OPEN: the filters could not be computed \(.*\), so every filter matches every path "
                       r"and every job runs\.")
FORCED_ALL = re.compile(r"# FORCED: every filter matches every path: .+\.")
FORCED_NAMES = re.compile(r"# FORCED: ([\w-]+(?:, [\w-]+)*) differ from the base tree's filters, so each matches "
                          r"every path\.")


def widened(path):
    if not path:
        return None, "FILTERS_FILE is not set, so which filters were widened to every path is unknown"
    try:
        # errors="replace": text-mode readline decodes a whole buffered chunk, so a byte that is
        # not UTF-8 on a later line must not refuse a good first line. On the first line it reads
        # as U+FFFD: one in the fixed text makes the line match no form, and one in a FAIL-OPEN or
        # FORCED line's free reason is accepted as that line (the generator writes only ASCII there).
        with open(path, errors="replace") as fh:
            first = fh.readline().rstrip("\n")
    except OSError as error:
        return None, f"FILTERS_FILE {path} cannot be read ({error.strerror or error}), so which filters were widened to every path is unknown"
    if FAIL_OPEN.fullmatch(first) or FORCED_ALL.fullmatch(first):
        return {"*"}, None
    forced = FORCED_NAMES.fullmatch(first)
    if forced:
        return set(forced.group(1).split(", ")), None
    try:
        from ci_filter_coverage import GENERATED_HEAD
    except Exception as error:  # noqa: BLE001 - any failure to load the engine leaves the header unchecked
        return None, (f"the first line of FILTERS_FILE {path} is no fail-open or FORCED line, and the computed "
                      f"header cannot be checked: importing ci_filter_coverage failed ({type(error).__name__}: "
                      f"{error}), so which filters were widened to every path is unknown")
    if first == GENERATED_HEAD[0]:
        return set(), None
    return None, (f"the first line of FILTERS_FILE {path} is in none of the forms ci-filters-generate.sh writes "
                  f"({first[:160]!r}), so which filters were widened to every path is unknown")


def split(items, op):
    """The operands of `op` among the tokens `items`, outside every parenthesis, a call's among them."""
    parts, depth = [[]], 0
    for kind, value in items:
        if kind == "op" and value == op and depth == 0:
            parts.append([])
            continue
        if kind == "op" and value == "(":
            depth += 1
        elif kind == "op" and value == ")":
            depth -= 1
        parts[-1].append((kind, value))
    return parts


def held_by_event(expression, context):
    """Whether the output's own term turns it off on this event: whether the first of the
    expression's `||` terms to hold, the one whose value GitHub's `||` yields, is
    `<condition> && 'false'` with a condition that reads the event's name and no other context, as
    download_retry's `(github.event_name == 'merge_group' || ...) && 'false'` does."""
    for term in split(tokens(expression), "||"):
        if not truthy(Evaluator(context).evaluate(" ".join(value for _, value in term))):
            continue
        *condition, last = split(term, "&&")
        read = {value.lower() for part in condition for kind, value in part if kind == "name"} - {"true", "false", "null"}
        return bool(condition) and last == [("string", "'false'")] and read == {"github.event_name"}
    return False


MATCHED = {
    True: "its filter was widened to every path, since the filters could not be computed or the change may alter them",
    False: "its paths matched",
    None: "dorny matched its filter, and whether that filter was widened to every path is UNKNOWN (the error above says why)",
}


def line(job, name, runs, event, every_job, wide, paths, carried, by_event, queue_off):
    """The line for one suite, and whether it is an error: what the output decided, with the fact
    that decided it. `by_event` is held_by_event's answer for an output that is false, and
    `queue_off` its answer for the output under a merge group's context."""
    matched = MATCHED[wide]
    if runs:
        if every_job:
            return f"{job}: runs, since this run selects every job", False
        if not paths:
            return f"::error::{job}: output {name} is true and its filter did not match", True
        if event != "pull_request":
            return f"{job}: runs on this {event} run: {matched}", False
        if not carried:
            return f"::error::{job}: output {name} is true on this pull request, which carries no label that runs it", True
        return f"{job}: runs on this head: {matched} and the pull request carries {' and '.join(carried)}", False
    if every_job:
        if by_event:
            return f"{job}: does not run on this {event} run: output {name}'s own term turns it off for this event", False
        return f"::error::{job}: this run selects every job and output {name} is false", True
    if not paths:
        return f"{job}: not selected: its paths did not match", False
    if by_event:
        return (f"{job}: does not run on this {event} run: {matched}, and output {name}'s own term turns it off for "
                f"this event"), False
    if event != "pull_request" or carried:
        held = f" and the pull request carries {' and '.join(carried)}" if carried else ""
        return f"::error::{job}: {matched}{held}, and output {name} is false on this {event} run", True
    kept = (f"{job}: does not run on this head: {matched} and the pull request does not carry lane:{name}, so "
            f"changes holds it back")
    if queue_off:
        return f"{kept}, and no merge group runs it: output {name}'s own term turns it off there", False
    return (f"{kept}; the merge queue runs the suites its own generator selects against its own base, which may "
            f"be fewer than this head's selection"), False


def context_of(event, labels, every_job, filter_outputs):
    """The context the changes job's outputs are evaluated in: the event, the pull request's labels,
    the scope step's every_job and the paths filter's outputs."""
    return {
        "github": {"event_name": event,
                   "event": {"pull_request": {"labels": [{"name": label} for label in labels]}}},
        "steps": {"scope": {"outputs": {"every_job": "true" if every_job else ""}},
                  "filter": {"outputs": filter_outputs}},
    }


def queue_off(document, read, filter_outputs):
    """The held-back outputs (ci_router_outputs.held_back, over `read`, ci-ok's classes) whose own
    term turns them off on a merge group with these paths verdicts (held_by_event), a merge group
    carrying no pull request and so no label: the suites no merge group runs. The line of each
    that a pull request held back says so, here and in ci-ok.sh, rather than that the merge queue
    runs it."""
    outputs = document["jobs"]["changes"]["outputs"]
    queued = context_of("merge_group", [], False, filter_outputs)
    return [name for name in held_back(document, read) if held_by_event(expression_of(outputs[name]), queued)]


def main():
    document = yaml.safe_load(WORKFLOW.read_text())
    outputs = document["jobs"]["changes"]["outputs"]
    filter_outputs = read_json("FILTER", {})
    if sys.argv[1:] == ["--queue-off"]:
        try:
            print(json.dumps(queue_off(document, classes(document), filter_outputs)))
        except Unreadable as refusal:
            print(f"lane-verdicts.py --queue-off cannot read ci-ok's classes off {WORKFLOW}: {refusal}", file=sys.stderr)
            return 2
        except Refused as refusal:
            print(f"lane-verdicts.py --queue-off cannot read the outputs: {refusal}", file=sys.stderr)
            return 2
        return 0
    if sys.argv[1:]:
        print(f"usage: lane-verdicts.py [--queue-off], not {' '.join(sys.argv[1:])}", file=sys.stderr)
        return 2
    event = os.environ.get("GITHUB_EVENT_NAME", "")
    labels = [str(label) for label in read_json("LABELS", [])]
    every_job = os.environ.get("EVERY_JOB", "") == "true"
    widened_names, unknown = widened(os.environ.get("FILTERS_FILE", ""))
    if unknown:
        print(f"::error::lane-verdicts.py: {unknown}")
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
    context = context_of(event, labels, every_job, filter_outputs)
    decided, by_event = {}, {}
    for name in held_back(document, read):
        try:
            expression = expression_of(outputs[name])
            decided[name] = text_of(Evaluator(context).evaluate(expression)) == "true"
            by_event[name] = not decided[name] and held_by_event(expression, context)
        except Refused as refusal:
            print(f"::error::lane-verdicts.py cannot read the output {name}: {refusal}")
            return 1
    try:
        no_queue = set(queue_off(document, read, filter_outputs))
    except Refused as refusal:
        print(f"::error::lane-verdicts.py cannot read the outputs over a merge group: {refusal}")
        return 1
    lowered = {label.lower() for label in labels}
    print("What decided each slow suite on this run (the paths filter's log above says only whether its paths "
          "matched):")
    errors = 1 if unknown else 0
    for name, runs in decided.items():
        carried = [f"lane:{name}"] if f"lane:{name}" in lowered else []
        text, error = line(", ".join(jobs_of.get(name, [name])), name, runs, event, every_job,
                           None if widened_names is None else ("*" in widened_names or name in widened_names),
                           filter_outputs.get(name) == "true", carried, by_event[name], name in no_queue)
        print(text)
        errors += error
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
