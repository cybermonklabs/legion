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

import yaml

sys.dont_write_bytecode = True
sys.path[:0] = ["bazel", ".github/scripts/ci-targets"]
import go_legs  # noqa: E402
import go_name_lists  # noqa: E402
import targets  # noqa: E402
from bazel_patterns import QueryFailed, RuleGraph, flag_value, path_of  # noqa: E402
from tree_aggregates import nested  # noqa: E402

BUN_RUNNER = "//bazel/bun:runner.sh"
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
GO_LEGS_RUN = re.compile(r"go_legs\.py\s+(\S+)\s+(\S+)")
NAMED_TESTS = re.compile(r"^\^\(?([\w|]+)\)?\$$")
HOLDING = ("data", "test", "service")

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
        bun = [name for name in tests if rules.listed(name, "srcs", re.escape(BUN_RUNNER))]
        if bun:
            held_by(rules, [".bun-version"], bun, "every Bun test target")
        else:
            problems.append(f"no test target runs {BUN_RUNNER}, so no Bun test target exists")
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

    def __init__(self, rules, execution):
        self.rules, self.execution = rules, execution

    @functools.cached_property
    def native(self):
        try:
            document = yaml.safe_load(Path(go_legs.LEGS).read_text()) or {}
        except (OSError, yaml.YAMLError) as error:
            problems.append(f"{go_legs.LEGS}: cannot read it, so no native-envoy-go test is accounted for: {error}")
            return None
        runs = defaultdict(list)
        for path in sorted(set(self.execution.get("Files") or [])):
            if not path.startswith(".github/workflows/") or not path.endswith((".yaml", ".yml")):
                continue
            try:
                workflow = yaml.safe_load(Path(path).read_text()) or {}
            except (OSError, yaml.YAMLError) as error:
                problems.append(f"{path}: cannot read it, so no native leg it runs is accounted for: {error}")
                continue
            for job in (workflow.get("jobs") or {}).values():
                for step in (job or {}).get("steps") or []:
                    text = "\n".join(line for line in str((step or {}).get("run") or "").splitlines()
                                     if not line.lstrip().startswith("#"))
                    found = GO_LEGS_RUN.findall(text)
                    if found:
                        skips = self.skips(path, text)
                        for module, leg_job in found:
                            runs[(module, leg_job)].append(skips)
        return {module: entry for module, entry in document.items() if isinstance(entry, dict)}, runs

    @staticmethod
    def skips(path, text):
        """The --skip patterns that skip top-level tests. A shell variable adds names on a pull request
        alone, and a pattern with subtest levels skips only subtests."""
        try:
            words = shlex.split(text, comments=True)
        except ValueError:
            return []
        found = []
        for at, word in enumerate(words[:-1]):
            if word == "--skip":
                pattern = re.sub(r"\$\{?\w+\}?", "", words[at + 1])
                for levels in go_alternatives(pattern):
                    if len(levels) > 1:
                        continue
                    try:
                        found.append(re.compile(levels[0]))
                    except re.error as error:
                        problems.append(f"{path}: a native step's --skip {pattern!r} is no regular expression: {error}")
        return found

    def runs_go(self, name):
        rules = self.rules.rules
        return rules[name].kind == "go_test" or any(
            label in rules and rules[label].kind == "go_test"
            for attribute in HOLDING for label in self.rules.values(name, attribute))

    def selected(self, name):
        """The top-level tests the target's go test runs, read as go test reads -test.run and
        -test.skip: each level against its own level of test and subtest."""
        rules = self.rules.rules
        go_rule = name if rules[name].kind == "go_test" else next(
            (label for attribute in HOLDING for label in self.rules.values(name, attribute)
             if label in rules and rules[label].kind == "go_test"), name)
        declared = set()
        for source in self.rules.values(go_rule, "srcs"):
            path = path_of(source)
            if path and path.endswith("_test.go") and Path(path).is_file():
                declared.update(test for _, test in go_name_lists.tests_of(go_name_lists.go_code_only(Path(path).read_text())))
        args = list(self.rules.values(name, "args"))
        run, skip = flag_value(args, "-test.run"), flag_value(args, "-test.skip")
        if not declared:
            named = NAMED_TESTS.match(run or "")
            return set(named.group(1).split("|")) if named else set()

        def matches(pattern, test):
            try:
                return re.search(pattern, test) is not None
            except re.error:
                return True
        runs = None if run is None else [levels[0] for levels in go_alternatives(run)]
        skips = [] if skip is None else [levels[0] for levels in go_alternatives(skip) if len(levels) == 1]
        return {test for test in declared
                if (runs is None or any(matches(level, test) for level in runs))
                and not any(matches(level, test) for level in skips)}

    def native_unrun(self, name):
        read = self.native
        if read is None:
            return f"{go_legs.LEGS} cannot be read"
        modules, runs = read
        package = name[2:].partition(":")[0]
        module = max((each for each in modules if package == each or package.startswith(each + "/")), key=len,
                     default=None)
        if module is None:
            return f"its package {package} is in no module of {go_legs.LEGS}"
        entry = modules[module]
        relative = package[len(module) + 1:] or "."
        held = [place for place in go_legs.places(entry)[0] if place.package == relative]
        jobs = {place.job for place in held} if held else {entry.get(go_legs.UNLISTED)}
        steps = [skips for job in sorted(jobs, key=str) for skips in runs.get((module, job), [])]
        if not steps:
            where = (", ".join(place.shown() for place in held) if held
                     else f"no place, so to its {go_legs.UNLISTED} job {entry.get(go_legs.UNLISTED)}")
            return (f"{go_legs.LEGS} gives {module}/{relative} to {where}, and no run: step of a workflow CI executes "
                    "runs that through go_legs.py")
        if not self.runs_go(name):
            return f"it is a {self.rules.rules[name].kind} that holds no go_test, and a native leg runs only go test"
        selected = sorted(self.selected(name))
        if selected and all(any(skip.search(test) for skip in skips) for skips in steps for test in selected):
            shown = ", ".join(selected[:5]) + (f" and {len(selected) - 5} more" if len(selected) > 5 else "")
            return f"each test it selects ({shown}) is in the --skip of the native step that runs {module}/{relative}"
        return None

    @functools.cached_property
    def images(self):
        text = text_of(CI_LEG)
        labels = dict(IMAGE_TARGET.findall(text))
        return {labels[target]: variable for variable, target in BUILD_IMAGE.findall(text) if target in labels}

    def image_unrun(self, name, placed):
        variable = self.images.get(name)
        if variable is None:
            return f"no build_image call of {CI_LEG} builds it"
        if any(variable in self.rules.values(test, "env_inherit") for test in placed):
            return None
        return f"{CI_LEG} builds it only for a test that inherits {variable}, and the full route places none"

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


