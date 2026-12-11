#!/usr/bin/env bash
# The answer of ci.yaml's first job (`changes`): which jobs of .github/workflows/ci.yaml a run
# starts, which of each job's units run, and on which targets. Nothing here reads a path list of
# this repository's own: a job runs because the tool reached one of its targets, or because one of
# the cases below runs it whole.
#
# A job's units are written in the workflows, in the env: of the sub-job that runs each
# (.github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel): BAZEL_UNIT is
# `<ci.yaml job id>/<unit>[<legs>]` ([1] when it has no brackets) and BAZEL_TARGETS its Bazel
# target patterns, a leading - subtracting; BAZEL_UNIT_<n> and BAZEL_TARGETS_<n>, n from 2 to 9,
# are further units of the same sub-job. They are read at the head, from every workflow ci.yaml's
# jobs call (and the workflows those call) and from ci.yaml's own jobs.
#
# THE VERBS, in the order the first job runs them.
#
#   event-fields
#       Prints, as one JSON object, the fields of the event this script and its harness read
#       (the artifact event-fields): event_name, ref and sha, the merge group's base_sha and
#       head_sha (a record: the plan measures a group from BASE, never from that base_sha), the
#       pull request's number, draft, base sha and label names, the
#       workflow_dispatch inputs, and selects_as_pull_request. That is true on a pull_request
#       event and on a dispatch that gives the as-pull-request-labels input a list of label names,
#       `[]` among them, and false on every other event: such a dispatch selects as a pull request
#       with those labels, none for `[]` (.github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request),
#       and its pull_request field holds them, with no number and no base. This verb is the one
#       reader of that input.
#       It refuses an input that is no JSON array of label names, and one given beside every-job,
#       two-builds-previous or formal-models-deep, on main, or on a ref that is no branch: each of
#       those selects every job, the two-build job alone or formal-models alone, which no pull
#       request does. Where $GITHUB_OUTPUT is
#       set it writes `pull_request` (true, or empty) and `labels` (the labels as JSON, [] on a run
#       that does not select as a pull request) there: the outputs that ci.yaml's label terms and
#       its pull-request gates read.
#       It reads $GITHUB_EVENT_PATH, $GITHUB_EVENT_NAME, $GITHUB_REF and $GITHUB_SHA, as Actions
#       sets them; the first job uploads the object as event-fields.
#
#   plan
#       Decides, before any Bazel step, how the run answers, and writes `mode`, `query`, `base`
#       and `head` to $GITHUB_OUTPUT and plan.json to $BAZEL_SELECT_DIR. The modes, in the order
#       they are tested:
#         two-builds   TWO_BUILDS_ALONE is set (a workflow_dispatch naming two-builds-previous):
#                      the two-build job alone, whole, and no Bazel at all.
#         formal-models
#                      FORMAL_MODELS_ALONE is set (a workflow_dispatch of a branch or of main with
#                      formal-models-deep): the formal-models job alone, whole, and no Bazel at
#                      all (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth).
#         every-job    EVERY_JOB is set (schedule, a dispatch of main, every-job, a dispatch of a
#                      ref that is no branch): every job, whole, and no Bazel at all.
#         no-workspace the base holds no MODULE.bazel (a base older than the Bazel workspace):
#                      every job, whole, no query, and no selector_failed.
#         bazel-version
#                      the base's .bazelversion and the head's pin different Bazel versions: every
#                      job, whole, no query, and no selector_failed. bazel-diff would hash the base
#                      with the base's Bazel, which is not the one .github/actions/setup-bazel
#                      verified: setup-bazel holds bazelisk to the digest of the head's Bazel alone,
#                      so bazelisk's download of the base's fails, and with it the query.
#         workflow     a merge group that changes any file under .github/workflows/, in its own
#                      entry or in one ahead of it (the diff runs from BASE), or a pull request
#                      (and its pull_request_review run, and a dispatch of a branch) that
#                      changes .github/workflows/ci.yaml: every job, whole, no query.
#         query        bazel-diff between the base and the head (bazel/affected.sh).
#                      On a pull-request-like run, each job whose own workflow (the file it
#                      calls, or one that file calls) changed runs whole as well.
#       `query` is true in the query mode, the one mode that calls Bazel: the first job sets Bazel
#       up and runs bazel-diff only there, and the other modes answer from the workflows' units as
#       written. The graph checks (the Gazelle diff and bazel/test-inventory.sh) run in lint.
#       The workflow rule reads the change's file list under .github/workflows/ alone: a workflow
#       is no input of the targets that run the job it defines.
#       Env: EVENT_FIELDS (the file event-fields wrote), BASE, HEAD, EVERY_JOB,
#       TWO_BUILDS_ALONE, FORMAL_MODELS_ALONE. BASE is the commit ci.yaml's base step found: on a
#       merge group main's
#       commit under the group, never the event's base_sha, the head of the group ahead, so a
#       group's change holds every entry ahead of it
#       (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). The base is fetched
#       where the checkout lacks it.
#
#   answer
#       Writes the outputs, and the files of the artifact bazel-reached under
#       $BAZEL_REACHED_DIR, and answer.json under $BAZEL_SELECT_DIR (lane-verdicts.py reads it).
#       Outputs (to $GITHUB_OUTPUT): one `true`/`false` per output of ci.yaml's changes job that
#       reads steps.select.outputs.<name>: a job's own output, the one ci-ok reads the job as
#       selected by (`selected_by` of .github/scripts/ci-ok-classes.jq, read through
#       ci_ok_classes.py as lane-verdicts.py and ci_router_outputs.py read it), is true when any
#       unit of a job it selects is listed below, and a step gate's output (one that selects no
#       job, such as go_notices) is true when the unit named after it, its `_` as `-`, is listed;
#       `bazel_units`, `{"<job>": {"<unit>": [<leg>, ...]}}`, every unit that runs and the legs that
#       have targets; and `selector_failed`. The label terms stay in ci.yaml's expressions:
#       these values are the tool's answer before them.
#       In the query mode a unit runs on the tests bazel-diff reached among
#       `tests(<its patterns>)` (bazel query), and a unit of no test (a build unit) on the
#       targets it reached among the patterns themselves. A job whose step files,
#       //.github/ci/jobs:<job>_steps, are reached runs all its units whole, since its own steps
#       changed; a unit that names its own step target (`//.github/ci/jobs:<name>_steps`) and has it
#       reached runs that unit whole on all its legs while every other unit of the job is decided
#       as before. A unit's reached labels, sorted, are split across its legs in contiguous runs of
#       equal count (no label dropped); a whole unit's file is the line `whole` and then its
#       patterns, and each of its legs takes its share when it expands them (the `leg` verb).
#       Any failure (a step of the plan's that did not succeed, a query that failed, a unit that
#       cannot be read, ci-ok's classes that cannot be read off ci.yaml, a job an output selects
#       that names no unit) fails open: every job true, every unit whole, and selector_failed=true,
#       which ci-ok fails.
#       Env: OUTCOMES, the outcome of each step the plan ran, as `<step>=<outcome>` words (plan,
#       and in the query mode setup and affected); BAZEL_AFFECTED_DIR, where bazel/affected.sh
#       left reached.txt (its stdout) and bazel-diff.txt (the tool's raw answer).
#
#   report-selection
#       Observes answer.json and the tested graph without selecting again. Writes selection.json,
#       a complete snapshot array per declared configuration set: tested tree, compared base,
#       universe with tags, reached targets, explicit complement and producer, the job that wrote
#       it. Reads comparison.json's comparison_head, recorded by edited-migrations-base.sh; a
#       missing observation refuses only this best-effort report. Outputs selection_report with
#       the JSON file's path.
#       Env: CHECK_RUN_ID, the job's own check run (`${{ job.check_run_id }}`), beside the
#       runner's GITHUB_JOB, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT: the producer. ci.yaml's
#       selection-report job sends the snapshot unchanged, and Dispatch reads the check run alone
#       and takes the job, run and attempt from GitHub's record of it
#       (.github/ci-notes/ci.md#the-selection-report-relay).
#
#   leg <file> <legs> <leg> <command>
#       The targets one leg of a unit runs, one a line: the file's labels as the first job wrote
#       them, or, for a `whole` file, the leg's share of `tests(<patterns>)` (command test) or the
#       patterns themselves on leg 1 (command build). .github/actions/bazel-test runs it.
#
#   units
#       Prints, as one JSON object, the units as the answer reads them, each with where it runs:
#       `{"<job>": {"<unit>": {"legs": n, "patterns": [...], "runs": [...]}}}`, where each run is
#       a sub-job that writes the unit, with its workflow, its job id, its `runs-on`, whether it
#       sets Bazel up (.github/actions/setup-bazel), and each .github/actions/bazel-test step of
#       it that runs the unit, with its command and its flags as words (a step with `list-only`
#       only reads the leg's targets, and is not one). It is the one reader of
#       the units for the other readers too, each of which runs this verb:
#       .github/scripts/ci-bazel-jobs.test.sh holds the jobs to them,
#       .github/scripts/go_name_lists.py holds the race units' packages to a plain run of their
#       plain-only tests, bazel/coverage-list.py --from-graph reads the tag sets and race flag
#       each unit's steps give its targets, and bazel/cache-fill.sh builds each job's units where
#       they run.
#       Finite matrices produce one run per concrete runner shape, using ci_router_outputs'
#       expression evaluator. A bazel-test call's changes and leg select work at runtime, not
#       its runner/cache/configuration shape. Runtime-selected axes used only there stay in
#       unresolved_matrix; an unknown runner, cache key or configuration fails the inventory
#       instead of dropping a cache user.
#       Each run also reports its concrete matrix and setup_bazel_calls: each call's evaluated
#       job, raw restore_cache and raw restore_disk_cache flags. The run-level restore_cache
#       retains the cache fill's existing meaning (any call with restore-cache enabled).
#
# BAZEL names the Bazel command (default: bazel). BAZEL_SELECT_DIR, BAZEL_REACHED_DIR and
# BAZEL_AFFECTED_DIR default to bazel-select, bazel-reached and bazel-affected under
# $RUNNER_TEMP (or $TMPDIR). Run from the root of the checkout at the head. Its harness is
# bazel/bazel-select.test.sh.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
temp=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
export BAZEL=${BAZEL:-bazel}
export BAZEL_SELECT_DIR=${BAZEL_SELECT_DIR:-$temp/bazel-select}
export BAZEL_REACHED_DIR=${BAZEL_REACHED_DIR:-$temp/bazel-reached}
export BAZEL_AFFECTED_DIR=${BAZEL_AFFECTED_DIR:-$temp/bazel-affected}
export FETCH_IF_SHALLOW="$script_dir/../.github/scripts/fetch-depth-if-shallow.sh"

