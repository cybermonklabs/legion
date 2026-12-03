#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current (dispatch://INFRA-6699).

The Go jobs split a package's tests between targets by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the claim model,
the source guards, the pg_stat_statements rows). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no unit, and stay
green. ci_job_reads.py held its own copies of these lists to the tests by these rules
(hold_plugin_pack_tests, hold_unit_alone_tests, hold_web_fixture_tests, race_impossible_tests_of),
and generated each step's -skip from the same lists as the -run; this program holds the targets'
lists, read from Bazel, to the same rules:

1. Each name of a part's `-test.run` is a test its package declares: a top-level Test, Fuzz or
   Example (TestMain apart) of a _test.go file that a linux/amd64 build compiles under some tag
   set of the module (go_build_tags.tag_sets), so a tagged part's names (the e2e rows) count. An
   alternative written as a pattern (`TestTable.*`) must match one. So is each name a package's
   test_groups.bzl lists (TEST_GROUPS): its last group, which the package's own `<dir>_test` runs
   by skipping the others, is in no target's `-test.run` or `-test.skip`, so the args alone never
   showed a name of it that no test declares (24 such names stood there before this held them).
2. Each test agentmodels_omp_test.go declares is a name of the plugin-pack part: that whole file
   moved into the plugin-pack job.
3. A test only a plain run covers (race_impossible_tests_of: every test of a `//go:build !race`
   file, and every test whose own body reads raceEnabled) of a package a race unit runs is run by
   a plain unit: that unit runs the package's `<dir>_test` with no --test_filter, or a part of the
   package whose names match it. The units are read as CUTOVER.md writes them: each sub-job's
   BAZEL_UNIT[_<n>] and BAZEL_TARGETS[_<n>], and the `.github/actions/bazel-test` step that runs
   the unit (its `unit` and `flags`); a race unit is one whose flags hold --config=race.
4. Each name of a target's `-test.skip` is a test its package declares, and each test it takes is
   run by another go_test target of the package by its `-test.run`: where a BUILD file writes a
   skip and its part's run as two lists, a name renamed or dropped in one would run nowhere.

Two refusals of ci_job_reads.py have no port, since the targets cannot make the hole they guarded:
a name an alone list holds that another package declares too (each package's own target skips
only its own list now, not the module's), and a by-name file (TEXT_CHECK_TESTS, CLAIM_MODEL_TESTS,
PG_STAT_STATEMENTS_TESTS) that lost its `//go:build !race` (its tests would then run twice, in the
race unit and in their part, not nowhere).

Usage: go_name_lists.py [--workflows <directory>]   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

import functools
import json
import os
import re
import subprocess
import sys
from pathlib import Path

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
from go_build_tags import compiled, tag_sets  # noqa: E402

BAZEL = os.environ.get("BAZEL", "bazel")
# The build every Go job's runner compiles: ubuntu-24.04's.
GOOS, GOARCH = "linux", "amd64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
BAZEL_TEST_ACTION = "./.github/actions/bazel-test"

# A test of a Go file, as ci_job_reads.py read one: `go help test`'s Test, Fuzz and Example
# functions, a name that goes on with no lower-case letter, in column 0 of gofmt'd code.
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


_built: dict = {}


def built_files(module: Path) -> set:
    """Every file a linux/amd64 build of `module` compiles under some tag set of the module."""
    if module not in _built:
        dirs = sorted({path.parent for path in module.rglob("*_test.go")
                       if "testdata" not in path.relative_to(module).parts
                       and module_of(path.parent) == module})
        files = set()
        for tags in tag_sets(module, GOOS, GOARCH):
            files |= compiled(module, GOOS, GOARCH, tags, dirs, CGO_ENABLED="1")
        _built[module] = files
    return _built[module]


# The files that split a package's tests into groups by name (bazel/go/defs.bzl's go_test_part), and a
# test's name as one of their lists writes it, a quoted string alone on its line.
TEST_GROUPS = "**/test_groups.bzl"
GROUP_NAME = re.compile(r'^\s*"((?:Test|Fuzz|Example)\w*)",\s*$')


@functools.cache
def declared(package: str) -> frozenset:
    """The tests the package's _test.go files declare in some linux/amd64 build (rules 1 and 4)."""
    directory = Path(package)
    built = built_files(module_of(directory))
    names = set()
    for path in sorted(directory.glob("*_test.go")):
        if str(path.resolve()) in built:
            names |= {name for _, name in tests_of(go_code_only(path.read_text(errors="replace")))}
    return frozenset(names)


def bazel_query(expression: str, output: str = "label") -> str:
    run = subprocess.run([BAZEL, "query", f"--output={output}", expression], capture_output=True, text=True)
    if run.returncode != 0:
        lines = [line for line in run.stderr.splitlines() if line.strip()]
        raise SystemExit(f"go_name_lists.py: bazel query {expression!r} failed: {(lines or ['?'])[-1]}")
    return run.stdout


def go_tests() -> dict:
    """Each go_test rule of the tree: label -> (package, name, args)."""
    rules = {}
    out = bazel_query('kind("go_test rule", //packages/... + //tools/...)', "streamed_jsonproto")
    for line in out.splitlines():
        if not line.strip():
            continue
        rule = json.loads(line).get("rule") or {}
        label = rule.get("name", "")
        args = next((a.get("stringListValue", []) for a in rule.get("attribute", []) if a.get("name") == "args"), [])
        package, _, name = label[2:].partition(":")
        rules[label] = (package, name, args)
    return rules


