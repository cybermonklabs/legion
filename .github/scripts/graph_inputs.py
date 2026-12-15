#!/usr/bin/env python3
"""The retained graph-input checker: what the Bazel graph must hold so that a change to a file the
surviving CI reads reaches a test, read from the graph and from ExecutedByCI, never from a catalog.

Usage: graph_inputs.py --execution FILE
FILE is the JSON that `bazel run //tools/bazelci/cmd/ci-executed -- --workspace <root>` prints:
repositoryinputs.ExecutedByCI's Files (the workflows, actions and scripts a run of ci.yaml
executes), Data (the files those steps read) and Tools (the Bazel labels they run). BAZEL names
the Bazel command (default: bazel). Run it from the repository root; .github/scripts/graph-checks.sh
runs it under the graph-input audit's ceiling, beside the Go name lists.

Each case prints one PASS or FAIL line, and one ::error:: line for each problem it found:
  every-step-file-declared       each tracked file ExecutedByCI names (Files and Data; a test file
                                 is its own test target's input, not a step's) is a source file a
                                 test target reads: a harness, or a retained native job's
                                 //.github/ci/jobs:<job>_steps, checks it.
  step-directories-declared      a step that reads a directory whole is a test now, whose inputs
                                 hold every tracked file there: STEP_DIRECTORIES names each test and
                                 its directories (files under a directory REPO.bazel ignores are
                                 left out, since no target can hold them).
  ignored-directories-untracked  no directory REPO.bazel's ignore_directories names holds a file git
                                 tracks: Bazel reads no file there, so no target holds it and a
                                 change to it starts no test, whatever reads it. An entry is a glob
                                 over directories, where ** matches any number of them.
  pin-inputs                     .bazelversion is an input of every test target, and .bun-version
                                 of every Bun test target; .bazelrc's option lines enter the runtime
                                 identity and widen pull-request selection when changed. Each shell-only pin
                                 named by an executed file is an input of some test target; bazel-diff's
                                 answer for a change to go.work's go
                                 line (bazel/testdata/f1/go-work-go-line.txt) names the tests its
                                 expect lines list.
  tree-aggregates-complete       bazel/tree_aggregates.py's nested() gives each row of NESTED, and
                                 bazel/tree-aggregates.sh --check passes: each tree aggregate lists
                                 the packages under its directory.
  image-inputs-tagged            each target whose deps reach a context repository of the worker
                                 image (a label worker_<kind>_<name>//:context, kinds as in
                                 CONTEXT_REPOSITORY) is tagged image-inputs (bazel/oci/defs.bzl), and
                                 at least one target is: the whole-graph queries of CI leave the
                                 tagged targets out, so a query of this job fetches no context
                                 repository, and an untagged reader would make them fetch one. A
                                 problem names the context, the untagged target that reaches it and
                                 the path between them.
The step files, .bazelversion and the shell pins are held to TESTS, every test but those tagged
image-inputs: a query over a closure loads each package in it, and loading a context repository's
package fetches it. Each image-inputs test holds .bazelversion all the same, as a harness_test
(bazel/sh/defs.bzl), and holds no test file and no inner test
(.github/ci-notes/ci-job-targets.md#the-graph-checks).
Each graph question is one query (rdeps or deps of a whole list at once); only where a target
misses a file does one more query name which.
"""

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

sys.dont_write_bytecode = True
sys.path[:0] = ["bazel"]
from bazel_patterns import QueryFailed, path_of, query  # noqa: E402
from tree_aggregates import nested  # noqa: E402

BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'
F1 = Path("bazel/testdata/f1")
# The targets whose analysis reaches a context repository of the worker image, tagged image-inputs
# (bazel/oci/defs.bzl), and the test population the cases hold files to, which leaves them out.
IMAGE_INPUTS = 'attr(tags, "\\bimage-inputs\\b", //...)'
IMAGE_INPUTS_TESTS = 'attr(tags, "\\bimage-inputs\\b", tests(//...))'
TESTS = f'(tests(//...) except {IMAGE_INPUTS_TESTS})'
# A context repository's label, as packages/daemon/docker/contexts.bzl names each one.
CONTEXT_REPOSITORY = "worker_(base|debs|fetch|src|gomod|npm|bun|pip)_[a-z0-9_]*//:context$"
TEST_FILE = re.compile(r"(\.test\.(sh|ts|tsx)|_test\.(go|py))$|(^|/)test_[^/]*\.py$")
# The tests that read a directory whole, which steps of deleted jobs read before the cut, and the
# directories each must hold: architecture-check judges every note under .dispatch/architecture
# (.github/actions/architecture-check/action.yml, inputs.path.default), and spec-check guard reads
# every regular file under the CI directories and scripts (packages/envoy/cmd/spec-check).
STEP_DIRECTORIES = {
    "//packages/envoy/cmd/architecture-check:architecture_notes": [".dispatch/architecture/"],
    "//packages/envoy/cmd/spec-check:guard_repository": [
        ".github/workflows/", ".github/actions/", ".github/scripts/", "scripts/"],
}
# bazel/tree_aggregates.py's nested() over a scratch tree in which d holds a go.mod (the module
# whose directory the aggregate is for), d/n holds one (a module of its own below d), and d/a/b
# holds none: each row is a package, its answer and why.
NESTED = [
    ("d", False, "the directory itself, whose go.mod is its own module's"),
    ("d/a/b", False, "a package with no go.mod between it and the directory"),
    ("d/n", True, "a package that holds a go.mod of its own"),
    ("d/n/p", True, "a package below a go.mod under the directory"),
]

