#!/usr/bin/env bash
# The inventory tests of dispatch://INFRA-6699's plan over this repository's own tree: every job
# of ci.yaml is either a set of Bazel targets or a job that runs on every change, and each input
# that decides what a job runs is an input of those targets in the Bazel graph.
#
# Cases (each prints one PASS or FAIL line, and the problems it found):
#   every-job-has-a-class      I1. Each job of ci.yaml is in one class of ci-ok's, as
#                              ci_ok_classes.py reads them off its if: (CI_OK_EXEMPT, run on
#                              every change, or selected by an output of changes), and each job
#                              an output selects has a unit: a BAZEL_UNIT and its BAZEL_TARGETS
#                              in the env: of a sub-job of the workflow it calls, or of its
#                              inline job (CUTOVER.md), as `bazel/bazel-select.sh units` reads
#                              them, the reader the first job's answer uses. Each config a
#                              bazel-test step of a unit names among its flags (--config=<x>) is
#                              a config of .bazelrc, and each config of .bazelrc but ci is named
#                              so; each pattern of a unit matches at least one test target (a
#                              target, for a unit no step runs with bazel test), but the job's
#                              own //.github/ci/jobs:<job>_steps, which holds its step files.
#   every-step-file-declared   I1. For each such job, and each other job that has a _steps target,
#                              each local action its steps use, each tracked file its run: steps
#                              run or read (resolving relative paths against the step's
#                              working-directory:), each tracked file a step's with: names, and
#                              each tracked path the code lines of those actions and
#                              .github/scripts/ scripts name (a path built from
#                              $GITHUB_ACTION_PATH or $script_dir joined to the file's own
#                              directory; comment lines left out; a Python script's imports of the
#                              modules beside it) is a source file of
#                              //.github/ci/jobs:<job>_steps (plan D21). A test file (*.test.sh,
#                              *.test.ts, *_test.go) is its test target's input (I2), not a step's.
#   every-test-file-in-a-target I2: bazel/test-inventory.sh passes.
#   tree-aggregates-complete   each tree aggregate (bazel/tree-aggregates.sh) lists the all_files
#                              of every package under its directory: the script's --check mode
#                              passes, and the script with no argument writes what it lacks.
#   lock-inputs                bun.lock, the root package.json, each workspace package.json, each
#                              file: tarball a manifest installs and each patch under patches/ are
#                              inputs of every Bun test target that installs (rdeps): one tagged
#                              bun-no-install (install = False in bazel/bun/defs.bzl) runs with
#                              no node_modules and reads none of them. bazel-diff's
#                              answers (fixtures F1) for a go.sum change and a MODULE.bazel.lock
#                              change name each Go test target that reads them.
#   pin-inputs                 .bazelversion and .bazelrc are inputs of every test target,
#                              .bun-version of every Bun test target; each of the pins only shell
#                              steps read is an input of a target of the units of each job whose
#                              step files name it (its _steps target among them, which starts it
#                              whole); bazel-diff's answer (fixture F1) for a change to
#                              the go line of go.work names every Go test target.
#   go-name-lists              the Go test name lists of the targets are current
#                              (.github/scripts/go_name_lists.py, which ports ci_job_reads.py's
#                              holds of its own copies): each name a part's -test.run or a
#                              target's -test.skip holds is a test its package declares; each test
#                              a -test.skip takes is run by another target of its package by its
#                              -test.run; each test of the plugin-pack file is in the plugin-pack
#                              part; and each test only a plain build runs (a `//go:build !race`
#                              file's, or one whose body reads raceEnabled) of a package a race
#                              unit runs is run by a plain unit, the units read from the workflows
#                              as CUTOVER.md writes them.
#
# A Bun test target is a test whose srcs is the runner of bazel/bun/defs.bzl. The F1 fixtures are
# bazel-diff's answer for one scratch change each, under bazel/testdata/f1/: go-sum.txt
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
import json
import os
import re
import subprocess
import sys
from pathlib import Path

