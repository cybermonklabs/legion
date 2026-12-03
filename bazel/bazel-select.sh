#!/usr/bin/env bash
# The answer of ci.yaml's first job (`changes`): which jobs of .github/workflows/ci.yaml a run
# starts, which of each job's units run, and on which targets (dispatch://INFRA-6699's plan, D2,
# D4, D10, D11, D13, D14, D15, D21, and CUTOVER.md beside the plan). Nothing here reads a path
# list of this repository's own: a job runs because the tool reached one of its targets, or
# because one of the cases below runs it whole.
#
# A job's units are written in the workflows, in the env: of the sub-job that runs each
# (CUTOVER.md): BAZEL_UNIT is `<ci.yaml job id>/<unit>[<legs>]` ([1] when it has no brackets) and
# BAZEL_TARGETS its Bazel target patterns, a leading - subtracting; BAZEL_UNIT_<n> and
# BAZEL_TARGETS_<n>, n from 2 to 9, are further units of the same sub-job. They are read at the
# head, from every workflow ci.yaml's jobs call (and the workflows those call) and from ci.yaml's
# own jobs.
#
# THE VERBS, in the order the first job runs them.
#
#   event-fields
#       Prints, as one JSON object, the fields of the event this script and its harness read
#       (fixture F4 of the plan): event_name, ref and sha, the merge group's base_sha and
#       head_sha, the pull request's number, draft, base sha and label names, and the
#       workflow_dispatch inputs. It reads $GITHUB_EVENT_PATH, $GITHUB_EVENT_NAME, $GITHUB_REF and
#       $GITHUB_SHA, as Actions sets them; the first job uploads the object as event-fields.
#
#   plan
#       Decides, before any Bazel step, how the run answers (D13, D14), and writes `mode`,
#       `query`, `checks`, `base` and `head` to $GITHUB_OUTPUT and plan.json to
#       $BAZEL_SELECT_DIR. The modes, in the order they are tested:
#         two-builds   TWO_BUILDS_ALONE is set (a workflow_dispatch naming two-builds-previous):
#                      the two-build job alone, whole, and no Bazel at all.
#         every-job    EVERY_JOB is set (schedule, a dispatch of main, every-job, a dispatch of a
#                      ref that is no branch): every job, whole, and no Bazel at all.
#         no-workspace the base holds no MODULE.bazel (the move's own runs, a branch cut before
#                      it): every job, whole, no query, and no selector_failed.
#         workflow     a merge group that changes any file under .github/workflows/, or a pull
#                      request (and its pull_request_review run, and a dispatch of a branch) that
#                      changes .github/workflows/ci.yaml: every job, whole, no query.
#         query        target-determinator between the base and the head (bazel/affected.sh).
#                      On a pull-request-like run, each job whose own workflow (the file it
#                      calls, or one that file calls) changed runs whole as well.
#       `checks` is true where the head's graph is checked, which is every mode but the first two
#       (D15: the Gazelle diff and bazel/test-inventory.sh); `query` is true in the query mode.
#       The workflow rule reads the change's file list under .github/workflows/ alone (R1, D14):
#       a workflow is no input of the targets that run the job it defines.
#       Env: EVENT_FIELDS (the file event-fields wrote), BASE, HEAD, EVERY_JOB,
#       TWO_BUILDS_ALONE. The base is fetched where the checkout lacks it.
#
#   answer
#       Writes the outputs, and the files of the artifact bazel-reached under
#       $BAZEL_REACHED_DIR, and answer.json under $BAZEL_SELECT_DIR (lane-verdicts.py reads it).
#       Outputs (to $GITHUB_OUTPUT): one `true`/`false` per output of ci.yaml's changes job that
#       reads steps.select.outputs.<name>: a job's own output is true when any unit of a job whose
#       `if:` tests it is listed below, and a step gate's output (one no job's `if:` tests, such as
#       go_notices) is true when the unit named after it, its `_` as `-`, is listed; `bazel_units`,
#       `{"<job>": {"<unit>": [<leg>, ...]}}`, every unit that runs and the legs that have targets;
#       and `selector_failed`. The label terms stay in ci.yaml's expressions (D10): these values are
#       the tool's answer before them.
#       In the query mode a unit runs on the tests target-determinator reached among
#       `tests(<its patterns>)` (bazel query), and a unit of no test (a build unit) on the
#       targets it reached among the patterns themselves. A job whose step files,
#       //.github/ci/jobs:<job>_steps, are reached runs all its units whole (D2's fourth case,
#       D21). A unit's reached labels, sorted, are split across its legs in contiguous runs of
#       equal count (no label dropped); a whole unit's file is the line `whole` and then its
#       patterns, and each of its legs takes its share when it expands them (the `leg` verb).
#       Any failure (a step of the plan's that did not succeed, a query that failed, a unit that
#       cannot be read, a job an output selects that names no unit) is D11's: every job true,
#       every unit whole, and selector_failed=true, which ci-ok fails.
#       Env: OUTCOMES, the outcome of each step the plan ran, as `<step>=<outcome>` words
#       (plan, setup, affected, gazelle, inventory); BAZEL_AFFECTED_DIR, where bazel/affected.sh
#       left reached.txt (its stdout) and target-determinator.txt (the tool's raw answer).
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
#       it that runs the unit, with its command and its flags as words. It is the one reader of
#       the units for the other readers too: .github/scripts/ci-bazel-jobs.test.sh holds the jobs
#       to them, and bazel/cache-fill.sh builds each job's units where they run.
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
    jq -c --arg event "${GITHUB_EVENT_NAME:?}" --arg ref "${GITHUB_REF:-}" --arg sha "${GITHUB_SHA:-}" '{
      event_name: $event,
      ref: $ref,
      sha: $sha,
      merge_group: (if .merge_group then {base_sha: .merge_group.base_sha, head_sha: .merge_group.head_sha} else null end),
      pull_request: (if .pull_request then {number: .pull_request.number, draft: .pull_request.draft,
        base_sha: .pull_request.base.sha, labels: [.pull_request.labels[]?.name]} else null end),
      inputs: (.inputs // null)
    }' "$GITHUB_EVENT_PATH"
    exit 0
    ;;
  plan | answer | leg | units) ;;
  *)
    echo "usage: bazel/bazel-select.sh event-fields | plan | answer | leg <file> <legs> <leg> <command> | units" >&2
    exit 2
    ;;
