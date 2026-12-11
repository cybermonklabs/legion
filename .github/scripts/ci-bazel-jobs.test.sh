#!/usr/bin/env bash
# The inventory tests over this repository's own tree: every job of ci.yaml is either a set of
# Bazel targets or a job that runs on every change, and each input that decides what a job runs is
# an input of those targets in the Bazel graph.
#
# Cases (each prints one PASS or FAIL line, and the problems it found):
#   every-job-has-a-class      Each job of ci.yaml is in one class of ci-ok's, as
#                              ci_ok_classes.py reads them off its if: (CI_OK_EXEMPT, run on
#                              every change, or selected by an output of changes).
#                              A graph-backed selected job has a unit: BAZEL_UNIT and
#                              BAZEL_TARGETS in its inline job or a sub-job of its called workflow,
#                              as `bazel/bazel-select.sh units` reads them.
#                              A policy-only native fallback needs no execution unit.
#                              (.github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel).
#                              Each config a
#                              bazel-test step of a unit names among its flags (--config=<x>) is
#                              a config of .bazelrc, and each config of .bazelrc but ci is named
#                              so; each pattern of a unit matches at least one test target (a
#                              target, for a unit no step runs with bazel test), but the job's
#                              own //.github/ci/jobs:<job>_steps, which holds its step files.
#   every-step-file-declared   For each such job, each local action its steps use, each tracked
#                              file its run: steps
#                              run or read (resolving relative paths against the step's
#                              working-directory:), each tracked file a step's with: names, and
#                              each tracked path the code lines of those actions and
#                              .github/scripts/ scripts name (a path built from
#                              $GITHUB_ACTION_PATH or $script_dir joined to the file's own
#                              directory; comment lines left out; a Python script's imports of the
#                              modules beside it) is a source file of
#                              //.github/ci/jobs:<job>_steps. A test file (*.test.sh,
#                              *.test.ts, *_test.go) is its test target's input, not a step's.
#   image-step-files-required  The real image callers accept complete declarations and reject
#                              each omitted Dockerfile, probe, registered workflow or reader input.
#   image-step-files-isolated  Each literal image caller accepts declarations without the other
#                              image's files; an injected foreign file read fails those declarations.
#   image-step-conditions-conservative Exact caller-string comparisons ignore case; unresolved
#                              inputs and unknown or compound job/step conditions retain dependencies.
#   step-directories-declared  a directory a step reads is declared whole: each file under
#                              .dispatch/architecture (envoy-go-build's architecture-check step)
#                              and under .github/workflows, .github/actions, .github/scripts and
#                              scripts (its spec-check guard step) is a source file of
#                              //.github/ci/jobs:envoy-go-build_steps or of a test of
#                              envoy-go-build's units (except files under a directory REPO.bazel
#                              ignores).
#   ignored-directories-untracked no directory REPO.bazel's ignore_directories names holds a
#                              file git tracks: Bazel reads no file there, so no target holds
#                              it and a change to it starts no job, whatever step or test reads
#                              it.
#   every-test-target-in-a-unit each test target is held by a modelled unit, or its tests run
#                              through an actual native fallback command, or ALWAYS_RUN_STEPS
#                              names the always-run step that runs it.
#                              Prepared native step targets remain declarations, not execution.
#   every-test-file-in-a-target bazel/test-inventory.sh passes.
#   tree-aggregates-complete   each tree aggregate (bazel/tree-aggregates.sh) lists the all_files
#                              of every package under its directory, each context_tree aggregate
#                              their context_files, each go_tree aggregate the go_files of every
#                              package under its directory outside a Go module of its own below
#                              it, and each go_tree_srcs the go_library targets there: the
#                              script's --check mode passes, and the script with no argument
#                              writes what they lack. The nested() of its program,
#                              bazel/tree_aggregates.py, which says whether a package is in a
#                              Go module of its own below a directory, gives each of the ROWS of
#                              the NESTED program below its answer over a scratch tree.
#   lock-inputs                bun.lock, the root package.json, each workspace package.json, each
#                              file: tarball a manifest installs and each patch under patches/ are
#                              inputs of every Bun test target that installs (rdeps): one tagged
#                              bun-no-install (install = False in bazel/bun/defs.bzl) runs with
#                              no node_modules and reads none of them. bazel-diff's
#                              answers (bazel/testdata/f1) for a go.sum change and a
#                              MODULE.bazel.lock change name each Go test target that reads them.
#   pin-inputs                 .bazelversion and .bazelrc are inputs of every test target,
#                              .bun-version of every Bun test target; each of the pins only shell
#                              steps read is an input of a target of the units of each job whose
#                              step files name it (its _steps target among them, which starts it
#                              whole); bazel-diff's answer (bazel/testdata/f1) for a change to
#                              the go line of go.work names every Go test target.
#   go-name-lists              the Go test name lists of the targets are current
#                              (.github/scripts/go_name_lists.py): each name a part's -test.run or
#                              a target's -test.skip holds is a test its package declares; each
#                              test a -test.skip takes is run by another target of its package by
#                              its -test.run; each test of the plugin-pack file is in the
#                              plugin-pack part; and each test only a plain build runs (a
#                              `//go:build !race` file's, or one whose body reads raceEnabled) of a
#                              package a race unit runs is run by a plain unit, the units read
#                              through `bazel/bazel-select.sh units`.
#
# A Bun test target is a test whose srcs is the runner of bazel/bun/defs.bzl. The fixtures under
# bazel/testdata/f1/ are bazel-diff's answer for one scratch change each: go-sum.txt
# (an empty line after packages/daemon/go.sum's last), module-bazel-lock.txt (the same after
# MODULE.bazel.lock's) and go-work-go-line.txt (go.work's go line one patch release up), each the
# raw answer of bazel/affected.sh from the commit the fixture names to a scratch commit on it that
# makes the change. Each starts with the line "# changed: <path>", the file the change edits, and
# a comment of how it was captured; each "# expect: <label>" line is a test the answer must name,
# the query the comment gives at that commit: the tests that read the file (rdeps), and for
# go.work's go line, which picks the Go SDK of every Go target, every go_test too. Every other line
# is a label the tool printed. The expectation is the capture's, not the head's: a test added later
# is in no answer captured before it, and the fixture is evidence of the tool's answer, which a
# change to these files recaptures. A go.sum edit that changes no module the build resolves
# changes no repository go_deps makes, so a Go test that reads only those repositories is not
# reached, rightly: under Bazel the go command reads go.sum only in the tests that run it.
#
# The graph-backed cases read the tree they run in and ask Bazel about it, so they need a Bazel
# server and the graph's external repositories, as ci.yaml's first job does.
# The image-step-* reader regressions need no Bazel query.
#
# Usage: .github/scripts/ci-bazel-jobs.test.sh [case...]   (no case: every case)
# BAZEL names the Bazel command to run (default: bazel).
#
# Timing records go live to stderr, outside the captured case diagnostics and Bazel answers.
# Elapsed times use a monotonic clock. Python cases share one batch, and PASS/FAIL records
# follow the requested order, including shell cases interleaved with the Python cases.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export BAZEL=${BAZEL:-bazel}

