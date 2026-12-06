#!/usr/bin/env python3
"""Say, in the changes job's log, what decided each slow suite on this run.

The paths filter's own log prints `Filter <name> = true` for every filter whose paths matched,
which for a slow suite on a pull-request push says the opposite of what the run does:
the suite's output is false and the suite does not run on this head. This step prints one line for
each output of `.github/workflows/ci.yaml#changes` that a pull request holds back
(ci_router_outputs.held_back), the job read as ci.yaml reads it (workflow_paths.router), in the file
ci.yaml's changes job calls for its steps. Whether the line says the suite runs is the output's own
expression, evaluated by ci_router_outputs.Evaluator over what this step is handed; the reason
beside it is a
fact the step is handed too: that the run selects every job, that the scope step selected the
suite, that the filter dorny read was widened to every path, or that the suite's paths matched. A
line that would contradict the output (paths matched on a merge group and the output false, or the
output true on a pull-request push) is written as an `::error::` naming both, as is an output the
evaluator cannot read. Apart from those it writes no annotation: ci-ok's notice names the suites a
run held back (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite).

Whether a filter was widened is read from the first line of the file the paths-filter step read,
which must be, as a whole line, one of the four ci-filters-generate.sh writes (FAIL_OPEN,
FORCED_ALL, FORCED_NAMES, and the computed filters' own header): the fail-open line and the
every-filter FORCED line (every filter), the FORCED line naming the filters that differ from the
base tree's (those), or the computed header (nothing widened). A file that cannot be read, a
first line in no such form, or a computed header that cannot be checked because
ci_filter_coverage does not import, is an `::error::` and exit 1, and each line that would say
its paths matched says instead that whether its filter was widened is UNKNOWN.

The computed header is the first line of ci_filter_coverage.GENERATED_HEAD, its owner's text, and
it is imported only when the first line is none of the other three forms.
The fail-open file is what ci-filters-generate.sh writes when the filter engine fails.
This script reads the fail-open and FORCED forms without importing ci_filter_coverage, provided
its own dependencies can load, including workflow_paths, imported here and by ci_router_outputs.
The engine also imports workflow_paths; a broken shared reader dependency can prevent this
script from writing a statement, so not every engine import failure leaves it able to run.
A computed header is written only by an engine that ran; if importing GENERATED_HEAD still
fails, that is the `::error::` above, never a header taken on trust.

ci-router-outputs.test.sh hands the script the env the changes job's step evaluates to, checks that
its FILTERS_FILE is the file the paths-filter step reads, feeds it files ci-filters-generate.sh
itself wrote, and holds each line to the output it is about.

Its inputs, from the step's env: GITHUB_EVENT_NAME, as Actions sets it; SCOPE,
`toJSON(steps.scope.outputs)`; FILTERS_FILE, the filters file the paths-filter step read; FILTER,
`toJSON(steps.filter.outputs)`. The job each output selects is read off ci.yaml's own jobs
(ci_ok_classes.py, the reading ci-ok makes); an output no class maps, as `dispatch_references`, is
named by the job whose `if:` tests it for `'true'`. The two browser previews' jobs start on a pull
request alone, so on any other event a preview's line says that its rows run in the full lane where
that lane runs, and that it does not run elsewhere; on a pull request its held-back line says that a
request of `dispatch-browser` runs the full lane, which supplies its rows. A changes job router
refuses is an `::error::` and exit 1.

Run from anywhere: .github/scripts/lane-verdicts.py"""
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
from ci_router_outputs import Evaluator, Refused, expression_of, held_back, text_of  # noqa: E402
from workflow_paths import RouterUnreadable, router  # noqa: E402

WORKFLOW = Path(__file__).resolve().parent.parent / "workflows" / "ci.yaml"
# The browser previews' outputs: their rows run in the full lane, and a request of either is refused.
PREVIEWS = ("dispatch_browser_pr", "dispatch_references")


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


MATCHED = {
    True: "its filter was widened to every path, since the filters could not be computed or the change may alter them",
    False: "its paths matched",
    None: "dorny matched its filter, and whether that filter was widened to every path is UNKNOWN (the error above says why)",
}


