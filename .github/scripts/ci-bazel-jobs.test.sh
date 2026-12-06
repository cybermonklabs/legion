#!/usr/bin/env bash
# The inventory tests over this repository's own tree: every job of ci.yaml is either a set of
# Bazel targets or a job that runs on every change, and each input that decides what a job runs is
# an input of those targets in the Bazel graph.
#
# Cases (each prints one PASS or FAIL line, and the problems it found):
#   every-job-has-a-class      Each job of ci.yaml is in one class of ci-ok's, as
#                              ci_ok_classes.py reads them off its if: (CI_OK_EXEMPT, run on
#                              every change, or selected by an output of changes), and each job
#                              an output selects has a unit: a BAZEL_UNIT and its BAZEL_TARGETS
#                              in the env: of a sub-job of the workflow it calls, or of its
#                              inline job, as `bazel/bazel-select.sh units` reads them, the
#                              reader the first job's answer uses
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
#   step-directories-declared  a directory a step reads is declared whole: each file under
#                              .dispatch/architecture (envoy-go-build's architecture-check step)
#                              and under .github/workflows, .github/actions, .github/scripts and
#                              scripts (its spec-check guard step) is a source file of
#                              //.github/ci/jobs:envoy-go-build_steps or of a test of
#                              envoy-go-build's units (except files under a directory REPO.bazel
#                              ignores).
#   step-transitive-reads      files a step's script or install reads transitively beyond the
#                              direct path walk of every-step-file-declared are inputs of its
#                              target: each row of STEP_TRANSITIVE_READS below names a target, a
#                              file or a directory ending in / (every file git tracks under it),
#                              and why the target reads it.
#   ignored-directories-untracked no directory REPO.bazel's ignore_directories names holds a
#                              file git tracks: Bazel reads no file there, so no target holds
#                              it and a change to it starts no job, whatever step or test reads
#                              it.
#   every-test-target-in-a-unit each test target of the graph is held by a unit of some job, so the
#                              job that unit belongs to runs it when the tool reaches it, or is
#                              one ALWAYS_RUN_STEPS names, whose file a step of lint runs on every
#                              change.
#   every-test-file-in-a-target bazel/test-inventory.sh passes.
#   tree-aggregates-complete   each tree aggregate (bazel/tree-aggregates.sh) lists the all_files
#                              of every package under its directory, and each go_tree aggregate
#                              the go_library targets under its directory: the script's --check
#                              mode passes, and the script with no argument writes what they lack.
#   lock-inputs                bun.lock, .bun-version, each file: tarball a manifest installs, each
#                              patch under patches/ and the root manifest's package_fields (its
#                              read fields, bun_manifest_fields of bazel/bun/defs.bzl) are inputs
#                              of every Bun
#                              test target that installs (rdeps), and so is the package_fields of
#                              each workspace it installs from (the one its package is in, and
#                              each whose manifest its package's BUILD file owns); no such
#                              target's runfiles hold a workspace manifest whole but those
#                              workspaces', beyond the rows of WHOLE_MANIFEST_READS, so a change
#                              to a field no Bun target reads of another workspace leaves the
#                              action key of each Bun target of another workspace the same, and a
#                              run that reads
#                              the cache serves it (CI's bazel-diff selection still reaches each
#                              target that holds that workspace's package_fields, whose rule reads
#                              the whole manifest). One tagged bun-no-install (install = False in
#                              bazel/bun/defs.bzl) runs with no node_modules and reads none of
#                              them.
#                              //:bun_frozen_install_inputs holds the lock and every manifest
#                              whole, for the targets of a frozen install outside Bazel, and
#                              //:bun_workspace_fields the package_fields of every workspace, for
#                              a pack's. bazel-diff's answers (bazel/testdata/f1) for a go.sum
#                              change and a MODULE.bazel.lock change name each Go test target that
#                              reads them.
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
# The cases read the tree they run in and ask Bazel about it, so they need a Bazel server and the
# graph's external repositories, as ci.yaml's first job does.
#
# Usage: .github/scripts/ci-bazel-jobs.test.sh [case...]   (no case: every case)
# BAZEL names the Bazel command to run (default: bazel).
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export BAZEL=${BAZEL:-bazel}