monotonic() {
  python3 -c 'import time; print(time.monotonic())'
}

report_duration() {
  python3 -u -c '
import sys
import time
print(f"timing: {sys.argv[1]} elapsed={time.monotonic() - float(sys.argv[2]):.3f}s", file=sys.stderr, flush=True)
' "$1" "$2"
}

harness_started=$(monotonic)
echo "timing: harness start" >&2

read -r -d '' PROGRAM <<'PY' || true
from functools import cache
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from time import monotonic

import yaml

sys.path[:0] = [".github/scripts", "bazel"]
import bazel_patterns  # noqa: E402
from bazel_patterns import Graph, expression, path_of  # noqa: E402
from ci_ok_classes import classes, native_fallbacks  # noqa: E402

BAZEL = os.environ["BAZEL"]
out_dir = Path(sys.argv[1])
modes = sys.argv[2:]
timing = open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1)
problems: list[str] = []
F1 = Path("bazel/testdata/f1")
BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'


@cache
def tracked():
    return set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


@cache
def shell_pins():
    return [".github/ci-tools.yaml", ".github/ci-images.yaml", ".omp-pin", ".claude-code-pin", ".codex-pin"] + sorted(
        path for path in tracked() if path == "lean-toolchain" or path.endswith("/lean-toolchain")
    )


@cache
def load(path):
    return yaml.safe_load(Path(path).read_text())


def query(text):
    """The labels bazel query prints for an expression, or None and the error's last line."""
    try:
        return bazel_patterns.query(text), None
    except bazel_patterns.QueryFailed as error:
        return None, error.reason


@cache
def graph(text):
    """A Graph of the labels bazel query prints for an expression, or None when it fails."""
    found, _ = query(text)
    return None if found is None else Graph(found)


def unit_targets(units, rules):
    """The rules the patterns of a job's units name, each unit's read left to right as
    expression() reads them (a leading - subtracts); None where rules is None or a pattern is of
    a shape Graph.names does not read."""
    if rules is None:
        return None
    held = set()
    for _, entry in sorted(units.items()):
        unit = rules.evaluate(entry["patterns"])
        if unit is None:
            return None
        held |= unit
    return held


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    raise AssertionError(path)


@cache
def ci_context():
    ci = load(".github/workflows/ci.yaml")
    ci_jobs = ci["jobs"]
    ci_classes = classes(ci)
    # Keep native callers here too: their step files still need declarations.
    ci_modelled = [name for name in ci_jobs if name in ci_classes["selected_by"]]
    return ci_jobs, ci_classes, ci_modelled


@cache
def ci_native():
    return native_fallbacks(load(".github/workflows/ci.yaml"), ci_context()[1])


@cache
def _ci_units_raw():
    """({job: {unit: {legs, patterns, runs}}}, error), as bazel/bazel-select.sh's units verb reads them."""
    try:
        return bazel_patterns.read_units(), None
    except bazel_patterns.UnitsFailed as error:
        return {}, f"bazel/bazel-select.sh units fails: {error.reason}"

def ci_units():
    units, error = _ci_units_raw()
    if error:
        problems.append(error)
    return units


def where_units(name):
    """Where the units of ci.yaml's job name are written, for a message."""
    jobs, _, _ = ci_context()
    uses = jobs[name].get("uses")
    return f"a sub-job of {uses[2:]}" if isinstance(uses, str) and uses.startswith("./") else "its env:"



def missing_execution_unit(name, units, native):
    return not units and name not in native


def pin_targets(name, units, native):
    targets = [expression(entry["patterns"]) for _, entry in sorted(units.items())]
    if name in native:
        targets.append(f"//.github/ci/jobs:{name}_steps")
    return " + ".join(targets)


@cache
def native_declarations():
    """Native source holders for lint; live framework inventories belong to coverage-list."""
    import importlib.util

    spec = importlib.util.spec_from_file_location("coverage_list", "bazel/coverage-list.py")
    coverage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(coverage)
    checkout = coverage.Checkout(Path.cwd())
    document = load(".github/workflows/ci.yaml")
    native = ci_native()
    rows = set()
    for job in native:
        for _, step in coverage.job_steps(checkout, document, job, ".github/workflows/ci.yaml", set(), native_only=True):
            rows |= coverage.native_step_tests(checkout, step, list_live=False)
    return coverage, checkout, rows, native


def prepared_native_target(label, rule, coverage, checkout, rows, native):
    if not native:
        return False
    if label in {f"//.github/ci/jobs:{name}_steps" for name in native}:
        return True
    command = coverage.checkout_command(rule)
    if command is not None and ("native-command", command) in rows:
        return True
    if rule["kind"] == "go_test":
        import go_legs

        package = label[2:].partition(":")[0] or "."
        names = set()
        for source in rule["srcs"]:
            path = path_of(source)
            if path and path.endswith("_test.go"):
                names.update(coverage.GO_TEST_DECL.findall(checkout.text(path)))
        run_pattern = bazel_patterns.flag_value(rule["args"], "-test.run")
        skip_pattern = bazel_patterns.flag_value(rule["args"], "-test.skip")
        names = {name for name in names
                 if name != "TestMain" and not name.startswith("Benchmark")
                 and (run_pattern is None or re.search(run_pattern, name))
                 and (skip_pattern is None or not re.search(skip_pattern, name))}
        for kind, lister in rows:
            if kind != "go-lister":
                continue
            module, job, skips = lister
            try:
                relative = Path(package).relative_to(module).as_posix()
            except ValueError:
                continue
            entry = load(go_legs.LEGS)[module]
            assigned = (relative in go_legs.job_packages(entry.get(job))
                        or entry.get(go_legs.UNLISTED) == job and go_legs.unlisted(entry, [relative]))
            if not assigned:
                continue
            if skips and (not names or any(re.search(pattern, name) for pattern in skips for name in names)):
                continue
            return True
        return False
    tests = coverage.holds(label, rule, {coverage.go_mode(checkout.expand([]))}, checkout)
    return bool(tests) and tests <= rows


