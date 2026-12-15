#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current.

The Go jobs split a package's tests between targets by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the claim model,
the source guards, the pg_stat_statements rows). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no unit, and stay
green. This program holds the targets' lists, read from Bazel, to these rules:

1. Each name of a part's `-test.run` is a test its package declares: a top-level Test, Fuzz or
   Example (TestMain apart) of a _test.go file that a linux/amd64 build compiles under some tag
   set of the listed packages' test files (go_build_tags.compiled_files), so a tagged part's names
   (the e2e rows) count. An alternative written as a pattern (`TestTable.*`) must match one. So is
   each name a package's test_groups.bzl lists (TEST_GROUPS): its last group, which the package's
   own `<dir>_test` runs by skipping the others, is in no target's `-test.run` or `-test.skip`, so
   the args alone never show a name of it that no test declares.
2. Each test agentmodels_omp_test.go declares is a name of the plugin-pack part: that whole file
   is the plugin-pack job's.
3. A test only a plain run covers (race_impossible_tests_of: every test of a `//go:build !race`
   file, and every test whose own body reads raceEnabled) of a package a race unit runs is run by
   a plain unit: that unit runs the package's `<dir>_test` with no --test_filter, or a part of the
   package whose names match it. The populations are read from .github/ci/configurations.json
   through bazel_patterns.pattern_sets; a wildcard leaves a manual target out, while a positive
   explicit label in any pattern set of its configuration opts it in, and a subtraction in the
   evaluated set still removes it. A race configuration has --config=race in its flags.
4. Each name of a target's `-test.skip` is a test its package declares, and each test it takes is
   run by another Go test target of the package by its `-test.run` and not excluded by its
   `-test.skip`: where a BUILD file writes a skip and its part's run as two lists, a name renamed
   or dropped in one would run nowhere.

The public service and tools wrappers of a Go test are read as that test, with the arguments
the wrapper actually runs. Their manual inner Go targets are not separate test targets here.
Shell service tests are not Go tests.

Two holes need no rule here, since the targets cannot make them: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's), and a by-name file (a _test.go file whose tests a plain part's -test.run names, such as
the claim model's or the pg_stat_statements rows') that lost its `//go:build !race` (its tests
would then run twice, in the race unit and in their part, not nowhere).

Usage: go_name_lists.py   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

import json
import re
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
from bazel_patterns import Graph, expression, flag_value  # noqa: E402
from go_build_tags import compiled_files  # noqa: E402

# The build whose test files the rules read: linux/amd64, ubuntu-24.04's (the Go jobs on
# ubuntu-24.04-arm compile linux/arm64).
GOOS, GOARCH = "linux", "amd64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
BAZEL_TEST_ACTION = "./.github/actions/bazel-test"

