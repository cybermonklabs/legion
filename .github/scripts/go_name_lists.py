#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current.

The Go test targets split a package's tests between them by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the claim model,
the source guards, the pg_stat_statements rows). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no target or in
two, and stay green. This program holds the targets' lists, read from Bazel, to these rules:

1. Each name of a part's `-test.run` is a test its package declares: a top-level Test, Fuzz or
   Example (TestMain apart) of a _test.go file that a linux/amd64 build compiles under some tag
   set of the listed packages' test files (go_build_tags.compiled_files), so a tagged part's names
   (the e2e rows) count. An alternative written as a pattern (`TestTable.*`) must match one. So is
   each name a package's test_groups.bzl lists (TEST_GROUPS): its last group, which the package's
   own `<dir>_test` runs by skipping the others, is in no target's `-test.run` or `-test.skip`, so
   the args alone never show a name of it that no test declares. A `-test.run` of `^$` names no
   test: it is a benchmark part's (docs_bench_test), which runs its package's benchmarks once and
   no test, and it must give a `-test.bench`, since without one the target runs nothing. Each
   alternative of a target's `-test.bench`, up to its first `/` (top_levels), must match a
   Benchmark its package declares, as one of a `-test.run` must match a test (`.` matches each): go
   test runs no benchmark for a name that matches none, and passes.
2. Each test agentmodels_omp_test.go declares is a name of the plugin-pack part: that whole file
   is the plugin-pack part's.
3. A test only a plain run covers (race_impossible_tests_of: every test of a `//go:build !race`
   file, and every test whose own body reads raceEnabled) of a package a race target runs (a
   go_test with race = "on") is run by a plain target: one of the package with race not on that
   runs the package's tests with no -test.run (its `<dir>_test`, or a part that runs it whole),
   or a part of the package whose names match it. A tagged wrapper runs only its tag's tests, so
   it covers none of these.
4. Each name of a target's `-test.skip` is a test its package declares, and each test it takes is
   run by another Go test target of the package by its `-test.run` and not excluded by its
   `-test.skip`, or by a model's Go test at the CI depth. Each model Go test's `run` must name
   declared tests too. A name renamed or dropped from both routes would run nowhere.
5. A test a part names by its `-test.run` runs in no other Go test target of the package in the
   same build (run_of: the race setting, the gotags, gc_goopts and x_defs, and the run's
   -test.count, -test.cpu and -test.fuzz): no other part of that build names it, and a target of
   that build that runs the package with no -test.run and hands tests to its parts by a
   `-test.skip` takes it in that skip, every part's names, not only those it hands over by name.
   Rule 4 holds the skip to the parts' lists from the other side, so a list dropped from the skip,
   or a name two lists take, runs once, not twice. A part of another build runs a test again on
   purpose (pmdoc's tables without inlining, the stamped merge-order tests, a two-build scenario
   under its tag), and the race build compiles no test of a `//go:build !race` file.
   What rule 5 does not check: a target with no -test.skip runs every test of its package, its
   parts' too, so a skip deleted whole goes unseen; two targets that both run the package with no
   -test.run are not compared; a tagged wrapper (--tagged) is no part; and a build is read from the
   target's attributes and every _test.go file of its directory, not its srcs, env, services or
   data.
6. Each public `telemetry_containers_*_test` part reserves `resources:memory:1500` or more:
   a part whose store runs two ClickHouse replicas reserves more.
   When the package is present, the graph must contain at least one such public test, so an empty
   enumeration cannot pass.