def bazelrc_configs():
    names = set()
    if Path(".bazelrc").is_file():
        for line in Path(".bazelrc").read_text().splitlines():
            match = re.match(r"\s*[a-z]+:([A-Za-z0-9_.-]+)\s", line)
            if match:
                names.add(match.group(1))
    return names


# --- what a job's steps read ------------------------------------------------------------------

TOKEN = re.compile(r"[A-Za-z0-9_.@%+/-]+")
# The words a step or script builds a path from its own directory with: an action's
# $GITHUB_ACTION_PATH (or ${{ github.action_path }}), and a script's $script_dir, which every
# script here sets to its own directory (script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)).
OWN_DIRECTORY = re.compile(
    r"\$\{\{\s*github\.action_path\s*\}\}|\$\{GITHUB_ACTION_PATH\}|\$GITHUB_ACTION_PATH\b|\$\{script_dir\}|\$script_dir\b"
)


def named_paths(text, directory=None, working_dir=None):
    """Each tracked file a text names. A path built from the text's own directory (directory, for
    an action's or a script's own lines) is joined to it, so $GITHUB_ACTION_PATH/../../scripts/x.sh
    in .github/actions/a/action.yml names .github/scripts/x.sh. Where working_dir is given (a step's
    working-directory:), a relative path is also resolved against it (so `gen/differential.sh` in
    packages/envoy/internal/dispatch/pmdoc names packages/envoy/internal/dispatch/pmdoc/gen/differential.sh).
    Any other path-like word names the longest end of it, cut at a slash, that git tracks (so
    ../../.github/scripts/x.py names .github/scripts/x.py), and a tracked dot-file at the root
    named alone names itself."""
    if directory is not None:
        text = OWN_DIRECTORY.sub(lambda _: directory, text)
    tracked_files = tracked()
    found = set()
    for match in TOKEN.finditer(text):
        word = match.group(0).rstrip(".")
        if "/" not in word and not word.startswith("."):
            continue
        candidates = []
        if working_dir:
            candidates.append(os.path.normpath(os.path.join(working_dir, word)))
        candidates.append(os.path.normpath(word))
        candidates += [word[at + 1 :] for at, char in enumerate(word) if char == "/"]
        for candidate in candidates:
            candidate = candidate.removeprefix("./")
            if candidate in tracked_files:
                found.add(candidate)
                break
    return found


def without_comments(text):
    """A shell text less its comment lines: a comment says what a file is for, not what it reads."""
    return "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))


def code_text(path, dockerfile=None):
    """The lines of a script that are code: a comment line says what a file is for, not what it
    reads. Python is read as its string constants, less each docstring, and the module file of
    each import that is a file beside it (bun_test_run.py imports bun_test_record).
    A literal image caller reads only its own BUILT_IMAGES entry in ci_images.py."""
    text = Path(path).read_text(errors="replace")
    if path.endswith(".py"):
        import ast

        try:
            tree = ast.parse(text)
        except SyntaxError:
            return text
        if path == ".github/scripts/ci_images.py" and dockerfile is not None:
            for node in tree.body:
                if (
                    isinstance(node, ast.Assign)
                    and any(isinstance(target, ast.Name) and target.id == "BUILT_IMAGES" for target in node.targets)
                    and isinstance(node.value, ast.Dict)
                ):
                    entries = [
                        (key, value)
                        for key, value in zip(node.value.keys, node.value.values)
                        if not isinstance(key, ast.Constant) or key.value == dockerfile
                    ]
                    node.value.keys = [key for key, _ in entries]
                    node.value.values = [value for _, value in entries]
        docstrings = set()
        imported = []
        for node in ast.walk(tree):
            body = getattr(node, "body", None)
            if isinstance(body, list) and body and isinstance(body[0], ast.Expr):
                docstrings.add(id(body[0].value))
            if isinstance(node, ast.Import):
                imported += [alias.name for alias in node.names]
            elif isinstance(node, ast.ImportFrom) and node.module and not node.level:
                imported.append(node.module)
        modules = [os.path.join(os.path.dirname(path), name.replace(".", "/") + ".py") for name in imported]
        tracked_files = tracked()
        return "\n".join(
            [
                node.value
                for node in ast.walk(tree)
                if isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in docstrings
            ]
            + [module for module in modules if module in tracked_files]
        )
    if path.endswith((".yml", ".yaml")):
        try:
            return step_text(load(path))
        except yaml.YAMLError:
            return text
    if path.endswith((".md", ".txt")):
        return ""
    return without_comments(text)


def step_text(document):
    """The run:, with: and env: values of every step of a workflow or composite action."""
    parts = []
    holders = []
    if isinstance(document, dict):
        holders += [job for job in (document.get("jobs") or {}).values() if isinstance(job, dict)]
        if isinstance(document.get("runs"), dict):
            holders.append(document["runs"])
    for holder_ in holders:
        for step in holder_.get("steps") or []:
            if not isinstance(step, dict):
                continue
            if isinstance(step.get("run"), str):
                parts.append(without_comments(step["run"]))
            if isinstance(step.get("uses"), str):
                parts.append(step["uses"])
            for key in ("with", "env"):
                if isinstance(step.get(key), dict):
                    parts += [str(value) for value in step[key].values()]
    return "\n".join(parts)


def caller_literal_false(condition, given):
    """Whether an exact caller-input string comparison is provably false."""
    if not isinstance(condition, str):
        return False
    condition = condition.strip()
    if condition.startswith("${{") and condition.endswith("}}"):
        condition = condition[3:-2].strip()
    compared = re.fullmatch(r"inputs\.([A-Za-z_][A-Za-z0-9_-]*)\s*==\s*'((?:[^']|'')*)'", condition)
    if not compared or "${{" in compared[2]:
        return False
    value = given.get(compared[1])
    return (
        isinstance(value, str)
        and "${{" not in value
        and value.casefold() != compared[2].replace("''", "'").casefold()
    )