problems = []
tracked = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


def ask(text):
    """The labels bazel query prints for text, or None where it fails, which is a problem."""
    try:
        return query(text)
    except QueryFailed as error:
        problems.append(f"bazel query {text[:200]} fails: {error.reason}")
        return None


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"


def ignored_patterns():
    entries = re.findall(r'^\s*"([^"]+)",', Path("REPO.bazel").read_text(), re.M)
    return entries, [re.compile(re.escape(entry).replace(r"\*\*/", "(?:[^/]+/)*").replace(r"\*", "[^/]*") + "/")
                     for entry in entries]


def is_ignored(path, patterns):
    return any(pattern.match(path) for pattern in patterns)


def held_by(paths, universe, what):
    """Each path is an input of every target of universe: one query asks it of every path at
    once; only where some target misses one does a query a path say which."""
    matched = []
    for path in paths:
        if path in tracked:
            matched.append(path)
        else:
            problems.append(f"{path}: git tracks no such file, so {what} cannot hold it")
    if not matched:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label_of(path)}")' for path in matched)
    if ask(f"let u = {universe} in $u except ({every})") in ([], None):
        return
    for path in matched:
        label = label_of(path)
        for target in ask(f'({universe}) except rdeps({universe}, "{label}")') or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def f1(name):
    """bazel-diff's answer in F1/<name> names each test its expect lines list."""
    path = F1 / name
    if not path.is_file():
        problems.append(f"{path}: no such fixture (bazel-diff's answer for a scratch change)")
        return
    lines = path.read_text().splitlines()
    changed = next((line.split(":", 1)[1].strip() for line in lines if line.startswith("# changed:")), None)
    if not changed:
        problems.append(f"{path}: no '# changed: <path>' line says which file its change edits")
        return
    if changed not in tracked:
        problems.append(f"{path}: its change edits {changed}, which git tracks no more: capture it again over a file that is")
    expected = {line.split(":", 1)[1].strip() for line in lines if line.startswith("# expect:")}
    answered = {line.strip() for line in lines if line.strip() and not line.startswith("#")}
    if not expected:
        problems.append(f"{path}: no '# expect: <label>' line names a test the change to {changed} must reach, which tests nothing")
    for target in sorted(expected - answered):
        problems.append(f"{path}: bazel-diff's answer for the change to {changed} does not name {target}")


def every_step_file_declared(execution):
    _entries, patterns = ignored_patterns()
    named = sorted(set(execution.get("Files") or []) | set(execution.get("Data") or []))
    if not named:
        problems.append("the ExecutedByCI file names no file a run of ci.yaml executes, so this checks nothing")
        return
    files = [path for path in named if path in tracked and not TEST_FILE.search(path) and not is_ignored(path, patterns)]
    labels = {label_of(path): path for path in files}
    quoted = " ".join(f'"{label}"' for label in labels)
    unread = ask(f"let f = set({quoted}) in $f except rdeps({TESTS}, $f)")
    for label in unread or []:
        path = labels.get(label, path_of(label))
        problems.append(f"{path}: a run of ci.yaml executes or reads it (ExecutedByCI), and no test target reads it: "
                        "put it in the data of the harness that checks it, or of the retained job's "
                        "//.github/ci/jobs:<job>_steps")


def step_directories_declared():
    _entries, patterns = ignored_patterns()
    for target, directories in STEP_DIRECTORIES.items():
        sources = ask(f'kind("source file", deps({target}))')
        if sources is None:
            continue
        held = {path_of(label) for label in sources}
        for directory in directories:
            under = sorted(path for path in tracked if path.startswith(directory) and not is_ignored(path, patterns))
            if not under:
                problems.append(f"{directory}: git tracks no file there, so {target} can hold none")
                continue
            missing = [path for path in under if path not in held]
            for path in missing[:5]:
                problems.append(f"{target}: {path} is no input of it, and it reads every file under {directory}, "
                                "so a change to that file would not reach it")
            if len(missing) > 5:
                problems.append(f"{target}: and {len(missing) - 5} more files under {directory}")


def ignored_directories_untracked():
    entries, patterns = ignored_patterns()
    if not entries:
        problems.append("REPO.bazel: no ignore_directories entry read, so this checks nothing")
    for entry, pattern in zip(entries, patterns):
        under = [path for path in sorted(tracked) if pattern.match(path)]
        for path in under[:5]:
            problems.append(f"REPO.bazel: ignore_directories names {entry}, and git tracks {path} there, so no "
                            "target holds it and a change to it starts no test: take the entry out, and keep "
                            "Gazelle off a Go module there with a gazelle:exclude directive in //:BUILD.bazel")
        if len(under) > 5:
            problems.append(f"REPO.bazel: and {len(under) - 5} more files git tracks under {entry}")