import yaml

BAZEL = os.environ["BAZEL"]
mode = sys.argv[1]
problems: list[str] = []

TRACKED = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())
F1 = Path("bazel/testdata/f1")
BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'
SHELL_PINS = [".github/ci-tools.yaml", ".github/ci-images.yaml", ".omp-pin", ".claude-code-pin"] + sorted(
    path for path in TRACKED if path == "lean-toolchain" or path.endswith("/lean-toolchain")
)


def load(path):
    return yaml.safe_load(Path(path).read_text())


def query(expression):
    """The labels bazel query prints for an expression, or None and the error's last line."""
    run = subprocess.run([BAZEL, "query", "--output=label", expression], capture_output=True, text=True)
    if run.returncode != 0:
        lines = [line for line in run.stderr.splitlines() if line.strip()]
        errors = [line for line in lines if line.startswith("ERROR:")]
        return None, ((errors or lines)[-1] if lines else f"exit {run.returncode}")
    return [line for line in run.stdout.splitlines() if line.strip()], None


class Graph:
    """Labels of the main repository, indexed by package, so a target pattern is read against them
    here rather than asked of Bazel once a pattern: each `bazel query` costs a second or two of
    its own on a runner, and the cases below would ask hundreds."""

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
            root = path[: -len("...")].rstrip("/")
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


def graph(expression):
    """A Graph of the labels bazel query prints for an expression, or None when it fails."""
    found, _ = query(expression)
    return None if found is None else Graph(found)


def unit_targets(units, rules):
    """The rules the patterns of a job's units name, each unit's read left to right as
    expression() reads them (a leading - subtracts); None where rules is None or a pattern is of
    a shape Graph.names does not read."""
    if rules is None:
        return None
    held = set()
    for _, entry in sorted(units.items()):
        unit = set()
        for pattern in entry["patterns"]:
            named = rules.names(pattern[1:] if pattern.startswith("-") else pattern)
            if named is None:
                return None
            unit = unit - named if pattern.startswith("-") else unit | named
        held |= unit
    return held


def path_of(label):
    """package/name for //package:name; None for a label of another repository."""
    if not label.startswith("//"):
        return None
    package, _, name = label[2:].partition(":")
    return f"{package}/{name}" if package else name


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    raise AssertionError(path)


ci = load(".github/workflows/ci.yaml")
jobs = ci["jobs"]
sys.path.insert(0, ".github/scripts")
from ci_ok_classes import classes  # noqa: E402  (the reading of the classes ci-ok makes)

CLASSES = classes(ci)
# The jobs the tool models: each job an output of changes selects.
modelled = [name for name in jobs if name in CLASSES["selected_by"]]


def ci_units():
    """{job: {unit: {legs, patterns, runs}}}, as bazel/bazel-select.sh's units verb reads them."""
    run = subprocess.run(["bazel/bazel-select.sh", "units"], capture_output=True, text=True)
    if run.returncode != 0:
        lines = [line for line in run.stderr.splitlines() if line.strip()]
        problems.append(f"bazel/bazel-select.sh units fails: {lines[-1] if lines else f'exit {run.returncode}'}")
        return {}
    return json.loads(run.stdout)


UNITS = ci_units()


def expression(patterns):
    """A unit's patterns as one query, read left to right as a command line reads them (a leading
    - subtracts), as bazel/bazel-select.sh reads them."""
    text = ""
    for pattern in patterns:
        word = json.dumps(pattern[1:] if pattern.startswith("-") else pattern)
        text = f"({text} {'-' if pattern.startswith('-') else '+'} {word})" if text else word
    return text


def where_units(name):
    """Where the units of ci.yaml's job name are written, for a message."""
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