def inner_jobs(path, caller):
    """Called jobs, omitting only an exact caller-literal condition proven false."""
    given = caller.get("with") or {}
    for name, job in (load(path).get("jobs") or {}).items():
        if not caller_literal_false(job.get("if"), given):
            yield name, job


def job_steps(job, caller=None):
    """Every step a job of ci.yaml may run, skipping only a provably false caller-literal if:."""
    uses = job.get("uses")
    if isinstance(uses, str) and uses.startswith("./"):
        for _, inner in inner_jobs(uses[2:], job):
            yield from job_steps(inner, job)
        return
    given = (caller or {}).get("with") or {}
    for step in job.get("steps") or []:
        if isinstance(step, dict) and not caller_literal_false(step.get("if"), given):
            yield step


# A test file is the input of the test target that runs it (every-test-file-in-a-target holds each
# to one), not a step file: a step that runs a harness or a bun test runs that target.
TEST_FILE = re.compile(r"(\.test\.(sh|ts|tsx)|_test\.(go|py))$")


@cache
def step_files(name):
    """{file: why} for the files the steps of ci.yaml's job name read, each with its reason."""
    why: dict[str, str] = {}
    queue: list[str] = []

    def add(path, reason):
        if path not in why and not TEST_FILE.search(path):
            why[path] = reason
            if path.startswith((".github/scripts/", ".github/actions/")):
                queue.append(path)

    jobs, _, _ = ci_context()
    tracked_files = tracked()
    caller = jobs[name]
    workflow = caller.get("uses")
    if workflow == "./.github/workflows/browser-image.yaml":
        add(workflow[2:], f"its steps run in {workflow}")
    dockerfile = (caller.get("with") or {}).get("dockerfile")
    if (
        workflow != "./.github/workflows/browser-image.yaml"
        or not isinstance(dockerfile, str)
        or "${{" in dockerfile
    ):
        dockerfile = None

    def add_action(directory, reason):
        for path in sorted(tracked_files):
            if path.startswith(directory + "/"):
                add(path, reason)

    for step in job_steps(caller):
        uses = step.get("uses")
        if isinstance(uses, str) and uses.startswith("./"):
            add_action(uses[2:].rstrip("/"), f"its steps use {uses}")
        run = step.get("run")
        if isinstance(run, str):
            wd = step.get("working-directory")
            for path in named_paths(without_comments(run), working_dir=wd if isinstance(wd, str) else None):
                add(path, "a step runs or reads it")
        # A with: value that names a file hands it to the action (pull-test-images' consts) or keys
        # a cache on it (hashFiles of a toolchain pin): the step reads it.
        for value in (step.get("with") or {}).values() if isinstance(step.get("with"), dict) else ():
            for path in named_paths(str(value)):
                add(path, f"a step's with: names it ({uses or 'run'})")
    while queue:
        path = queue.pop()
        for named in named_paths(code_text(path, dockerfile), os.path.dirname(path)):
            add(named, f"{path} names it")
        if path.endswith(("action.yml", "action.yaml")):
            for step in (load(path).get("runs") or {}).get("steps") or []:
                uses = step.get("uses") if isinstance(step, dict) else None
                if isinstance(uses, str) and uses.startswith("./"):
                    add_action(uses[2:].rstrip("/"), f"{path} uses {uses}")
    return why


# --- the cases ----------------------------------------------------------------------------------


def every_job_has_a_class():
    _, ci_classes, modelled = ci_context()
    native = ci_native()
    units_by_job = ci_units()
    configs = bazelrc_configs()
    named = set()
    # Two queries read every pattern of every unit: the tests and the rules of the whole graph. A
    # pattern they hold nothing for is asked of Bazel on its own, so what this case says of it is
    # what `bazel query` says (a test_suite's tests, a file, an error).
    every_test, every_rule = graph("tests(//...)"), graph("//...")
    for name, outputs in sorted(ci_classes["unclassified"].items()):
        problems.append(f"{name}: ci-ok reads no one class off its if:, which tests the outputs {', '.join(outputs) or 'none'}")
    for name in modelled:
        units = units_by_job.get(name) or {}
        if missing_execution_unit(name, units, native):
            problems.append(f"{name}: the output {ci_classes['selected_by'][name]} of changes selects it, and no BAZEL_UNIT of {where_units(name)} names it")
            continue
        if not units:
            continue
        steps_target = f"//.github/ci/jobs:{name}_steps"
        for unit, entry in sorted(units.items()):
            steps = [step for run in entry["runs"] for step in run["steps"]]
            for step in steps:
                for flag in step["flags"]:
                    if flag.startswith("--config="):
                        config = flag.split("=", 1)[1]
                        named.add(config)
                        if config not in configs:
                            problems.append(f"{name}/{unit}: a bazel-test step of it names --config={config}, which is no config of .bazelrc")
            # A unit a bazel test step runs holds tests; one only a build step or no step runs
            # (a step gate's unit) holds targets.
            tested = any(step["command"] == "test" for step in steps)
            for pattern in entry["patterns"]:
                if pattern.startswith("-"):
                    continue
                wants_tests = tested and pattern != steps_target
                universe = every_test if wants_tests else every_rule
                if universe is not None and universe.names(pattern):
                    continue
                found, error = query(f'tests("{pattern}")' if wants_tests else f'"{pattern}"')
                what = "test target" if wants_tests else "target"
                if found is None:
                    problems.append(f"{name}/{unit}: its pattern {pattern} fails: {error}")
                elif not found:
                    problems.append(f"{name}/{unit}: its pattern {pattern} matches no {what}")
    for config in sorted(configs - {"ci"} - named):
        problems.append(f".bazelrc: no bazel-test step of a unit names the config {config} in its flags, so no job runs the tests it builds")


