#!/usr/bin/env python3
"""The retained graph-input checker: what the Bazel graph must hold so that a change to a file the
surviving CI reads reaches a test, and that some CI unit runs each test target, read from the graph
and from ExecutedByCI, never from a catalog.

Usage: graph_inputs.py --execution FILE
FILE is the JSON that `bazel run //tools/bazelci/cmd/ci-executed -- --workspace <root>` prints:
repositoryinputs.ExecutedByCI's Files (the workflows, actions and scripts a run of ci.yaml
executes), Data (the files those steps read) and Tools (the Bazel labels they run). BAZEL names
the Bazel command (default: bazel). Run it from the repository root; .github/scripts/graph-checks.sh
runs it under the graph-input audit's ceiling, beside the Go name lists.

Each case prints one PASS or FAIL line, and one ::error:: line for each problem it found:
  every-step-file-declared       each tracked file ExecutedByCI names (Files and Data; a test file
                                 is its own test target's input, not a step's) is a source file a
                                 test target reads: the harness that checks it.
  step-directories-declared      a step that reads a directory whole is a test now, whose inputs
                                 hold every tracked file there: STEP_DIRECTORIES names each test and
                                 its directories (files under a directory REPO.bazel ignores are
                                 left out, since no target can hold them).
  ignored-directories-untracked  no directory REPO.bazel's ignore_directories names holds a file git
                                 tracks: Bazel reads no file there, so no target holds it and a
                                 change to it starts no test, whatever reads it. An entry is a glob
                                 over directories, where ** matches any number of them.
  pin-inputs                     .bazelversion is an input of every test target, and .bun-version
                                 of every Bun test target; .bazelrc's option lines, those of the
                                 bazel/rc/ files it imports among them, widen pull-request
                                 selection when changed. Each shell-only pin
                                 named by an executed file is an input of some test target; bazel-diff's
                                 answer for a change to go.work's go
                                 line (bazel/testdata/f1/go-work-go-line.txt) names the tests its
                                 expect lines list.
  every-test-target-placed       some CI unit runs each test target: the full route as targets.py
                                 selects it, or what that route leaves the test to instead. A vet
                                 twin (bazel/go/vet.bzl) is placed by a go_vet_set that holds it in
                                 its data and that a test run in a CI leg builds.
  go-files-compiled              each tracked .go file under a directory VET_MODULES of
                                 bazel/go/vet.bzl names, outside testdata and the directories go
                                 ignores (a name that starts with . or _), is a source of a Go
                                 target there, in its srcs or in a filegroup of its srcs: nogo vets
                                 only the files of some target, and Gazelle leaves out a file whose
                                 //go:build line needs a tag the root BUILD.bazel's
                                 `# gazelle:build_tags` does not name.
  tree-aggregates-complete       each package's aggregates are those all_files() of
                                 bazel/go/defs.bzl declares: `tree` holds the package's all_files
                                 and the tree of each package directly below it, `context_tree` its
                                 context_files and their context_tree, `go_tree` its go_files and
                                 go_tree_srcs and the go_subtree of each of them outside a Go module
                                 of its own, and `go_subtree` its go_tree, or nothing where the
                                 package holds a go.mod; and its all_files holds each tracked file
                                 of the package. A package that writes its own aggregate, or its own
                                 all_files, so leaves no file out of //:tree.
Every graph question is read from one query of every rule of the main repository
(bazel_patterns.RuleGraph), asked once: none asks Bazel for the tests' dependencies, whose
external repositories it would fetch and load first.
"""

import argparse
import ast
import functools
import json
import os
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

sys.dont_write_bytecode = True
sys.path[:0] = ["bazel", ".github/scripts/ci-targets"]
import targets  # noqa: E402
from bazel_patterns import QueryFailed, RuleGraph, path_of  # noqa: E402