read -r -d '' PROGRAM <<'PY' || true
from functools import cache
import json
import os
import re
import subprocess
import sys
from pathlib import Path

import yaml

sys.path[:0] = [".github/scripts", "bazel"]
import bazel_patterns  # noqa: E402
from bazel_patterns import Graph, expression, path_of  # noqa: E402
from ci_ok_classes import classes  # noqa: E402  (the reading of the classes ci-ok makes)

BAZEL = os.environ["BAZEL"]
out_dir = Path(sys.argv[1])
modes = sys.argv[2:]
problems: list[str] = []
F1 = Path("bazel/testdata/f1")
BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'


@cache
def tracked():
    return set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


@cache
def shell_pins():
    return [".github/ci-tools.yaml", ".github/ci-images.yaml"] + sorted(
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


# The Starlark expression bazel cquery prints a target's runfiles with: a `label<TAB>path` line for
# each file.
RUNFILES_EXPR = (r'"\n".join([str(target.label) + "\t" + f.short_path'
                 r' for f in providers(target)["DefaultInfo"].default_runfiles.files.to_list()])')
_runfiles = {}


def runfiles(targets):
    """({target: the paths of its default runfiles}, None) for each of targets, from one bazel
    cquery of those not asked before, or (None, the error's last line). What a test's key holds of
    the tree is its runfiles; its graph reaches more, through a rule whose outputs leave a
    dependency's files out (a go_srcs holds the Go sources of the go_test it names, not the test's
    data)."""
    wanted = sorted(set(targets) - _runfiles.keys())
    if wanted:
        done = subprocess.run(
            [BAZEL, "cquery", f"set({' '.join(wanted)})", "--output=starlark", f"--starlark:expr={RUNFILES_EXPR}"],
            capture_output=True, text=True,
        )
        if done.returncode != 0:
            lines = [line for line in done.stderr.splitlines() if line.strip()]
            errors = [line for line in lines if line.startswith("ERROR:")]
            return None, (errors or lines or [f"exit {done.returncode}"])[-1]
        found = {target: set() for target in wanted}
        for line in done.stdout.splitlines():
            if not line.strip():
                continue
            label, _, path = line.partition("\t")
            # Bazel prints a label of the main repository as @@//package:name.
            label = label.removeprefix("@@")
            if label not in found:
                return None, f"bazel cquery printed the runfiles of {label}, which it was not asked of"
            found[label].add(path)
        _runfiles.update(found)
    return {target: _runfiles[target] for target in targets}, None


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
    # The jobs the tool models: each job an output of changes selects.
    ci_modelled = [name for name in ci_jobs if name in ci_classes["selected_by"]]
    return ci_jobs, ci_classes, ci_modelled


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


def code_text(path):
    """The lines of a script that are code: a comment line says what a file is for, not what it
    reads. Python is read as its string constants, less each docstring, and the module file of
    each import that is a file beside it (bun_test_run.py imports bun_test_record)."""
    text = Path(path).read_text(errors="replace")
    if path.endswith(".py"):
        import ast

        try:
            tree = ast.parse(text)
        except SyntaxError:
            return text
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


def inner_jobs(path, caller):
    """The jobs of a called workflow that run for this caller: a job whose if: compares an input
    with values none of which is the caller's value for that input runs for another caller. A
    value the caller computes (${{ ... }}) may be any of them, so it skips no job."""
    given = {key: str(value) for key, value in (caller.get("with") or {}).items() if "${{" not in str(value)}
    for name, job in (load(path).get("jobs") or {}).items():
        condition = str(job.get("if") or "")
        skip = False
        for key, value in given.items():
            compared = re.findall(rf"inputs\.{re.escape(key)}\s*==\s*'([^']*)'", condition)
            if compared and value not in compared:
                skip = True
        if not skip:
            yield name, job


def job_steps(job):
    """Every step a job of ci.yaml runs, through each local workflow it calls."""
    uses = job.get("uses")
    if isinstance(uses, str) and uses.startswith("./"):
        for _, inner in inner_jobs(uses[2:], job):
            yield from job_steps(inner)
        return
    for step in job.get("steps") or []:
        if isinstance(step, dict):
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

    def add_action(directory, reason):
        for path in sorted(tracked_files):
            if path.startswith(directory + "/"):
                add(path, reason)

    for step in job_steps(jobs[name]):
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
        for named in named_paths(code_text(path), os.path.dirname(path)):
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
        if not units:
            problems.append(f"{name}: the output {ci_classes['selected_by'][name]} of changes selects it, and no BAZEL_UNIT of {where_units(name)} names it")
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
    roots = set()
    if "every-step-file-declared" in modes:
        roots.update(f"//.github/ci/jobs:{name}_steps" for name in modelled if f"//.github/ci/jobs:{name}_steps" in declared)
    if "step-transitive-reads" in modes:
        roots.update(target for target, _, _ in STEP_TRANSITIVE_READS)
    return closures(sorted(roots))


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
        for path, reason in sorted(step_files(name).items()):
            if path not in held:
                problems.append(f"{name}: {path} is no source file of {target} ({reason})")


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
    """Each path of inputs is an input of every target of universe: held_labels of their labels,
    where the problem of a failed query names the path."""
    tracked_files = tracked()
    labels = []
    path_of_label = {}
    for path in inputs:
        if path not in tracked_files:
            problems.append(f"{path}: git tracks no such file")
            continue
        label = label_of(path)
        labels.append(label)
        path_of_label[label] = path
    held_labels(labels, universe, what, failed=lambda label: f"{path_of_label[label]}: rdeps of {label} fails")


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


def held_labels(labels, universe, what, failed=lambda label: f"{label}: rdeps of it fails"):
    """Each label is a dependency of every target of universe. One query asks it of every label at
    once; only where some target misses one does a query a label say which. failed(label) begins
    the problem a failed query of one label reports."""
    if not labels:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label}")' for label in labels)
    missing, _ = query(f"let u = {universe} in $u except ({every})")
    if missing == []:
        return
    for label in labels:
        missing, error = query(f'({universe}) except rdeps({universe}, "{label}")')
        if missing is None:
            problems.append(f"{failed(label)}: {error}")
        for target in missing or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