The targets are every go_test, sh_test, service_test and timed_service_test of //packages/... and
//tools/... (go_test_rules), read from the one answer every graph check reads
(bazel_patterns.RuleGraph.load): under graph-checks.sh, whose --rules FILE names the file the
checks share, it reads the answer the inventory already asked for, and asks Bazel only where no
earlier check wrote one. Run by itself, it asks Bazel. A go_test tagged ci-inner is the
inner test of a wrapper (bazel/go/defs.bzl, and packages/envoy/scripts/defs.bzl's two-build
scenarios), which only the wrapper's public test runs, so it is no target here: the public test
(a tools, tagged or deadline sh_test, or a service owner's service_test or timed_service_test) is,
by its own label, read as its inner (the inner's package, race and build) with the arguments it
passes the inner (its effective -test.run and -test.skip). A shell service test holds no inner Go
test, so it is no target here either. Nor is a model's leg: a step whose command, in the checkout
(bazel/sh:checkout.sh, named in its args or LEGION_WRAPPED_TEST), is `bash
tests/models/matrix-leg.sh run <models> <leg id> [ci|deep]`, whose model is the leg's id up to
its first / (models_leg), and which names the inner it holds in neither
(formal_model_dispatch_fence): the models command runs the inner's package itself, as the
executable its env's MODELS_GO_TEST_BINARY declares or with go test, so the step passes the inner
no arguments of its own to read. A MODELS_GO_TEST_BINARY that is no JSON object fails once. A step
that declares one holds that executable as its one inner, beside its faults' executables where
the step is a model's leg, and the converter, for a CI Go test of its package in the model
manifest (tests/models/manifest.json, check_model_inner); one that runs go test needs its model's
manifest entry to list that package under go_tests, or the inner runs nowhere and the check
fails. Where a leg's declaration has a `faults` object, even an empty one, it names the leg's
model and a go test of that model as the models command matches them (the model and the module
as written, the package cleaned), since the command ignores any other declaration, and it maps
each Go fault of the declared package, and nothing else, to the executable that fault runs
(fault_binaries): a go_test the leg's data holds, built from one go_patched_library of the
fault's own patch and no other, which no other fault and not the declared go test runs; and each
such go_test the leg's data holds is one a fault maps. Any other step that holds an inner and
names it nowhere fails.

Two holes need no rule here, since the targets cannot make them: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's), and a by-name file (a _test.go file whose tests a plain part's -test.run names, such as
the claim model's or the pg_stat_statements rows') that lost its `//go:build !race` (its tests
would then run twice, in the race target and in their part, not nowhere).

Usage: go_name_lists.py   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
"""

from functools import cache
import itertools
import json
import os
import re
import sys
from pathlib import Path
from typing import NamedTuple

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
from bazel_patterns import flag_value  # noqa: E402
from go_build_tags import compiled, compiled_files  # noqa: E402

# The build whose test files the rules read: linux/amd64, ubuntu-24.04's (test-x86_64's runner;
# the test-arm64 legs, on ubuntu-24.04-arm, compile linux/arm64).
GOOS, GOARCH = "linux", "amd64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
TELEMETRY_PACKAGE = "packages/envoy/internal/dispatch/telemetry"
TELEMETRY_MEMORY_MB = 1500
TELEMETRY_MEMORY_TAG = f"resources:memory:{TELEMETRY_MEMORY_MB}"
RESERVATION_TAG = "resources:memory:"
# A label a test's args name by a make variable, as $(rootpath <label>) and its kin write it.
LABEL_VARIABLE = re.compile(r"\$\((?:rootpaths?|locations?|execpaths?|rlocationpaths?) ([^)\s]+)\)")
# A model's leg runs its held Go test through the manifest, not as its wrapped executable.
CHECKOUT_RUNNER = "//bazel/sh:checkout.sh"
MODELS_LEG = "tests/models/matrix-leg.sh"
MANIFEST = Path("tests/models/manifest.json")
# tools/models/internal/runner/go.go's declaration of the executables a model's leg runs.
DECLARED_GO_TEST = "MODELS_GO_TEST_BINARY"
# The kind of bazel/go_patch.bzl's rule that builds a fault's copy of a Go library with the fault's
# patch applied.
PATCHED_LIBRARY = "go_patched_library"

# A test of a Go file: `go help test`'s Test, Fuzz and Example functions, a name that goes on with
# no lower-case letter, in column 0 of gofmt'd code.
GO_TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)(?:[^\Wa-z]\w*)?)\(", re.M)
# A benchmark of a Go file, named as GO_TEST_FUNC's tests are.
GO_BENCHMARK_FUNC = re.compile(r"^func (Benchmark(?:[^\Wa-z]\w*)?)\(", re.M)
GO_BUILD_LINE = re.compile(r"^//go:build +(.+?) *$", re.M)
GO_TOP_FUNC = re.compile(r"^func\b", re.M)
GO_BRACE = re.compile(r"[{}]")
RACE_ENABLED = re.compile(r"\braceEnabled\b")
RACE_ENABLED_DECLARATION = re.compile(r"^const +raceEnabled\b|^\t*raceEnabled +=", re.M)
# What go_code_only blanks, each from its opening character, read left to right: a line comment to
# its newline; a block comment to its first `*/`; a string or rune literal to its closing quote,
# where a backslash in a "..." or '...' literal escapes the character after it (a lone backslash at
# the end of the text escapes nothing); and an unclosed one of each to the end of the text.
GO_NOT_CODE = re.compile(r"""//[^\n]*|/\*.*?(?:\*/|\Z)|"(?:[^"\\]|\\.?)*(?:"|\Z)|'(?:[^'\\]|\\.?)*(?:'|\Z)|`[^`]*(?:`|\Z)""",
                         re.S)
NOT_NEWLINE = re.compile(r"[^\n]")

problems: list[str] = []


def go_code_only(text: str) -> str:
    """`text` with every comment, string and rune literal (GO_NOT_CODE) blanked out and its
    newlines kept, in one substitution in the regular expression engine: over the 231 M characters
    of every .go file git tracks, a Python loop over each character took 35 s, this 7 s."""
    return GO_NOT_CODE.sub(lambda found: NOT_NEWLINE.sub(" ", found.group()), text)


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


@cache
def file_test_names(path: Path) -> tuple[frozenset[str], frozenset[str]]:
    """Parse each compiled source once for the declared and build-specific name checks."""
    code = go_code_only(path.read_text(errors="replace"))
    return frozenset(name for _, name in tests_of(code)), frozenset(GO_BENCHMARK_FUNC.findall(code))


