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
   through bazel_patterns.pattern_sets (.github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel);
   a race configuration has --config=race in its flags.
4. Each name of a target's `-test.skip` is a test its package declares, and each test it takes is
   run by another go_test target of the package by its `-test.run`: where a BUILD file writes a
   skip and its part's run as two lists, a name renamed or dropped in one would run nowhere.
5. Daemon groups are disjoint and contain no PLUGIN_PACK name. Each group but the last runs
   exactly its names in its go_test_part; daemon_test uses one skip pattern for exactly those
   earlier groups and PLUGIN_PACK, with no run pattern. The last group and unlisted tests run
   there. These are configuration checks, not checks of test bodies' parallel behaviour.

Two holes need no rule here, since the targets cannot make them: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's), and a by-name file (a _test.go file whose tests a plain part's -test.run names, such as
the claim model's or the pg_stat_statements rows') that lost its `//go:build !race` (its tests
would then run twice, in the race unit and in their part, not nowhere).

Usage: go_name_lists.py   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

import ast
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
DAEMON_PACKAGE = "packages/daemon/internal/daemon"
DAEMON_GROUPS = Path(DAEMON_PACKAGE) / "test_groups.bzl"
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


def go_tests() -> dict:
    """Each go_test rule of the tree: label -> (package, name, args)."""
    rules = {}
    for line in bazel_query('kind("go_test rule", //packages/... + //tools/...)', "streamed_jsonproto"):
        rule = json.loads(line).get("rule") or {}
        label = rule.get("name", "")
        args = next((a.get("stringListValue", []) for a in rule.get("attribute", []) if a.get("name") == "args"), [])
        package, _, name = label[2:].partition(":")
        rules[label] = (package, name, args)
    return rules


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


def group_lists(path: Path) -> dict:
    """The literal lists of a test_groups.bzl, without executing Starlark."""
    return {
        target.id: ast.literal_eval(statement.value)
        for statement in ast.parse(path.read_text(), filename=str(path)).body
        if isinstance(statement, ast.Assign)
        for target in statement.targets
        if isinstance(target, ast.Name) and target.id in {"GROUPS", "PLUGIN_PACK"}
    }


def target_list_problems(label: str, args: list, flag: str, expected: set) -> list:
    """One anchored name list, and no second run/skip pattern, for one resolved target."""
    pattern = flag_value(args, flag)
    opposite = "-test.skip" if flag == "-test.run" else "-test.run"
    flags = [arg.split("=", 1)[0] for arg in args]
    if flags.count(flag) != 1 or opposite in flags:
        return [f"{label}: use one {flag} pattern and no {opposite} pattern"]
    listed = alternatives(pattern) if pattern is not None else []
    if (not pattern or not pattern.startswith("^(") or not pattern.endswith(")$")
            or len(listed) != len(set(listed)) or set(listed) != expected):
        return [f"{label}: its {flag} must name exactly its configured tests "
                f"(missing: {', '.join(sorted(expected - set(listed))) or 'none'}; "
                f"extra: {', '.join(sorted(set(listed) - expected)) or 'none'})"]
    return []


def daemon_group_problems(groups: list, plugin_pack: list, rules: dict) -> list:
    """Rule 5 over parsed group lists and Bazel's resolved go_test args; no Bazel calls."""
    found, seen = [], {}
    for index, group in enumerate(groups):
        for name in group:
            if name in seen:
                found.append(f"{DAEMON_GROUPS}: {name} is in both GROUPS[{seen[name]}] and GROUPS[{index}]")
            else:
                seen[name] = index
            if name in plugin_pack:
                found.append(f"{DAEMON_GROUPS}: GROUPS[{index}] contains PLUGIN_PACK test {name}")
    for index, group in enumerate(groups[:-1]):
        label = f"//{DAEMON_PACKAGE}:daemon_group{index + 1}_test"
        found.extend(target_list_problems(label, rules.get(label, ("", "", []))[2],
                                          "-test.run", set(group)))
    label = f"//{DAEMON_PACKAGE}:daemon_test"
    expected = set(plugin_pack).union(*map(set, groups[:-1]))
    found.extend(target_list_problems(label, rules.get(label, ("", "", []))[2],
                                      "-test.skip", expected))
    return found


def units():
    """Every configured pattern set that Bazel tests, with its invocation's flags. A native
    configuration runs no Bazel test and a build configuration runs no test, so neither is a unit
    here. A tagged configuration runs only the tests of its tag: the planner computes its
    --test_filter at plan time (configurations.TaggedFilter), so the marker stands for that filter."""
    try:
        return [(patterns, configuration["flags"] + (["--test_filter"] if configuration.get("tag") else []))
                for _, _, patterns, _, configuration
                in bazel_patterns.pattern_sets(REPO_ROOT)
                if configuration["execution"] == "bazel" and configuration["command"] == "test"]
    except bazel_patterns.ConfigurationsFailed as error:
        problems.append(str(error))
        return None


def reached(patterns: list, graph: Graph) -> set:
    """The go_test labels of `graph` the patterns reach, read left to right (a leading - subtracts).
    The patterns are read against the go_test rules themselves, which is what
    `kind("go_test rule", tests(...))` answers here: no test_suite widens a pattern (this tree
    declares none), and only a label of `graph` is read below. A pattern of another shape is asked
    of Bazel, one query a unit."""
    if not any(not p.startswith("-") for p in patterns):
        return set()
    found = graph.evaluate(patterns)
    if found is not None:
        return found
    return set(bazel_query(f'kind("go_test rule", tests({expression(patterns)}))'))


def main():
    if len(sys.argv) != 1:
        raise SystemExit("usage: go_name_lists.py")
    rules = go_tests()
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
            names_of.setdefault(label, set()).update(hit)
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
                problems.append(f"{label}: its -test.skip takes {test}, which no other go_test target of {package} "
                                "runs by its -test.run, so no target runs it: name it in the part that runs it, or "
                                "take it out of the skip")
    # Rule 5 reads the same expanded args as the name coverage checks above.
    lists = group_lists(DAEMON_GROUPS)
    problems.extend(daemon_group_problems(lists["GROUPS"], lists["PLUGIN_PACK"], rules))
    # Rule 3.
    every = units()
    if every is None:
        return
    race = [u for u in every if "--config=race" in u[1]]
    if not race:
        problems.append("no configuration in .github/ci/configurations.json runs with --config=race, so the "
                        "rule of the tests only a plain run covers reads no race unit")
    plain = [u for u in every if "--config=race" not in u[1] and not any(f.startswith("--test_filter") for f in u[1])]
    graph = Graph(rules)
    race_reached = set().union(*(reached(u[0], graph) for u in race)) if race else set()
    plain_reached = set().union(*(reached(u[0], graph) for u in plain)) if plain else set()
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