@cache
def workspaces():
    """The directory of each workspace the root manifest lists."""
    root = json.loads(Path("package.json").read_text())
    return tuple(workspace.rstrip("/") for workspace in root.get("workspaces") or [])


def package_of(target):
    """The package of a label //<package>:<name>."""
    return target[2:].partition(":")[0]


def workspace_of(package):
    """The workspace whose directory holds a package, the deepest such, or None outside them all."""
    found = None
    for workspace in workspaces():
        if package == workspace or package.startswith(workspace + "/"):
            if found is None or len(workspace) > len(found):
                found = workspace
    return found


def installed_by(package):
    """The workspaces a Bun target of a package installs from (BUN_WORKSPACES of
    bazel/bun/defs.bzl): the one whose directory holds the package, and each whose manifest the
    package's BUILD file owns (a directory of the package that is a workspace of its own)."""
    found = workspace_of(package)
    owned = [workspace for workspace in workspaces()
             if workspace != found and package_of(label_of(f"{workspace}/package.json")) == package]
    return ([found] if found is not None else []) + owned


def fields_of(workspace):
    """The label of a workspace's package_fields, beside its manifest in the package that owns it."""
    return label_of(f"{workspace}/package_fields")


def manifests():
    """The root manifest and each workspace manifest it lists."""
    return ["package.json"] + [f"{workspace}/package.json" for workspace in workspaces()]