def line(job, name, runs, event, every_job, scoped, wide, paths):
    """The line for one suite, and whether it is an error: what the output decided, with the fact
    that decided it."""
    matched = MATCHED[wide]
    if runs:
        if every_job and scoped:
            return f"{job}: runs, since this run selects every job", False
        if scoped:
            return f"{job}: runs, since the scope step selected {name}", False
        if not paths:
            return f"::error::{job}: output {name} is true and its filter did not match", True
        if event != "pull_request":
            return f"{job}: runs on this {event} run: {matched}", False
        return f"::error::{job}: output {name} is true on this pull request, where changes holds slow suites back", True
    if every_job:
        return f"::error::{job}: this run selects every job and output {name} is false", True
    if scoped:
        return f"::error::{job}: the scope step selected {name} and output {name} is false", True
    if not paths:
        return f"{job}: not selected: its paths did not match", False
    if event != "pull_request":
        return f"::error::{job}: {matched}, and output {name} is false on this {event} run", True
    if name in PREVIEWS:
        request = ("`gh workflow run ci.yaml --ref <branch> -f job=dispatch-browser -f pull-request=<n> "
                   "-f head-sha=<sha> -f issue=<key> -f check=<id>` at this head runs the full lane, which "
                   "supplies its rows, for a check that names `dispatch-browser / <leg>`")
    else:
        request = (f"request it at this head with `gh workflow run ci.yaml --ref <branch> -f job={job} "
                   f"-f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>`")
    return (f"{job}: does not run on this head: {matched}, so changes holds it back on pull-request pushes "
            f"({request}); the merge queue runs the suites its own generator selects against its own base, "
            f"which may be fewer than this head's selection"), False


def main():
    event = os.environ.get("GITHUB_EVENT_NAME", "")
    scope_outputs = read_json("SCOPE", {})
    filter_outputs = read_json("FILTER", {})
    every_job = scope_outputs.get("every_job") == "true"
    widened_names, unknown = widened(os.environ.get("FILTERS_FILE", ""))
    if unknown:
        print(f"::error::lane-verdicts.py: {unknown}")
    document = yaml.safe_load(WORKFLOW.read_text())
    try:
        outputs = router(WORKFLOW).outputs
    except RouterUnreadable as refusal:
        print(f"::error::lane-verdicts.py cannot read the changes job's outputs as {WORKFLOW} reads them, so it "
              f"cannot say what decided any slow suite: {refusal}")
        return 1
    # ci-ok's classes name each judged job. An exempt preview's own positive output test below
    # names its job without adding it to ci-ok's verdict.
    try:
        read = classes(document)
    except Unreadable as refusal:
        print(f"::error::lane-verdicts.py cannot read ci-ok's classes off {WORKFLOW}, so it cannot say which "
              f"job each output selects: {refusal}")
        return 1
    jobs_of = {}
    for job, output in read["selected_by"].items():
        jobs_of.setdefault(output, []).append(job)
    context = {
        "github": {"event_name": event},
        "steps": {"scope": {"outputs": scope_outputs},
                  "filter": {"outputs": filter_outputs}},
    }
    decided = {}
    for name in held_back(outputs):
        try:
            decided[name] = text_of(Evaluator(context).evaluate(expression_of(outputs[name]))) == "true"
        except Refused as refusal:
            print(f"::error::lane-verdicts.py cannot read the output {name}: {refusal}")
            return 1
    print("What decided each slow suite on this run (the paths filter's log above says only whether its paths "
          "matched):")
    errors = 1 if unknown else 0
    for name, runs in decided.items():
        if name not in jobs_of:
            jobs_of[name] = [job for job, spec in document["jobs"].items()
                             if re.search(r"needs\.changes\.outputs\." + re.escape(name) + r"\s*==\s*'true'",
                                          str(spec.get("if", "")))] or [name]
        jobs = ", ".join(jobs_of[name])
        if name in PREVIEWS and event != "pull_request":
            if decided.get("dispatch_browser"):
                print(f"{jobs}: rows run in the full dispatch-browser lane on this {event} run")
            else:
                print(f"{jobs}: does not run on this {event} run: its job starts on a pull request alone")
            continue
        text, error = line(jobs, name, runs, event, every_job,
                           bool(scope_outputs.get(name)),
                           None if widened_names is None else ("*" in widened_names or name in widened_names),
                           filter_outputs.get(name) == "true")
        print(text)
        errors += error
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