BUN_RUNNER = "//bazel/bun:runner.sh"
# Every test target bazel/bun/defs.bzl's macros make carries this tag, whatever runs first: the
# runner, deadline.sh before it, or with-tools.sh.
BUN_TAG = "bun-runner"
F1 = Path("bazel/testdata/f1")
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
CI_LEG = Path(".github/scripts/ci-leg.sh")
IMAGE_TARGET = re.compile(r"^([A-Z_]+_IMAGE_TARGET)=(//\S+)$", re.M)
# ci-leg.sh prepare builds an image only for a test of its part that inherits the image's variable.
BUILD_IMAGE = re.compile(r'^\s*build_image (\w+) (?:[^\n]*\\\n)*[^\n]*"\$(\w+_IMAGE_TARGET)"', re.M)
GRAPH_CHECKS = Path(".github/scripts/graph-checks.sh")
GRAPH_CHECK = re.compile(r'^check "[^"]*" [0-9]+ (.+)$', re.M)
CHECK_PROGRAM = re.compile(r"(?:^|python3\s+|bash\s+)([\w./-]+)")
# A harness_test's src is its runner's first argument (bazel/sh/defs.bzl).
HARNESS_RUNNERS = ("bazel/sh/harness.sh", "bazel/sh/checkout.sh")
INTERPRETERS = ("bash", "sh", "python3")
HOLDING = ("data", "test", "service")
# A vet twin's holder: its package's vet sets hold it in their data, and a go_vet_test builds them
# (bazel/go/vet.bzl).
VET_SET_RULE = "go_vet_set"
VET_BZL = Path("bazel/go/vet.bzl")
GO_RULES = ("go_library", "go_test", "go_binary")

problems = []
tracked = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())
# The file --rules names, where graph-checks.sh shares one answer of the query among its checks.
rules_file = None


@functools.cache
def asked():
    """The one query of every rule of the main repository: its RuleGraph, or None and why Bazel
    gave no answer."""
    try:
        return RuleGraph.load(rules_file), None
    except QueryFailed as error:
        return None, error.reason


def graph():
    """The main repository's rules, asked of Bazel the first time; None where the query fails,
    which is a problem of each case that reads it."""
    rules, reason = asked()
    if rules is None:
        problems.append(f"bazel query {RuleGraph.QUERY} fails: {reason}")
    return rules


@functools.cache
def read_by_tests(rules):
    """Every label some test holds, directly or through others."""
    return rules.deps(rules.tests())


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, 0, -1):
        package = "/".join(parts[:cut])
        if any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    return f"//:{path}"


def ignored_patterns():
    entries = re.findall(r'^\s*"([^"]+)",', Path("REPO.bazel").read_text(), re.M)
    return entries, [re.compile(re.escape(entry).replace(r"\*\*/", "(?:[^/]+/)*").replace(r"\*", "[^/]*") + "/")
                     for entry in entries]


def is_ignored(path, patterns):
    return any(pattern.match(path) for pattern in patterns)


def held_by(rules, paths, universe, what):
    """Each path is an input of every target of universe."""
    for path in paths:
        if path not in tracked:
            problems.append(f"{path}: git tracks no such file, so {what} cannot hold it")
            continue
        label = label_of(path)
        for target in sorted(set(universe) - rules.reaching(label)):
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
    rules = graph()
    if rules is None:
        return
    read = read_by_tests(rules)
    for label in sorted(labels):
        if label not in read:
            problems.append(f"{labels[label]}: a run of ci.yaml executes or reads it (ExecutedByCI), and no test target "
                            "reads it: put it in the data of the harness that checks it")


def step_directories_declared():
    _entries, patterns = ignored_patterns()
    rules = graph()
    if rules is None:
        return
    for target, directories in STEP_DIRECTORIES.items():
        if target not in rules.rules:
            problems.append(f"{target}: no such rule in the graph, so this check cannot say which files it holds")
            continue
        held = {path_of(label) for label in rules.sources(rules.deps([target]))}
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
    rules = graph()
    if rules is not None:
        tests = rules.tests()
        bun = [name for name in tests if rules.listed(name, "tags", rf"\b{BUN_TAG}\b")]
        if bun:
            held_by(rules, [".bun-version"], bun, "every Bun test target")
        else:
            problems.append(f"no test target carries the tag {BUN_TAG}, which bazel/bun/defs.bzl gives each that runs "
                            f"{BUN_RUNNER}, so no Bun test target exists")
        held_by(rules, [".bazelversion"], tests, "every test target")
        pins = {label_of(pin): pin for pin in shell_pins_read(execution)}
        read = read_by_tests(rules)
        for label in sorted(pins):
            if label not in read:
                problems.append(f"{pins[label]}: a file a run of ci.yaml executes reads this pin, and no test target "
                                "holds it, so a change to it starts no test: put it in the data of the target that "
                                "runs that step's work")
    f1("go-work-go-line.txt")