def declared_by_package(packages: set) -> tuple:
    """({package: frozenset of declared test names}, {package: frozenset of declared benchmark
    names}) for each package of `packages` (rules 1 and 4).

    `packages` are the packages that hold a name list (a target's -test.run, -test.skip or
    -test.bench, or a test_groups.bzl). Their test files are listed with `go list` under the tag
    sets those files need (go_build_tags.compiled_files), with CGO_ENABLED=1.
    """
    by_module: dict = {}
    for package in sorted(packages):
        directory = Path(package)
        if directory.is_dir():
            by_module.setdefault(module_of(directory), []).append(directory)
    built: set = set()
    for module, dirs in by_module.items():
        built |= compiled_files(module, GOOS, GOARCH, dirs, CGO_ENABLED="1")
    declared, benchmarks = {}, {}
    for package in sorted(packages):
        names, benches = set(), set()
        for path in sorted(Path(package).glob("*_test.go")):
            if str(path.resolve()) in built:
                tests, benchmarks_in_file = file_test_names(path)
                names.update(tests)
                benches.update(benchmarks_in_file)
        declared[package] = frozenset(names)
        benchmarks[package] = frozenset(benches)
    return declared, benchmarks


def built_tests(builds: set) -> dict:
    """{(package, gotags, race): frozenset of test names} for each build of `builds` (rule 5): the
    tests of the package's _test.go files that `go list` lists under the build's gotags, and under
    the race tag too for a race build, as the race build sets it, with CGO_ENABLED=1. A test of a
    `//go:build !race` file is no test of a race build, a test of a file of another tag is none of
    an untagged build, and a test that a race file and a !race file both declare is one of each."""
    listing = {build: (module_of(Path(build[0])), tuple(sorted({*build[1], *(("race",) if build[2] else ())})))
               for build in builds if Path(build[0]).is_dir()}
    dirs: dict = {}
    for (package, _, _), key in listing.items():
        dirs.setdefault(key, set()).add(Path(package))
    listed = {key: compiled(key[0], GOOS, GOARCH, list(key[1]), sorted(held), CGO_ENABLED="1")
              for key, held in dirs.items()}
    tests = {}
    for build in builds:
        names = set()
        for path in sorted(Path(build[0]).glob("*_test.go")) if build in listing else ():
            resolved = str(path.resolve())
            if resolved in listed[listing[build]]:
                names.update(file_test_names(path)[0])
        tests[build] = frozenset(names)
    return tests


# The files that split a package's tests into groups by name (bazel/go/defs.bzl's go_test_part), and a
# test's name as one of their lists writes it, a quoted string alone on its line.
TEST_GROUPS = "**/test_groups.bzl"
GROUP_NAME = re.compile(r'^\s*"((?:Test|Fuzz|Example)\w*)",\s*$')


# The Go test targets CI runs: a rule of //packages/... or //tools/... whose class kind() reads as
# GO_TEST_KIND, less the test executables of a rig_binaries collector of //packages/..., which the
# skill-scenario rig runs with its own -test.run selection (ci-targets/targets.py), and less the
# service test and runner such an executable runs under it when it is a service test.
GO_TEST_KIND = re.compile(r"(?:(go|sh|service|timed_service)_test|go_test_binary|sh_binary|service_test_binary) rule")
GO_TEST_ROOTS = ("//packages/", "//packages:", "//tools/", "//tools:")


def go_test_rules(graph) -> dict:
    """{label: rule as the query prints it} for each Go test target (GO_TEST_KIND) of `graph`, the
    graph the other graph checks read (bazel_patterns.RuleGraph.load), not a query of its own:
    kind("(go|sh|service|timed_service)_test rule", //packages/... + //tools/...) except
    labels(binaries, kind("^rig_binaries rule$", //packages/...)), and except the service and test
    of each service test that leaves out, and of theirs."""
    rig = {label for name, rule in graph.rules.items()
           if rule.kind == "rig_binaries" and name.startswith(("//packages/", "//packages:"))
           for label in graph.values(name, "binaries")}
    # A held service test's runner holds its inner and names it in no argument, so read alone it is
    # a wrapper that hides what it passes the inner. rig_binaries refuses a service test, and only
    # its guard's fixtures (packages/daemon/rig_binaries_test.bzl) hold one.
    walk = list(rig)
    while walk:
        label = walk.pop()
        if label in graph.rules and graph.rules[label].kind in ("service_test", "timed_service_test", "service_test_binary"):
            package = label[2:].partition(":")[0]
            for attr in ("service", "test"):
                for value in graph.values(label, attr):
                    if (part := absolute(value, package)) not in rig:
                        rig.add(part)
                        walk.append(part)
    return {name: {"name": name, "ruleClass": rule.kind, "attribute": list(rule.attrs.values())}
            for name, rule in graph.rules.items()
            if name.startswith(GO_TEST_ROOTS) and GO_TEST_KIND.search(f"{rule.kind} rule") and name not in rig}


class GoTest(NamedTuple):
    """A Go test target as CI runs it: its package, the arguments its go test binary gets, whether
    it is a race build, the wrapper's build tag, the binary's build options (build_of), and its
    Bazel source labels. A tagged wrapper runs only the tests its tag adds."""

    package: str
    args: list
    race: bool
    tag: str | None
    build: tuple
    sources: tuple = ()