def closures(roots):
    """{root: the labels kind("source file", deps(root)) prints} for each target of roots, read
    off two queries, the graph of deps(roots) and the source files in it, rather than one query a
    root. None when a query fails."""
    if not roots:
        return {}
    run = subprocess.run([BAZEL, "query", "--output=graph", "--nograph:factored", f"deps({' + '.join(roots)})"], capture_output=True, text=True)
    files, _ = query(f'kind("source file", deps({" + ".join(roots)}))')
    if run.returncode != 0 or files is None:
        return None
    edges = {}
    for line in run.stdout.splitlines():
        match = re.match(r'\s*"([^"]+)"\s*->\s*"([^"]+)"', line)
        if match:
            edges.setdefault(match.group(1), []).append(match.group(2))
    files = set(files)
    held = {}
    for root in roots:
        seen, stack = {root}, [root]
        while stack:
            for child in edges.get(stack.pop(), ()):
                if child not in seen:
                    seen.add(child)
                    stack.append(child)
        held[root] = seen & files
    return held


@cache
def jobs_package():
    package, error = query("//.github/ci/jobs:all")
    return set(package or []), error


@cache
def step_closures():
    _, _, modelled = ci_context()
    declared, _ = jobs_package()
    return closures(sorted(f"//.github/ci/jobs:{name}_steps" for name in modelled if f"//.github/ci/jobs:{name}_steps" in declared))


def undeclared_step_files(name, held):
    """The actual step reads absent from a caller's declared source files."""
    return {path: reason for path, reason in step_files(name).items() if path not in held}


def every_step_file_declared():
    _, _, modelled = ci_context()
    declared, error = jobs_package()
    reached = step_closures()
    for name in modelled:
        target = f"//.github/ci/jobs:{name}_steps"
        if target not in declared:
            problems.append(f"{name}: no target {target} holds the files its own steps read ({error or 'no such target'})")
            continue
        if reached is not None:
            sources = reached[target]
        else:
            sources, query_error = query(f'kind("source file", deps({target}))')
            if sources is None:
                problems.append(f"{name}: bazel query of {target} fails: {query_error}")
                continue
        held = {path_of(label) for label in sources}
        for path, reason in sorted(undeclared_step_files(name, held).items()):
            problems.append(f"{name}: {path} is no source file of {target} ({reason})")


# Independent expectations for the real callers, not a second copy of the reader's mapping.
IMAGE_STEP_INPUTS = {
    "browser-image": {
        ".github/docker/browser.Dockerfile",
        ".github/scripts/browser-image.sh",
        ".github/workflows/browser-image.yaml",
        ".github/workflows/browser-image-publish.yaml",
    },
    "pgvector-textsearch-image": {
        ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile",
        ".github/scripts/pgvector-textsearch-image.sh",
        ".github/workflows/browser-image.yaml",
        ".github/workflows/ci-image-build.yaml",
        ".github/workflows/pgvector-textsearch-image-publish.yaml",
    },
}


def image_step_files_required():
    """An omitted real dependency fails the same required-file comparison CI uses."""
    complete = tracked()
    for name, own in IMAGE_STEP_INPUTS.items():
        missing = undeclared_step_files(name, complete)
        if missing:
            problems.append(f"{name}: complete declarations reject {', '.join(sorted(missing))}")
        required = own | {".github/ci-images.yaml", ".github/scripts/ci_images.py"}
        for path in sorted(required):
            missing = undeclared_step_files(name, complete - {path})
            if set(missing) != {path}:
                problems.append(f"{name}: omitting required {path} rejects {sorted(missing)}, not just that file")


def image_step_files_isolated():
    """An isolated declaration passes until a real step reads a foreign image's file."""
    document = load(".github/workflows/browser-image.yaml")
    steps = document["jobs"]["build"]["steps"]
    for name, own in IMAGE_STEP_INPUTS.items():
        foreign = set().union(*(paths for other, paths in IMAGE_STEP_INPUTS.items() if other != name)) - own
        contexts = [str(Path(path).parent) + "/" for path in foreign if path.endswith(".Dockerfile")]
        held = tracked() - foreign - {path for path in tracked() if path.startswith(tuple(contexts))}
        missing = undeclared_step_files(name, held)
        if missing:
            problems.append(f"{name}: isolated declarations reject {', '.join(sorted(missing))}")
        foreign_probe = next(path for path in foreign if path.endswith(".sh"))
        # Change only the parsed workflow fixture, never the shared working-copy file.
        steps.append({"run": f"cat {foreign_probe}"})
        step_files.cache_clear()
        try:
            missing = undeclared_step_files(name, held)
            if set(missing) != {foreign_probe}:
                problems.append(
                    f"{name}: attributing foreign {foreign_probe} rejects {sorted(missing)}, not just that file"
                )
        finally:
            steps.pop()
            step_files.cache_clear()


def image_step_conditions_conservative():
    from unittest.mock import patch

    browser = ".github/docker/browser.Dockerfile"
    postgres = ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile"
    literal = {"dockerfile": browser}
    rows = [
        ("no condition", None, literal, True),
        ("matching literal", f"inputs.dockerfile == '{browser}'", literal, True),
        ("false literal", f"inputs.dockerfile == '{postgres}'", literal, False),
        ("case-insensitive match", f"inputs.dockerfile == '{browser.upper()}'", literal, True),
        ("wrapped match", "${{ inputs.dockerfile == '" + browser + "' }}", literal, True),
        ("wrapped mismatch", "${{ inputs.dockerfile == '" + postgres + "' }}", literal, False),
        ("escaped quote match", "inputs.name == 'browser''s'", {"name": "BROWSER'S"}, True),
        ("unresolved input", f"inputs.dockerfile == '{postgres}'", {"dockerfile": "${{ inputs.image }}"}, True),
        ("absent input", f"inputs.dockerfile == '{postgres}'", {}, True),
        ("non-string input", "inputs.dockerfile == 'other'", {"dockerfile": False}, True),
        ("nonliteral comparison", "inputs.dockerfile == inputs.other", literal, True),
        ("interpolated comparison", "inputs.dockerfile == '${{ inputs.other }}'", literal, True),
        ("unknown condition", "contains(inputs.dockerfile, 'other')", literal, True),
        ("boolean condition", False, literal, True),
        ("parenthesized condition", f"(inputs.dockerfile == '{postgres}')", literal, True),
        ("OR can still run", f"inputs.dockerfile == '{postgres}' || github.event_name == 'push'", literal, True),
        ("OR matches later", f"inputs.dockerfile == '{postgres}' || inputs.dockerfile == '{browser}'", literal, True),
        ("compound AND", f"inputs.dockerfile == '{postgres}' && github.event_name == 'push'", literal, True),
    ]
    workflow = "./.github/workflows/browser-image.yaml"
    called_jobs = load(workflow[2:])["jobs"]
    for description, condition, given, keep in rows:
        step = {"if": condition, "run": f"cat {browser}"}
        got = list(job_steps({"steps": [step]}, {"with": given}))
        if got != ([step] if keep else []):
            problems.append(f"{description}: caller-literal step retention is {bool(got)}, not {keep}")
        unconditional = {"run": f"cat {browser}"}
        called = {"if": condition, "steps": [unconditional]}
        with patch.dict(called_jobs, {"conditional": called}, clear=True):
            got = list(job_steps({"uses": workflow, "with": given}))
        if got != ([unconditional] if keep else []):
            problems.append(f"{description}: caller-literal called-job retention is {bool(got)}, not {keep}")

    jobs, _, _ = ci_context()
    required = set().union(*IMAGE_STEP_INPUTS.values())
    for description, dockerfile in (("unresolved", "${{ inputs.image }}"), ("absent", None)):
        caller = dict(jobs["browser-image"])
        caller["with"] = dict(caller["with"])
        if dockerfile is None:
            caller["with"].pop("dockerfile")
        else:
            caller["with"]["dockerfile"] = dockerfile
        name = f"image-step-files-{description}-fixture"
        with patch.dict(jobs, {name: caller}):
            missing = required - step_files(name).keys()
            if missing:
                problems.append(f"{description} caller loses applicable files: {', '.join(sorted(missing))}")
        step_files.cache_clear()