def flag_value(args: list, flag: str):
    """The value of a go test flag (`-test.run`, `-test.skip`) in a target's args, Bazel's `$$`
    read as `$`, or None."""
    for i, arg in enumerate(args):
        if arg == flag and i + 1 < len(args):
            return args[i + 1].replace("$$", "$")
        if arg.startswith(flag + "="):
            return arg.split("=", 1)[1].replace("$$", "$")
    return None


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


def units(workflows: Path) -> list:
    """(where, patterns, flags) of each unit a step of the workflows runs (CUTOVER.md)."""
    found = []
    for path in sorted(workflows.glob("*.y*ml")):
        document = yaml.safe_load(path.read_text()) or {}
        for job_id, job in (document.get("jobs") or {}).items():
            env = job.get("env") or {}
            named = {}
            for key, value in env.items():
                own = re.fullmatch(r"BAZEL_UNIT(_[2-9])?", key)
                if own:
                    unit = str(value).split("/", 1)[-1].split("[", 1)[0]
                    named[unit] = str(env.get("BAZEL_TARGETS" + (own.group(1) or ""), "")).split()
            for step in job.get("steps") or []:
                if str(step.get("uses", "")).rstrip("/") != BAZEL_TEST_ACTION:
                    continue
                given = step.get("with") or {}
                unit = str(given.get("unit", ""))
                if unit not in named:
                    problems.append(f"{path}: job {job_id} runs {BAZEL_TEST_ACTION} for unit {unit!r}, "
                                    "which no BAZEL_UNIT of the job names")
                    continue
                found.append((f"{path.name} {job_id} {unit}", named[unit], str(given.get("flags", "")).split()))
    return found


def pattern_labels(pattern: str, labels: set):
    """The labels of `labels` a target pattern names, as a command line reads it: //p/... and //...
    (with :all, :* or :all-targets or without), //p:all, //p:*, //p:all-targets, //p:name, and //p
    for //p:<its last part>. None for a pattern of another shape."""
    if not pattern.startswith("//"):
        return None
    path, colon, target = pattern[2:].partition(":")
    if path == "..." or path.endswith("/..."):
        if target not in ("", "all", "*", "all-targets"):
            return None
        root = path[: -len("...")].rstrip("/")
        return {label for label in labels
                if not root or label[2:].partition(":")[0] == root or label[2:].startswith(root + "/")}
    if "..." in path:
        return None
    if not colon:
        target = path.rsplit("/", 1)[-1]
    if target in ("all", "*", "all-targets"):
        return {label for label in labels if label[2:].partition(":")[0] == path}
    return {f"//{path}:{target}"} & labels


def reached(patterns: list, rules: dict) -> set:
    """The go_test labels of `rules` the patterns reach (a leading - subtracts). The patterns are
    read against the go_test rules themselves, which is what `kind("go_test rule", tests(...))`
    answers here: no test_suite widens a pattern (this tree declares none), and only a label of
    `rules` is read below. A pattern of another shape is asked of Bazel, one query a unit, as
    before; one query a unit cost minutes over the workflows' units."""
    plus = [p for p in patterns if not p.startswith("-")]
    if not plus:
        return set()
    labels = set(rules)
    found = set()
    for pattern in plus:
        named = pattern_labels(pattern, labels)
        if named is None:
            break
        found |= named
    else:
        for pattern in patterns:
            if not pattern.startswith("-"):
                continue
            named = pattern_labels(pattern[1:], labels)
            if named is None:
                break
            found -= named
        else:
            return found
    expression = " + ".join(plus) + "".join(f" - {p[1:]}" for p in patterns if p.startswith("-"))
    return set(bazel_query(f'kind("go_test rule", tests({expression}))').split())


def main():
    workflows = Path(".github/workflows")
    if sys.argv[1:2] == ["--workflows"] and len(sys.argv) == 3:
        workflows = Path(sys.argv[2])
    elif len(sys.argv) != 1:
        raise SystemExit("usage: go_name_lists.py [--workflows <directory>]")
    rules = go_tests()
    names_of = {}
    # Rule 1.
    for label, (package, name, args) in sorted(rules.items()):
        pattern = flag_value(args, "-test.run")
        if pattern is None:
            continue
        for alternative, hit in named(pattern, declared(package)):
            if not hit:
                problems.append(f"{label}: its -test.run names {alternative}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the list")
            names_of.setdefault(label, set()).update(hit)
    # Rule 1, over each test_groups.bzl: every name of its lists, the last group's among them.
    for groups in sorted(Path("packages").glob(TEST_GROUPS)):
        package = groups.parent.as_posix()
        for number, line in enumerate(groups.read_text().splitlines(), 1):
            for name in GROUP_NAME.findall(line):
                if name not in declared(package):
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
        for alternative, hit in named(pattern, declared(package)):
            if not hit:
                problems.append(f"{label}: its -test.skip names {alternative}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the list")
            for test in sorted(hit - elsewhere):
                problems.append(f"{label}: its -test.skip takes {test}, which no other go_test target of {package} "
                                "runs by its -test.run, so no target runs it: name it in the part that runs it, or "
                                "take it out of the skip")
    # Rule 3.
    every = units(workflows)
    race = [u for u in every if "--config=race" in u[2]]
    if not race:
        problems.append(f"no step of {workflows} runs {BAZEL_TEST_ACTION} with --config=race, so the rule of the "
                        "tests only a plain run covers reads no race unit")
    plain = [u for u in every if "--config=race" not in u[2] and not any(f.startswith("--test_filter") for f in u[2])]
    race_reached = set().union(*(reached(u[1], rules) for u in race)) if race else set()
    plain_reached = set().union(*(reached(u[1], rules) for u in plain)) if plain else set()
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


main()
for problem in problems:
    print(problem)
sys.exit(1 if problems else 0)