verb=${1:-}
case "$verb" in
  event-fields)
    : "${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH names the event payload}"
    if ! fields=$(jq -c --arg event "${GITHUB_EVENT_NAME:?}" --arg ref "${GITHUB_REF:-}" --arg sha "${GITHUB_SHA:-}" '
      def refused($why): error("as-pull-request-labels \($why)");
      (.inputs // {}) as $inputs
      | ($inputs["as-pull-request-labels"] // "" | tostring) as $given
      | (if $event != "workflow_dispatch" or ($given | test("^\\s*$")) then null
         # Collect the parse result before binding it: jq 1.6 otherwise catches downstream
         # refusal errors here as if fromjson had failed.
         else ($given | [try fromjson catch null][0]) as $labels
         | if ($labels | type) != "array" or any($labels[]; type != "string") then
             refused("is \($given | tojson), which is no JSON array of label names")
           elif ($inputs["every-job"] | tostring) == "true" then
             refused("and every-job are given together: a pull request never selects every job")
           elif ($inputs["two-builds-previous"] // "" | tostring) != "" then
             refused("and two-builds-previous are given together: a pull request never runs the two-build job alone")
           elif ($inputs["formal-models-deep"] | tostring) == "true" then
             refused("and formal-models-deep are given together: a pull request never runs formal-models alone")
           elif $ref == "refs/heads/main" then
             refused("is given on a dispatch of main, which selects every job: dispatch a branch")
           elif ($ref | startswith("refs/heads/") | not) then
             refused("is given on \($ref), which is no branch and so selects every job: dispatch a branch")
           else $labels end
         end) as $dispatched
      | {
          event_name: $event,
          ref: $ref,
          sha: $sha,
          merge_group: (if .merge_group then {base_sha: .merge_group.base_sha, head_sha: .merge_group.head_sha} else null end),
          pull_request: (if .pull_request then {number: .pull_request.number, draft: .pull_request.draft,
              base_sha: .pull_request.base.sha, labels: [.pull_request.labels[]?.name]}
            elif $dispatched then {number: null, draft: false, base_sha: null, labels: $dispatched}
            else null end),
          selects_as_pull_request: ($event == "pull_request" or $dispatched != null),
          inputs: (.inputs // null)
        }' "$GITHUB_EVENT_PATH" 2>&1); then
      echo "::error::bazel/bazel-select.sh event-fields: $(sed -E 's/^jq: error \(at [^)]*\): //' <<<"$fields")" >&2
      exit 1
    fi
    printf '%s\n' "$fields"
    if [ -n "${GITHUB_OUTPUT:-}" ]; then
      jq -r 'if .selects_as_pull_request then "pull_request=true", "labels=\(.pull_request.labels | tojson)"
        else "pull_request=", "labels=[]" end' <<<"$fields" >> "$GITHUB_OUTPUT"
    fi
    exit 0
    ;;
  plan | answer | leg | units | report-selection) ;;
  *)
    echo "usage: bazel/bazel-select.sh event-fields | plan | answer | report-selection | leg <file> <legs> <leg> <command> | units" >&2
    exit 2
    ;;
esac

# The patterns' reader and `bazel query` are bazel_patterns.py's, beside this script; ci-ok's classes
# of ci.yaml's jobs, which say the job each output selects, are .github/scripts/ci_ok_classes.py's.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir:$script_dir/../.github/scripts${PYTHONPATH:+:$PYTHONPATH}" exec python3 - "$@" <<'PY'
import json
import os
import re
import subprocess
import sys
from pathlib import Path

import yaml

import bazel_patterns
from bazel_patterns import Graph, expression

SELECT_DIR = Path(os.environ["BAZEL_SELECT_DIR"])
REACHED_DIR = Path(os.environ["BAZEL_REACHED_DIR"])
AFFECTED_DIR = Path(os.environ["BAZEL_AFFECTED_DIR"])
CI = Path(".github/workflows/ci.yaml")
WORKFLOWS = ".github/workflows/"
BAZEL_VERSION = ".bazelversion"
UNIT = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)(?:\[([1-9][0-9]*)\])?")
UNIT_KEY = re.compile(r"BAZEL_UNIT(_[2-9])?")
MACHINERY = {"bazel_units", "selector_failed"}
STEPS_PREFIX = "//.github/ci/jobs:"
STEPS_SUFFIX = "_steps"
RUN_SHAPE_FIELDS = {
    "setup-bazel": {"job": "", "restore-cache": "true", "restore-disk-cache": "true"},
    "bazel-test": {"job": None, "unit": "", "list-only": "false", "command": "test", "flags": ""},
}
BARE_FLAG_EXPRESSION = re.compile(r"(?<!\S)\$\{\{")


def is_steps_target(label):
    return label.startswith(STEPS_PREFIX) and label.endswith(STEPS_SUFFIX)


class Failed(Exception):
    """The first job cannot answer, so the selector fails open."""


def output(pairs):
    """name=value lines to $GITHUB_OUTPUT, or to stdout where it is unset."""
    lines = "".join(f"{name}={value}\n" for name, value in pairs)
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as handle:
            handle.write(lines)
    else:
        sys.stdout.write(lines)


def git(*args, check=True):
    done = subprocess.run(["git", *args], capture_output=True, text=True)
    if check and done.returncode != 0:
        raise Failed(f"git {' '.join(args)} exited {done.returncode}: {done.stderr.strip()}")
    return done


def pinned_bazel(commit):
    """The Bazel version the commit's .bazelversion pins (its text, less the white space around it),
    or None where the commit holds no .bazelversion."""
    done = git("show", f"{commit}:{BAZEL_VERSION}", check=False)
    return done.stdout.strip() if done.returncode == 0 else None


def load(path):
    try:
        return yaml.safe_load(Path(path).read_text()) or {}
    except (OSError, yaml.YAMLError) as error:
        raise Failed(f"{path} cannot be read: {error}") from error


def called(path, seen=None):
    """The workflow files a job that calls <path> runs: <path> and every file it calls in turn."""
    seen = set() if seen is None else seen
    if path in seen:
        return seen
    seen.add(path)
    for job in (load(path).get("jobs") or {}).values():
        uses = str((job or {}).get("uses", ""))
        if uses.startswith("./" + WORKFLOWS):
            called(uses[2:], seen)
    return seen


def jobs_of_ci():
    return load(CI).get("jobs") or {}


def job_workflows():
    """Each job of ci.yaml and the workflow files it runs: ci.yaml for an inline job, else the
    file it calls and the files that one calls."""
    found = {}
    for job_id, job in jobs_of_ci().items():
        uses = str((job or {}).get("uses", ""))
        found[job_id] = called(uses[2:]) if uses.startswith("./" + WORKFLOWS) else {str(CI)}
    return found


def caller_inputs(path, owner):
    """Workflow-call inputs on each path from this CI job to the unit's workflow.

    Runtime inputs are absent from the static context, not expression strings masquerading as
    values. Reading one refuses evaluation; only runner/cache/configuration reads must resolve.
    """
    from ci_router_outputs import workflow_inputs

    if str(path) == str(CI):
        return [{}]
    found = []

    def visit(caller, inputs, seen):
        uses = str(caller.get("uses", ""))
        if not uses.startswith("./" + WORKFLOWS) or uses[2:] in seen:
            return
        destination = uses[2:]
        document = load(destination)
        passed = workflow_inputs(document, caller.get("with") or {}, {"inputs": inputs})
        if destination == str(path):
            found.append(passed)
        else:
            for child in (document.get("jobs") or {}).values():
                visit(child or {}, passed, seen | {destination})

    visit(jobs_of_ci()[owner], {}, set())
    if not found:
        raise Failed(f"{owner}: no workflow_call path reaches {path}")
    return found


def run_contexts(path, sub, owner):
    """Finite matrix shapes, keeping irrelevant runtime-selected leg axes symbolic."""
    from ci_router_outputs import Evaluator, Refused, Unknown, resolved_matrix

    # Track only the inputs run_of reads. In particular, bazel-test's changes and leg choose
    # work on this run; they cannot change its runner, cache ownership or build configuration.
    shape = [sub.get("runs-on", "")]
    for step in sub.get("steps") or []:
        if not isinstance(step, dict):
            continue
        uses = str(step.get("uses", ""))
        for action, fields in RUN_SHAPE_FIELDS.items():
            if uses.endswith(f"/actions/{action}"):
                shape.extend((step.get("with") or {}).get(field, "") for field in fields)
                break
    needed = set(re.findall(r"\bmatrix\.([A-Za-z0-9_-]+)", json.dumps(shape), re.I))
    for inputs in caller_inputs(path, owner):
        context = {"inputs": inputs}
        try:
            variants, unresolved = resolved_matrix((sub.get("strategy") or {}).get("matrix", {}), Evaluator(context))
        except Refused as error:
            raise Failed(f"{path}: cannot resolve a run-shape matrix: {error}") from error
        for key in needed:
            if key in unresolved:
                raise Failed(f"{path}: matrix.{key} affects the run shape but cannot be resolved: {unresolved[key]!r}")
        for row in variants:
            runtime = dict(unresolved)
            if isinstance(row, Unknown):
                runtime["matrix"] = row.description
            else:
                runtime.update({key: value.description for key, value in row.items()
                                if isinstance(value, Unknown) and key not in runtime})
            yield {**context, "matrix": row}, runtime


def read_units(runs=None):
    """{job: {unit: {"legs": n, "patterns": [...]}}} from every BAZEL_UNIT the workflows of
    ci.yaml's jobs write (the header says how), each checked: the job it names is a job of ci.yaml that
    runs that workflow, its targets are not empty, and one unit is written one way. Where runs is
    a dict, it gets {job: {unit: [run, ...]}}, each sub-job that writes the unit (run_of), and each
    bazel-test step is checked to run a unit its sub-job's BAZEL_UNIT names."""
    workflows = job_workflows()
    units, problems = {}, []
    for path in sorted(set().union(*workflows.values())):
        for sub_id, sub in (load(path).get("jobs") or {}).items():
            env = (sub or {}).get("env") or {}
            declared = set()
            for key, value in env.items():
                own = UNIT_KEY.fullmatch(str(key))
                if not own:
                    continue
                where = f"{path} job {sub_id} {key}"
                match = UNIT.fullmatch(str(value).strip())
                if not match:
                    problems.append(f"{where} is {value!r}, which is no <ci.yaml job>/<unit>[<legs>]")
                    continue
                job, unit, legs = match.group(1), match.group(2), int(match.group(3) or 1)
                declared.add(unit)
                patterns = str(env.get("BAZEL_TARGETS" + (own.group(1) or ""), "")).split()
                if job not in workflows or path not in workflows[job]:
                    problems.append(f"{where} names {job}, which is no job of {CI} that runs {path}")
                    continue
                if not patterns or all(p.startswith("-") for p in patterns):
                    problems.append(f"{where}: its BAZEL_TARGETS names no target")
                    continue
                entry = {"legs": legs, "patterns": patterns}
                earlier = units.setdefault(job, {}).get(unit)
                if earlier is not None and earlier != entry:
                    problems.append(f"{where} writes {job}/{unit} again, and otherwise than before")
                    continue
                units[job][unit] = entry
                if runs is not None:
                    runs.setdefault(job, {}).setdefault(unit, []).extend(
                        run_of(path, sub_id, sub, unit, job, context, unresolved)
                        for context, unresolved in run_contexts(path, sub, job)
                    )
            if runs is not None:
                # A bazel-test step must run a unit that a BAZEL_UNIT of its own sub-job names:
                # if the step's if: reads the unit in bazel_units, the step never runs; if it has
                # no if:, it finds no leg file and no unit to run whole, and fails.
                for step in (sub or {}).get("steps") or []:
                    if not isinstance(step, dict) or not str(step.get("uses", "")).endswith("/actions/bazel-test"):
                        continue
                    unit = str((step.get("with") or {}).get("unit", ""))
                    if unit not in declared:
                        problems.append(f"{path} job {sub_id} runs .github/actions/bazel-test for unit {unit!r}, "
                                        "which no BAZEL_UNIT of the job names")
    if problems:
        raise Failed("the units cannot be read: " + "; ".join(problems))
    return units


def run_of(path, sub_id, sub, unit, owner, context, unresolved):
    """One concrete runner/cache/configuration shape of a sub-job's unit."""
    from ci_router_outputs import Evaluator, Refused, Unknown, input_enabled, interpolate

    def value(text, strict=True):
        try:
            return str(interpolate(text, Evaluator(context)))
        except Refused as error:
            if strict:
                raise Failed(f"{path} job {sub_id}: cannot resolve run shape {text!r}: {error}") from error
            return str(text)

    def fields_of(step, action):
        given = step.get("with") or {}
        return {name: given.get(name, owner if default is None else default)
                for name, default in RUN_SHAPE_FIELDS[action].items()}

    steps = [step for step in (sub.get("steps") or []) if isinstance(step, dict)]
    setup_steps = [step for step in steps if str(step.get("uses", "")).endswith("/actions/setup-bazel")]
    setup_calls = []
    for step in setup_steps:
        given = fields_of(step, "setup-bazel")
        setup_calls.append({"job": value(given["job"]),
                            "restore_cache": input_enabled(value(given["restore-cache"])),
                            "restore_disk_cache": input_enabled(value(given["restore-disk-cache"]))})
    runs_unit = []
    for step in steps:
        if not str(step.get("uses", "")).endswith("/actions/bazel-test"):
            continue
        given = fields_of(step, "bazel-test")
        if (value(given["unit"]) == unit
                and value(given["job"]) == owner
                and value(given["list-only"]).strip().lower() != "true"):
            flags = str(given["flags"] or "")
            # Runtime test filters do not change cache-fill's build configuration. A dynamic
            # configuration, matrix value or whole flags token can, and must resolve.
            strict = ("matrix." in flags or bool(re.search(r"--config=\S*\$\{\{", flags))
                      or bool(BARE_FLAG_EXPRESSION.search(flags)))
            flags = value(flags, strict=strict)
            if BARE_FLAG_EXPRESSION.search(flags):
                raise Failed(f"{path} job {sub_id}: flags still contain an unresolved expression: {flags!r}")
            runs_unit.append({"command": value(given["command"] or RUN_SHAPE_FIELDS["bazel-test"]["command"]),
                              "flags": flags.split()})
    matrix = context["matrix"]
    concrete = {key: value for key, value in matrix.items() if not isinstance(value, Unknown)} if isinstance(matrix, dict) else {}
    return {"workflow": str(path), "job": sub_id, "runs_on": value(sub.get("runs-on", "")),
            "matrix": concrete, "unresolved_matrix": unresolved,
            "setup_bazel": bool(setup_steps), "restore_cache": any(call["restore_cache"] for call in setup_calls),
            "setup_bazel_calls": setup_calls, "steps": runs_unit}

def answered_outputs():
    """The outputs of the changes job this script answers, in the file's order."""
    from ci_ok_classes import select_reads

    changes = (jobs_of_ci().get("changes") or {}).get("outputs") or {}
    answered = []
    for value in changes.values():
        for read in sorted(select_reads(str(value))):
            if read not in answered and read not in MACHINERY:
                answered.append(read)
    return answered


def selections(answered):
    """{output: [job, ...]}: the jobs each answered output selects, as ci-ok reads them
    (`selected_by` of .github/scripts/ci-ok-classes.jq, through ci_ok_classes.py), so this answer
    and ci-ok's verdict never read a job's output two ways. An answered output that selects no job
    is a step gate."""
    # Imported here and not above: the answer alone reads the classes, and the leg and units verbs,
    # which .github/actions/bazel-test runs in every job, read no file of .github/scripts.
    from ci_ok_classes import Unreadable, classes

    try:
        selected_by = classes(load(CI))["selected_by"]
    except Unreadable as error:
        raise Failed(f"ci-ok's classes cannot be read off {CI}: {error}") from error
    selects = {}
    for job_id, output in selected_by.items():
        output = output.lower()
        if output in answered:
            selects.setdefault(output, []).append(job_id)
    return selects


def query(text):
    """The labels bazel query prints for text, sorted and each once; Failed where it fails."""
    try:
        return sorted(set(bazel_patterns.query(text)))
    except bazel_patterns.QueryFailed as error:
        raise Failed(str(error)) from error


def share(labels, legs, leg):
    """Leg <leg> (from 1) of <legs> contiguous runs of equal count, the first ones one longer."""
    used = min(legs, len(labels))
    if leg > used:
        return []
    base, extra = divmod(len(labels), used)
    start = (leg - 1) * base + min(leg - 1, extra)
    return labels[start:start + base + (1 if leg <= extra else 0)]


def labels_in(path):
    try:
        text = Path(path).read_text()
    except OSError as error:
        raise Failed(f"{path} cannot be read: {error}") from error
    return {line.strip() for line in text.splitlines() if line.strip() and not line.startswith("#")}


# ------------------------------------------------------------------ plan
def plan():
    fields = json.loads(Path(os.environ["EVENT_FIELDS"]).read_text())
    event = fields.get("event_name") or ""
    two_builds = bool(os.environ.get("TWO_BUILDS_ALONE"))
    formal_models = bool(os.environ.get("FORMAL_MODELS_ALONE"))
    every_job = bool(os.environ.get("EVERY_JOB"))
    base = os.environ.get("BASE", "")
    head = os.environ.get("HEAD", "")
    record = {"event": event, "base": base, "head": head, "whole_jobs": {}, "changed_workflows": []}
    if two_builds:
        record.update(mode="two-builds", why="two-builds-previous runs the two-build job alone")
    elif formal_models:
        record.update(mode="formal-models", why="formal-models-deep runs the formal-models job alone")
    elif every_job:
        record.update(mode="every-job", why="this run selects every job")
    else:
        if not base or not head:
            raise Failed(f"this {event} run names no base or no head (base {base!r}, head {head!r})")
        if git("cat-file", "-e", f"{base}^{{commit}}", check=False).returncode != 0:
            fetched = subprocess.run([os.environ["FETCH_IF_SHALLOW"], "--depth=1", "--no-tags", "origin", base],
                                     capture_output=True, text=True)
            if fetched.returncode != 0:
                raise Failed(f"the base {base} is not in the checkout and cannot be fetched: {fetched.stderr.strip()}")
        base = record["base"] = git("rev-parse", f"{base}^{{commit}}").stdout.strip()
        head = record["head"] = git("rev-parse", f"{head}^{{commit}}").stdout.strip()
        changed = [line for line in git("diff", "--name-only", base, head, "--", WORKFLOWS).stdout.splitlines() if line]
        record["changed_workflows"] = changed
        pull_request_like = event != "merge_group"
        base_bazel, head_bazel = pinned_bazel(base), pinned_bazel(head)
        if git("cat-file", "-e", f"{base}:MODULE.bazel", check=False).returncode != 0:
            record.update(mode="no-workspace",
                          why=f"the base {base[:12]} holds no MODULE.bazel, so there is no graph to compare the head with")
        elif base_bazel != head_bazel:
            record.update(mode="bazel-version",
                          why=f"{BAZEL_VERSION} pins Bazel {base_bazel or 'in no file'} at the base and "
                              f"{head_bazel or 'in no file'} at the head, and bazel-diff would hash the base with "
                              "the base's Bazel, which is not the one setup-bazel verified")
        elif event == "merge_group" and changed:
            record.update(mode="workflow", why=f"this merge group changes {', '.join(changed)} under {WORKFLOWS}")
        elif pull_request_like and str(CI) in changed:
            record.update(mode="workflow", why=f"this change edits {CI}")
        else:
            record.update(mode="query", why="bazel-diff between the base and the head")
            if pull_request_like:
                for job_id, files in job_workflows().items():
                    hit = sorted(set(changed) & (files - {str(CI)}))
                    if hit:
                        record["whole_jobs"][job_id] = f"{', '.join(hit)}, which runs this job, changed"
    SELECT_DIR.mkdir(parents=True, exist_ok=True)
    (SELECT_DIR / "plan.json").write_text(json.dumps(record, indent=2) + "\n")
    mode = record["mode"]
    print(f"bazel-select plan: {mode}: {record['why']}")
    for job_id, why in record["whole_jobs"].items():
        print(f"bazel-select plan: {job_id} runs whole: {why}")
    output([("mode", mode), ("query", "true" if mode == "query" else ""),
            ("base", record["base"]), ("head", record["head"])])


# ------------------------------------------------------------------ answer
# The modes that run one job alone, whole, each with the output that selects that job: the
# two-build job for two-builds-previous, and formal-models for formal-models-deep.
ALONE = {"two-builds": "dispatch_two_builds", "formal-models": "formal_models"}


def outcomes():
    found = {}
    for word in os.environ.get("OUTCOMES", "").split():
        step, _, outcome = word.partition("=")
        found[step] = outcome
    return found


def answer():
    answered = answered_outputs()
    failure = None
    try:
        units = read_units()
    except Failed as error:
        units, failure = {}, str(error)
    selects = {}
    if failure is None:
        try:
            selects = selections(answered)
        except Failed as error:
            failure = str(error)
    jobs_by_output = {name: selects.get(name, []) for name in answered}
    gates = [name for name in answered if not jobs_by_output[name]]
    record = None
    if failure is None:
        try:
            record = json.loads((SELECT_DIR / "plan.json").read_text())
        except (OSError, ValueError) as error:
            failure = f"the plan step left no plan ({error})"
    if failure is None and outcomes().get("plan", "success") != "success":
        failure = f"the plan step ended {outcomes()['plan']}"
    mode = record["mode"] if record else "failed"
    if failure is None:
        if mode in ALONE:
            wanted = set(jobs_by_output.get(ALONE[mode], []))
            missing = sorted(wanted - set(units))
        else:
            missing = sorted({job for jobs in jobs_by_output.values() for job in jobs} - set(units))
        gate_units = {unit.replace("-", "_") for job in units.values() for unit in job}
        missing_gates = [name for name in gates if name not in gate_units]
        if missing or missing_gates:
            failure = ("no BAZEL_UNIT names " + ", ".join(
                [f"the job {job}, which an output of changes selects" for job in missing]
                + [f"the unit {name.replace('_', '-')}, which answers the step gate {name}" for name in missing_gates]))
    whole, whole_units, ran = {}, {}, {}
    # The steps the plan ran must each have succeeded: the Bazel setup and the query, which run in
    # the query mode alone.
    if failure is None and mode == "query":
        steps = outcomes()
        for step in ("setup", "affected"):
            if steps.get(step) != "success":
                failure = f"the {step} step ended {steps.get(step) or 'without running'}"
                break
        if failure is None:
            try:
                reached = labels_in(AFFECTED_DIR / "reached.txt")
                raw = labels_in(AFFECTED_DIR / "bazel-diff.txt")
                todo = []
                for job, job_units in units.items():
                    steps_target = f"{STEPS_PREFIX}{job}{STEPS_SUFFIX}"
                    if job in record["whole_jobs"]:
                        whole[job] = record["whole_jobs"][job]
                    elif steps_target in reached:
                        whole[job] = f"{steps_target}, this job's own step files, is reached"
                    if job in whole or not (reached or raw):
                        continue
                    todo.append((job, job_units))
                if todo:
                    # One whole-graph query for every test unit; a second (//...) only if the first
                    # gives some unit no tests (a build unit, or a unit with a pattern the first
                    # cannot read); per-unit query only as a fallback for patterns Graph.names
                    # cannot read or that match nothing in the whole-graph sets.
                    every_test = Graph(query('tests("//...")'))
                    every_rule = None
                    for job, job_units in todo:
                        for unit, entry in job_units.items():
                            is_test_unit = True
                            tests = every_test.evaluate(entry["patterns"], every_positive_names=True)
                            if tests:
                                hit = sorted(tests & reached)
                            else:
                                if every_rule is None:
                                    every_rule = Graph(query('"//..."'))
                                rules = every_rule.evaluate(entry["patterns"], every_positive_names=True)
                                if rules is not None and not (rules & every_test.labels):
                                    is_test_unit = False
                                    hit = sorted(rules & raw)
                                else:
                                    fallback = query(f"tests({expression(entry['patterns'])})")
                                    if fallback:
                                        hit = sorted(set(fallback) & reached)
                                    else:
                                        is_test_unit = False
                                        hit = sorted(set(query(expression(entry["patterns"]))) & raw)
                            reached_steps = [label for label in hit if is_steps_target(label)] if is_test_unit else []
                            if reached_steps:
                                be = "is" if len(reached_steps) == 1 else "are"
                                whole_units.setdefault(job, {})[unit] = (
                                    f"{', '.join(reached_steps)}, this unit's own step files, {be} reached"
                                )
                            elif hit:
                                ran.setdefault(job, {})[unit] = hit
            except Failed as error:
                failure = str(error)
    elif failure is None and mode in ALONE:
        for job in jobs_by_output.get(ALONE[mode], []):
            whole[job] = record["why"]
    elif failure is None:
        whole = {job: record["why"] for job in units}
    if failure is not None:
        mode = "failed"
        ran = {}
        whole_units = {}
        whole = {job: f"the first job could not answer, so every job runs whole: {failure}" for job in units}
        print(f"::error::bazel-select: {failure}; every job runs whole, and selector_failed=true fails ci-ok")

    # The files of bazel-reached and the leg lists.
    listed = {}
    for job, job_units in sorted(units.items()):
        for unit, entry in sorted(job_units.items()):
            folder = REACHED_DIR / job
            if job in whole or unit in whole_units.get(job, {}):
                legs = list(range(1, entry["legs"] + 1))
                body = "whole\n" + "".join(f"{p}\n" for p in entry["patterns"])
                folder.mkdir(parents=True, exist_ok=True)
                for leg in legs:
                    (folder / f"{unit}.{leg}.txt").write_text(body)
            elif unit in ran.get(job, {}):
                labels = ran[job][unit]
                legs = list(range(1, min(entry["legs"], len(labels)) + 1))
                folder.mkdir(parents=True, exist_ok=True)
                for leg in legs:
                    (folder / f"{unit}.{leg}.txt").write_text("".join(f"{label}\n" for label in share(labels, entry["legs"], leg)))
            else:
                continue
            listed.setdefault(job, {})[unit] = legs
    REACHED_DIR.mkdir(parents=True, exist_ok=True)

    # On a run that cannot answer, every output is true, a job with no unit listed among
    # them, so every job starts and ci-ok reads selector_failed.
    values = []
    listed_units = {unit.replace("-", "_") for job in listed.values() for unit in job}
    for name in answered:
        if mode == "failed":
            values.append((name, "true"))
        elif jobs_by_output[name]:
            values.append((name, "true" if any(job in listed for job in jobs_by_output[name]) else "false"))
        else:
            values.append((name, "true" if name in listed_units else "false"))
    values.append(("bazel_units", json.dumps(listed, separators=(",", ":"), sort_keys=True)))
    values.append(("selector_failed", "true" if mode == "failed" else "false"))
    output(values)

    SELECT_DIR.mkdir(parents=True, exist_ok=True)
    summary = {"mode": mode, "why": failure if mode == "failed" else (record or {}).get("why", ""),
               "whole": whole, "whole_units": whole_units,
               "reached": {job: {u: len(l) for u, l in us.items()} for job, us in ran.items()},
               "units": listed, "outputs": dict(values[:-2])}
    (SELECT_DIR / "answer.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    print(f"bazel-select answer: {mode}; {len(listed)} job(s) with units to run")
    for job in sorted(listed):
        how = f"whole ({whole[job]})" if job in whole else "reached"
        parts = []
        for u, legs in sorted(listed[job].items()):
            why = whole_units.get(job, {}).get(u)
            parts.append(f"{u} {legs} (whole: {why})" if why else f"{u} {legs}")
        print(f"bazel-select answer: {job}: {how}: " + ", ".join(parts))


# -------------------------------------------------------- report-selection
def configuration_groups(units, runs):
    """{configuration: {(job, unit): entry}}: each executing test unit under the --config set of
    each of its test steps' declared flags, as citarget.ConfigurationKey writes a set (names but
    ci, sorted, space-joined, "" for none). A unit whose test steps declare two sets is in both."""
    groups = {}
    for job, own in sorted(units.items()):
        for unit, entry in sorted(own.items()):
            for run in runs[job][unit]:
                for step in run["steps"]:
                    if step.get("command") != "test":
                        continue
                    try:
                        names = bazel_patterns.configurations(step["flags"])
                    except ValueError as error:
                        raise Failed(f"{run['workflow']} job {run['job']} runs {job}/{unit} with flags "
                                     f"{' '.join(step['flags'])!r}: {error}") from error
                    groups.setdefault(" ".join(names), {})[(job, unit)] = entry
    return groups


def captured_universe(producers, path):
    """{label: tags}: the tested graph's test rules the producers' patterns expand to, with
    `tests(...)` in one `bazel query`, whose answer is kept at path."""
    query_text = " + ".join(f"tests({expression(entry['patterns'])})" for entry in producers.values())
    tags = {}
    try:
        with path.open("w") as captured:
            for line in bazel_patterns.query_lines(query_text, output="streamed_jsonproto"):
                captured.write(line + "\n")
                row = json.loads(line)
                if row.get("type") != "RULE":
                    raise Failed("the test-universe query returned a non-rule")
                rule = row.get("rule") or {}
                label = rule.get("name")
                if not label or not rule.get("ruleClass", "").endswith("_test"):
                    raise Failed("the test-universe query returned no concrete test rule")
                attributes = {a["name"]: a for a in rule.get("attribute", [])}
                tags[label] = sorted(attributes.get("tags", {}).get("stringListValue", []))
    except (bazel_patterns.QueryFailed, OSError, ValueError) as error:
        raise Failed(f"the tested graph could not be captured: {error}") from error
    return tags


def selection_producer():
    """The job writing the snapshot, as it names itself: GITHUB_JOB, its own check run
    (CHECK_RUN_ID), and the run and attempt it runs in (GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT). A
    snapshot that cannot name its check run is no report Dispatch takes, so this refuses it."""
    job = os.environ.get("GITHUB_JOB", "")
    if not job:
        raise Failed("GITHUB_JOB names no job that writes the snapshot")
    numbers = {}
    for name in ("CHECK_RUN_ID", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"):
        value = os.environ.get(name, "")
        if not re.fullmatch(r"[1-9][0-9]*", value):
            raise Failed(f"{name} is {value!r}, not the positive number of the job that writes the snapshot")
        numbers[name] = int(value)
    return {"job": job, "check_run_id": numbers["CHECK_RUN_ID"], "run_id": numbers["GITHUB_RUN_ID"],
            "run_attempt": numbers["GITHUB_RUN_ATTEMPT"]}


def report_selection():
    """Observe the selector answer and head graph per --config set; never select affectedness again."""
    producer = selection_producer()
    try:
        plan_record = json.loads((SELECT_DIR / "plan.json").read_text())
        answer_record = json.loads((SELECT_DIR / "answer.json").read_text())
        compared = json.loads((SELECT_DIR / "comparison.json").read_text())
    except (OSError, ValueError) as error:
        raise Failed(f"no readable selector/comparison snapshot: {error}") from error
    if plan_record.get("mode") != "query" or answer_record.get("mode") != "query":
        raise Failed("whole or failed selection makes no nonselection claim")
    if git("rev-parse", "HEAD").stdout.strip() != plan_record.get("head"):
        raise Failed("the checkout moved after the selector read its tested graph")
    runs = {}
    groups = configuration_groups(read_units(runs), runs)
    if not groups:
        raise Failed("the workflow model names no executing test unit")
    snapshots = []
    for number, (configuration, producers) in enumerate(sorted(groups.items()), start=1):
        tags = captured_universe(producers, SELECT_DIR / f"head-test-graph.{number}.jsonl")
        graph = Graph(tags)
        reached = set()
        for job, unit in producers:
            for leg in answer_record.get("units", {}).get(job, {}).get(unit, []):
                file = REACHED_DIR / job / f"{unit}.{leg}.txt"
                try:
                    lines = [line.strip() for line in file.read_text().splitlines() if line.strip()]
                except OSError as error:
                    raise Failed(f"the selector named an unreadable reached-target file {file}: {error}") from error
                if lines[:1] == ["whole"]:
                    selected = graph.evaluate(lines[1:], every_positive_names=True)
                    if selected is None:
                        raise Failed(f"the recorded whole-unit patterns of {job}/{unit} cannot be expanded in its tested graph")
                else:
                    selected = set(lines)
                if not selected <= tags.keys():
                    raise Failed(f"{job}/{unit} reached targets outside the captured test universe "
                                 f"of the configuration {configuration!r}")
                reached.update(selected)
        snapshots.append({"commit": "", "tested_tree": plan_record["head"], "base": plan_record["base"],
                          "comparison_head": compared.get("comparison_head", ""), "configuration": configuration,
                          "universe": [{"label": label, "tags": tags[label]} for label in sorted(tags)],
                          "reached": sorted(reached), "not_selected": sorted(tags.keys() - reached),
                          "producer": producer})
    destination = SELECT_DIR / "selection.json"
    destination.write_text(json.dumps(snapshots, separators=(",", ":"), sort_keys=True) + "\n")
    output([("selection_report", str(destination))])


# ------------------------------------------------------------------ leg
def leg(path, legs, number, command):
    lines = [line.strip() for line in Path(path).read_text().splitlines() if line.strip()]
    legs, number = int(legs), int(number)
    if lines[:1] != ["whole"]:
        print("\n".join(lines))
        return
    patterns = lines[1:]
    if command == "build":
        if number == 1:
            print("\n".join(patterns))
        return
    labels = query(f"tests({expression(patterns)})")
    picked = share(labels, legs, number)
    if picked:
        print("\n".join(picked))


verb = sys.argv[1]
try:
    if verb == "plan":
        plan()
    elif verb == "answer":
        answer()
    elif verb == "report-selection":
        report_selection()
    elif verb == "units":
        where = {}
        found = read_units(where)
        print(json.dumps({job: {unit: {**entry, "runs": where[job][unit]} for unit, entry in sorted(units.items())}
                          for job, units in sorted(found.items())}, sort_keys=True))
    else:
        if len(sys.argv) != 6:
            raise SystemExit("usage: bazel/bazel-select.sh leg <file> <legs> <leg> <command>")
        leg(*sys.argv[2:])
except Failed as error:
    print(f"::error::bazel-select {verb}: {error}", file=sys.stderr)
    raise SystemExit(1)
PY