@cache
def _bun_targets_raw():
    found, error = query(BUN_TARGETS)
    if found is None:
        return None, f"the Bun test targets cannot be listed: {error}"
    if not found:
        return None, f"no test target runs {BUN_RUNNER}, so no Bun test target exists"
    return found, None


def bun_targets():
    found, error = _bun_targets_raw()
    if error:
        problems.append(error)
    return found


def held_by(inputs, universe, what):
    """Each path of inputs is an input of every target of universe. One query asks it of every
    path at once; only where some target misses one does a query a path say which."""
    tracked_files = tracked()
    matched = []
    for path in inputs:
        if path not in tracked_files:
            problems.append(f"{path}: git tracks no such file")
            continue
        matched.append(path)
    if not matched:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label_of(path)}")' for path in matched)
    missing, _ = query(f"let u = {universe} in $u except ({every})")
    if missing == []:
        return
    for path in matched:
        label = label_of(path)
        missing, error = query(f'({universe}) except rdeps({universe}, "{label}")')
        if missing is None:
            problems.append(f"{path}: rdeps of {label} fails: {error}")
        for target in missing or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def f1(name):
    """Fixture bazel/testdata/f1/<name>: bazel-diff's answer for its change names each test its
    expect lines list, the tests that read the changed file at the commit it was captured at."""
    path = F1 / name
    if not path.is_file():
        problems.append(f"{path}: no such fixture (bazel-diff's answer for a scratch change)")
        return
    lines = path.read_text().splitlines()
    changed = next((line.split(":", 1)[1].strip() for line in lines if line.startswith("# changed:")), None)
    if not changed:
        problems.append(f"{path}: no '# changed: <path>' line says which file its change edits")
        return
    if changed not in tracked():
        problems.append(f"{path}: its change edits {changed}, which git tracks no more: capture it again over a file that is")
    expected = {line.split(":", 1)[1].strip() for line in lines if line.startswith("# expect:")}
    answered = {line.strip() for line in lines if line.strip() and not line.startswith("#")}
    if not expected:
        problems.append(f"{path}: no '# expect: <label>' line names a test the change to {changed} must reach, which tests nothing")
    for target in sorted(expected - answered):
        problems.append(f"{path}: bazel-diff's answer for the change to {changed} does not name {target}")