# A test of a Go file: `go help test`'s Test, Fuzz and Example functions, a name that goes on with
# no lower-case letter, in column 0 of gofmt'd code.
GO_TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)(?:[^\Wa-z]\w*)?)\(", re.M)
GO_BUILD_LINE = re.compile(r"^//go:build +(.+?) *$", re.M)
GO_TOP_FUNC = re.compile(r"^func\b", re.M)
GO_BRACE = re.compile(r"[{}]")
RACE_ENABLED = re.compile(r"\braceEnabled\b")
RACE_ENABLED_DECLARATION = re.compile(r"^const +raceEnabled\b|^\t*raceEnabled +=", re.M)

problems: list[str] = []


def go_code_only(text: str) -> str:
    """`text` with every comment, string and rune literal blanked out and its newlines kept."""
    out, i, n = [], 0, len(text)
    while i < n:
        if text.startswith("//", i):
            end = text.find("\n", i)
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            end = -1 if end < 0 else end + 2
        elif text[i] in "\"'`":
            quote, end = text[i], i + 1
            while end < n and text[end] != quote:
                end += 2 if quote != "`" and text[end] == "\\" else 1
            end = min(end + 1, n)
        else:
            out.append(text[i])
            i += 1
            continue
        end = n if end < 0 else end
        out.append("".join(c if c == "\n" else " " for c in text[i:end]))
        i = end
    return "".join(out)


def tests_of(code: str) -> list:
    """(offset, name) of each test `code` (go_code_only) declares, TestMain apart."""
    return [(m.start(), m.group(1)) for m in GO_TEST_FUNC.finditer(code) if m.group(1) != "TestMain"]


def top_level_spans(code: str, path) -> list:
    """Each top-level function declaration of `code` as (start, end): its `func` and the `}` that
    closes its own body. A declaration whose braces never balance is a problem of the file."""
    starts = [m.start() for m in GO_TOP_FUNC.finditer(code)]
    spans = []
    for i, start in enumerate(starts):
        limit = starts[i + 1] if i + 1 < len(starts) else len(code)
        opened = code.find("{", start, limit)
        if opened < 0:
            continue
        depth = 0
        for brace in GO_BRACE.finditer(code, opened):
            depth += 1 if brace.group() == "{" else -1
            if depth == 0:
                spans.append((start, brace.start()))
                break
        else:
            raise ValueError(f"{path}:{code.count(chr(10), 0, start) + 1}: the braces of this top-level "
                             "declaration never balance, so its body cannot be read")
    return spans


def race_impossible_tests_of(path: Path) -> set:
    """The tests of one _test.go file that only a plain run covers: every test of a file the race
    build does not compile (`//go:build !race`), and every test whose own body reads raceEnabled.
    The constant's declaration, and a mention in a comment or a string, count for nothing. A
    `//go:build` that names race in another form, and a raceEnabled no top-level test encloses (a
    helper's, which a later test may be the one caller of), are problems of the file."""
    text = path.read_text(errors="replace")
    found = GO_BUILD_LINE.search(text)
    constraint = found.group(1) if found else ""
    if constraint not in ("", "race", "!race") and re.search(r"\brace\b", constraint):
        raise ValueError(f"{path}: `//go:build {constraint}` names race in a form this check does not read; "
                         "teach race_impossible_tests_of() the form, or the plain run loses the file's tests")
    if constraint != "!race" and not RACE_ENABLED.search(text):
        return set()
    code = go_code_only(text)
    tests = [] if constraint == "race" else tests_of(code)
    names = {name for _, name in tests} if constraint == "!race" else set()
    enclosing = dict(tests)
    spans = top_level_spans(code, path)
    declarations = [(m.start(), code.find("\n", m.start())) for m in RACE_ENABLED_DECLARATION.finditer(code)]
    for use in RACE_ENABLED.finditer(code):
        if any(start <= use.start() < (len(code) if end < 0 else end) for start, end in declarations):
            continue
        holder = next((start for start, end in spans if start <= use.start() <= end), None)
        if holder not in enclosing:
            raise ValueError(f"{path}:{code.count(chr(10), 0, use.start()) + 1}: raceEnabled is read where no "
                             "top-level test encloses it, so no test can be named as the one that runs smaller "
                             "under the detector; move the read into that test, or teach this check the idiom")
        names.add(enclosing[holder])
    return names


def module_of(directory: Path) -> Path:
    """The directory of the go.mod nearest above `directory`."""
    for candidate in [directory, *directory.parents]:
        if (candidate / "go.mod").is_file():
            return candidate
    raise ValueError(f"{directory} is in no Go module")


def declared_by_package(packages: set) -> dict:
    """{package: frozenset of declared test names} for each package of `packages` (rules 1 and 4).

    `packages` are the packages that hold a name list (a target's -test.run or -test.skip, or a
    test_groups.bzl). Their test files are listed with `go list` under the tag sets those files
    need (go_build_tags.compiled_files), with CGO_ENABLED=1.
    """
    by_module: dict = {}
    for package in sorted(packages):
        directory = Path(package)
        if directory.is_dir():
            by_module.setdefault(module_of(directory), []).append(directory)
    built: set = set()
    for module, dirs in by_module.items():
        built |= compiled_files(module, GOOS, GOARCH, dirs, CGO_ENABLED="1")
    declared = {}
    for package in sorted(packages):
        names = set()
        for path in sorted(Path(package).glob("*_test.go")):
            if str(path.resolve()) in built:
                names |= {name for _, name in tests_of(go_code_only(path.read_text(errors="replace")))}
        declared[package] = frozenset(names)
    return declared


# The files that split a package's tests into groups by name (bazel/go/defs.bzl's go_test_part), and a
# test's name as one of their lists writes it, a quoted string alone on its line.
TEST_GROUPS = "**/test_groups.bzl"
GROUP_NAME = re.compile(r'^\s*"((?:Test|Fuzz|Example)\w*)",\s*$')


def bazel_query(text: str, output: str = "label") -> list:
    try:
        return bazel_patterns.query(text, output=output)
    except bazel_patterns.QueryFailed as error:
        raise SystemExit(f"go_name_lists.py: {error}") from None


def go_tests() -> tuple:
    """Each public Go test label -> (package, name, arguments passed to its executable), and the
    manual labels among them."""
    targets = {}
    query = ('kind("(go_test|service_test|sh_test) rule", '
             '//packages/... + //tools/...)')
    for line in bazel_query(query, "streamed_jsonproto"):
        rule = json.loads(line).get("rule") or {}
        label = rule.get("name", "").removeprefix("@@")
        attrs = {a["name"]: a for a in rule.get("attribute", [])}
        targets[label] = (rule.get("ruleClass"), attrs)

    def values(attrs, name):
        return [value.removeprefix("@@") for value in attrs.get(name, {}).get("stringListValue", [])]

    go = {label for label, (kind, _) in targets.items() if kind == "go_test"}
    wrapped = {}
    for label, (kind, attrs) in targets.items():
        inner = label + "_inner"
        if inner not in go:
            continue
        if kind == "service_test":
            runner_label = attrs.get("test", {}).get("stringValue", "").removeprefix("@@")
            runner_kind, runner = targets.get(runner_label, (None, {}))
            if (runner_label != label + "_run" or runner_kind != "sh_test"
                    or values(runner, "srcs") != ["//bazel/go:service-test-run.sh"]
                    or inner not in values(runner, "data")):
                continue
        elif kind == "sh_test":
            if (values(attrs, "srcs") != ["//bazel/tools:with-tools.sh"]
                    or inner not in values(attrs, "data")):
                continue
        else:
            continue
        wrapped[inner] = label

    rules, manual = {}, set()
    for inner in go:
        label = wrapped.get(inner, inner)
        attrs = targets[label][1]
        args = attrs.get("args", {}).get("stringListValue", [])
        tags = attrs.get("tags", {}).get("stringListValue", [])
        package, _, name = label[2:].partition(":")
        rules[label] = (package, name, args)
        if "manual" in tags:
            manual.add(label)
    return rules, manual


def alternatives(pattern: str) -> list:
    """The alternatives of an anchored `^(A|B)$` (bazel/go/defs.bzl's anchored), else the pattern."""
    whole = re.fullmatch(r"\^\((.*)\)\$", pattern)
    return whole.group(1).split("|") if whole and "(" not in whole.group(1) else [pattern]


def matched(pattern: str, names: set) -> set:
    return {name for name in names if re.search(pattern, name)}


def named(pattern: str, have: set) -> list:
    """(alternative, the tests of `have` it names) for each alternative of a `-test.run` or
    `-test.skip`: an anchored list names each test whole; another pattern (`^TestXidWindow`) is go
    test's own unanchored match."""
    listed = alternatives(pattern)
    if listed == [pattern]:
        return [(pattern, matched(pattern, have))]
    return [(alternative, matched(f"^(?:{alternative})$", have)) for alternative in listed]


def units():
    """Every configured pattern set that Bazel tests, its flags and all its configuration's patterns.
    A native configuration runs no Bazel test and a build configuration runs no test. A tagged
    configuration runs only the tests of its tag: the planner computes its --test_filter at plan
    time (configurations.TaggedFilter), so the marker stands for that filter."""
    try:
        return [(patterns, configuration["flags"] + (["--test_filter"] if configuration.get("tag") else []),
                 [p for item in configuration["pattern_sets"] for p in item["patterns"]])
                for _, _, patterns, _, configuration
                in bazel_patterns.pattern_sets(REPO_ROOT)
                if configuration["execution"] == "bazel" and configuration["command"] == "test"]
    except bazel_patterns.ConfigurationsFailed as error:
        problems.append(str(error))
        return None


def reached(patterns: list, graph: Graph, named_patterns: list) -> set:
    """The public Go test labels the patterns reach, read left to right, with manual opt-ins from
    the whole configuration.

    Graph handles ordinary patterns without a query. For other patterns Bazel expands test suites;
    intersecting with the public Go labels excludes shell tests and manual wrapper internals, and a
    manual label stays only where a positive pattern of the configuration names it.
    """
    if not any(not p.startswith("-") for p in patterns):
        return set()
    found = graph.evaluate(patterns, named_patterns=named_patterns)
    if found is not None:
        return found
    found = {label.removeprefix("@@") for label in bazel_query(f'tests({expression(patterns)})')} & graph.labels
    return graph.filter_manual(found, named_patterns)


def main():
    if len(sys.argv) != 1:
        raise SystemExit("usage: go_name_lists.py")
    rules, manual = go_tests()
    group_files = sorted(Path("packages").glob(TEST_GROUPS))
    needed = {
        package
        for package, _, args in rules.values()
        if flag_value(args, "-test.run") is not None or flag_value(args, "-test.skip") is not None
    } | {groups.parent.as_posix() for groups in group_files}
    declared = declared_by_package(needed)
    names_of = {}
    # Rule 1.
    for label, (package, name, args) in sorted(rules.items()):
        pattern = flag_value(args, "-test.run")
        if pattern is None:
            continue
        for alternative, hit in named(pattern, declared[package]):
            if not hit:
                problems.append(f"{label}: its -test.run names {alternative}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the list")
            skip = flag_value(args, "-test.skip")
            names_of.setdefault(label, set()).update(hit - (matched(skip, hit) if skip else set()))
    # Rule 1, over each test_groups.bzl: every name of its lists, the last group's among them.
    for groups in group_files:
        package = groups.parent.as_posix()
        for number, line in enumerate(groups.read_text().splitlines(), 1):
            for name in GROUP_NAME.findall(line):
                if name not in declared[package]:
                    problems.append(f"{groups}:{number}: its group names {name}, which no _test.go file of {package} "
                                    "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                    "the name out of the group")
    # Rule 2.
    if PLUGIN_PACK_FILE.is_file():
        whole = {name for _, name in tests_of(go_code_only(PLUGIN_PACK_FILE.read_text()))}
        for name in sorted(whole - names_of.get(PLUGIN_PACK_TARGET, set())):
            problems.append(f"{PLUGIN_PACK_FILE} declares {name}, which {PLUGIN_PACK_TARGET} does not name: the "
                            "whole file is the plugin-pack job's, so its list names every test of it")
    else:
        problems.append(f"{PLUGIN_PACK_FILE} is gone: follow the plugin-pack tests in this check")
    # Rule 4.
    for label, (package, name, args) in sorted(rules.items()):
        pattern = flag_value(args, "-test.skip")
        if pattern is None:
            continue
        elsewhere = set().union(*(names for other, names in names_of.items()
                                  if other != label and rules[other][0] == package))
        for alternative, hit in named(pattern, declared[package]):
            if not hit:
                problems.append(f"{label}: its -test.skip names {alternative}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the list")
            for test in sorted(hit - elsewhere):
                problems.append(f"{label}: its -test.skip takes {test}, which no other Go test target of {package} "
                                "runs by its -test.run without skipping it, so no target runs it: name it in the "
                                "part that runs it, or take it out of the skip")
    # Rule 3.
    every = units()
    if every is None:
        return
    race = [u for u in every if "--config=race" in u[1]]
    if not race:
        problems.append("no configuration in .github/ci/configurations.json runs with --config=race, so the "
                        "rule of the tests only a plain run covers reads no race unit")
    plain = [u for u in every if "--config=race" not in u[1] and not any(f.startswith("--test_filter") for f in u[1])]
    graph = Graph(rules, manual=manual)
    race_reached = set().union(*(reached(u[0], graph, u[2]) for u in race)) if race else set()
    plain_reached = set().union(*(reached(u[0], graph, u[2]) for u in plain)) if plain else set()
    for package in sorted({rules[label][0] for label in race_reached if label in rules}):
        try:
            only_plain = set()
            for path in sorted(Path(package).glob("*_test.go")):
                only_plain |= race_impossible_tests_of(path)
        except ValueError as error:
            problems.append(str(error))
            continue
        if not only_plain:
            continue
        # A plain unit's target of the package with no -test.run (its <dir>_test, or a part that
        # runs it whole) runs each of these its -test.skip does not take; a part runs its names.
        covered = set()
        for label in plain_reached:
            if rules.get(label, ("",))[0] != package:
                continue
            if flag_value(rules[label][2], "-test.run") is None:
                skip = flag_value(rules[label][2], "-test.skip")
                covered |= only_plain - (matched(skip, only_plain) if skip else set())
            else:
                covered |= names_of.get(label, set())
        main_label = f"//{package}:{Path(package).name}_test"
        for name in sorted(only_plain - covered):
            problems.append(f"//{package}: {name} runs only in a plain build (`//go:build !race`, or its body reads "
                            f"raceEnabled), a race unit runs {main_label}, and no plain unit runs it: name it in "
                            "a plain part of the package (its _norace_test) that a plain unit runs")


if __name__ == "__main__":
    main()
    for problem in problems:
        print(problem)
    sys.exit(1 if problems else 0)
