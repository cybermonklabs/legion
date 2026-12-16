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
5. The native legs skip exactly the counted tests of the packages they run. A counted part is a Go
   test target whose data holds a go_cover_test_binary (bazel/go/cover_test_binary.bzl): it runs
   the counted test binary a build action made, and in a GitHub Actions job a plain go test of one
   of its tests fails (countedtest.Declared). Each workflow step that runs a job's legs through
   .github/scripts/go_legs.py names, in its `run:`'s `skip_counted='A|B'`, each test a counted part
   of a package the job's legs run runs by its `-test.run`, and no other name, and its go test's
   skip, with skip_counted put in and every other variable left empty, takes each of them. A name
   the BUILD file's part drops and skip_counted keeps would run nowhere, and one the part adds and
   skip_counted lacks would fail the native leg; a counted part with no `-test.run` names nothing
   to hold, so it fails too.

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

Usage: go_name_lists.py   (run from the repository's root, whose .github/go-legs.yaml and
.github/workflows rule 5 reads)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

import json
import re
import sys
from pathlib import Path
from typing import NamedTuple

import yaml

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
import go_legs  # noqa: E402
from bazel_patterns import flag_value  # noqa: E402
from go_build_tags import compiled_files  # noqa: E402
import shell_commands  # noqa: E402

# The build whose test files the rules read: linux/amd64, ubuntu-24.04's (the Go jobs on
# ubuntu-24.04-arm compile linux/arm64).
GOOS, GOARCH = "linux", "amd64"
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

COUNTED_BINARY = "go_cover_test_binary"
WORKFLOWS = Path(".github/workflows")
# A skip rule 5 can read: an anchored alternation of whole test names (bazel/go/defs.bzl's anchored),
# each name free of regex metacharacters (go_legs.TEST_NAME), so a name it takes is one it lists.
ANCHORED = re.compile(r"\^\((.+)\)\$")
# The words that open and close a compound command, around which an assignment is conditional.
OPENS, CLOSES = {"if", "case", "for", "while", "until", "select", "{"}, {"fi", "esac", "done", "}"}


class NativeStep(NamedTuple):
    """A workflow step that runs legs of a job through go_legs.py: its workflow, the module and job
    go_legs.py reads, the names of its skip_counted and the names its go test's skip takes, or why
    rule 5 cannot read them."""

    workflow: str
    module: str
    job: str
    counted: tuple
    skipped: tuple
    unread: str | None


def raw_commands(run: str) -> list:
    """Each simple command of a `run:` as (its words with their quotes kept, the unquoted `|`, `;`,
    `&` or newline that ends it, how many compound commands it sits in). A quote runs across
    newlines, a `#` at a word's start comments out the rest of its line, and a backslash-newline
    outside single quotes joins two lines; a `${{ }}` expression is the word EXPR, as
    shell_commands.commands_of reads it."""
    text, commands, words, word, quote, depth = shell_commands.EXPRESSION.sub("EXPR", run), [], [], "", None, 0
    i = 0
    while i < len(text):
        char = text[i]
        if quote:
            word += char
            if char == "\\" and quote == '"':
                word += text[i + 1:i + 2]
                i += 1
            elif char == quote:
                quote = None
        elif char == "\\":
            if text[i + 1:i + 2] != "\n":
                word += text[i:i + 2]
            i += 1
        elif char in "'\"":
            quote, word = char, word + char
        elif char == "#" and not word:
            i = text.find("\n", i) - 1 if "\n" in text[i:] else len(text)
        elif char in " \t" or char in "|;&\n":
            if word:
                words.append(word)
            word = ""
            if char not in " \t" and words:
                if words[0] in CLOSES:
                    depth -= 1
                commands.append((words, char, depth))
                if words[0] in OPENS:
                    depth += 1
                words = []
        else:
            word += char
        i += 1
    if word:
        words.append(word)
    if words:
        commands.append((words, "\n", depth))
    return commands