def workspace_inputs():
    root = json.loads(Path("package.json").read_text())
    inputs = ["bun.lock", "package.json"]
    for workspace in root.get("workspaces") or []:
        manifest = f"{workspace}/package.json"
        inputs.append(manifest)
        data = json.loads(Path(manifest).read_text()) if Path(manifest).is_file() else {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    inputs += sorted(path for path in tracked() if path.startswith("patches/"))
    return inputs


def lock_inputs():
    targets = bun_targets()
    if targets is not None:
        # A target that runs with no install (bun-no-install) reads no manifest or lock file.
        held_by(workspace_inputs(), f'{BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...))', "every Bun test target that installs")
    f1("go-sum.txt")
    f1("module-bazel-lock.txt")


def pin_inputs():
    _, _, modelled = ci_context()
    units_by_job = ci_units()
    native = ci_native()
    held_by([".bazelversion", ".bazelrc"], "tests(//...)", "every test target")
    if bun_targets() is not None:
        held_by([".bun-version"], BUN_TARGETS, "every Bun test target")
    # Each pin's holders among the targets of every unit of the jobs that read it, in one query a
    # pin; each job's targets are its patterns read against the rules of the graph, so a job with
    # a holder costs no query. A job they find none for is asked of Bazel on its own, as the
    # message it gets says.
    rules = graph("//...")
    for pin in shell_pins():
        readers = {}
        for name in modelled:
            if pin not in step_files(name):
                continue
            units = units_by_job.get(name) or {}
            if missing_execution_unit(name, units, native):
                problems.append(f"{name}: its steps read {pin}, and it has no unit whose target could hold it")
                continue
            readers[name] = pin_targets(name, units, native)
        if not readers:
            continue
        holders, _ = query(f'rdeps({" + ".join(readers.values())}, "{label_of(pin)}")')
        holder_set = set(holders) if holders is not None else None
        for name, targets in readers.items():
            held = unit_targets(units_by_job.get(name, {}), rules)
            if name in native and held is not None:
                held.add(f"//.github/ci/jobs:{name}_steps")
            if holder_set is not None and held and held & holder_set:
                continue
            found, error = query(f'({targets}) intersect rdeps({targets}, "{label_of(pin)}")')
            if found is None:
                problems.append(f"{name}: rdeps of {pin} fails: {error}")
            elif not found:
                problems.append(f"{name}: its steps read {pin}, and no target of its units holds it")
    f1("go-work-go-line.txt")


# The test targets no unit holds whose test files a step of a job that runs on every change runs
# itself, each with that job and the file its step names: lint runs them on every change, so no
# unit needs to.
ALWAYS_RUN_STEPS = {
    "//scripts/e2e/lib:bun_test_worker_tar": ("lint", "scripts/e2e/lib/worker-tar.test.ts"),
}


def every_test_target_in_a_unit():
    units = ci_units()
    expressions = [f"tests({expression(entry['patterns'])})" for job in units.values() for entry in job.values()]
    if not expressions:
        problems.append("bazel/bazel-select.sh units names no unit")
        return
    unheld, error = query(f"tests(//...) except ({' + '.join(expressions)})")
    if unheld is None:
        problems.append(f"the query of the test targets no unit holds fails: {error}")
        return
    coverage, checkout, native_rows, native = native_declarations()
    rules = coverage.query_rules("set(" + " ".join(unheld) + ")") if unheld else {}
    for label in sorted(unheld):
        if label in rules and prepared_native_target(label, rules[label], coverage, checkout, native_rows, native):
            continue
        held = ALWAYS_RUN_STEPS.get(label)
        if held is None:
            problems.append(f"{label}: no unit of any job holds it, so no job runs it")
            continue
        job, path = held
        if path not in Path(f".github/workflows/ci-job-{job}.yaml").read_text():
            problems.append(f"{label}: no unit holds it, and {job}'s steps no longer run {path}")
    for label in sorted(set(ALWAYS_RUN_STEPS) - set(unheld)):
        problems.append(f"{label}: a unit holds it now, so ALWAYS_RUN_STEPS names it for nothing")


# The directories a step of envoy-go-build reads whole, each with the step that reads it.
STEP_DIRECTORIES = {
    ".dispatch/architecture/": "its architecture-check step judges the action's default path, .dispatch/architecture",
    ".github/workflows/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ".github/actions/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ".github/scripts/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    "scripts/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
}


def step_directories_declared():
    """A step that reads a directory reads every file under it, so a change to one must start the
    job: each file there is a source of the job's step target or of a test of its units.
    envoy-go-build's step "Check this repository's architecture notes" runs
    .github/actions/architecture-check with no path:, so it judges the action's default,
    .dispatch/architecture (action.yml, inputs.path.default), and its step "Check that no CI file
    of this repository compares the spec files" runs spec-check guard, which reads every regular
    file under .github/workflows, .github/actions, .github/scripts and scripts."""
    target = "//.github/ci/jobs:envoy-go-build_steps"
    units = ci_units().get("envoy-go-build") or {}
    holders = [f"tests({expression(entry['patterns'])})" for entry in units.values()] + [target]
    sources, error = query(f'kind("source file", deps({" + ".join(holders)}))')
    if sources is None:
        problems.append(f"envoy-go-build: bazel query of its targets' sources fails: {error}")
        return
    held = {path_of(label) for label in sources}
    files = tracked()
    # A directory REPO.bazel's ignore_directories names is outside the graph: no target can hold
    # its files, and bazel-diff sees no change to them.
    ignored = tuple(f"{entry}/" for entry in re.findall(r'^\s*"([^"*]+)",', Path("REPO.bazel").read_text(), re.M))
    for directory, why in STEP_DIRECTORIES.items():
        under = sorted(path for path in files if path.startswith(directory) and not path.startswith(ignored))
        if not under:
            problems.append(f"{directory}: git tracks no file there, so nothing here can be held")
            continue
        missing = [path for path in under if path not in held]
        for path in missing[:5]:
            problems.append(f"envoy-go-build: {path} is a source of neither {target} nor a test of its units, "
                            f"so a change to it starts no envoy-go-build, which reads it ({why})")
        if len(missing) > 5:
            problems.append(f"envoy-go-build: and {len(missing) - 5} more files under {directory}")


def ignored_directories_untracked():
    """No file git tracks is under a directory REPO.bazel's ignore_directories names: Bazel reads
    no file there, so no target can hold one and bazel-diff sees no change to it, and a step or a
    test that reads it (spec-check guard's walk of scripts, api_repository_walk_test's of every
    tracked Go and TypeScript file) would not start for a change to it. An entry is a glob
    pattern over directories, where ** matches any number of them."""
    entries = re.findall(r'^\s*"([^"]+)",', Path("REPO.bazel").read_text(), re.M)
    if not entries:
        problems.append("REPO.bazel: no ignore_directories entry read, so this case checks nothing")
    files = sorted(tracked())
    for entry in entries:
        pattern = re.compile(re.escape(entry).replace(r"\*\*/", "(?:[^/]+/)*").replace(r"\*", "[^/]*") + "/")
        under = [path for path in files if pattern.match(path)]
        for path in under[:5]:
            problems.append(f"REPO.bazel: ignore_directories names {entry}, and git tracks {path} there, so no "
                            "target holds it and a change to it starts no job: take the entry out, and keep "
                            "Gazelle off a Go module there with a gazelle:exclude directive in //:BUILD.bazel")
        if len(under) > 5:
            problems.append(f"REPO.bazel: and {len(under) - 5} more files git tracks under {entry}")


CASES = {
    "every-job-has-a-class": every_job_has_a_class,
    "every-step-file-declared": every_step_file_declared,
    "image-step-files-required": image_step_files_required,
    "image-step-files-isolated": image_step_files_isolated,
    "image-step-conditions-conservative": image_step_conditions_conservative,
    "every-test-target-in-a-unit": every_test_target_in_a_unit,
    "lock-inputs": lock_inputs,
    "pin-inputs": pin_inputs,
    "step-directories-declared": step_directories_declared,
    "ignored-directories-untracked": ignored_directories_untracked,
}
for mode in modes:
    os.environ["CI_BAZEL_JOBS_CASE"] = mode
    started = monotonic()
    print(f"timing: case {mode} start", file=timing, flush=True)
    try:
        problems.clear()
        CASES[mode]()
        (out_dir / f"{mode}.out").write_text("\n".join(problems) + ("\n" if problems else ""))
        (out_dir / f"{mode}.status").write_text("1" if problems else "0")
    finally:
        print(f"timing: case {mode} elapsed={monotonic() - started:.3f}s", file=timing, flush=True)
PY

# bazel/tree_aggregates.py's nested(), imported and run over a scratch tree in which d holds a
# go.mod (the module whose directory the aggregate is for), d/n holds one (a module of its own
# below d), and d/a/b holds none: each row is a package and its answer.
read -r -d '' NESTED <<'PY' || true
import sys
import tempfile
from pathlib import Path

sys.path[:0] = ["bazel"]
from tree_aggregates import nested  # noqa: E402

ROWS = [
    ("d", False, "the directory itself, whose go.mod is its own module's"),
    ("d/a/b", False, "a package with no go.mod between it and the directory"),
    ("d/n", True, "a package that holds a go.mod of its own"),
    ("d/n/p", True, "a package below a go.mod under the directory"),
]
failed = False
with tempfile.TemporaryDirectory() as root:
    for directory in ("d/a/b", "d/n/p"):
        Path(root, directory).mkdir(parents=True)
    for module in ("d", "d/n"):
        Path(root, module, "go.mod").write_text("module example.com/m\n")
    for package, want, what in ROWS:
        got = nested(f"{root}/d", f"{root}/{package}")
        if got != want:
            print(f"bazel/tree_aggregates.py: nested(d, {package}) is {got}, not {want}: {what}")
            failed = True
sys.exit(1 if failed else 0)
PY

# tree_aggregates_complete: NESTED's rows, then bazel/tree-aggregates.sh --check; fails when either
# fails.
tree_aggregates_complete() {
  local status=0
  env PYTHONDONTWRITEBYTECODE=1 python3 -c "$NESTED" || status=1
  bazel/tree-aggregates.sh --check || status=1
  return "$status"
}

# run_case <case> <command…>: runs one case, prints what it found, and counts it.
run_case() {
  local name=$1 out status started
  shift
  local -x CI_BAZEL_JOBS_CASE=$name
  echo "case: $name"
  started=$(monotonic)
  echo "timing: case $name start" >&2
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  report_duration "case $name" "$started"
  if [ -n "$out" ]; then
    sed 's/^/    /' <<< "$out"
  fi
  check "$name" "$(is "$status" 0)"
}

cases=("$@")
if [ "${#cases[@]}" -eq 0 ]; then
  cases=(every-job-has-a-class every-step-file-declared image-step-files-required image-step-files-isolated image-step-conditions-conservative step-directories-declared ignored-directories-untracked every-test-target-in-a-unit every-test-file-in-a-target tree-aggregates-complete lock-inputs pin-inputs go-name-lists)
fi

py_cases=()
for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target | tree-aggregates-complete | go-name-lists) ;;
    every-job-has-a-class | every-step-file-declared | image-step-files-required | image-step-files-isolated | image-step-conditions-conservative | every-test-target-in-a-unit | ignored-directories-untracked | lock-inputs | pin-inputs | step-directories-declared)
      py_cases+=("$name")
      ;;
    *)
      echo "unknown case: $name" >&2
      exit 2
      ;;
  esac