# --- what a job's steps read (plan D21) ---------------------------------------------------------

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
    found = set()
    for match in TOKEN.finditer(text):
        word = match.group(0).rstrip(".")
        if "/" not in word:
            if word.startswith("."):
                if working_dir:
                    candidate = os.path.normpath(os.path.join(working_dir, word)).removeprefix("./")
                    if candidate in TRACKED:
                        found.add(candidate)
                        continue
                if word in TRACKED:
                    found.add(word)
            continue
        candidates = []
        if working_dir:
            candidates.append(os.path.normpath(os.path.join(working_dir, word)))
        candidates.append(os.path.normpath(word))
        candidates += [word[at + 1 :] for at, char in enumerate(word) if char == "/"]
        for candidate in candidates:
            candidate = candidate.removeprefix("./")
            if candidate in TRACKED:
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
        return "\n".join(
            [
                node.value
                for node in ast.walk(tree)
                if isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in docstrings
            ]
            + [module for module in modules if module in TRACKED]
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


STEP_FILES: dict[str, dict[str, str]] = {}
# A test file is the input of the test target that runs it (I2 holds each to one), not a step
# file: a step that runs a harness or a bun test today runs that target after the cut-over.
TEST_FILE = re.compile(r"(\.test\.(sh|ts|tsx)|_test\.(go|py))$")


def step_files(name):
    """{file: why} for the files the steps of ci.yaml's job name read, each with its reason."""
    if name in STEP_FILES:
        return STEP_FILES[name]
    why: dict[str, str] = {}
    queue: list[str] = []

    def add(path, reason):
        if path not in why and not TEST_FILE.search(path):
            why[path] = reason
            if path.startswith((".github/scripts/", ".github/actions/")):
                queue.append(path)

    def add_action(directory, reason):
        for path in sorted(TRACKED):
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
    STEP_FILES[name] = why
    return why


# --- the cases ----------------------------------------------------------------------------------


def every_job_has_a_class():
    configs = bazelrc_configs()
    named = set()
    # Two queries read every pattern of every unit: the tests and the rules of the whole graph. A
    # pattern they hold nothing for is asked of Bazel on its own, so what this case says of it is
    # what `bazel query` says (a test_suite's tests, a file, an error).
    every_test, every_rule = graph("tests(//...)"), graph("//...")
    for name, outputs in sorted(CLASSES["unclassified"].items()):
        problems.append(f"{name}: ci-ok reads no one class off its if:, which tests the outputs {', '.join(outputs) or 'none'}")
    for name in modelled:
        units = UNITS.get(name) or {}
        if not units:
            problems.append(f"{name}: the output {CLASSES['selected_by'][name]} of changes selects it, and no BAZEL_UNIT of {where_units(name)} names it")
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


def every_step_file_declared():
    package, error = query("//.github/ci/jobs:all")
    declared = set(package or [])
    # A job ci-ok exempts may still be modelled (dispatch-references, plan D9): its _steps target,
    # where one exists, holds its steps' files as a selected job's does.
    others = [name for name in jobs if name not in modelled and f"//.github/ci/jobs:{name}_steps" in declared]
    targets = [f"//.github/ci/jobs:{name}_steps" for name in modelled + others]
    reached = closures([target for target in targets if target in declared])
    for name in modelled + others:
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


def bun_targets():
    found, error = query(BUN_TARGETS)
    if found is None:
        problems.append(f"the Bun test targets cannot be listed: {error}")
        return None
    if not found:
        problems.append(f"no test target runs {BUN_RUNNER}, so no Bun test target exists")
        return None
    return found


def held_by(inputs, universe, what):
    """Each path of inputs is an input of every target of universe. One query asks it of every
    path at once; only where some target misses one does a query a path say which."""
    tracked = []
    for path in inputs:
        if path not in TRACKED:
            problems.append(f"{path}: git tracks no such file")
            continue
        tracked.append(path)
    if not tracked:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label_of(path)}")' for path in tracked)
    missing, _ = query(f"let u = {universe} in $u except ({every})")
    if missing == []:
        return
    for path in tracked:
        label = label_of(path)
        missing, error = query(f'({universe}) except rdeps({universe}, "{label}")')
        if missing is None:
            problems.append(f"{path}: rdeps of {label} fails: {error}")
        for target in missing or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def f1(name):
    """Fixture F1 name: bazel-diff's answer for its change names each test its expect
    lines list, the tests that read the changed file at the commit it was captured at."""
    path = F1 / name
    if not path.is_file():
        problems.append(f"{path}: no such fixture (bazel-diff's answer for a scratch change, plan F1)")
        return
    lines = path.read_text().splitlines()
    changed = next((line.split(":", 1)[1].strip() for line in lines if line.startswith("# changed:")), None)
    if not changed:
        problems.append(f"{path}: no '# changed: <path>' line says which file its change edits")
        return
    if changed not in TRACKED:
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
    inputs += sorted(path for path in TRACKED if path.startswith("patches/"))
    return inputs