@functools.cache
def text_of(path):
    try:
        return path.read_text()
    except OSError as error:
        problems.append(f"{path}: cannot read it, so no test it would run is accounted for: {error}")
        return ""


class Instead:
    """What runs each test that the full route leaves out; each *_unrun gives why nothing does, or None."""

    def __init__(self, rules):
        self.rules = rules

    @functools.cached_property
    def images(self):
        text = text_of(CI_LEG)
        labels = dict(IMAGE_TARGET.findall(text))
        return {labels[target]: variable for variable, target in BUILD_IMAGE.findall(text)
                if target in labels and labels[target] in self.rules.rules}

    def built_images(self, placed):
        """ci-leg.sh also builds an image that an image it builds holds in its data."""
        built = {name for name, variable in self.images.items()
                 if any(variable in self.rules.values(test, "env_inherit") for test in placed)}
        while more := {label for name in built for label in self.rules.values(name, "data") if label in self.images} - built:
            built |= more
        return built

    def image_unrun(self, name, built):
        variable = self.images.get(name)
        if variable is None:
            return f"no build_image call of {CI_LEG} builds it"
        if name in built:
            return None
        return (f"{CI_LEG} builds it only for a test that inherits {variable} or under an image it builds that "
                "holds it, and the full route needs neither")

    @functools.cached_property
    def audit_programs(self):
        return {word for command in GRAPH_CHECK.findall(text_of(GRAPH_CHECKS))
                for word in CHECK_PROGRAM.findall(command) if word in tracked}

    def audit_unrun(self, name):
        """checkout.sh runs a `-- <interpreter> <script>` command from its --in directory."""
        srcs = self.rules.values(name, "srcs")
        program = path_of(srcs[0]) if srcs else None
        if program in HARNESS_RUNNERS:
            args = list(self.rules.values(name, "args"))
            directory = "."
            if args[:1] == ["--in"]:
                directory, args = (args[1] if len(args) > 1 else "."), args[2:]
            if args[:1] == ["--"]:
                args = args[1:]
                while args and args[0] in INTERPRETERS:
                    args = args[1:]
                program = os.path.normpath(os.path.join(directory, args[0])) if args else None
            else:
                program = args[0] if args else None
        if program in self.audit_programs:
            return None
        return f"its program {program} is none that a check line there runs"


LEFT_TO = {targets.SHARED_IMAGE_TAG: "the image leg's prepare", targets.AUDIT_TAG: str(GRAPH_CHECKS)}
# A test tagged ci-excluded needs a server no CI configuration starts, so by design no CI unit runs
# it: a person runs it by hand (.github/ci-notes/ci-job-targets.md). It and the inners only it
# holds are accounted for, not unplaced.