esac

PYTHONDONTWRITEBYTECODE=1 exec python3 - "$@" <<'PY'
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml

BAZEL = os.environ["BAZEL"]
SELECT_DIR = Path(os.environ["BAZEL_SELECT_DIR"])
REACHED_DIR = Path(os.environ["BAZEL_REACHED_DIR"])
AFFECTED_DIR = Path(os.environ["BAZEL_AFFECTED_DIR"])
CI = Path(".github/workflows/ci.yaml")
WORKFLOWS = ".github/workflows/"
UNIT = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)(?:\[([1-9][0-9]*)\])?")
UNIT_KEY = re.compile(r"BAZEL_UNIT(_[2-9])?")
# An output of the changes job that this script answers, and the one test of an output a job's
# `if:` makes for it to select the job: a test for NOT 'true' turns a job off and selects none.
READS_SELECT = re.compile(r"\bsteps\.select\.outputs\.([A-Za-z0-9_-]+)")
TESTED = re.compile(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+)(\s*!=)?")
MACHINERY = {"bazel_units", "selector_failed"}


class Failed(Exception):
    """The first job cannot answer: D11's case."""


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


def read_units(runs=None):
    """{job: {unit: {"legs": n, "patterns": [...]}}} from every BAZEL_UNIT the workflows of
    ci.yaml's jobs write (CUTOVER.md), each checked: the job it names is a job of ci.yaml that
    runs that workflow, its targets are not empty, and one unit is written one way. Where runs is
    a dict, it gets {job: {unit: [run, ...]}}, each sub-job that writes the unit (run_of)."""
    workflows = job_workflows()
    units, problems = {}, []
    for path in sorted(set().union(*workflows.values())):
        for sub_id, sub in (load(path).get("jobs") or {}).items():
            env = (sub or {}).get("env") or {}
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
                    runs.setdefault(job, {}).setdefault(unit, []).append(run_of(path, sub_id, sub, unit))
    if problems:
        raise Failed("the units cannot be read: " + "; ".join(problems))
    return units


def run_of(path, sub_id, sub, unit):
    """Where a sub-job runs a unit: its runner, whether it sets Bazel up, and each bazel-test step
    of it whose `unit` is this unit, with that step's command and flags."""
    steps = [step for step in (sub.get("steps") or []) if isinstance(step, dict)]
    uses = [str(step.get("uses", "")) for step in steps]
    runs_unit = []
    for step in steps:
        given = step.get("with") or {}
        if str(step.get("uses", "")).endswith("/actions/bazel-test") and str(given.get("unit", "")) == unit:
            runs_unit.append({"command": str(given.get("command") or "test"), "flags": str(given.get("flags") or "").split()})
    return {"workflow": str(path), "job": sub_id, "runs_on": str(sub.get("runs-on", "")),
            "setup_bazel": any(use.endswith("/actions/setup-bazel") for use in uses), "steps": runs_unit}