def go_alternatives(pattern):
    """A go test -run or -skip pattern split as testing's splitRegexp splits it: alternatives, each
    a list of levels."""
    alternatives, levels, current, depth, bracket, at = [], [], "", 0, False, 0
    while at < len(pattern):
        char = pattern[at]
        if char == "\\" and at + 1 < len(pattern):
            current += pattern[at:at + 2]
            at += 2
            continue
        if bracket:
            bracket = char != "]"
        elif char == "[":
            bracket = True
        elif char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
        elif char in "/|" and depth == 0:
            levels.append(current)
            current, at = "", at + 1
            if char == "|":
                alternatives.append(levels)
                levels = []
            continue
        current += char
        at += 1
    return alternatives + [levels + [current]]


LEFT_TO = {targets.NATIVE_TAG: "the native Go legs", targets.SHARED_IMAGE_TAG: "the image leg's prepare",
           targets.AUDIT_TAG: str(GRAPH_CHECKS)}


def every_test_target_placed(execution):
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
    instead = Instead(rules, execution)
    # A graph check and an image build run no Bazel test, so no test they hold runs; a native leg's
    # go test runs only the Go tests its target holds.
    run, native, unrun, images = set(), set(), {}, []
    for name in tests - held - set(collectors):
        reason = targets.left_out(rules.values(name, "tags"), "full", event="schedule")
        if reason is None:
            run.add(name)
        elif reason == targets.SHARED_IMAGE_TAG:
            images.append(name)
        elif reason in LEFT_TO:
            why = instead.native_unrun(name) if reason == targets.NATIVE_TAG else instead.audit_unrun(name)
            if why is not None:
                unrun[name] = f"tagged {reason}, which every route leaves to {LEFT_TO[reason]}, and {why}"
            elif reason == targets.NATIVE_TAG:
                native.add(name)
        else:
            unrun[name] = f"the full route leaves it out ({reason}), and nothing here says what runs it instead"
    placed = set(run)
    for name in images:
        why = instead.image_unrun(name, placed)
        if why is not None:
            unrun[name] = (f"tagged {targets.SHARED_IMAGE_TAG}, which every route leaves to "
                           f"{LEFT_TO[targets.SHARED_IMAGE_TAG]}, and {why}")
    holders = defaultdict(set)
    for name in tests:
        for attribute in HOLDING:
            for label in rules.values(name, attribute):
                holders[label].add(name)
    waiting = (held | set(collectors)) - run
    while waiting:
        reached = rules.deps(run) if waiting & set(collectors) else set()
        found = {name for name in waiting if holders.get(name, set()) & run or collectors.get(name, set()) & reached}
        found_native = {name for name in waiting - found if name in held and holders.get(name, set()) & native
                        and instead.runs_go(name)}
        if not found and not found_native:
            break
        run |= found
        native |= found_native
        waiting -= found | found_native
    for name in waiting:
        if name in collectors:
            unrun[name] = (f"an executable of {', '.join(sorted(collectors[name]))}, which no route selects since the "
                           "skill-scenario rig runs it, and no test Bazel runs in a CI leg holds that collector")
            continue
        by = sorted(holders.get(name, ()))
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
        ("every-test-target-placed", lambda: every_test_target_placed(execution)),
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
