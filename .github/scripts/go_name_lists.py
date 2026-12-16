#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current.

The Go test targets split a package's tests between them by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the claim model,
the source guards, the pg_stat_statements rows). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no target, and
stay green. This program holds the targets' lists, read from Bazel, to these rules:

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
   file, and every test whose own body reads raceEnabled) of a package a race target runs (a
   go_test with race = "on") is run by a plain target: one of the package with race not on that
   runs the package's tests with no -test.run (its `<dir>_test`, or a part that runs it whole),
   or a part of the package whose names match it. A tagged wrapper runs only its tag's tests, so
   it covers none of these.
4. Each name of a target's `-test.skip` is a test its package declares, and each test it takes is
   run by another Go test target of the package by its `-test.run` and not excluded by its
   `-test.skip`: where a BUILD file writes a skip and its part's run as two lists, a name renamed
   or dropped in one would run nowhere.
5. Each counted part runs exactly its package's counted list. A counted part is a Go test target
   whose data holds a go_cover_test_binary (bazel/go/cover_test_binary.bzl): it runs the counted
   test binary a build action made, and in a GitHub Actions job a plain go test of one of its tests
   fails (countedtest.Declared). The package's counted.bzl lists those tests: its BUILD file loads
   that COUNTED for the part's `-test.run`, and each native leg that runs the package leaves them
   out (go_legs.py --counted). So a test the part runs that the list lacks would run in a native
   leg and fail there, and a name the list keeps that a part does not run would run nowhere. A
   counted part with no `-test.run` or tagged so no route selects it, a package with counted parts
   and no counted.bzl, a counted.bzl of a package with no counted part, and a counted name another
   package of the module declares too (a native leg's one skip pattern would leave that test out)
   fail too.

The targets are read from the graph, in one query of every go_test, sh_test, service_test,
timed_service_test and go_cover_test_binary of //packages/... and //tools/... (go_tests). A go_test
tagged ci-inner is the inner test of a wrapper (bazel/go/defs.bzl, and
packages/envoy/scripts/defs.bzl's two-build scenarios), which only the wrapper's public test runs,
so it is no target here: the public test (a tools, tagged or deadline sh_test, or a service owner's
service_test or timed_service_test) is, by its own label, read as its inner (the inner's package,
race and data) with the arguments it passes the inner (its effective -test.run and -test.skip). A
shell service test holds no inner Go test, so it is no target here either.

Two holes need no rule here, since the targets cannot make them: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's), and a by-name file (a _test.go file whose tests a plain part's -test.run names, such as
the claim model's or the pg_stat_statements rows') that lost its `//go:build !race` (its tests
would then run twice, in the race target and in their part, not nowhere).

Usage: go_name_lists.py   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

import json
import re
import sys
from pathlib import Path
from typing import NamedTuple

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(Path(__file__).resolve().parent / "ci-targets"),
                str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
import go_legs  # noqa: E402
from bazel_patterns import flag_value  # noqa: E402
from go_build_tags import compiled, compiled_files  # noqa: E402
from targets import AUDIT_TAG, NATIVE_TAG, SHARED_IMAGE_TAG  # noqa: E402

# The build whose test files the rules read: linux/amd64, ubuntu-24.04's (the Go jobs on
# ubuntu-24.04-arm compile linux/arm64).
GOOS, GOARCH = "linux", "amd64"
# The build the native legs run (ci-job-envoy-go.yaml's and ci-job-envoy-go-race-docs.yaml's
# ubuntu-24.04-arm runners), whose one skip pattern rule 5's collision check is about.
NATIVE_GOOS, NATIVE_GOARCH = "linux", "arm64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
# A label a test's args name by a make variable, as $(rootpath <label>) and its kin write it.
LABEL_VARIABLE = re.compile(r"\$\((?:rootpaths?|locations?|execpaths?|rlocationpaths?) ([^)\s]+)\)")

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

# Rule 5: the rule of a counted test binary, and each package's list of the tests its counted part
# runs, which the native legs read too (go_legs.py --counted).
COUNTED_BINARY = "go_cover_test_binary"
COUNTED_FILES = f"**/{go_legs.COUNTED_FILE}"


def bazel_query(text: str, output: str = "label") -> list:
    try:
        return bazel_patterns.query(text, output=output)
    except bazel_patterns.QueryFailed as error:
        raise SystemExit(f"go_name_lists.py: {error}") from None


class GoTest(NamedTuple):
    """A Go test target as CI runs it: its package, the arguments its go test binary gets, whether
    it is a race build, the tag of a tagged wrapper, which runs only that tag's tests, the data of
    its go_test (a wrapper's inner's), where a counted part holds its counted test binary, and the
    public target's own Bazel tags."""

    package: str
    args: list
    race: bool
    tag: str | None
    data: frozenset
    tags: frozenset


# The tags of a target that ci-targets/targets.py selects on no route: a counted part with one runs
# nowhere.
UNSELECTED_TAGS = frozenset({NATIVE_TAG, AUDIT_TAG, SHARED_IMAGE_TAG})


def absolute(label: str, package: str) -> str:
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
    if label.startswith("@"):
        return label
    if label.startswith("//"):
        path, colon, name = label[2:].partition(":")
        return f"//{path}:{name if colon else path.rsplit('/', 1)[-1]}"
    return f"//{package}:{label.removeprefix(':')}"


def attributes_of(rule: dict) -> dict:
    return {a.get("name"): a for a in rule.get("attribute", [])}


def strings(attributes: dict, name: str) -> list:
    return attributes.get(name, {}).get("stringListValue", [])


def env_of(attributes: dict) -> dict:
    """A rule's env, a string dict, as streamed_jsonproto prints it."""
    return {entry.get("key"): entry.get("value", "") for entry in attributes.get("env", {}).get("stringDictValue", [])}


def go_tests() -> tuple:
    """Each Go test target CI runs, by its public label (label -> GoTest), and the labels of the
    counted test binaries (go_cover_test_binary).

    A go_test not tagged ci-inner is itself. An sh_test holds its inner in data and names it in
    its args or LEGION_WRAPPED_TEST. A service_test or timed_service_test holds the inner in data;
    its args are the Go arguments, or the tagged/checked wrapper's arguments. A timed service
    has the deadline and service executable before those arguments. Internal service and runner
    tests are not independent targets.
    """
    tests, inners, wrappers, services = {}, {}, [], []
    internal, rules, binaries = set(), {}, set()
    # The rig's test executables (a rig_binaries collector's binaries) are no test CI runs: the
    # skill-scenario rig runs them with its own -test.run selection (ci-targets/targets.py).
    for line in bazel_query(f'kind("((go|sh|service|timed_service)_test|{COUNTED_BINARY}) rule", //packages/... + //tools/...) '
                            'except labels(binaries, kind("^rig_binaries rule$", //packages/...))', "streamed_jsonproto"):
        rule = json.loads(line).get("rule") or {}
        label = rule.get("name", "")
        package = label[2:].partition(":")[0]
        attributes = attributes_of(rule)
        rules[label] = rule
        if rule.get("ruleClass") == COUNTED_BINARY:
            binaries.add(label)
        elif rule.get("ruleClass") == "go_test":
            test = GoTest(package, strings(attributes, "args"),
                          attributes.get("race", {}).get("stringValue") == "on", None,
                          frozenset(strings(attributes, "data")), frozenset(strings(attributes, "tags")))
            (inners if "ci-inner" in strings(attributes, "tags") else tests)[label] = test
        elif rule.get("ruleClass") in ("service_test", "timed_service_test"):
            kind = rule["ruleClass"]
            for attr in ("test", "service"):
                value = attributes.get(attr, {}).get("stringValue")
                if value:
                    internal.add(absolute(value, package))
            services.append((label, package, kind, strings(attributes, "args"), strings(attributes, "data"),
                             frozenset(strings(attributes, "tags"))))
        else:
            wrappers.append((label, package, strings(attributes, "args"), strings(attributes, "data"),
                             env_of(attributes).get("LEGION_WRAPPED_TEST", ""), frozenset(strings(attributes, "tags"))))
    for label, package, args, data, wrapped, tags in wrappers:
        if label in internal:
            continue
        held = [item for item in data if item in inners]
        if not held:
            continue
        named = [at for at, word in enumerate(args)
                 if (variable := LABEL_VARIABLE.fullmatch(word)) and absolute(variable.group(1), package) in held]
        in_env = (variable := LABEL_VARIABLE.fullmatch(wrapped)) and absolute(variable.group(1), package) in held
        if len(named) + bool(in_env) != 1:
            how = ("in no $(rootpath ...) and its env in no LEGION_WRAPPED_TEST" if not named and not in_env
                   else "in more than one $(rootpath ...)" if len(named) > 1
                   else "in a $(rootpath ...) and its env in LEGION_WRAPPED_TEST too")
            problems.append(f"{label}: its data holds the inner test {', '.join(held)}, and its args name it {how}, "
                            "so what it passes the inner cannot be read: name the inner once, ahead of the "
                            "inner's arguments")
            continue
        if in_env:
            # With a deadline, deadline.sh runs with-tools.sh: the seconds and its $(rootpath) come first.
            if len(args) > 1 and args[0].isdigit() and LABEL_VARIABLE.fullmatch(args[1]):
                args = args[2:]
            inner = inners[absolute(LABEL_VARIABLE.fullmatch(wrapped).group(1), package)]
            tests[label] = GoTest(inner.package, args, inner.race, None, inner.data, tags)
            continue
        at = named[0]
        inner = inners[absolute(LABEL_VARIABLE.fullmatch(args[at]).group(1), package)]
        before, passed = args[:at], args[at + 1:]
        tag = None
        if "--tagged" in before and before.index("--tagged") + 2 < len(before):
            tag = before[before.index("--tagged") + 2]
        if "--test" in before and before.index("--test") + 1 < len(before):
            passed = ["-test.run", f"^{before[before.index('--test') + 1]}$"] + passed
        tests[label] = GoTest(inner.package, passed, inner.race, tag, inner.data, tags)
    for label, package, kind, args, data, tags in services:
        if label in internal:
            continue
        held = [item for item in data if item in inners]
        if not held:
            continue
        if len(held) != 1:
            problems.append(f"{label}: its data holds {len(held)} inner Go tests, expected one")
            continue
        service = rules.get(label, {})
        if kind == "timed_service_test":
            service_label = attributes_of(service).get("service", {}).get("stringValue", "")
            service = rules.get(absolute(service_label, package), {}) if service_label else {}
        runner_label = attributes_of(service).get("test", {}).get("stringValue", "")
        runner = rules.get(absolute(runner_label, package), {}) if runner_label else {}
        if (service.get("ruleClass") != "service_test" or runner.get("ruleClass") != "sh_test"
                or held[0] not in strings(attributes_of(runner), "data")):
            problems.append(f"{label}: its service does not name a runner holding the inner Go test")
            continue
        inner = inners[held[0]]
        if kind == "timed_service_test":
            if len(args) < 2 or not args[0].isdigit() or not LABEL_VARIABLE.fullmatch(args[1]):
                problems.append(f"{label}: timed service arguments lack the deadline and service executable")
                continue
            args = args[2:]
        named = [at for at, word in enumerate(args)
                 if (variable := LABEL_VARIABLE.fullmatch(word)) and absolute(variable.group(1), package) == held[0]]
        if len(named) > 1:
            problems.append(f"{label}: its args name the inner Go test more than once")
            continue
        if not named and ("--tagged" in args or "--check" in args):
            problems.append(f"{label}: its service wrapper arguments do not name the inner Go test")
            continue
        tag = None
        if named:
            at = named[0]
            before, args = args[:at], args[at + 1:]
            if "--tagged" in before and before.index("--tagged") + 2 < len(before):
                tag = before[before.index("--tagged") + 2]
            if "--test" in before and before.index("--test") + 1 < len(before):
                args = ["-test.run", f"^{before[before.index('--test') + 1]}$"] + args
        tests[label] = GoTest(inner.package, args, inner.race, tag, inner.data, tags)
    return tests, binaries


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


def main():
    if len(sys.argv) != 1:
        raise SystemExit("usage: go_name_lists.py")
    rules, binaries = go_tests()
    group_files = sorted(Path("packages").glob(TEST_GROUPS))
    needed = {
        test.package
        for test in rules.values()
        if flag_value(test.args, "-test.run") is not None or flag_value(test.args, "-test.skip") is not None
    } | {groups.parent.as_posix() for groups in group_files}
    declared = declared_by_package(needed)
    names_of = {}
    # Rule 1.
    for label, (package, args, *_) in sorted(rules.items()):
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
    for label, (package, args, *_) in sorted(rules.items()):
        pattern = flag_value(args, "-test.skip")
        if pattern is None:
            continue
        elsewhere = set().union(*(names for other, names in names_of.items()
                                  if other != label and rules[other].package == package))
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
    race = {label for label, test in rules.items() if test.race}
    if not race:
        problems.append('no go_test of //packages/... or //tools/... sets race = "on", so the rule of the tests '
                        "only a plain run covers reads no race target")
    plain = {label for label, test in rules.items() if not test.race and test.tag is None}
    for package in sorted({rules[label].package for label in race}):
        try:
            only_plain = set()
            for path in sorted(Path(package).glob("*_test.go")):
                only_plain |= race_impossible_tests_of(path)
        except ValueError as error:
            problems.append(str(error))
            continue
        if not only_plain:
            continue
        # A plain target of the package with no -test.run (its <dir>_test, or a part that runs it
        # whole) runs each of these its -test.skip does not take; a part runs its names.
        covered = set()
        for label in plain:
            if rules[label].package != package:
                continue
            if flag_value(rules[label].args, "-test.run") is None:
                skip = flag_value(rules[label].args, "-test.skip")
                covered |= only_plain - (matched(skip, only_plain) if skip else set())
            else:
                covered |= names_of.get(label, set())
        race_labels = ", ".join(sorted(label for label in race if rules[label].package == package))
        for name in sorted(only_plain - covered):
            problems.append(f"//{package}: {name} runs only in a plain build (`//go:build !race`, or its body reads "
                            f"raceEnabled), the race build of {race_labels} runs the package, and no plain target "
                            "runs it: name it in a plain part of the package (its _norace_test)")
    # Rule 5.
    parts: dict = {}
    for label, test in sorted(rules.items()):
        held = sorted(test.data & binaries)
        if not held:
            continue
        if label not in names_of:
            problems.append(f"{label}: its data holds the counted test binary {', '.join(held)}, and its args give no "
                            "-test.run, so which tests it counts cannot be read: name them, its package's COUNTED, "
                            "in its -test.run")
            continue
        unselected = sorted(test.tags & UNSELECTED_TAGS)
        if unselected:
            problems.append(f"{label} runs counted tests and is tagged {', '.join(unselected)}, so no route of CI "
                            "selects it while the native legs leave its tests out: give it tags of its own without "
                            "them")
        parts.setdefault(test.package, {})[label] = names_of[label]
    if not parts:
        problems.append(f"no Go test target of //packages/... or //tools/... holds a {COUNTED_BINARY} in its data, so "
                        "the rule of the counted lists reads no counted part")
    lists = {path.parent.as_posix(): path
             for path in sorted([*Path("packages").glob(COUNTED_FILES), *Path("tools").glob(COUNTED_FILES)])
             if "testdata" not in path.parts}
    owners: dict = {}
    for package, labels in sorted(parts.items()):
        path = lists.get(package)
        if path is None:
            problems.append(f"//{package}: {', '.join(labels)} run counted test binaries, and the package has no "
                            f"{go_legs.COUNTED_FILE}, which the native legs read for the tests to leave out "
                            "(go_legs.py --counted): write its COUNTED, and load it for the parts' -test.run")
            continue
        try:
            listed = set(go_legs.counted_names(path))
        except ValueError as refused:
            problems.append(str(refused))
            continue
        for name in listed:
            owners.setdefault((module_of(Path(package)), name), set()).add(package)
        for label, names in sorted(labels.items()):
            for name in sorted(names - listed):
                problems.append(f"{label} runs {name} from a counted test binary, and {path}'s COUNTED does not name "
                                "it, so a native leg that runs the package runs it too, where a plain go test of it "
                                "fails: name it in COUNTED, and load COUNTED for the part's -test.run")
            for name in sorted(listed - names):
                problems.append(f"{path}'s COUNTED names {name}, which {label} does not run, so the native legs leave "
                                "it out and that part does not run it: run COUNTED whole in each counted part, or take "
                                "it out")
    for package, path in sorted(lists.items()):
        if package not in parts:
            problems.append(f"{path} lists counted tests, and no Go test target of //{package} holds a counted test "
                            "binary, so the native legs leave them out and no target runs them")
    # A native leg's skip is one pattern over every package of its job and over the internal and
    # external test packages of each, in its plain build (envoy-go) or its race build
    # (envoy-go-race-docs), on linux/arm64 with no other tag. So each package that counts a name
    # must declare it once, in a file its plain build compiles, which its counted part then runs;
    # any other declaration either build compiles would be left out with it.
    native = {"GOOS": NATIVE_GOOS, "GOARCH": NATIVE_GOARCH, "CGO_ENABLED": "1"}
    for module in sorted({module for module, _ in owners}):
        counted = {name for owner_module, name in owners if owner_module == module}
        packages = [module.as_posix() if relative == "." else (module / relative).as_posix()
                    for relative in go_legs.go_packages(module.as_posix(), native)]
        dirs = [Path(package) for package in packages if any(Path(package).glob("*_test.go"))]
        plain = compiled(module, NATIVE_GOOS, NATIVE_GOARCH, [], dirs, CGO_ENABLED="1") if dirs else set()
        race = compiled(module, NATIVE_GOOS, NATIVE_GOARCH, ["race"], dirs, CGO_ENABLED="1") if dirs else set()
        declaring: dict = {}
        for package in packages:
            for path in sorted(Path(package).glob("*_test.go")):
                resolved = str(path.resolve())
                if resolved not in plain and resolved not in race:
                    continue
                for name in counted & {name for _, name in tests_of(go_code_only(path.read_text(errors="replace")))}:
                    declaring.setdefault((package, name), []).append(path)
        for (package, name), paths in sorted(declaring.items()):
            listing = owners[(module, name)]
            if package not in listing:
                problems.append(f"//{package} declares {name}, which the {go_legs.COUNTED_FILE} of "
                                f"{', '.join(f'//{owner}' for owner in sorted(listing))} names, so a native leg "
                                "that runs both packages leaves this test out too: rename one")
        for (owner_module, name), listing in sorted(owners.items()):
            if owner_module != module:
                continue
            for package in sorted(listing):
                paths = declaring.get((package, name), [])
                if len(paths) != 1 or str(paths[0].resolve()) not in plain:
                    found = ", ".join(str(path) for path in paths) or "none"
                    problems.append(f"//{package} counts {name}, which its plain and race builds on linux/arm64 "
                                    f"declare in {found}: declare it once, in a file the plain build compiles, so "
                                    "its counted part runs every declaration the native legs leave out")


if __name__ == "__main__":
    main()
    for problem in problems:
        print(problem)
    sys.exit(1 if problems else 0)