def absolute(label: str, package: str) -> str:
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
    if label.startswith("@"):
        return label
    if label.startswith("//"):
        path, colon, name = label[2:].partition(":")
        return f"//{path}:{name if colon else path.rsplit('/', 1)[-1]}"
    return f"//{package}:{label.removeprefix(':')}"


def label_of(word: str, package: str):
    """The label a whole argument names by a make variable, as //p:name; None for any other word."""
    variable = LABEL_VARIABLE.fullmatch(word)
    return absolute(variable.group(1), package) if variable else None


def models_leg(args: list, package: str, env: dict):
    """The model a step runs as a model's leg: its command in the checkout, the words after the
    launcher's first --, is `bash tests/models/matrix-leg.sh run <models> <leg id> [ci|deep]`, and
    the model's id is the leg's id up to its first /, as matrix-leg.sh reads them. None for any
    other wrapper, such as one whose command passes bash an option, runs another program first or
    gives matrix-leg.sh another word, which runs no model.
    The checkout runner may be named in args or wrapped (LEGION_WRAPPED_TEST); step_test
    shell-quotes each command word ('tests/models/matrix-leg.sh')."""
    words = [word.strip("'") for word in args]
    command = words[words.index("--") + 1:] if "--" in words else []
    if (command[:3] != ["bash", MODELS_LEG, "run"] or len(command) < 5
            or command[5:] not in ([], ["ci"], ["deep"])
            or (label_of(env.get("LEGION_WRAPPED_TEST", ""), package) != CHECKOUT_RUNNER
                and CHECKOUT_RUNNER not in (label_of(word, package) for word in args))):
        return None
    return command[4].partition("/")[0]


def manifest_entries(model: str) -> list:
    """The entries of the model manifest (MANIFEST) whose id is `model`."""
    return [entry for entry in json.loads(MANIFEST.read_text()).get("models", []) if entry.get("id") == model]


def unlisted_inners(model: str, entries: list, held: list) -> list:
    """The problems of the inners a model's leg holds: each must be a go_tests package of the model's
    manifest entries, which the models command runs, or it runs nowhere."""
    listed = {os.path.normpath(os.path.join(test["module"], test["package"]))
              for entry in entries for test in entry.get("go_tests", [])}
    return [f"its models leg runs {model}, whose manifest entry lists no go_tests package {inner[2:].partition(':')[0]}, "
            "so the inner test it holds runs nowhere" for inner in held if inner[2:].partition(":")[0] not in listed]


def patched_libraries(graph, label: str) -> list:
    return [item for item in graph.dependencies.get(label, ())
            if item in graph.rules and graph.rules[item].kind == PATCHED_LIBRARY]


def patched_go_test(graph, label: str) -> bool:
    """Whether label is a go_test whose direct inputs hold a go_patched_library: a fault's replay."""
    return label in graph.rules and graph.rules[label].kind == "go_test" and bool(patched_libraries(graph, label))


def declaration_of(raw: str):
    """The MODELS_GO_TEST_BINARY declaration `raw` decodes to, or None where it is no JSON object."""
    try:
        declared = json.loads(raw)
    except ValueError:
        return None
    return declared if isinstance(declared, dict) else None


def fault_inners(declared: dict, held: list, graph) -> set:
    """The inners of `held` that check_model_inner leaves out of a model's leg (models_leg) whose
    MODELS_GO_TEST_BINARY declaration holds a `faults` object: each fault's replay
    (patched_go_test), which fault_binaries checks, whether or not a fault maps it."""
    if "faults" not in declared:
        return set()
    return {item for item in held if patched_go_test(graph, item)}