def shell_word(raw: str, variables: dict) -> str:
    """The value bash gives the raw word `raw`: single-quoted text as it stands, and double-quoted
    text with each ${NAME} or $NAME put in (variables[NAME], "" for an unset one). It refuses what it
    does not model, so a word it reads is one bash reads the same: an unquoted `$` or backslash, a
    backslash, `$(` or backtick inside double quotes, and an unclosed quote."""
    value, i = "", 0
    while i < len(raw):
        char = raw[i]
        if char == "'":
            end = raw.find("'", i + 1)
            if end < 0:
                raise ValueError(f"{raw!r} leaves a single quote open")
            value, i = value + raw[i + 1:end], end + 1
        elif char == '"':
            end = raw.find('"', i + 1)
            if end < 0:
                raise ValueError(f"{raw!r} leaves a double quote open")
            inner = raw[i + 1:end]
            if "\\" in inner or "`" in inner or "$(" in inner:
                raise ValueError(f"{raw!r} holds a backslash, a backtick or a $( inside double quotes")
            value += re.sub(r"\$(?:\{(\w+)\}|(\w+))", lambda m: variables.get(m.group(1) or m.group(2), ""), inner)
            i = end + 1
        elif char in "$\\`":
            raise ValueError(f"{raw!r} holds an unquoted {char}")
        else:
            value, i = value + char, i + 1
    return value


def native_step(path: Path, commands: list, at: int) -> NativeStep:
    """The NativeStep of the go_legs.py command commands[at] of a step's `run:` (raw_commands). A
    step that sets no skip_counted skips no counted test."""
    words, end, _ = commands[at]
    script = next(i for i, word in enumerate(words) if word.endswith("/go_legs.py"))
    module, job = (words[script + 1:script + 3] + ["", ""])[:2]

    def unread(why: str) -> NativeStep:
        return NativeStep(path.as_posix(), module, job, (), (), why)

    assigned = [words[0] for words, _, depth in commands
                if len(words) == 1 and words[0].startswith("skip_counted=") and depth == 0]
    if not assigned:
        return NativeStep(path.as_posix(), module, job, (), (), None)
    if len(assigned) > 1:
        return unread(f"sets skip_counted {len(assigned)} times outside a compound command")
    if end != "|" or at + 1 == len(commands):
        return unread("pipes go_legs.py's packages to no command")
    go_test = commands[at + 1][0]
    flags = [i for i, word in enumerate(go_test) if word in ("-skip", "--skip") or word.startswith(("-skip=", "--skip="))]
    if len(flags) != 1:
        return unread(f"gives its go test {len(flags)} skip flags, not one")
    flag = go_test[flags[0]]
    raw = flag.partition("=")[2] if "=" in flag else (go_test[flags[0] + 1] if flags[0] + 1 < len(go_test) else "")
    try:
        counted = shell_word(assigned[0].removeprefix("skip_counted="), {})
        skip = shell_word(raw, {"skip_counted": counted})
    except ValueError as error:
        return unread(f"has a word this rule cannot read as bash does: {error}")
    anchored = ANCHORED.fullmatch(skip)
    names, skipped = counted.split("|"), anchored.group(1).split("|") if anchored else []
    if not all(go_legs.TEST_NAME.fullmatch(name) for name in names):
        return unread(f"sets skip_counted to {counted!r}, which is not test names joined by |")
    if not skipped or not all(go_legs.TEST_NAME.fullmatch(name) for name in skipped):
        return unread(f"gives its go test the skip {skip!r}, which is not ^( test names joined by | )$")
    return NativeStep(path.as_posix(), module, job, tuple(names), tuple(skipped), None)


def native_steps() -> list:
    """Each NativeStep of the workflows, once (a YAML alias repeats a job's steps)."""
    found = set()
    for path in sorted(WORKFLOWS.glob("*.y*ml")):
        for job in (yaml.safe_load(path.read_text()) or {}).get("jobs", {}).values():
            for step in (job or {}).get("steps") or []:
                run = step.get("run") if isinstance(step, dict) else None
                if not isinstance(run, str) or "go_legs.py" not in run:
                    continue
                commands = raw_commands(run)
                found |= {native_step(path, commands, at) for at, (words, _, _) in enumerate(commands)
                          if any(word.endswith("/go_legs.py") for word in words)}
    return sorted(found, key=lambda step: (step.workflow, step.module, step.job, step.unread or ""))


def native_jobs(package: str) -> set:
    """The jobs of .github/go-legs.yaml whose legs run `package`: those that place it, or, where none
    does and it is not elsewhere, its module's unlisted job; none for a module the file lacks."""
    module = module_of(Path(package))
    try:
        entry = go_legs.module_entry(module.as_posix(), Path(go_legs.LEGS))
    except LookupError:
        return set()
    relative = Path(package).relative_to(module).as_posix()
    placed = {place.job for place in go_legs.places(entry)[0] if place.package == relative}
    return placed - {go_legs.ELSEWHERE} if placed else {entry.get(go_legs.UNLISTED)} - {None}