def outputs_of_ci():
    """The outputs of the changes job this script answers, in the file's order, and the job each
    selects (from each job's `if:`), and the step gates."""
    ci_jobs = jobs_of_ci()
    changes = (ci_jobs.get("changes") or {}).get("outputs") or {}
    answered = []
    for name, expression in changes.items():
        for read in READS_SELECT.findall(str(expression)):
            if read not in answered and read not in MACHINERY:
                answered.append(read)
    selects = {}
    for job_id, job in ci_jobs.items():
        for tested, negated in TESTED.findall(str((job or {}).get("if", ""))):
            if not negated and tested in answered:
                selects.setdefault(tested, []).append(job_id)
    return answered, selects


def expression(patterns):
    """The patterns as one query, read left to right as a command line reads them."""
    text = ""
    for pattern in patterns:
        word = json.dumps(pattern[1:] if pattern.startswith("-") else pattern)
        if not text:
            text = word
        else:
            text = f"({text} {'-' if pattern.startswith('-') else '+'} {word})"
    return text


def canonical(label):
    """target-determinator prints //a/b for //a/b:b; bazel query prints the second."""
    label = label.strip()
    return label if ":" in label else f"{label}:{label.rsplit('/', 1)[-1]}"


def query(text):
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(text + "\n")
    try:
        done = subprocess.run([BAZEL, "query", "--output=label", f"--query_file={handle.name}"],
                              capture_output=True, text=True)
    finally:
        os.unlink(handle.name)
    if done.returncode != 0:
        lines = [line for line in done.stderr.splitlines() if line.strip()]
        errors = [line for line in lines if line.startswith("ERROR:")]
        raise Failed(f"bazel query {text[:200]} failed: {(errors or lines or ['exit %d' % done.returncode])[-1]}")
    return sorted({canonical(line) for line in done.stdout.splitlines() if line.strip()})


class Graph:
    """Labels of the main repository, indexed by package, so every unit's patterns are answered
    from one whole-graph query rather than one `bazel query` per unit."""

    def __init__(self, labels):
        self.labels = set(labels)
        self.packages = {}
        for label in self.labels:
            if label.startswith("//"):
                self.packages.setdefault(label[2:].partition(":")[0], set()).add(label)

    def names(self, pattern):
        """The labels a target pattern names, read as a command line reads it: //p/... and //...
        (with :all, :* or :all-targets or without), //p:all, //p:*, //p:all-targets, //p:name and
        //p, which is //p:<its last part>. None for a pattern of another shape."""
        if not pattern.startswith("//"):
            return None
        path, colon, target = pattern[2:].partition(":")
        if path == "..." or path.endswith("/..."):
            if target not in ("", "all", "*", "all-targets"):
                return None
            root = path[:-len("...")].rstrip("/")
            return {
                label
                for package, labels in self.packages.items()
                if not root or package == root or package.startswith(root + "/")
                for label in labels
            }
        if "..." in path:
            return None
        if not colon:
            target = path.rsplit("/", 1)[-1]
        if target in ("all", "*", "all-targets"):
            return set(self.packages.get(path, ()))
        label = f"//{path}:{target}"
        return {label} & self.labels


def unit_labels(patterns, graph):
    """The labels of graph that patterns name, read left to right (- subtracts). None where a
    pattern is outside Graph.names or a positive pattern names nothing in graph, so the caller
    falls back to bazel query (for test_suites, files, external targets or bad patterns)."""
    held = set()
    for pattern in patterns:
        neg = pattern.startswith("-")
        named = graph.names(pattern[1:] if neg else pattern)
        if named is None or (not neg and not named):
            return None
        held = held - named if neg else held | named
    return held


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
    return {canonical(line.split()[0]) for line in text.splitlines() if line.strip() and not line.startswith("#")}


# ------------------------------------------------------------------ plan
def plan():
    fields = json.loads(Path(os.environ["EVENT_FIELDS"]).read_text())
    event = fields.get("event_name") or ""
    two_builds = bool(os.environ.get("TWO_BUILDS_ALONE"))
    every_job = bool(os.environ.get("EVERY_JOB"))
    base = os.environ.get("BASE", "")
    head = os.environ.get("HEAD", "")
    record = {"event": event, "base": base, "head": head, "whole_jobs": {}, "changed_workflows": []}
    if two_builds:
        record.update(mode="two-builds", why="two-builds-previous runs the two-build job alone")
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
        if git("cat-file", "-e", f"{base}:MODULE.bazel", check=False).returncode != 0:
            record.update(mode="no-workspace",
                          why=f"the base {base[:12]} holds no MODULE.bazel, so there is no graph to compare the head with")
        elif event == "merge_group" and changed:
            record.update(mode="workflow", why=f"this merge group changes {', '.join(changed)} under {WORKFLOWS}")
        elif pull_request_like and str(CI) in changed:
            record.update(mode="workflow", why=f"this change edits {CI}")
        else:
            record.update(mode="query", why="target-determinator between the base and the head")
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
            ("checks", "" if mode in ("two-builds", "every-job") else "true"),
            ("base", record["base"]), ("head", record["head"])])