def lock_inputs():
    targets = bun_targets()
    if targets is not None:
        # A target that runs with no install (bun-no-install) reads no manifest or lock file.
        held_by(workspace_inputs(), f'{BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...))', "every Bun test target that installs")
    f1("go-sum.txt")
    f1("module-bazel-lock.txt")


def pin_inputs():
    held_by([".bazelversion", ".bazelrc"], "tests(//...)", "every test target")
    if bun_targets() is not None:
        held_by([".bun-version"], BUN_TARGETS, "every Bun test target")
    # Each pin's holders among the targets of every unit of the jobs that read it, in one query a
    # pin; each job's targets are its patterns read against the rules of the graph, so a job with
    # a holder costs no query. A job they find none for is asked of Bazel on its own, as the
    # message it gets says.
    rules = graph("//...")
    for pin in SHELL_PINS:
        readers = {}
        for name in modelled:
            if pin not in step_files(name):
                continue
            units = UNITS.get(name) or {}
            if not units:
                problems.append(f"{name}: its steps read {pin}, and it has no unit whose target could hold it")
                continue
            readers[name] = " + ".join(expression(entry["patterns"]) for _, entry in sorted(units.items()))
        if not readers:
            continue
        holders, _ = query(f'rdeps({" + ".join(readers.values())}, "{label_of(pin)}")')
        for name, targets in readers.items():
            held = unit_targets(UNITS[name], rules)
            if holders is not None and held and held & set(holders):
                continue
            found, error = query(f'({targets}) intersect rdeps({targets}, "{label_of(pin)}")')
            if found is None:
                problems.append(f"{name}: rdeps of {pin} fails: {error}")
            elif not found:
                problems.append(f"{name}: its steps read {pin}, and no target of its units holds it")
    f1("go-work-go-line.txt")


{
    "every-job-has-a-class": every_job_has_a_class,
    "every-step-file-declared": every_step_file_declared,
    "lock-inputs": lock_inputs,
    "pin-inputs": pin_inputs,
}[mode]()
for problem in problems:
    print(problem)
sys.exit(1 if problems else 0)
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
  cases=(every-job-has-a-class every-step-file-declared every-test-file-in-a-target tree-aggregates-complete lock-inputs pin-inputs go-name-lists)
fi
for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target) run_case "$name" bazel/test-inventory.sh ;;
    tree-aggregates-complete) run_case "$name" bazel/tree-aggregates.sh --check ;;
    go-name-lists) run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py ;;
    every-job-has-a-class | every-step-file-declared | lock-inputs | pin-inputs)
      # The program imports ci_ok_classes.py from .github/scripts; no __pycache__ is left there.
      run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 -c "$PROGRAM" "$name"
      ;;
    *)
      echo "unknown case: $name" >&2
      exit 2
      ;;
  esac
done

summary "ci-bazel-jobs: the jobs of ci.yaml and the inputs of their Bazel targets"
