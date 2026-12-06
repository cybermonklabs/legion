#!/usr/bin/env bash
# The units the workflows write, and the targets one leg of a unit runs: the two reads of
# .github/actions/bazel-test, which the workflows that run their Bazel targets by unit still use
# (dispatch-browser.yaml, docs-site.yaml, worker-image.yaml and browser-image.yaml). ci.yaml's own
# jobs run the shard plan of tools/bazelci/cmd/bazel-shards instead
# (.github/ci-notes/ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan).
#
# A job's units are written in the workflows, in the env: of the sub-job that runs each:
# BAZEL_UNIT is `<job>/<unit>[<legs>]` ([1] when it has no brackets) and BAZEL_TARGETS its Bazel
# target patterns, a leading - subtracting; BAZEL_UNIT_<n> and BAZEL_TARGETS_<n>, n from 2 to 9,
# are further units of the same sub-job. <job> is the job id the workflow's caller hands
# .github/actions/bazel-test: in a workflow a job of ci.yaml runs, that job's id; in a workflow no
# job of ci.yaml runs, such as dispatch-browser.yaml under dispatch-browser-nightly.yaml or
# docs-site.yaml under docs-pages.yaml, the id its own caller passes. They are read at the head,
# from every workflow file that writes one.
#
#   leg <file> <legs> <leg> <command>
#       The targets one leg of a unit runs, one a line: the file's labels as written, or, for a
#       `whole` file (the line `whole`, then the unit's patterns), the leg's share of
#       `tests(<patterns>)` (command test) or the patterns themselves on leg 1 (command build).
#       A unit's labels, sorted, are split across its legs in contiguous runs of equal count, the
#       first ones one longer, and no label is dropped. .github/actions/bazel-test runs it.
#
#   units
#       Prints, as one JSON object, the units, each with where it runs:
#       `{"<job>": {"<unit>": {"legs": n, "patterns": [...], "runs": [...]}}}`, where each run is
#       a sub-job that writes the unit, with its workflow, its job id, its `runs-on`, whether it
#       sets Bazel up (.github/actions/setup-bazel), and each .github/actions/bazel-test step of
#       it that runs the unit, with its command and its flags as words. It is the one reader of
#       the units for the other readers too, each of which runs this verb:
#       .github/actions/bazel-test runs a unit whole from it, .github/scripts/go_name_lists.py
#       holds the race units' packages to a plain run of their plain-only tests, and
#       bazel/coverage-list.py --from-graph reads the tag sets and race flag each unit's steps
#       give its targets.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout at the head.
# Its harness is bazel/bazel-select.test.sh.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
export BAZEL=${BAZEL:-bazel}

case "${1:-}" in
  leg | units) ;;
  *)
    echo "usage: bazel/bazel-select.sh leg <file> <legs> <leg> <command> | units" >&2
    exit 2
    ;;
esac

# The patterns' reader and `bazel query` are bazel_patterns.py's, beside this script.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir${PYTHONPATH:+:$PYTHONPATH}" exec python3 - "$@" <<'PY'
import json
import re
import sys
from pathlib import Path

import yaml

import bazel_patterns
from bazel_patterns import expression

CI = Path(".github/workflows/ci.yaml")
WORKFLOWS = ".github/workflows/"
UNIT = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)(?:\[([1-9][0-9]*)\])?")
UNIT_KEY = re.compile(r"BAZEL_UNIT(_[2-9])?")


class Failed(Exception):
    """The units or a leg's targets cannot be read."""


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


def workflow_files():
    """Every workflow file of the repository, as a path from the checkout's root."""
    root = Path(WORKFLOWS)
    if not root.is_dir():
        return set()
    return {f"{WORKFLOWS}{p.name}" for p in root.iterdir() if p.is_file() and p.suffix in (".yaml", ".yml")}


def read_units(runs=None):
    """{job: {unit: {"legs": n, "patterns": [...]}}} from every BAZEL_UNIT a workflow file writes
    (the header says how), each checked: in a workflow a job of ci.yaml runs, the job it names is a
    job of ci.yaml that runs that workflow; in a workflow no job of ci.yaml runs, it names no job of
    ci.yaml, since it is the job id the workflow's own caller hands .github/actions/bazel-test; its
    targets are not empty, and one unit is written one way. Where runs is a dict, it gets {job:
    {unit: [run, ...]}}, each sub-job that writes the unit (run_of), and each bazel-test step is
    checked to run a unit its sub-job's BAZEL_UNIT names."""
    workflows = job_workflows()
    run_by_ci = set().union(*workflows.values())
    units, problems = {}, []
    for path in sorted(run_by_ci | workflow_files()):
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
                    problems.append(f"{where} is {value!r}, which is no <job>/<unit>[<legs>]")
                    continue
                job, unit, legs = match.group(1), match.group(2), int(match.group(3) or 1)
                declared.add(unit)
                patterns = str(env.get("BAZEL_TARGETS" + (own.group(1) or ""), "")).split()
                if (job in workflows or path in run_by_ci) and path not in workflows.get(job, ()):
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
            if runs is not None:
                # A bazel-test step must run a unit that a BAZEL_UNIT of its own sub-job names:
                # otherwise it finds no unit to run whole, and fails.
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


def run_of(path, sub_id, sub, unit):
    """Where a sub-job runs a unit: its runner, whether it sets Bazel up and restores its Actions
    caches, and each bazel-test step of it whose `unit` is this unit, with that step's command and
    flags."""
    steps = [step for step in (sub.get("steps") or []) if isinstance(step, dict)]
    setup_steps = [step for step in steps if str(step.get("uses", "")).endswith("/actions/setup-bazel")]
    runs_unit = []
    for step in steps:
        given = step.get("with") or {}
        if str(step.get("uses", "")).endswith("/actions/bazel-test") and str(given.get("unit", "")) == unit:
            runs_unit.append({"command": str(given.get("command") or "test"), "flags": str(given.get("flags") or "").split()})
    restore_cache = any(
        str((step.get("with") or {}).get("restore-cache", "true")).strip().lower() != "false"
        for step in setup_steps
    )
    return {"workflow": str(path), "job": sub_id, "runs_on": str(sub.get("runs-on", "")),
            "setup_bazel": bool(setup_steps), "restore_cache": restore_cache, "steps": runs_unit}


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
    if verb == "units":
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