# The pins only shell steps read: the tool and image lists and the agent clients' pins. A file a run
# of ci.yaml executes reads a pin it names, and ExecutedByCI lists only .github/ files as data, so
# a change to a pin outside .github/ reaches the tests only through a target that holds it.
SHELL_PINS = [".github/ci-tools.yaml", ".github/ci-images.yaml", ".omp-pin", ".claude-code-pin", ".codex-pin"]


def shell_pins_read(execution):
    """Each tracked pin that the text of a file ExecutedByCI lists names."""
    pins = SHELL_PINS + sorted(path for path in tracked if path == "lean-toolchain" or path.endswith("/lean-toolchain"))
    texts = []
    for path in execution.get("Files") or []:
        try:
            texts.append(Path(path).read_text(errors="replace"))
        except OSError:
            continue
    return [pin for pin in pins if pin in tracked and any(pin in text for text in texts)]


def pin_inputs(execution):
    bun = ask(BUN_TARGETS)
    if bun == []:
        problems.append(f"no test target runs {BUN_RUNNER}, so no Bun test target exists")
    elif bun is not None:
        held_by([".bun-version"], BUN_TARGETS, "every Bun test target")
    held_by([".bazelversion"], TESTS, "every test target")
    pins = {label_of(pin): pin for pin in shell_pins_read(execution)}
    if pins:
        quoted = " ".join(f'"{label}"' for label in pins)
        for label in ask(f"let p = set({quoted}) in $p except rdeps({TESTS}, $p)") or []:
            problems.append(f"{pins.get(label, path_of(label))}: a file a run of ci.yaml executes reads this pin, and no "
                            "test target holds it, so a change to it starts no test: put it in the data of the "
                            "target that runs that step's work")
    f1("go-work-go-line.txt")


def tree_aggregates_complete():
    with tempfile.TemporaryDirectory() as root:
        for directory in ("d/a/b", "d/n/p"):
            Path(root, directory).mkdir(parents=True)
        for module in ("d", "d/n"):
            Path(root, module, "go.mod").write_text("module example.com/m\n")
        for package, want, what in NESTED:
            got = nested(f"{root}/d", f"{root}/{package}")
            if got != want:
                problems.append(f"bazel/tree_aggregates.py: nested(d, {package}) is {got}, not {want}: {what}")
    if subprocess.run(["bazel/tree-aggregates.sh", "--check"], env=dict(os.environ, PYTHONDONTWRITEBYTECODE="1")).returncode != 0:
        problems.append("a tree aggregate does not list every package under its directory; run bazel/tree-aggregates.sh, "
                        "which writes what they lack")


def image_inputs_tagged():
    """Each target whose deps reach a context repository is tagged image-inputs (I5 of the worker
    image's plan), so the queries that leave those targets out load no context repository."""
    tagged = ask(IMAGE_INPUTS)
    if tagged is None:
        return
    if not tagged:
        problems.append("no target is tagged image-inputs, so this case checks nothing")
        return
    untagged = f"//... except {IMAGE_INPUTS}"
    for label in ask(f'filter("{CONTEXT_REPOSITORY}", deps({untagged}))') or []:
        path = ask(f"somepath({untagged}, {label})")
        if path is None:
            continue
        if not path:
            problems.append(f"{label}: an untagged target reaches it, and somepath names no path to it: tag each "
                            "target that reaches it image-inputs, or take the context out of its deps")
            continue
        problems.append(f"{label}: {path[0]} reaches it ({' -> '.join(path)}) and is not tagged image-inputs: "
                        "tag each target on that path image-inputs, or take the context out of its deps")


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0])
    parser.add_argument("--execution", required=True, help="the JSON bazel run //tools/bazelci/cmd/ci-executed printed")
    args = parser.parse_args(argv)
    try:
        execution = json.loads(Path(args.execution).read_text())
    except (OSError, ValueError) as error:
        print(f"::error::graph_inputs.py: cannot read the ExecutedByCI JSON {args.execution}: {error}", file=sys.stderr)
        return 1
    cases = [
        ("every-step-file-declared", lambda: every_step_file_declared(execution)),
        ("step-directories-declared", step_directories_declared),
        ("ignored-directories-untracked", ignored_directories_untracked),
        ("pin-inputs", lambda: pin_inputs(execution)),
        ("tree-aggregates-complete", tree_aggregates_complete),
        ("image-inputs-tagged", image_inputs_tagged),
    ]
    failed = False
    for name, case in cases:
        problems.clear()
        case()
        for problem in problems:
            print(f"::error::{problem}")
        print(f"{'FAIL' if problems else 'PASS'}: {name}")
        failed = failed or bool(problems)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