done

py_dir=$(mktemp -d)
trap 'rm -rf "$py_dir"' EXIT
# A separate pipe keeps timing live even when a reader captures both of Bazel's output streams.
# Keep one writer open until exit, then drain the reader before removing the scratch directory.
export CI_BAZEL_JOBS_TIMING_PIPE="$py_dir/timing"
mkfifo "$CI_BAZEL_JOBS_TIMING_PIPE"
cat "$CI_BAZEL_JOBS_TIMING_PIPE" >&2 &
timing_pid=$!
exec {timing_fd}>"$CI_BAZEL_JOBS_TIMING_PIPE"
trap 'exec {timing_fd}>&-; wait "$timing_pid" || true; rm -rf "$py_dir"' EXIT

# All helpers already honor BAZEL. This temporary wrapper times their calls without buffering or
# changing the real command's stdin, stdout or stderr, and without changing its cache options.
export CI_BAZEL_JOBS_REAL_BAZEL=$BAZEL
cat > "$py_dir/bazel" <<'PY'
#!/usr/bin/env python3
import os
import shlex
import signal
import subprocess
import sys
from pathlib import Path
from time import monotonic

command = [os.environ["CI_BAZEL_JOBS_REAL_BAZEL"], *sys.argv[1:]]
identity = f"bazel[{os.getpid()}] case={os.environ['CI_BAZEL_JOBS_CASE']}"
details = f"command={shlex.join(command)}"
for argument in sys.argv[1:]:
    if argument.startswith("--query_file="):
        details += f" query={Path(argument.split('=', 1)[1]).read_text().strip()!r}"
status = None
with open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1) as timing:
    started = monotonic()
    print(f"timing: {identity} start {details}", file=timing, flush=True)
    try:
        status = subprocess.call(command)
    finally:
        print(f"timing: {identity} elapsed={monotonic() - started:.3f}s exit={status}", file=timing, flush=True)
if status < 0:
    if -status not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(-status, signal.SIG_DFL)
    os.kill(os.getpid(), -status)
sys.exit(status)
PY
chmod +x "$py_dir/bazel"
export BAZEL="$py_dir/bazel"
report_duration startup "$harness_started"
py_err=""
if [ "${#py_cases[@]}" -gt 0 ]; then
  batch_started=$(monotonic)
  echo "timing: shared-python-batch start" >&2
  # All requested Python cases run in one process, sharing tracked files, units, step files and
  # graph queries; PYTHONDONTWRITEBYTECODE leaves no __pycache__ in .github/scripts or bazel.
  py_err=$(env PYTHONDONTWRITEBYTECODE=1 python3 -u -c "$PROGRAM" "$py_dir" "${py_cases[@]}" 2>&1) || true
  report_duration shared-python-batch "$batch_started"
fi

for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target) run_case "$name" bazel/test-inventory.sh ;;
    tree-aggregates-complete) run_case "$name" tree_aggregates_complete ;;
    go-name-lists) run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py ;;
    every-job-has-a-class | every-step-file-declared | image-step-files-required | image-step-files-isolated | image-step-conditions-conservative | every-test-target-in-a-unit | ignored-directories-untracked | lock-inputs | pin-inputs | step-directories-declared)
      echo "case: $name"
      if [ -f "$py_dir/$name.status" ]; then
        out=$(cat "$py_dir/$name.out")
        status=$(cat "$py_dir/$name.status")
      else
        out=$py_err
        status=1
      fi
      if [ -n "$out" ]; then
        sed 's/^/    /' <<< "$out"
      fi
      check "$name" "$(is "$status" 0)"
      ;;
  esac
done

report_duration total "$harness_started"
summary "ci-bazel-jobs: the jobs of ci.yaml and the inputs of their Bazel targets"