def fault_binaries(model: str, entries: list, package: str, data: list, declared: dict, graph) -> list:
    """The problems of the executables a model's leg gives the faults of the model's manifest
    entries. The leg's MODELS_GO_TEST_BINARY declares the go test the models command runs in place
    of go test of its package, and its `faults` object maps a Go fault of that package (one whose
    property a go test of the package checks) to the executable the fault runs in place of go test
    of its patched tree. The models command uses the declaration only where it names the leg's
    model and a go test of that model whose module is the declared one as written and whose package
    is the declared one once both are cleaned (tools/models/internal/runner/go.go's declaredGoTest),
    so a declaration with such an object that names no such go test runs none of its executables. A
    leg with such an object, even an empty one, maps each Go fault of the package, and nothing else,
    or the fault left out builds its patched tree within the leg's deadline. Each executable must be
    named by one make variable, a go_test the leg's data holds, whose direct inputs hold one
    go_patched_library that applies the fault's own patch and no other.
    A fault that ran the declared go test's executable would test no change, and one that ran
    another fault's would be caught by that fault's change, not its own. A fault's replay the leg's
    data holds that no fault maps runs nowhere."""
    faults = declared.get("faults", {})
    if not isinstance(faults, dict) or not all(isinstance(value, str) for value in faults.values()):
        return [f"its {DECLARED_GO_TEST} is no JSON object whose faults map each fault's name to a string, so what "
                "the faults run cannot be read: set it to json.encode of the declaration with faults = "
                "{fault: \"$(rlocationpath ...)\"}"]
    if "faults" not in declared:
        return []
    declared_model, module, go_package = (str(declared.get(key, "")) for key in ("model", "module", "package"))
    tests = {test["name"] for entry in entries for test in entry.get("go_tests", [])
             if declared_model == model and test["module"] == module
             and os.path.normpath(test["package"]) == os.path.normpath(go_package)}
    if not tests:
        return [f'its {DECLARED_GO_TEST} declares the model "{declared_model}", the module "{module}" and the package '
                f'"{go_package}", which name no go test of {model} as the models command matches them (the model '
                "and the module as written, the package cleaned), so the models command ignores the declaration "
                f"and runs none of the executables it declares: name {model} and the module and package of one of "
                f"its go tests as {MANIFEST} writes them"]
    declared_package = os.path.normpath(os.path.join(module, go_package))
    checked = {prop["name"] for entry in entries for prop in entry.get("properties", [])
               if prop.get("go_test") in tests}
    go_faults = {fault["name"]: fault for entry in entries for fault in entry.get("faults", [])
                 if fault.get("violates") in checked}
    binary = declared.get("binary")
    unpatched = label_of(binary, package) if isinstance(binary, str) else None
    found = [f"its {DECLARED_GO_TEST} maps {name}, which is no fault of {model} on a property a go test of "
             f"{declared_package} checks, so the models command refuses it: map only the manifest's Go faults of "
             "that package" for name in sorted(faults) if name not in go_faults]
    mapped = {}
    for name, fault in go_faults.items():
        patch = os.path.normpath(fault["patch"])
        build = f"map it to the $(rlocationpath ...) of a go_test built from {patch}"
        if name not in faults:
            found.append(f"its {DECLARED_GO_TEST} maps faults of {model} but not its Go fault {name}, so the fault "
                         f"builds its patched tree with go test within the leg's deadline: {build}")
            continue
        maps = f"its {DECLARED_GO_TEST} maps the {model} fault {name} to"
        target = label_of(faults[name], package)
        if target is None:
            found.append(f'{maps} "{faults[name]}", which is not one $(rlocationpath ...), so what the fault runs '
                         f"cannot be read: {build}")
            continue
        if target not in data:
            found.append(f"{maps} {target}, which its data does not hold, so Bazel does not build it for the leg: "
                         f"hold {target} in its data")
            continue
        if target == unpatched:
            found.append(f"{maps} {target}, the unpatched executable its binary declares, so the fault runs no "
                         f"patched code: {build}")
            continue
        mapped.setdefault(target, []).append(name)
        if target not in graph.rules or graph.rules[target].kind != "go_test":
            found.append(f"{maps} {target}, which is no go_test, so it runs no patched replay: {build}")
            continue
        libraries = patched_libraries(graph, target)
        if len(libraries) != 1:
            found.append(f"{maps} {target}, whose direct inputs hold {len(libraries) or 'no'} {PATCHED_LIBRARY} "
                         f"rules, not one, so it does not build the fault's own patched code: build it from one "
                         f"{PATCHED_LIBRARY} of {patch}")
            continue
        patches = sorted(path for item in graph.dependencies.get(libraries[0], ())
                         if (path := bazel_patterns.path_of(item)) and path.endswith(".patch"))
        if patches != [patch]:
            found.append(f"{maps} {target}, whose {PATCHED_LIBRARY} {libraries[0]} applies "
                         f"{', '.join(patches) or 'no patch'}, not {patch} alone, so the fault does not run its own "
                         f"patched code: patch {libraries[0]} with {patch} alone")
    for target, names in mapped.items():
        if len(names) > 1:
            found.append(f"its {DECLARED_GO_TEST} maps the {model} faults {' and '.join(names)} to the one target "
                         f"{target}, so at most one of them runs its own patched code: give each fault the go_test "
                         "built from its own patch")
    for target in sorted(set(data) - set(mapped)):
        if patched_go_test(graph, target):
            found.append(f"its data holds {target}, a go_test built from a {PATCHED_LIBRARY}, which its "
                         f"{DECLARED_GO_TEST} maps to no fault, so it runs nowhere: map its fault to it, or take it "
                         "out of the data")
    return found


def attributes_of(rule: dict) -> dict:
    return {a.get("name"): a for a in rule.get("attribute", [])}


def strings(attributes: dict, name: str) -> list:
    return attributes.get(name, {}).get("stringListValue", [])


def env_of(attributes: dict) -> dict:
    """A rule's env, a string dict, as streamed_jsonproto prints it."""
    return string_dict(attributes, "env")


def string_dict(attributes: dict, name: str) -> dict:
    return {entry.get("key"): entry.get("value", "") for entry in attributes.get(name, {}).get("stringDictValue", [])}


