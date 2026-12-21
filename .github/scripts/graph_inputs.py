#!/usr/bin/env python3
"""The retained graph-input checker: what the Bazel graph must hold so that a change to a file the
surviving CI reads reaches a test, that some CI unit runs each test target, and that no cached test
takes a value of one CI run, read from the graph, ExecutedByCI and .bazelrc, never from a catalog.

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
                                 of every Bun test target; .bazelrc's option lines enter the runtime
                                 identity and widen pull-request selection when changed. Each shell-only pin
                                 named by an executed file is an input of some test target; bazel-diff's
                                 answer for a change to go.work's go
                                 line (bazel/testdata/f1/go-work-go-line.txt) names the tests its
                                 expect lines list.
  every-test-target-placed       some CI unit runs each test target: the full route as targets.py
                                 selects it, or what that route leaves the test to instead.
  tree-aggregates-complete       bazel/tree_aggregates.py's nested() gives each row of NESTED, and
                                 bazel/tree-aggregates.sh --check passes: each tree aggregate lists
                                 the packages under its directory.
  no-per-run-values              no test target without external takes a per-run value (a GITHUB_
                                 or RUNNER_ variable but GITHUB_ACTIONS, or LEGION_BASE_SHA,
                                 REGISTRY_HEAD_SHA, REGISTRY_BASE_SHA, REGISTRY_MODE,
                                 CI_COMPARISON_KIND, TWO_BUILDS_PREVIOUS or DISPATCH_BUILD_CACHE)
                                 through its env_inherit, an env key or a $(NAME) or ${NAME} in an
                                 env value; a test tagged ci-inner or ci-service-inner is judged by
                                 the tags of the public tests that run it. Nor does a --test_env
                                 line of .bazelrc, or of a file it imports, pass one, and each of
                                 their lines splits into words.
Every graph question is read from one query of every rule of the main repository
(bazel_patterns.RuleGraph), asked once: none asks Bazel for the tests' dependencies, whose
external repositories it would fetch and load first.
"""

import argparse
import functools
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
from collections import defaultdict
from pathlib import Path

sys.dont_write_bytecode = True
sys.path[:0] = ["bazel", ".github/scripts/ci-targets"]
import targets  # noqa: E402
from bazel_patterns import QueryFailed, RuleGraph, path_of  # noqa: E402
from tree_aggregates import nested  # noqa: E402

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
# bazel/tree_aggregates.py's nested() over a scratch tree in which d holds a go.mod (the module
# whose directory the aggregate is for), d/n holds one (a module of its own below d), and d/a/b
# holds none: each row is a package, its answer and why.
NESTED = [
    ("d", False, "the directory itself, whose go.mod is its own module's"),
    ("d/a/b", False, "a package with no go.mod between it and the directory"),
    ("d/n", True, "a package that holds a go.mod of its own"),
    ("d/n/p", True, "a package below a go.mod under the directory"),
]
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
# The variables one CI run gives: each GITHUB_ and RUNNER_ variable but GITHUB_ACTIONS, which is
# always true; those ci-leg.sh sets from the head, the base and the event, CI_COMPARISON_KIND among
# them, which it sets to none for a run with no base; TWO_BUILDS_PREVIOUS, which ci.yaml takes from
# a dispatch's two-builds-previous input; and DISPATCH_BUILD_CACHE, whose reason is RUNNER_FILES.
PER_RUN_PREFIXES = ("GITHUB_", "RUNNER_")
PER_RUN_NAMES = ("LEGION_BASE_SHA", "REGISTRY_HEAD_SHA", "REGISTRY_BASE_SHA", "REGISTRY_MODE", "CI_COMPARISON_KIND",
                 "TWO_BUILDS_PREVIOUS", "DISPATCH_BUILD_CACHE")
PER_RUN = "a per-run value, which gives a cached test a new key on every run"
# ci.yaml points DISPATCH_BUILD_CACHE at directories under RUNNER_TEMP that its cache restores fill
# with earlier Dispatch builds, which no target declares.
RUNNER_FILES = "a per-run value, which points a cached test at runner files its key does not hold"
# An env value reads a variable as a make variable Bazel expands, $(NAME), or as the shell that
# runs it reads one, ${NAME}.
REFERENCE = re.compile(r"\$\((\w+)\)|\$\{(\w+)\}")
RC = Path(".bazelrc")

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


def held_tags(rules, name):
    """The tags of targets.HELD_TAGS the test carries, read as the full route's query reads them."""
    return [tag for tag in targets.HELD_TAGS if rules.listed(name, "tags", rf"\b{re.escape(tag)}\b")]