# ------------------------------------------------------------------ answer
def outcomes():
    found = {}
    for word in os.environ.get("OUTCOMES", "").split():
        step, _, outcome = word.partition("=")
        found[step] = outcome
    return found


def answer():
    answered, selects = outputs_of_ci()
    jobs_by_output = {name: selects.get(name, []) for name in answered}
    gates = [name for name in answered if not jobs_by_output[name]]
    failure = None
    try:
        units = read_units()
    except Failed as error:
        units, failure = {}, str(error)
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
        if mode == "two-builds":
            wanted = {job for name, jobs in jobs_by_output.items() for job in jobs if name == "dispatch_two_builds"}
            missing = sorted(wanted - set(units))
        else:
            missing = sorted({job for jobs in jobs_by_output.values() for job in jobs} - set(units))
        gate_units = {unit.replace("-", "_") for job in units.values() for unit in job}
        missing_gates = [name for name in gates if name not in gate_units]
        if missing or missing_gates:
            failure = ("no BAZEL_UNIT names " + ", ".join(
                [f"the job {job}, which an output of changes selects" for job in missing]
                + [f"the unit {name.replace('_', '-')}, which answers the step gate {name}" for name in missing_gates]))
    whole, ran = {}, {}
    # The steps the plan ran must each have succeeded: the graph checks on every run that checks
    # the head's graph (D15), and the query where it ran.
    if failure is None and mode in ("no-workspace", "workflow", "query"):
        steps = outcomes()
        for step in ("setup", "affected", "gazelle", "inventory") if mode == "query" else ("setup", "gazelle", "inventory"):
            if steps.get(step) != "success":
                failure = f"the {step} step ended {steps.get(step) or 'without running'}"
                break
    if failure is None and mode == "query":
        try:
            reached = labels_in(AFFECTED_DIR / "reached.txt")
            raw = labels_in(AFFECTED_DIR / "target-determinator.txt")
            todo = []
            for job, job_units in units.items():
                steps_target = f"//.github/ci/jobs:{job}_steps"
                if job in record["whole_jobs"]:
                    whole[job] = record["whole_jobs"][job]
                elif steps_target in reached:
                    whole[job] = f"{steps_target}, this job's own step files, is reached"
                if job in whole or not reached:
                    continue
                todo.append((job, job_units))
            if todo:
                # One whole-graph query for every test unit; a second (//...) only if some unit
                # holds no tests (a build unit); per-unit query only as a fallback for patterns
                # Graph.names cannot read or that match nothing in the whole-graph sets.
                every_test = Graph(query('tests("//...")'))
                every_rule = None
                for job, job_units in todo:
                    for unit, entry in job_units.items():
                        tests = unit_labels(entry["patterns"], every_test)
                        if tests:
                            hit = sorted(tests & reached)
                        else:
                            if every_rule is None:
                                every_rule = Graph(query('"//..."'))
                            rules = unit_labels(entry["patterns"], every_rule)
                            if rules is not None and not (rules & every_test.labels):
                                hit = sorted(rules & raw)
                            else:
                                fallback = query(f"tests({expression(entry['patterns'])})")
                                hit = (
                                    sorted(set(fallback) & reached)
                                    if fallback
                                    else sorted(set(query(expression(entry["patterns"]))) & raw)
                                )
                        if hit:
                            ran.setdefault(job, {})[unit] = hit
        except Failed as error:
            failure = str(error)
    elif failure is None and mode == "two-builds":
        for job in {job for job in jobs_by_output.get("dispatch_two_builds", [])}:
            whole[job] = record["why"]
    elif failure is None:
        whole = {job: record["why"] for job in units}
    if failure is not None:
        mode = "failed"
        ran = {}
        whole = {job: f"the first job could not answer, so every job runs whole: {failure}" for job in units}
        print(f"::error::bazel-select: {failure}; every job runs whole, and selector_failed=true fails ci-ok (D11)")

    # The files of bazel-reached and the leg lists.
    listed = {}
    for job, job_units in sorted(units.items()):
        for unit, entry in sorted(job_units.items()):
            folder = REACHED_DIR / job
            if job in whole:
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

    # D11: on a run that cannot answer, every output is true, a job with no unit listed among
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
               "whole": whole, "reached": {job: {u: len(l) for u, l in us.items()} for job, us in ran.items()},
               "units": listed, "outputs": dict(values[:-2])}
    (SELECT_DIR / "answer.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    print(f"bazel-select answer: {mode}; {len(listed)} job(s) with units to run")
    for job in sorted(listed):
        how = f"whole ({whole[job]})" if job in whole else "reached"
        print(f"bazel-select answer: {job}: {how}: " + ", ".join(f"{u} {legs}" for u, legs in sorted(listed[job].items())))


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