def build_of(attributes: dict) -> tuple:
    """What a go_test compiles its binary with beside its sources and race (rule 5): its gotags, as
    a set, since their order changes nothing, its gc_goopts and its x_defs. Two builds that differ in
    any of them are two programs, so a test may run in each: pmdoc's tables with inlining and
    without it, the merge-order shape tests stamped and unstamped, a two-build scenario's inner
    under the scenario's tag."""
    return (tuple(sorted(set(strings(attributes, "gotags")))), tuple(strings(attributes, "gc_goopts")),
            tuple(sorted(string_dict(attributes, "x_defs").items())))


def check_model_inner(label, package, data, held, inners, declaration):
    """Precompiled model tests take their selection from the CI model manifest."""
    try:
        binary = LABEL_VARIABLE.fullmatch(declaration["binary"])
        converter = LABEL_VARIABLE.fullmatch(declaration["test2json"])
        model_package = (Path(declaration["module"]) / declaration["package"]).as_posix()
        model = declaration["model"]
        if (
            len(held) == 1 and binary and converter
            and absolute(binary.group(1), package) == held[0]
            and absolute(converter.group(1), package) in data
            and inners[held[0]].package == model_package
            and any(key == model and path == model_package and in_ci
                    for key, _, path, _, in_ci in model_go_tests())
        ):
            return
    except (KeyError, TypeError, ValueError):
        pass
    problems.append(f"{label}: MODELS_GO_TEST_BINARY does not name its held inner and converter "
                    "for a CI Go test in the model manifest")


def go_tests(saved=None, *, graph=None) -> dict:
    """Each Go test target CI runs, by its public label: label -> GoTest.

    A caller can supply an already evaluated, scoped graph instead of the full CI inventory.

    A go_test not tagged ci-inner is itself. An sh_test holds its inner in data and names it in
    its args or LEGION_WRAPPED_TEST, but for a model's leg, which names it in neither: its models
    command runs the inner's package itself, so it is no target here (models_leg). A
    service_test or timed_service_test holds the inner in data;
    its args are the Go arguments, or the tagged/checked wrapper's arguments. A timed service
    has the deadline and service executable before those arguments. Internal service and runner
    tests are not independent targets.
    """
    scoped = graph is not None
    if graph is None:
        try:
            graph = bazel_patterns.RuleGraph.load(saved)
        except bazel_patterns.QueryFailed as error:
            raise SystemExit(f"go_name_lists.py: {error}") from None
    tests, inners, wrappers, services = {}, {}, [], []
    internal, rules = set(), go_test_rules(graph)
    telemetry_parts = 0
    for label, rule in rules.items():
        package = label[2:].partition(":")[0]
        attributes = attributes_of(rule)
        # The shard guard lists the inner binary's tests without executing them.
        if "//bazel/go:shard-partition-check.sh" in strings(attributes, "srcs"):
            continue
        tags = strings(attributes, "tags")
        if (label.startswith(f"//{TELEMETRY_PACKAGE}:telemetry_containers_")
                and label.endswith("_test") and "ci-inner" not in tags):
            telemetry_parts += 1
            reserved = [int(tag[len(RESERVATION_TAG):]) for tag in tags
                        if tag.startswith(RESERVATION_TAG) and tag[len(RESERVATION_TAG):].isdigit()]
            if max(reserved, default=0) < TELEMETRY_MEMORY_MB:
                problems.append(f"{label}: its public target lacks {TELEMETRY_MEMORY_TAG} or more")
        if rule.get("ruleClass") in ("go_test", "go_test_binary"):
            test = GoTest(package, strings(attributes, "args"),
                          attributes.get("race", {}).get("stringValue") == "on", None, build_of(attributes),
                          tuple(strings(attributes, "srcs")))
            (inners if "ci-inner" in tags else tests)[label] = test
        elif rule.get("ruleClass") in ("service_test", "timed_service_test", "service_test_binary"):
            kind = rule["ruleClass"]
            for attr in ("test", "service"):
                value = attributes.get(attr, {}).get("stringValue")
                if value:
                    internal.add(absolute(value, package))
            services.append((label, package, kind, strings(attributes, "args"), strings(attributes, "data")))
        elif rule.get("ruleClass") == "sh_test":
            env = env_of(attributes)
            wrappers.append((label, package, strings(attributes, "args"), strings(attributes, "data"), env))
    for label, package, args, data, env in wrappers:
        if label in internal:
            continue
        held = [item for item in data if item in inners]
        if DECLARED_GO_TEST in env:
            declared = declaration_of(env[DECLARED_GO_TEST])
            if declared is None:
                problems.append(f"{label}: its {DECLARED_GO_TEST} is no JSON object, so what it declares cannot be "
                                "read: set it to json.encode of the declaration")
                continue
            model = models_leg(args, package, env)
            faulted = fault_inners(declared, held, graph) if model is not None else set()
            check_model_inner(label, package, data, [item for item in held if item not in faulted], inners, declared)
            if model is not None:
                problems.extend(f"{label}: {problem}"
                                for problem in fault_binaries(model, manifest_entries(model), package, data, declared,
                                                              graph))
            continue
        if not held:
            continue
        wrapped = env.get("LEGION_WRAPPED_TEST", "")
        named = [at for at, word in enumerate(args) if label_of(word, package) in held]
        in_env = label_of(wrapped, package) in held
        if not named and not in_env and (model := models_leg(args, package, env)) is not None:
            problems.extend(f"{label}: {problem}" for problem in unlisted_inners(model, manifest_entries(model), held))
            continue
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
            inner = inners[label_of(wrapped, package)]
            tests[label] = inner._replace(args=args)
            continue
        at = named[0]
        inner = inners[label_of(args[at], package)]
        before, passed = args[:at], args[at + 1:]
        tag = None
        if "--tagged" in before and before.index("--tagged") + 2 < len(before):
            tag = before[before.index("--tagged") + 2]
        if "--test" in before and before.index("--test") + 1 < len(before):
            passed = ["-test.run", f"^{before[before.index('--test') + 1]}$"] + passed
        tests[label] = inner._replace(args=passed, tag=tag)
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
        if (service.get("ruleClass") not in ("service_test", "service_test_binary")
                or runner.get("ruleClass") not in ("sh_test", "sh_binary")
                or held[0] not in strings(attributes_of(runner), "data")):
            problems.append(f"{label}: its service does not name a runner holding the inner Go test")
            continue
        inner = inners[held[0]]
        if kind == "timed_service_test":
            if len(args) < 2 or not args[0].isdigit() or not LABEL_VARIABLE.fullmatch(args[1]):
                problems.append(f"{label}: timed service arguments lack the deadline and service executable")
                continue
            args = args[2:]
        named = [at for at, word in enumerate(args) if label_of(word, package) == held[0]]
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
        tests[label] = inner._replace(args=args, tag=tag)
    if not scoped and Path(TELEMETRY_PACKAGE).is_dir() and not telemetry_parts:
        problems.append(f"//{TELEMETRY_PACKAGE}: no container parts were found in the test graph")
    return tests