@cache
def lock_sources():
    """What decides the install beside the manifests: the lock, the Bun version, each file: tarball
    a manifest installs and each patch under patches/."""
    inputs = ["bun.lock", ".bun-version"]
    for workspace in workspaces():
        manifest = f"{workspace}/package.json"
        data = json.loads(Path(manifest).read_text()) if Path(manifest).is_file() else {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    inputs += sorted(path for path in tracked() if path.startswith("patches/"))
    return tuple(inputs)


# The Bun targets that hold a manifest whole beside their own workspace's: (target, manifest, what
# the target reads of it that its package_fields.json does not hold).
WHOLE_MANIFEST_READS = [
    (
        "//packages/dispatch:check_programs",
        "packages/proof-editor/package.json",
        "scripts/check-programs.ts reads the proof editor's scripts: the project its typecheck script hands "
        "tsc, and each script //packages/proof-editor's targets run with bun run",
    ),
    (
        "//packages/dispatch:bun_test_harness",
        "packages/contracts/package.json",
        "its before runs bun run build:contracts, which runs contracts' build:dispatch script, and "
        "e2e/__tests__/contracts-build-entries.test.ts runs that script too: bun run reads contracts' scripts",
    ),
    (
        "//packages/pi-legion:bun_test",
        "packages/pi-envoy/package.json",
        "rig.sh packs pi-envoy (scripts/e2e/lib/pack-plugin.sh), and the pack reads its scripts, files and omp fields",
    ),
    (
        "//packages/pi-legion:bun_test_score",
        "packages/pi-envoy/package.json",
        "rig.sh packs pi-envoy (scripts/e2e/lib/pack-plugin.sh), and the pack reads its scripts, files and omp fields",
    ),
    (
        "//scripts/e2e/lib:bun_test",
        "package.json",
        "it runs the root manifest's test:e2e-lib script, which bun run reads from its scripts",
    ),
]


def bun_fields(universe):
    """The Bun targets of universe hold the package_fields of the root and of each workspace they
    install from, and no workspace manifest whole but those workspaces' and the rows of
    WHOLE_MANIFEST_READS: so a change to a field that no Bun target reads of another workspace, in
    one workspace's manifest, leaves the action key of each Bun target of another the same."""
    found, error = query(universe)
    if found is None:
        problems.append(f"the Bun test targets that install cannot be listed: {error}")
        return
    held_labels(["//:package_fields"], universe, "every Bun test target that installs")

    by_workspace = {}
    for target in found:
        for workspace in installed_by(package_of(target)):
            by_workspace.setdefault(workspace, []).append(target)
    terms = {}
    for workspace, members in sorted(by_workspace.items()):
        members_set = f"set({' '.join(members)})"
        terms[workspace] = f'({members_set} except rdeps({members_set}, "{fields_of(workspace)}"))'
    if terms:
        missing, error = query(" + ".join(terms.values()))
        if missing is None:
            problems.append(f"the query of each Bun target's own workspace fields fails: {error}")
        elif missing:
            # Only where some target misses one does a query a workspace say which.
            for workspace, term in terms.items():
                lacking, error = query(term)
                if lacking is None:
                    problems.append(f"{fields_of(workspace)}: the query of its holders fails: {error}")
                for target in lacking or []:
                    problems.append(f"{target}: {fields_of(workspace)} is no input of it, and a Bun target "
                                    f"that installs from the workspace {workspace} must hold it "
                                    f"(bazel/bun/defs.bzl adds it)")

    # A target's graph holds a manifest whole when a node of its closure other than a
    # bun_manifest_fields rule names the manifest directly (its own data, a filegroup's srcs): the
    # field rule names it too, as the input its action reads, and holding that rule holds only the
    # fields. A field rule's own dependencies are other field rules and its tools, so a node that
    # names the manifest directly and is no field rule is reached from the target only through
    # nodes that are none. The graph is a superset of what the target's key holds (runfiles).
    def whole(manifest):
        label = label_of(manifest)
        return (f'($u intersect rdeps($u, rdeps($d, "{label}", 1) except "{label}" except '
                f'kind("^_bun_manifest_fields rule$", $d)))')

    rows = {}
    for target, manifest, _ in WHOLE_MANIFEST_READS:
        rows.setdefault(manifest, set()).add(target)
    allowed = {}
    for manifest in manifests():
        if manifest not in tracked():
            problems.append(f"{manifest}: git tracks no such file, and the root manifest lists its workspace")
            continue
        owner = None if manifest == "package.json" else manifest.rpartition("/")[0]
        allowed[manifest] = set(by_workspace.get(owner, ())) | rows.get(manifest, set())

    def beyond(manifest):
        kept = allowed[manifest]
        return f"({whole(manifest)} except set({' '.join(sorted(kept))}))" if kept else whole(manifest)

    if allowed:
        prefix = f"let u = {universe} in let d = deps($u) in "
        extra, error = query(prefix + " + ".join(beyond(manifest) for manifest in allowed))
        if extra is None:
            problems.append(f"the query of the manifests the Bun targets hold whole fails: {error}")
        elif extra:
            # The graph names the candidates, and a candidate holds a manifest whole only where its
            # runfiles hold it. Only where one does does a query a manifest say which.
            files, error = runfiles(extra)
            if files is None:
                problems.append(f"the query of the manifests the Bun targets hold whole fails: {error}")
            elif any(manifest in files[target] for target in extra for manifest in allowed):
                for manifest in allowed:
                    holders, error = query(prefix + beyond(manifest))
                    if holders is None:
                        problems.append(f"{manifest}: the query of its holders fails: {error}")
                        continue
                    held, error = runfiles(holders)
                    if held is None:
                        problems.append(f"{manifest}: the query of its holders fails: {error}")
                        continue
                    for target in holders:
                        if manifest in held[target]:
                            problems.append(f"{target}: holds {manifest} whole, which is no manifest of a "
                                            f"workspace it installs from: hold that workspace's package_fields "
                                            f"(bazel/bun/defs.bzl), or add a row to WHOLE_MANIFEST_READS naming "
                                            f"what it reads beyond those fields")

    if WHOLE_MANIFEST_READS:
        # A row's target holds its manifest whole where its runfiles hold it, and the row is stale
        # where they do not, whatever the graph reaches.
        files, error = runfiles(sorted({target for target, _, _ in WHOLE_MANIFEST_READS}))
        for target, manifest, _ in WHOLE_MANIFEST_READS:
            if files is None:
                problems.append(f"{target}: the query of whether it holds {manifest} whole fails: {error}")
            elif manifest not in files[target]:
                problems.append(f"{target}: WHOLE_MANIFEST_READS names it for {manifest}, which it does not "
                                f"hold whole: take the row out")


def lock_inputs():
    targets = bun_targets()
    if targets is not None:
        # A target that runs with no install (bun-no-install) reads no manifest or lock file.
        installing = f'{BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...))'
        held_by(lock_sources(), installing, "every Bun test target that installs")
        bun_fields(installing)
    held_by([*manifests(), *lock_sources()], "//:bun_frozen_install_inputs", "//:bun_frozen_install_inputs")
    held_labels(
        ["//:package_fields"] + [fields_of(workspace) for workspace in workspaces()],
        "//:bun_workspace_fields",
        "//:bun_workspace_fields",
    )
    f1("go-sum.txt")
    f1("module-bazel-lock.txt")


def pin_inputs():
    _, _, modelled = ci_context()
    units_by_job = ci_units()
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
            if not units:
                problems.append(f"{name}: its steps read {pin}, and it has no unit whose target could hold it")
                continue
            readers[name] = " + ".join(expression(entry["patterns"]) for _, entry in sorted(units.items()))
        if not readers:
            continue
        holders, _ = query(f'rdeps({" + ".join(readers.values())}, "{label_of(pin)}")')
        holder_set = set(holders) if holders is not None else None
        for name, targets in readers.items():
            held = unit_targets(units_by_job[name], rules)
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
    "//.github/scripts:ci_citations_test": ("lint", ".github/scripts/ci-citations.test.sh"),
    "//scripts/e2e/lib:bun_test_nats_image": ("lint", "scripts/e2e/lib/nats-image.test.ts"),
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
    for label in sorted(unheld):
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

# Transitive reads a step's script or install performs that every-step-file-declared's direct path
# walk does not reach: (target, path, why). A path is a file, which must be a source file of
# deps(target), or a directory ending in /, every file of which git tracks must be one.
STEP_TRANSITIVE_READS = [
    (
        "//.github/ci/jobs:tool-fallback_steps",
        ".github/actions/",
        "the grep of tool-fallback-row-call-sites.sh reads every file under .github/actions for each row's readers",
    ),
    (
        "//docs/site:build",
        "packages/envoy/internal/cipher/secretstore/",
        "cipher-refgen's storeExitCalls, which docs:build runs, walks every non-test Go file under the secretstore directory",
    ),
    (
        "//.github/ci/jobs:pg_connection_ceiling",
        "packages/envoy/internal/dispatch/store/cmd/connections/main.go",
        "pg-connection-ceiling.sh runs `go run ./internal/dispatch/store/cmd/connections`",
    ),
    (
        "//.github/ci/jobs:pg_connection_ceiling",
        "go.work",
        "pg-connection-ceiling.sh runs `go run` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:daemon-go_steps",
        "scripts/daemon-contract-order.sh",
        "bazel/go/contract-order-status.sh runs scripts/daemon-contract-order.sh for daemon-go's merge-order unit",
    ),
    (
        "//.github/ci/jobs:proof-sdk-offline_steps",
        "packages/contracts/scripts/gen-api.ts",
        "bun install runs the root package.json postinstall (packages/contracts/scripts/gen-api.ts)",
    ),
    (
        "//.github/ci/jobs:proof-sdk-offline_steps",
        "packages/contracts/schemas/dispatch-openapi.json",
        "packages/contracts/scripts/gen-api.ts reads both Dispatch OpenAPI documents during postinstall",
    ),
    (
        "//.github/ci/jobs:proof-sdk-offline_steps",
        "packages/contracts/schemas/dispatch-openapi-v2.json",
        "packages/contracts/scripts/gen-api.ts reads both Dispatch OpenAPI documents during postinstall",
    ),
    (
        "//.github/ci/jobs:lint_go_notices_steps",
        "go.work",
        "go-release-notices.sh runs host `go` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:lint_go_notices_steps",
        "packages/envoy/infra/internal/natschart/LICENSE",
        "go-third-party-notices.sh copies the NATS Helm chart's LICENSE into the notices of "
        "pulumi-resource-envoy-infra, which links internal/natschart, and fails when it is missing or empty",
    ),
    (
        "//.github/ci/jobs:lint_release_paths_steps",
        "go.work",
        "check-legion-release-paths.sh runs `go env GOWORK` and `go list` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "go.work",
        "lint's boundary step runs golangci-lint from packages/envoy, which loads the packages under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "packages/envoy/.golangci-boundaries.yml",
        "lint's boundary step runs `golangci-lint run -c .golangci-boundaries.yml` in packages/envoy",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "tools/quality/internal/tools/golangci.go",
        "lint's boundary step reads golangci-lint's version from the GolangciVersion line of this file",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "packages/envoy/internal/dispatch/",
        "lint's boundary step runs golangci-lint over ./internal/dispatch/..., whose files, tests among them, are where a denied import or a raw NATS handle would be written",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "packages/envoy/cmd/dispatch/",
        "lint's boundary step runs golangci-lint over ./cmd/dispatch/..., whose files, tests among them, are where a denied import or a raw NATS handle would be written",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "packages/envoy/internal/pgmigrate/identity.go",
        "golangci-lint type-checks the Dispatch server's packages, so it reads the packages they import outside both directories (the go_tree aggregates)",
    ),
    (
        "//.github/ci/jobs:lint_boundary_steps",
        "packages/envoy/internal/testpg/testdb/testdb.go",
        "golangci-lint type-checks the test helpers under internal/dispatch too, so it reads the packages they import, which no release command imports (the go_tree aggregates)",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "bun.lock",
        "build-dispatch-build.sh runs `bun install --frozen-lockfile` in the archive of HEAD",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "packages/contracts/scripts/gen-go.ts",
        "build-dispatch-build.sh runs the contracts' `bun run gen:go` and `bun run build` in the archive of HEAD",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "packages/dispatch/web/src/main.tsx",
        "build-dispatch-build.sh runs `bun run build:web` in packages/dispatch of the archive of HEAD",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "packages/envoy-client/bin/dispatch.ts",
        "build-dispatch-build.sh bundles the dispatch command with build-dispatch-cli.sh of the archive of HEAD",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "go.work",
        "build-dispatch-build.sh runs `go build ./cmd/dispatch` under the archive's root Go workspace",
    ),
    (
        "//.github/ci/jobs:dispatch-two-builds-same_steps",
        "packages/envoy/internal/dispatch/text/testdata/head-refs.json",
        "build-dispatch-build.sh copies text's testdata whole into the build",
    ),
    (
        "//docs/site:build",
        "go.work",
        "docs/site/scripts/build-binaries.sh runs host `go build` under the root Go workspace",
    ),
    (
        "//packages/dispatch:e2e_data",
        "go.work",
        "dispatch-browser builds Go servers with host `go build` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:postgres_service_settings",
        ".github/scripts/fetch-depth-if-shallow.sh",
        "postgres-service-settings.sh fetches a workflow revision it lacks through ./fetch-depth-if-shallow.sh",
    ),
    (
        "//.github/scripts:check_workflow_files",
        ".github/scripts/",
        "check-workflow-files.sh's rule 6 (helper_reachers) reads every non-test .github/scripts/*.sh to find scripts that reach gh-read.sh",
    ),
]


def step_transitive_reads():
    """Each transitive file a step's script or install reads beyond every-step-file-declared's walk
    is a source file of the target that runs it. A path that ends in / is a directory the step
    reads whole: every file git tracks under it must be a source file of the target."""
    reached = step_closures()
    for target, path, why in STEP_TRANSITIVE_READS:
        if reached is not None:
            sources = reached[target]
        else:
            sources, error = query(f'kind("source file", deps({target}))')
            if sources is None:
                problems.append(f"{target}: bazel query of its sources fails: {error}")
                continue
        held = {path_of(label) for label in sources}
        if not path.endswith("/"):
            if path not in held:
                problems.append(f"{target}: {path} is no source file of it ({why})")
            continue
        under = sorted(name for name in tracked() if name.startswith(path))
        if not under:
            problems.append(f"{path}: git tracks no file there, so this row checks nothing ({why})")
        missing = [name for name in under if name not in held]
        for name in missing[:5]:
            problems.append(f"{target}: {name} is no source file of it ({why})")
        if len(missing) > 5:
            problems.append(f"{target}: and {len(missing) - 5} more files under {path} are none ({why})")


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
    "every-test-target-in-a-unit": every_test_target_in_a_unit,
    "lock-inputs": lock_inputs,
    "pin-inputs": pin_inputs,
    "step-directories-declared": step_directories_declared,
    "step-transitive-reads": step_transitive_reads,
    "ignored-directories-untracked": ignored_directories_untracked,
}
for mode in modes:
    problems.clear()
    CASES[mode]()
    (out_dir / f"{mode}.out").write_text("\n".join(problems) + ("\n" if problems else ""))
    (out_dir / f"{mode}.status").write_text("1" if problems else "0")