def every_test_target_placed():
    rules = graph()
    if rules is None:
        return
    tests = set(rules.tests())
    if not tests:
        problems.append("the graph holds no test target, so this checks nothing")
        return
    tags_held = {name: [tag for tag in targets.HELD_TAGS if rules.listed(name, "tags", rf"\b{re.escape(tag)}\b")]
                 for name in tests}
    held = {name for name, tags in tags_held.items() if tags}
    collectors = defaultdict(set)
    for name, rule in rules.rules.items():
        if rule.kind == targets.RIG_RULE:
            for label in rules.values(name, "binaries"):
                if label in tests:
                    collectors[label].add(name)
    instead = Instead(rules)
    # A graph check and an image build run no Bazel test, so no test they hold runs.
    run, unrun, images, excluded = set(), {}, [], set()
    for name in tests - held - set(collectors):
        reason = targets.left_out(rules.values(name, "tags"), "full", event="schedule")
        if reason is None:
            run.add(name)
        elif reason == targets.SHARED_IMAGE_TAG:
            images.append(name)
        elif reason == targets.CI_EXCLUDED_TAG:
            excluded.add(name)
        elif reason == targets.AUDIT_TAG:
            why = instead.audit_unrun(name)
            if why is not None:
                unrun[name] = f"tagged {reason}, which every route leaves to {LEFT_TO[reason]}, and {why}"
        else:
            unrun[name] = f"the full route leaves it out ({reason}), and nothing here says what runs it instead"
    built = instead.built_images(run)
    for name in images:
        why = instead.image_unrun(name, built)
        if why is not None:
            unrun[name] = (f"tagged {targets.SHARED_IMAGE_TAG}, which every route leaves to "
                           f"{LEFT_TO[targets.SHARED_IMAGE_TAG]}, and {why}")
    holders = defaultdict(set)
    for name in tests:
        for attribute in HOLDING:
            for label in rules.values(name, attribute):
                holders[label].add(name)
    # A vet twin is held by its package's vet sets, which no route selects since they are no tests:
    # it is placed once a test that runs builds one of them (a go_vet_test, through its sets).
    vet_sets = defaultdict(set)
    for name, rule in rules.rules.items():
        if rule.kind == VET_SET_RULE:
            for label in rules.values(name, "data"):
                vet_sets[label].add(name)
    waiting = (held | set(collectors)) - run
    while waiting:
        reached = rules.deps(run) if waiting & (set(collectors) | set(vet_sets)) else set()
        found = {name for name in waiting
                 if holders.get(name, set()) & run or (collectors.get(name, set()) | vet_sets.get(name, set())) & reached}
        if not found:
            break
        run |= found
        waiting -= found
    # The inners that only ci-excluded tests hold, through any chain of holders, run with them.
    while waiting:
        found = {name for name in waiting if holders.get(name, set()) & excluded}
        if not found:
            break
        excluded |= found
        waiting -= found
    for name in waiting:
        if name in collectors:
            unrun[name] = (f"an executable of {', '.join(sorted(collectors[name]))}, which no route selects since the "
                           "skill-scenario rig runs it, and no test Bazel runs in a CI leg holds that collector")
            continue
        by = sorted(holders.get(name, set()) | vet_sets.get(name, set()))
        unrun[name] = (f"tagged {' and '.join(tags_held[name])}, so no route selects it and only a test that holds it "
                       "runs it, and no test Bazel runs in a CI leg holds it in its data, test or service"
                       + (f" (only {', '.join(by)} hold{'s' if len(by) == 1 else ''} it)" if by else ""))
    for name in sorted(unrun):
        problems.append(f"{name}: {unrun[name]}, so no CI unit runs it")


def vet_modules():
    """VET_MODULES of bazel/go/vet.bzl, the Go modules nogo vets; None where it cannot be read."""
    try:
        found = re.search(r"^VET_MODULES = (\[[^\]]*\])", VET_BZL.read_text(), re.M)
        modules = ast.literal_eval(found.group(1)) if found else None
    except (OSError, ValueError, SyntaxError):
        modules = None
    if not modules or not all(isinstance(module, str) for module in modules):
        problems.append(f"{VET_BZL} holds no VET_MODULES list of directories, so which .go files nogo vets is unknown")
        return None
    return modules


def go_files_compiled():
    rules = graph()
    modules = vet_modules()
    if rules is None or modules is None:
        return
    under = lambda label: any(label.startswith(f"//{module}/") or label.startswith(f"//{module}:") for module in modules)
    go = [name for name, rule in rules.rules.items() if rule.kind in GO_RULES and under(name)]
    if not go:
        problems.append(f"the graph holds no Go target under {', '.join(modules)}, so this checks nothing")
        return
    sources = set()
    for name in go:
        for label in rules.values(name, "srcs"):
            held = rules.rules.get(label)
            sources.update(rules.values(label, "srcs") if held is not None and held.kind == "filegroup" else [label])
    compiled = {path_of(label) for label in sources}
    for module in modules:
        for root, dirs, files in os.walk(module):
            dirs[:] = sorted(d for d in dirs if d != "testdata" and not d.startswith((".", "_")))
            for name in sorted(files):
                path = f"{root}/{name}"
                if name.endswith(".go") and path in tracked and path not in compiled:
                    problems.append(f"{path} is in no Go target's srcs, so nogo vets nothing of it: if its //go:build line "
                                    "needs a tag that the root BUILD.bazel's `# gazelle:build_tags` line does not name, add "
                                    "the tag there and run `bazel run //:gazelle`")