def alternatives(pattern: str) -> list:
    """The alternatives of an anchored `^(A|B)$` (bazel/go/defs.bzl's anchored), else the pattern."""
    whole = re.fullmatch(r"\^\((.*)\)\$", pattern)
    return whole.group(1).split("|") if whole and "(" not in whole.group(1) else [pattern]


def matched(pattern: str, names: set) -> set:
    return {name for name in names if re.search(pattern, name)}


def select_go_names(names: set, run: str | None, skip: str | None) -> set:
    """Apply a Go target's run and skip patterns to the candidate top-level names."""
    selected = matched(run, names) if run else names
    return selected - matched(skip, selected) if skip else selected


# An alternative of an anchored list that is a name alone: it can match no test but the one of that
# name, so a set answers it, not a regular expression run over every test of the package.
PLAIN_NAME = re.compile(r"\w+")

# The -test.run of a part that runs no test, only its package's benchmarks (-test.bench).
NO_TESTS = "^$"


def top_levels(pattern: str) -> list:
    """The patterns go test matches a top-level benchmark's name against for a `-test.bench`, as
    testing's splitRegexp reads it: each alternative of a `|` outside brackets and parentheses, up
    to its first `/` outside them, since a sub-benchmark's name comes after a `/`
    (`BenchmarkKeystroke/enter`). `^(A|B)$` is one, whose `|` is inside parentheses."""
    tops, start, cut, brackets, parens, i = [], 0, None, 0, 0, 0
    while i < len(pattern):
        character = pattern[i]
        if character == "[":
            brackets += 1
        elif character == "]":
            brackets = max(brackets - 1, 0)
        elif character in "()" and brackets == 0:
            parens += 1 if character == "(" else -1
        elif character == "\\":
            i += 1
        elif character == "/" and brackets == parens == 0 and cut is None:
            cut = i
        elif character == "|" and brackets == parens == 0:
            tops.append(pattern[start:i if cut is None else cut])
            start, cut = i + 1, None
        i += 1
    tops.append(pattern[start:len(pattern) if cut is None else cut])
    return tops


def named(pattern: str, have: set) -> list:
    """(alternative, the tests of `have` it names) for each alternative of a `-test.run`,
    `-test.skip` or `-test.bench`: an anchored list names each test whole; another pattern
    (`^TestXidWindow`) is go test's own unanchored match. A name alone (PLAIN_NAME) is looked up in
    `have`: running its regular expression over every test of the package is slow."""
    listed = alternatives(pattern)
    if listed == [pattern]:
        return [(pattern, matched(pattern, have))]
    return [(alternative, {alternative} & have if PLAIN_NAME.fullmatch(alternative)
             else matched(f"^(?:{alternative})$", have)) for alternative in listed]


def run_of(test: GoTest) -> tuple:
    """What two targets of one package must share for a test both run to run twice (rule 5): the race
    build, the rest of the build (build_of), and the run's shape: its -test.count, where 1, go
    test's default, is none; its -test.cpu, where an empty one is go test's default; and its
    -test.fuzz, where an empty one fuzzes nothing. A test run ten times, on other GOMAXPROCS
    values, or fuzzed is another run of it."""
    count = flag_value(test.args, "-test.count")
    count = None if count is None or count.strip() == "1" else count.strip()
    return (test.race, test.build, count, (flag_value(test.args, "-test.cpu") or "").strip() or None,
            flag_value(test.args, "-test.fuzz") or None)