@functools.cache
def holders(rules):
    """Each label's holders: the tests that hold it in their data, test or service."""
    found = defaultdict(set)
    for name in rules.tests():
        for attribute in HOLDING:
            for label in rules.values(name, attribute):
                found[label].add(name)
    return dict(found)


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
    tags_held = {name: held_tags(rules, name) for name in tests}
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
    holding = holders(rules)
    waiting = (held | set(collectors)) - run
    while waiting:
        reached = rules.deps(run) if waiting & set(collectors) else set()
        found = {name for name in waiting if holding.get(name, set()) & run or collectors.get(name, set()) & reached}
        if not found:
            break
        run |= found
        waiting -= found
    # The inners that only ci-excluded tests hold, through any chain of holders, run with them.
    while waiting:
        found = {name for name in waiting if holding.get(name, set()) & excluded}
        if not found:
            break
        excluded |= found
        waiting -= found
    for name in waiting:
        if name in collectors:
            unrun[name] = (f"an executable of {', '.join(sorted(collectors[name]))}, which no route selects since the "
                           "skill-scenario rig runs it, and no test Bazel runs in a CI leg holds that collector")
            continue
        by = sorted(holding.get(name, ()))
        unrun[name] = (f"tagged {' and '.join(tags_held[name])}, so no route selects it and only a test that holds it "
                       "runs it, and no test Bazel runs in a CI leg holds it in its data, test or service"
                       + (f" (only {', '.join(by)} hold{'s' if len(by) == 1 else ''} it)" if by else ""))
    for name in sorted(unrun):
        problems.append(f"{name}: {unrun[name]}, so no CI unit runs it")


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


def per_run(name):
    """Why no test without external may take the variable, or None where one may."""
    if name not in PER_RUN_NAMES and (not name.startswith(PER_RUN_PREFIXES) or name == "GITHUB_ACTIONS"):
        return None
    return RUNNER_FILES if name == "DISPATCH_BUILD_CACHE" else PER_RUN


def rc_lines(path, seen):
    """(path, number, words) for each line of the rc file at path, with the lines of each file it
    imports in the import's place, as Bazel reads them: a backslash at the end of a line goes on into
    the next, or ends the file's last line, # starts a comment, and %workspace% is the repository's
    root. A line shlex cannot split into words is a problem of the case, and is left out. A file
    that is not there has no lines: try-import skips it, and Bazel refuses every command, the
    graph's query too, where an import names it."""
    if path.resolve() in seen or not path.is_file():
        return
    seen.add(path.resolve())
    joined, start = "", None
    # The empty line after the last ends a backslash there, as the end of the file does for Bazel.
    for number, line in enumerate([*path.read_text().splitlines(), ""], 1):
        start = start or number
        if line.endswith("\\"):
            joined += line[:-1]
            continue
        text, first, joined, start = joined + line, start, "", None
        try:
            words = shlex.split(text, comments=True)
        except ValueError as error:
            problems.append(f"{path}:{first}: cannot split the line into words ({error}), "
                            "so a per-run value it passes goes unseen")
            continue
        if len(words) == 2 and words[0] in ("import", "try-import"):
            yield from rc_lines(Path(words[1].replace("%workspace%", ".", 1)), seen)
        elif words:
            yield path, first, words


def no_per_run_values():
    for path, number, words in rc_lines(RC, set()):
        for index, word in enumerate(words):
            if word.startswith("--test_env="):
                value = word.split("=", 1)[1]
            elif word == "--test_env" and index + 1 < len(words):
                value = words[index + 1]
            else:
                continue
            variable = value.split("=", 1)[0]
            reason = per_run(variable)
            if reason:
                problems.append(f"{path}:{number}: --test_env={value} passes {variable}, {reason}")
    rules = graph()
    if rules is None:
        return
    held = {name for name in rules.tests() if held_tags(rules, name)}
    # A held test runs only inside the tests that hold it, so its public tests are those a walk up
    # through the held ones reaches.
    holding = holders(rules)
    runs = {name: holding.get(name, ()) for name in held}
    for name in sorted(rules.tests()):
        taken = [(f"its env_inherit takes {variable}", variable) for variable in rules.values(name, "env_inherit")]
        for key, value in rules.entries(name, "env"):
            taken.append((f"its env sets {key}", key))
            taken += [(f"its env's {key} reads {variable}", variable)
                      for reference in REFERENCE.finditer(value) for variable in reference.groups() if variable]
        taken = [(how, per_run(variable)) for how, variable in taken]
        taken = [(how, reason) for how, reason in taken if reason]
        if not taken:
            continue
        judges = rules.closure([name], runs) - held if name in held else set()
        for judge in sorted(judges) or [name]:
            if targets.EXTERNAL_TAG in rules.values(judge, "tags"):
                continue
            whose = "it is" if judge == name else f"its public test {judge} is"
            for how, reason in taken:
                problems.append(f"{name}: {how}, {reason}, and {whose} not tagged external")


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
        ("tree-aggregates-complete", tree_aggregates_complete),
        ("no-per-run-values", no_per_run_values),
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