# Each aggregate all_files() of bazel/go/defs.bzl declares in a package: its name, the package's own
# targets it holds, and the aggregate it holds of each package directly below it.
AGGREGATES = (("tree", ("all_files",), "tree"), ("context_tree", ("context_files",), "context_tree"),
              ("go_tree", ("go_files", "go_tree_srcs"), "go_subtree"))


def some_of(labels, limit=5):
    shown = sorted(labels)[:limit]
    return ", ".join(shown) + (f" and {len(labels) - limit} more" if len(labels) > limit else "")


def tree_aggregates_complete():
    rules = graph()
    if rules is None:
        return
    packages = {name[2:].partition(":")[0] for name in rules.rules if name.startswith("//")}
    if not any(f"//{package}:tree" in rules.rules for package in packages):
        problems.append("the graph holds no tree aggregate, so this checks nothing")
        return

    def package_of(directory):
        """The package that holds the directory: it, or the nearest directory above it that is one."""
        while directory not in packages and directory:
            directory = directory.rpartition("/")[0]
        return directory if directory in packages else None

    below = defaultdict(list)
    for package in packages:
        if package:
            parent = package_of(package.rpartition("/")[0])
            if parent is not None:
                below[parent].append(package)
    # A go.mod in a directory of a package below its own starts a Go module of its own, whose
    # packages give nothing to that package's go_tree (a go.mod in a package's own directory gives
    # nothing through its go_subtree instead).
    modules = defaultdict(list)
    for path in tracked:
        if path == "go.mod" or path.endswith("/go.mod"):
            directory = path.rpartition("/")[0]
            owner = package_of(directory)
            if owner is not None and directory != owner:
                modules[owner].append(directory)
    for package in sorted(packages):
        label = lambda name, of=package: f"//{of}:{name}"
        for name, own, of_below in AGGREGATES:
            if label(name) not in rules.rules:
                continue
            subs = below[package]
            if name == "go_tree":
                subs = [sub for sub in subs if not any(sub == module or sub.startswith(module + "/") for module in modules[package])]
            want = {label(target) for target in own} | {label(of_below, sub) for sub in subs}
            have = set(rules.values(label(name), "srcs"))
            if want != have:
                problems.append(f"{label(name)} is not the aggregate all_files() of bazel/go/defs.bzl declares"
                                + (f": it lacks {some_of(want - have)}" if want - have else "")
                                + (f"; it holds {some_of(have - want)}, which it should not" if have - want else "")
                                + ": declare the package's aggregates with all_files(), not by hand, so that no file of the "
                                "package or of the packages below it drops out of //:tree")
        if label("go_subtree") in rules.rules:
            want = set() if f"{package}/go.mod".lstrip("/") in tracked else {label("go_tree")}
            have = set(rules.values(label("go_subtree"), "srcs"))
            if want != have:
                problems.append(f"{label('go_subtree')} holds {some_of(have) or 'nothing'}, not "
                                f"{some_of(want) or 'nothing'}: declare it with all_files() of bazel/go/defs.bzl, not by hand")
    _entries, patterns = ignored_patterns()
    unheld = defaultdict(set)
    for path in tracked:
        owner = package_of(path.rpartition("/")[0])
        # A tracked link to a directory (packages/claude-envoy/skills/*) is a directory to a glob,
        # which holds no directory.
        if owner is not None and not is_ignored(path, patterns) and not os.path.isdir(path):
            unheld[owner].add(f"//{owner}:{path[len(owner) + 1:] if owner else path}")
    for package in sorted(unheld):
        name = f"//{package}:all_files"
        if name in rules.rules:
            missing = unheld[package] - set(rules.values(name, "srcs"))
            if missing:
                problems.append(f"{name} lacks {len(missing)} tracked files of its package, {some_of(missing)}, so //:tree "
                                "lacks them too: declare it with all_files() of bazel/go/defs.bzl, not by hand")


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0])
    parser.add_argument("--execution", required=True, help="the JSON bazel run //tools/bazelci/cmd/ci-executed printed")
    parser.add_argument("--rules", help="a file that holds, or is to hold, the answer of the query of every rule, "
                        "which graph-checks.sh shares among its checks")
    args = parser.parse_args(argv)
    global rules_file
    rules_file = args.rules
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
        ("every-test-target-placed", every_test_target_placed),
        ("go-files-compiled", go_files_compiled),
        ("tree-aggregates-complete", tree_aggregates_complete),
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