def bazel_query(text: str, output: str = "label") -> list:
    try:
        return bazel_patterns.query(text, output=output)
    except bazel_patterns.QueryFailed as error:
        raise SystemExit(f"go_name_lists.py: {error}") from None


class GoTest(NamedTuple):
    """A Go test target as CI runs it: its package, the arguments its go test binary gets, whether
    it is a race build, the tag of a tagged wrapper, which runs only that tag's tests, and the data
    of its go_test (a wrapper's inner's), where a counted part holds its counted test binary."""

    package: str
    args: list
    race: bool
    tag: str | None
    data: frozenset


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
                          frozenset(strings(attributes, "data")))
            (inners if "ci-inner" in strings(attributes, "tags") else tests)[label] = test
        elif rule.get("ruleClass") in ("service_test", "timed_service_test"):
            kind = rule["ruleClass"]
            for attr in ("test", "service"):
                value = attributes.get(attr, {}).get("stringValue")
                if value:
                    internal.add(absolute(value, package))
            services.append((label, package, kind, strings(attributes, "args"), strings(attributes, "data")))
        else:
            wrappers.append((label, package, strings(attributes, "args"), strings(attributes, "data"),
                             env_of(attributes).get("LEGION_WRAPPED_TEST", "")))
    for label, package, args, data, wrapped in wrappers:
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
            tests[label] = GoTest(inner.package, args, inner.race, None, inner.data)
            continue
        at = named[0]
        inner = inners[absolute(LABEL_VARIABLE.fullmatch(args[at]).group(1), package)]
        before, passed = args[:at], args[at + 1:]
        tag = None
        if "--tagged" in before and before.index("--tagged") + 2 < len(before):
            tag = before[before.index("--tagged") + 2]
        if "--test" in before and before.index("--test") + 1 < len(before):
            passed = ["-test.run", f"^{before[before.index('--test') + 1]}$"] + passed
        tests[label] = GoTest(inner.package, passed, inner.race, tag, inner.data)
    for label, package, kind, args, data in services:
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
        tests[label] = GoTest(inner.package, args, inner.race, tag, inner.data)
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
    counted_names: dict = {}
    for label, test in sorted(rules.items()):
        held = sorted(test.data & binaries)
        if not held:
            continue
        if label not in names_of:
            problems.append(f"{label}: its data holds the counted test binary {', '.join(held)}, and its args give no "
                            "-test.run, so which tests the native legs must skip cannot be read: name them in its "
                            "-test.run")
            continue
        counted_names.setdefault(test.package, {}).update(dict.fromkeys(names_of[label], label))
    runs: dict = {}
    for package, names in sorted(counted_names.items()):
        for job in native_jobs(package):
            runs.setdefault((module_of(Path(package)).as_posix(), job), {}).update(names)
    steps = native_steps()
    if not counted_names:
        problems.append(f"no Go test target of //packages/... or //tools/... holds a {COUNTED_BINARY} in its data, so "
                        "the rule of the native legs' counted skips reads no counted part")
    if not steps:
        problems.append(f"no step of {WORKFLOWS} runs go_legs.py, so the rule of the native legs' counted skips reads "
                        "no native leg")
    for step in steps:
        names = runs.get((step.module, step.job), {})
        where = f"{step.workflow}: the go_legs.py step of job {step.job}"
        if step.unread:
            problems.append(f"{where} {step.unread}, so which tests it skips cannot be read: write skip_counted='A|B' "
                            "once, and put ${skip_counted} in its go test's one skip, ^(...)$ of test names")
            continue
        listed = set(step.counted)
        for name in sorted(set(names) - listed):
            problems.append(f"{where} runs the package of {names[name]}, a counted part that runs {name}, and its "
                            "skip_counted does not name it: a plain go test of it in a GitHub Actions job fails "
                            "(countedtest.Declared), so add it to skip_counted")
        for name in sorted(listed - set(names)):
            problems.append(f"{where} names {name} in its skip_counted, which no counted part of a package its legs "
                            "run runs by its -test.run, so the leg skips it and no target may run it: take it out of "
                            "skip_counted, or name it in its package's counted part")
        for name in sorted(listed - set(step.skipped)):
            problems.append(f"{where}: its go test's skip does not take {name}, which its skip_counted names: put "
                            "${skip_counted} in the skip's alternation")


if __name__ == "__main__":
    main()
    for problem in problems:
        print(problem)
    sys.exit(1 if problems else 0)