PY

# run_case <case> <command…>: runs one case, prints what it found, and counts it.
run_case() {
  local name=$1 out status
  shift
  echo "case: $name"
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  if [ -n "$out" ]; then
    sed 's/^/    /' <<< "$out"
  fi
  check "$name" "$(is "$status" 0)"
}

cases=("$@")
if [ "${#cases[@]}" -eq 0 ]; then
  cases=(every-job-has-a-class every-step-file-declared step-directories-declared step-transitive-reads ignored-directories-untracked every-test-target-in-a-unit every-test-file-in-a-target tree-aggregates-complete lock-inputs pin-inputs go-name-lists)
fi

py_cases=()
for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target | tree-aggregates-complete | go-name-lists) ;;
    step-transitive-reads | ignored-directories-untracked) ;&
    every-job-has-a-class | every-step-file-declared | every-test-target-in-a-unit | lock-inputs | pin-inputs | step-directories-declared)
      py_cases+=("$name")
      ;;
    *)
      echo "unknown case: $name" >&2
      exit 2
      ;;
  esac
done

py_dir=""
py_err=""
if [ "${#py_cases[@]}" -gt 0 ]; then
  py_dir=$(mktemp -d)
  trap 'rm -rf "$py_dir"' EXIT
  # All requested Python cases run in one process, sharing tracked files, units, step files and
  # graph queries; PYTHONDONTWRITEBYTECODE leaves no __pycache__ in .github/scripts or bazel.
  py_err=$(env PYTHONDONTWRITEBYTECODE=1 python3 -c "$PROGRAM" "$py_dir" "${py_cases[@]}" 2>&1) || true
fi

for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target) run_case "$name" bazel/test-inventory.sh ;;
    tree-aggregates-complete) run_case "$name" bazel/tree-aggregates.sh --check ;;
    go-name-lists) run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py ;;
    step-transitive-reads | ignored-directories-untracked) ;&
    every-job-has-a-class | every-step-file-declared | every-test-target-in-a-unit | lock-inputs | pin-inputs | step-directories-declared)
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

summary "ci-bazel-jobs: the jobs of ci.yaml and the inputs of their Bazel targets"