def model_go_tests() -> list:
    """The model manifest's Go test patterns and whether a CI property runs each one."""
    manifest = json.loads(Path("tests/models/manifest.json").read_text())
    tests = []
    for model in manifest["models"]:
        ci_tests = {prop["go_test"] for prop in model["properties"]
                    if prop.get("go_test") and (not prop.get("depths") or "ci" in prop["depths"])}
        for test in model.get("go_tests", []):
            package = (Path(test["module"]) / test["package"]).as_posix()
            tests.append((model["id"], test["name"], package, test["run"], test["name"] in ci_tests))
    return tests


def main():
    args = sys.argv[1:]
    if args and not (len(args) == 2 and args[0] == "--rules"):
        raise SystemExit("usage: go_name_lists.py [--rules FILE]")
    rules = go_tests(args[1] if args else None)
    group_files = sorted(Path("packages").glob(TEST_GROUPS))
    model_tests = model_go_tests()
    needed = {test[2] for test in model_tests}
    needed |= {
        test.package
        for test in rules.values()
        if any(flag_value(test.args, flag) is not None for flag in ("-test.run", "-test.skip", "-test.bench"))
    } | {groups.parent.as_posix() for groups in group_files}
    declared, benchmarks = declared_by_package(needed)
    names_of = {}
    # Rule 1.
    for label, (package, args, *_) in sorted(rules.items()):
        bench = flag_value(args, "-test.bench")
        for top in top_levels(bench) if bench else ():
            for alternative, hit in named(top, benchmarks[package]):
                if not hit:
                    problems.append(f"{label}: its -test.bench names {alternative}, which no _test.go file of "
                                    f"{package} that a linux/amd64 build compiles declares as a benchmark, so it runs "
                                    "none: follow the rename, or take the name out of the list")
        pattern = flag_value(args, "-test.run")
        if pattern is None:
            continue
        if pattern == NO_TESTS:
            if not bench:
                problems.append(f"{label}: its -test.run ^$ runs no test, and it gives no -test.bench, so it runs "
                                "nothing: give it the benchmarks it runs, or a list of its tests")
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
                            "whole file is the plugin-pack part's, so its list names every test of it")
    else:
        problems.append(f"{PLUGIN_PACK_FILE} is gone: follow the plugin-pack tests in this check")
    model_names: dict = {}
    for model, name, package, pattern, in_ci in model_tests:
        for alternative, hit in named(pattern, declared[package]):
            if not hit:
                problems.append(f"tests/models/manifest.json: {model} go_tests {name} names {alternative}, which "
                                f"no _test.go file of {package} that a linux/amd64 build compiles declares")
            if in_ci:
                model_names.setdefault(package, set()).update(hit)
    # Rule 4.
    for label, (package, args, *_) in sorted(rules.items()):
        pattern = flag_value(args, "-test.skip")
        if pattern is None:
            continue
        elsewhere = set().union(model_names.get(package, set()), *(names for other, names in names_of.items()
                                  if other != label and rules[other].package == package))
        for alternative, hit in named(pattern, declared[package]):
            if not hit:
                problems.append(f"{label}: its -test.skip names {alternative}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the list")
            for test in sorted(hit - elsewhere):
                problems.append(f"{label}: its -test.skip takes {test}, which no other Go test target of {package} "
                                "runs by its -test.run without skipping it and no CI model test runs, so no target "
                                "runs it: name it in the part that runs it, or take it out of the skip")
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
    # Rule 5. A part runs the names of its list that its own build compiles.
    parts_of: dict = {}
    for label, test in sorted(rules.items()):
        if test.tag is None and label in names_of:
            parts_of.setdefault(test.package, []).append(label)
    build_tests = built_tests({(rules[label].package, rules[label].build[0], rules[label].race)
                               for parts in parts_of.values() for label in parts})
    runs = {label: names_of[label] & build_tests[(rules[label].package, rules[label].build[0], rules[label].race)]
            for parts in parts_of.values() for label in parts}
    for package, parts in sorted(parts_of.items()):
        for label, test in sorted(rules.items()):
            skip = flag_value(test.args, "-test.skip")
            if test.package != package or test.tag is not None or label in names_of or skip is None:
                continue
            for part in parts:
                if run_of(rules[part]) != run_of(test):
                    continue
                skipped = set().union(*(hit for _, hit in named(skip, runs[part])))
                for name in sorted(runs[part] - skipped):
                    problems.append(f"{label}: its -test.skip does not take {name}, which {part} runs by its -test.run "
                                    "in the same build, so CI runs it in both: take it in the skip, or out of the "
                                    "part's list")
        for first, second in itertools.combinations(parts, 2):
            if run_of(rules[first]) == run_of(rules[second]):
                for name in sorted(runs[first] & runs[second]):
                    problems.append(f"//{package}: {name} is in the -test.run of both {first} and {second}, which "
                                    "run it in the same build, so CI runs it twice: take it out of one of the lists")


if __name__ == "__main__":
    main()
    for problem in problems:
        print(problem)
    sys.exit(1 if problems else 0)
