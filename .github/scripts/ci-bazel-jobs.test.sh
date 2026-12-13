#!/usr/bin/env bash
# The inventory tests over this repository's own tree: every job of ci.yaml is either a set of
# Bazel targets or a job that runs on every change, and each input that decides what a job runs is
# an input of those targets in the Bazel graph.
#
# Cases (each prints one PASS or FAIL line, and the problems it found):
#   every-job-has-a-class      Each job of ci.yaml is in one class of ci-ok's, as
#                              ci_ok_classes.py reads them off its if: (CI_OK_EXEMPT, run on
#                              every change, or selected by an output of changes).
#                              A graph-backed selected job has a configured population in
#                              .github/ci/configurations.json (read through
#                              bazel_patterns.configured_units).
#                              A policy-only native fallback needs no execution unit.
#                              Each config a
#                              bazel-test step of a unit names among its flags (--config=<x>) is
#                              a config of .bazelrc, and each config of .bazelrc but ci is named
#                              so; each pattern of a unit matches at least one test target (a
#                              target, for a unit no step runs with bazel test), but the job's
#                              own //.github/ci/jobs:<job>_steps, which holds its step files.
#                              Each Bazel configuration of .github/ci/configurations.json whose
#                              pattern set (keyed <job>/<unit> by its from) names Envoy targets
#                              selects testhooks through its flags, the .bazelrc configs they name
#                              expanded, except PRODUCTION_UNITS below, which must exist and stay
#                              untagged; HOOK_LAUNCHER_UNITS must exist and select it. The same
#                              rule holds direct Bazel commands, host Go test/vet steps, literal
#                              step_test Go commands in envoy's BUILD.bazel files and the Go
#                              commands of each script
#                              the targets and workflow steps name: a script with a Go test or vet
#                              needs an AUDITED_GO_SCRIPTS reading its SHA-256 still matches, and
#                              each reading's commands meet the rule. Production step targets must exist
#                              and stay untagged; production test names agree with their pass
#                              check and name top-level tests compiled without testhooks. Both lists
#                              hold REQUIRED_PRODUCTION_TESTS in their recorded packages and each
#                              top-level test of the module's !testhooks _test.go files, whose
#                              packages the production run must list.
#                              Both OpenAPI steps hold their directory and complete script.
#   envoy-build-tags           The envoy tag rule of every-job-has-a-class alone, without Bazel.
#                              Inline controls refuse missing tags in a scratch catalog's flags,
#                              tagged production entries, stale production and hook-launcher
#                              entries, production name drift, names absent from the untagged
#                              packages, and a required production or !testhooks test absent from
#                              either list or outside the run's packages, incomplete OpenAPI
#                              steps, unread or changed scripts and untagged readings.
#   every-step-file-declared   For each such job, each local action its steps use, each tracked
#                              file its run: steps
#                              run or read (resolving relative paths against the step's
#                              working-directory:), each tracked file a step's with: names, and
#                              each tracked path the code lines of those actions and
#                              .github/scripts/ scripts name (a path built from
#                              $GITHUB_ACTION_PATH or $script_dir joined to the file's own
#                              directory; comment lines left out; a Python script's imports of the
#                              modules beside it) is a source file of
#                              //.github/ci/jobs:<job>_steps. A test file (*.test.sh,
#                              *.test.ts, *_test.go) is its test target's input, not a step's.
#                              No _steps target but envoy-go-build's holds every workflow file
#                              (//:github_workflows), so a change to one called workflow starts
#                              only the jobs it defines or that call it.
#   step-directories-declared  a directory a step reads is declared whole: each file under
#                              .dispatch/architecture (envoy-go-build's architecture-check step)
#                              and under .github/workflows, .github/actions, .github/scripts and
#                              scripts (its spec-check guard step) is a source file of
#                              //.github/ci/jobs:envoy-go-build_steps or of a test of
#                              envoy-go-build's units (except files under a directory REPO.bazel
#                              ignores).
#   ignored-directories-untracked no directory REPO.bazel's ignore_directories names holds a
#                              file git tracks: Bazel reads no file there, so no target holds
#                              it and a change to it starts no job, whatever step or test reads
#                              it.
#   every-test-target-in-a-unit each test target is held by a modelled unit, or its tests run
#                              through an actual native fallback command, or ALWAYS_RUN_STEPS
#                              names the always-run step that runs it.
#                              Prepared native step targets remain declarations, not execution.
#   every-test-file-in-a-target bazel/test-inventory.sh passes.
#   tree-aggregates-complete   each tree aggregate (bazel/tree-aggregates.sh) lists the all_files
#                              of every package under its directory, each context_tree aggregate
#                              their context_files, each go_tree aggregate the go_files of every
#                              package under its directory outside a Go module of its own below
#                              it, and each go_tree_srcs the go_library targets there: the
#                              script's --check mode passes, and the script with no argument
#                              writes what they lack. The nested() of its program,
#                              bazel/tree_aggregates.py, which says whether a package is in a
#                              Go module of its own below a directory, gives each of the ROWS of
#                              the NESTED program below its answer over a scratch tree.
#   lock-inputs                bun.lock, the root package.json, each workspace package.json, each
#                              file: tarball a manifest installs and each patch under patches/ are
#                              inputs of every Bun test target that installs (rdeps): one tagged
#                              bun-no-install (install = False in bazel/bun/defs.bzl) runs with
#                              no node_modules and reads none of them. bazel-diff's
#                              answers (bazel/testdata/f1) for a go.sum change and a
#                              MODULE.bazel.lock change name each Go test target that reads them.
#   pin-inputs                 .bazelversion and .bazelrc are inputs of every test target,
#                              .bun-version of every Bun test target; each of the pins only shell
#                              steps read is an input of a target of the units of each job whose
#                              step files name it (its _steps target among them, which starts it
#                              whole); bazel-diff's answer (bazel/testdata/f1) for a change to
#                              the go line of go.work names every Go test target.
#   go-name-lists              the Go test name lists of the targets are current
#                              (.github/scripts/go_name_lists.py): each name a part's -test.run or
#                              a target's -test.skip holds is a test its package declares; each
#                              test a -test.skip takes is run by another target of its package by
#                              its -test.run; each test of the plugin-pack file is in the
#                              plugin-pack part; and each test only a plain build runs (a
#                              `//go:build !race` file's, or one whose body reads raceEnabled) of a
#                              package a race unit runs is run by a plain unit, the populations read
#                              from .github/ci/configurations.json.
#
# A Bun test target is a test whose srcs is the runner of bazel/bun/defs.bzl. The fixtures under
# bazel/testdata/f1/ are bazel-diff's answer for one scratch change each: go-sum.txt
# (an empty line after packages/daemon/go.sum's last), module-bazel-lock.txt (the same after
# MODULE.bazel.lock's) and go-work-go-line.txt (go.work's go line one patch release up), each the
# raw answer of bazel/affected.sh from the commit the fixture names to a scratch commit on it that
# makes the change. Each starts with the line "# changed: <path>", the file the change edits, and
# a comment of how it was captured; each "# expect: <label>" line is a test the answer must name,
# the query the comment gives at that commit: the tests that read the file (rdeps), and for
# go.work's go line, which picks the Go SDK of every Go target, every go_test too. Every other line
# is a label the tool printed. The expectation is the capture's, not the head's: a test added later
# is in no answer captured before it, and the fixture is evidence of the tool's answer, which a
# change to these files recaptures. A go.sum edit that changes no module the build resolves
# changes no repository go_deps makes, so a Go test that reads only those repositories is not
# reached, rightly: under Bazel the go command reads go.sum only in the tests that run it.
#
# The graph cases ask Bazel about the tree, so they need a Bazel server and the graph's external
# repositories, as ci.yaml's first job does. envoy-build-tags reads files alone and needs neither.
#
# Usage: .github/scripts/ci-bazel-jobs.test.sh [case...]   (no case: every case)
# BAZEL names the Bazel command to run (default: bazel).
#
# Timing records go live to stderr, outside the captured case diagnostics and Bazel answers.
# Elapsed times use a monotonic clock. Python cases share one batch, and PASS/FAIL records
# follow the requested order, including shell cases interleaved with the Python cases.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export BAZEL=${BAZEL:-bazel}

monotonic() {
  python3 -c 'import time; print(time.monotonic())'
}

report_duration() {
  python3 -u -c '
import sys
import time
print(f"timing: {sys.argv[1]} elapsed={time.monotonic() - float(sys.argv[2]):.3f}s", file=sys.stderr, flush=True)
' "$1" "$2"
}

harness_started=$(monotonic)
echo "timing: harness start" >&2

read -r -d '' PROGRAM <<'PY' || true
from functools import cache
import ast
import copy
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import unicodedata
from pathlib import Path
from time import monotonic
from typing import NamedTuple

import yaml

sys.path[:0] = [".github/scripts", "bazel"]
import bazel_patterns  # noqa: E402
from bazel_patterns import Graph, expression, path_of  # noqa: E402
import go_build_tags  # noqa: E402
from ci_ok_classes import classes, native_fallbacks  # noqa: E402
from ci_workflow_rules import pin_difference, script_lines, step_workdir  # noqa: E402

BAZEL = os.environ["BAZEL"]
out_dir = Path(sys.argv[1])
modes = sys.argv[2:]
timing = open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1)
problems: list[str] = []
F1 = Path("bazel/testdata/f1")
BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'


@cache
def tracked():
    return set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


@cache
def shell_pins():
    return [".github/ci-tools.yaml", ".github/ci-images.yaml", ".omp-pin", ".claude-code-pin", ".codex-pin"] + sorted(
        path for path in tracked() if path == "lean-toolchain" or path.endswith("/lean-toolchain")
    )


@cache
def load(path):
    return yaml.safe_load(Path(path).read_text())


def query(text):
    """The labels bazel query prints for an expression, or None and the error's last line."""
    try:
        return bazel_patterns.query(text), None
    except bazel_patterns.QueryFailed as error:
        return None, error.reason


@cache
def graph(text):
    """A Graph of the labels bazel query prints for an expression, or None when it fails."""
    found, _ = query(text)
    return None if found is None else Graph(found)


def unit_targets(units, rules):
    """The rules the patterns of a job's units name, each unit's read left to right as
    expression() reads them (a leading - subtracts); None where rules is None or a pattern is of
    a shape Graph.names does not read."""
    if rules is None:
        return None
    held = set()
    for _, entry in sorted(units.items()):
        unit = rules.evaluate(entry["patterns"])
        if unit is None:
            return None
        held |= unit
    return held


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    raise AssertionError(path)


@cache
def ci_context():
    ci = load(".github/workflows/ci.yaml")
    ci_jobs = ci["jobs"]
    ci_classes = classes(ci)
    # Keep native callers here too: their step files still need declarations.
    ci_modelled = [name for name in ci_jobs if name in ci_classes["selected_by"]]
    return ci_jobs, ci_classes, ci_modelled


@cache
def ci_native():
    return native_fallbacks(load(".github/workflows/ci.yaml"), ci_context()[1])


@cache
def _ci_units_raw():
    """The catalog's inventory projection, or its read failure."""
    try:
        return bazel_patterns.configured_units("."), None
    except bazel_patterns.ConfigurationsFailed as error:
        return {}, str(error)

def ci_units():
    units, error = _ci_units_raw()
    if error:
        problems.append(error)
    return units


def where_units(name):
    """Where the units of ci.yaml's job name are written, for a message."""
    jobs, _, _ = ci_context()
    uses = jobs[name].get("uses")
    return f"a sub-job of {uses[2:]}" if isinstance(uses, str) and uses.startswith("./") else "its env:"


@cache
def bazelrc_options():
    configs = {}
    for line in Path(".bazelrc").read_text().splitlines():
        words = shlex.split(line, comments=True)
        if words:
            command, _, name = words[0].partition(":")
            if command in ("build", "test", "common"):
                configs.setdefault(name, []).extend(words[1:])
    return configs


def missing_execution_unit(name, units, native):
    return not units and name not in native


def pin_targets(name, units, native):
    targets = [expression(entry["patterns"]) for _, entry in sorted(units.items())]
    if name in native:
        targets.append(f"//.github/ci/jobs:{name}_steps")
    return " + ".join(targets)


@cache
def native_declarations():
    """Native source holders for lint; live framework inventories belong to coverage-list."""
    import importlib.util

    spec = importlib.util.spec_from_file_location("coverage_list", "bazel/coverage-list.py")
    coverage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(coverage)
    checkout = coverage.Checkout(Path.cwd())
    document = load(".github/workflows/ci.yaml")
    native = ci_native()
    rows = set()
    for job in native:
        for _, step in coverage.job_steps(checkout, document, job, ".github/workflows/ci.yaml", set(), native_only=True):
            rows |= coverage.native_step_tests(checkout, step, list_live=False)
    return coverage, checkout, rows, native


def prepared_native_target(label, rule, coverage, checkout, rows, native):
    if not native:
        return False
    if label in {f"//.github/ci/jobs:{name}_steps" for name in native}:
        return True
    command = coverage.checkout_command(rule)
    if command is not None and ("native-command", command) in rows:
        return True
    if rule["kind"] == "go_test":
        import go_legs

        package = label[2:].partition(":")[0] or "."
        names = set()
        for source in rule["srcs"]:
            path = path_of(source)
            if path and path.endswith("_test.go"):
                names.update(coverage.GO_TEST_DECL.findall(checkout.text(path)))
        run_pattern = bazel_patterns.flag_value(rule["args"], "-test.run")
        skip_pattern = bazel_patterns.flag_value(rule["args"], "-test.skip")
        names = {name for name in names
                 if name != "TestMain" and not name.startswith("Benchmark")
                 and (run_pattern is None or re.search(run_pattern, name))
                 and (skip_pattern is None or not re.search(skip_pattern, name))}
        for kind, lister in rows:
            if kind != "go-lister":
                continue
            module, job, skips = lister
            try:
                relative = Path(package).relative_to(module).as_posix()
            except ValueError:
                continue
            entry = load(go_legs.LEGS)[module]
            assigned = (relative in go_legs.job_packages(entry.get(job))
                        or entry.get(go_legs.UNLISTED) == job and go_legs.unlisted(entry, [relative]))
            if not assigned:
                continue
            if skips and (not names or any(re.search(pattern, name) for pattern in skips for name in names)):
                continue
            return True
        return False
    tests = coverage.holds(label, rule, {coverage.go_mode(checkout.expand([]))}, checkout)
    return bool(tests) and tests <= rows


def bazelrc_configs():
    return set(bazelrc_options()) - {""}


def expanded_flags(flags, active=()):
    """Expand configs in place: rules_go's non-repeatable tags flag takes its last value."""
    options = bazelrc_options()
    for flag in flags:
        yield flag
        if flag.startswith("--config="):
            name = flag.split("=", 1)[1]
            if name in active:
                raise ValueError(f".bazelrc: recursive config {' -> '.join((*active, name))}")
            yield from expanded_flags(options.get(name, []), (*active, name))


def has_testhooks(flags):
    tags = []
    for flag in expanded_flags([*bazelrc_options().get("", []), "--config=ci", *flags]):
        if re.match(r"--@@?rules_go[^/]*//go/config:tags=", flag):
            tags = flag.split("=", 1)[1].split(",")
    return "testhooks" in tags


# These units exercise production code that testhooks replaces, or build release services.
# A stale exemption or one that selects testhooks is refused, not silently kept.
PRODUCTION_UNITS = frozenset({"envoy-go/production", "envoy-go-build/services", "envoy-go-build/production-vet"})
PRODUCTION_STEP_TARGETS = frozenset({
    "//packages/envoy:go_vet_production",
    "//packages/envoy:production_tests",
})
# These production-path tests compile with and without testhooks, so the !testhooks scan below
# cannot keep them in the run and pass-check lists. Keep this inventory independent of both lists,
# with each name's package so a declaration in another package cannot stand in for it.
REQUIRED_PRODUCTION_TESTS = {
    Path("packages/envoy/internal/dispatch/api"): frozenset({
        "TestARepeatUnderAKeyReplaysTheFirstAnswerAndRunsOnce",
        "TestTheNewIssueSettingsReadAnswersWhatTheDeploymentConfigured",
        "TestTheTestModelHeaderIsRefusedWithoutTheTestHooks",
        "TestThePublicDocumentsHoldNoTestHook",
    }),
    Path("packages/envoy/internal/dispatch/docs"): frozenset({
        "TestARolledBackWriteIsNoAuthorOfTheNextVersion",
        "TestFailedLiveWritesReloadTheDurableDocument",
        "TestTheCompactionSweepFoldsADocumentTheRestartedServiceNeverOpened",
    }),
    Path("packages/envoy/internal/dispatch/embedqueue"): frozenset({
        "TestTheCountsLoopRecountsAtLeastEveryElevenMinutes",
    }),
    Path("packages/envoy/internal/session"): frozenset({
        "TestADeleteOverARepublishedRecordDeletesItAtItsTrueSequence",
        "TestPutClearingGapDecidesFromEachPassRecord",
    }),
}
PRODUCTION_OPENAPI_STEP = (
    ".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build",
    "Check the OpenAPI document is generated from the route table")
PRODUCTION_BAZEL_STEPS = frozenset({PRODUCTION_OPENAPI_STEP})
# The complete Bazel replacements of the two OpenAPI checks: neither a build alone nor the other
# build's check covers the document this invocation compares. The workflow, job, name, directory
# and whole script are held, not just the build's flags.
OPENAPI_BAZEL_STEPS = {
    PRODUCTION_OPENAPI_STEP: (".", """\
bazel build --config=ci //packages/envoy/cmd/dispatch:dispatch
bin="$(bazel info execution_root)/$(bazel cquery --config=ci --output=files //packages/envoy/cmd/dispatch:dispatch)"
python3 .github/scripts/ci_unit_results.py record-openapi --receipt "$RUNNER_TEMP/ci-unit-openapi/openapi-check.json" -- "$bin" openapi --check"""),
    (".github/workflows/ci-job-envoy-go-build.yaml", "envoy-go-build-production-vet",
     "Check dispatchd-test's OpenAPI documents are generated from the route table"): (".", """\
bazel build --config=ci --config=testhooks //packages/envoy/cmd/dispatch:dispatch
bin="$(bazel info execution_root)/$(bazel cquery --config=ci --config=testhooks --output=files //packages/envoy/cmd/dispatch:dispatch)"
"$bin" openapi --check"""),
}


class AuditedScript(NamedTuple):
    """A person's reading of one script a graph target or workflow step reaches, pinned by the
    SHA-256 of its whole text: each Go test, vet or test compile it runs, as (the module directory it
    runs in, the command), or none;
    why, the reading's grounds; and callers, for a reading that holds only for the files naming it
    when it was read, each (path, SHA-256), since a stand-in go or the verb that never reaches a
    command is the caller's (None: whoever names it)."""
    sha256: str
    commands: tuple
    why: str
    callers: tuple | None = None


# The digest holds every use of each flag array, every reassignment and the control flow around
# them, so no reading infers a command's tags from one assignment. Argument-dependent race, skip,
# timeout and package values are written as the script spells them: they change no base tag.
AUDITED_GO_SCRIPTS = {
    "packages/envoy/scripts/database-skips.sh": AuditedScript(
        "c87c2628bbaf900b0ac30567c8b49eddc3ae04bc22073b2a2d206a3b4abbcc50",
        (("packages/envoy", 'go test -json -count=1 -tags testhooks "${race[@]}" "${skip[@]}" '
          '-timeout "${timeout:-${GO_TEST_TIMEOUT:-15m}}" "${tested[@]}"'),),
        'cd "$(dirname "$0")/.." moves into packages/envoy; build=(-tags testhooks) is the only '
        "assignment of the array its go list and go test calls pass; --report runs no test"),
    "packages/envoy/scripts/backend-count.sh": AuditedScript(
        "bb760eecd94551d384326930ed45250a3db1f1dcaf1cdc9f43af371741c46112",
        (("packages/envoy", 'go test -json -count=1 -tags testhooks -timeout "${GO_TEST_TIMEOUT:-5m}" '
          '-run "$run" ${GO_TEST_SKIP:+-skip "$GO_TEST_SKIP"} "${packages[@]}"'),),
        'cd "$(dirname "$0")/.." moves into packages/envoy; --report runs no test'),
    "packages/envoy/scripts/forced-order.sh": AuditedScript(
        "3d148e0f500a6b14761e88dadd3d5853ea56579aaf547b0e57176a29c4478fd0",
        tuple((module, f'go test {flags} {arguments}')
              for module, flags in (("packages/envoy", "-tags odatrace,testhooks -race"),
                                    ("packages/daemon", "-tags odatrace -race"))
              for arguments in ("-list '^TestForcedOrder' \"$@\"",
                                "-json -count=1 -v -timeout \"${GO_TEST_TIMEOUT:-10m}\" -run '^TestForcedOrder' \"$@\"")),
        'cd "$module" moves into -C\'s module, packages/envoy by default; tags is odatrace,testhooks '
        "there and odatrace in any other module, and flags=(... -tags \"$tags\" -race) reaches both "
        '"${go_cmd[@]}" test calls in either go_cmd branch. -timeout sets GO_TEST_TIMEOUT for the '
        "run's timeout. The Envoy targets pass -C packages/envoy and forced-order.test.sh runs the "
        "default, the DAEMON_HARNESSES pass -C packages/daemon, and forced-order.test.sh's temporary "
        "modules are no module of this repository"),
    "packages/envoy/internal/dispatch/pmdoc/gen/differential.sh": AuditedScript(
        "cb731e246ce94021af462c791926d2237c1f7258dda73a7efde63fd1f7aaac09",
        (("packages/envoy", 'GOWORK=off go test -tags testhooks -c -o "$out/$1.test" .'),),
        "build() compiles pmdoc's test binary in packages/envoy's pmdoc, or in an archived revision of "
        "packages/envoy with the head's differential_test.go; it builds the head, and the base unless "
        "CI_COMPARISON_KIND=none"),
    "packages/envoy/scripts/airlock-check.sh": AuditedScript(
        "2e0da77d9eee34b1519f7afa9aa8f1d542ddd4161200acd3596abff3472b8337", (),
        "its Go tests are check_k15's fuzz runs, which a person runs; airlock-check.test.sh runs it as "
        "k7 and k6 alone, each of which exits at the stand-in mktemp on its PATH before any check runs, "
        "and evals named functions of it that run no go test",
        (("packages/envoy/scripts/airlock-check.test.sh",
          "b9bf9238b4d2c688e2e167b29de11c5038c72d23a66f0cf7cbd318879b80cffa"),)),
    "packages/envoy/scripts/airlock-mutants.sh": AuditedScript(
        "b774c66370b4ecf00695316a543a4807f7309ca6830f5becce554352564ebbd7", (),
        "airlock-mutants.test.sh runs a copy of it with PATH=$work/bin:$PATH, whose go is a stand-in "
        "that copies or runs a shell fixture.test; airlock-check.sh runs it only in check_k15, which "
        "no target or workflow runs (its reading above)",
        (("packages/envoy/scripts/airlock-check.sh",
          "2e0da77d9eee34b1519f7afa9aa8f1d542ddd4161200acd3596abff3472b8337"),
         ("packages/envoy/scripts/airlock-mutants.test.sh",
          "2e126fee1f464b8fa751044048ad6eea4e97eb6b2ec51469f160cd1da06e26e3"))),
    "packages/envoy/scripts/store-live-check.sh": AuditedScript(
        "4b246be8d1d6a610cd28ccf7d6a783ca0aeba9790beeb662689939da80865de8", (),
        "store-live-check.test.sh runs it with PATH=$WORK/bin:$PATH, whose go is a stand-in that "
        "prints recorded events; the gcplive and onepasswordlive runs against a real store are a "
        "person's",
        (("packages/envoy/scripts/store-live-check.test.sh",
          "ae1c633d7bdf3f6258d028fc85f6cdb3fdc20b96eeeca780f7b7d5df53ca92aa"),)),
    "packages/envoy/loadtest/replay.sh": AuditedScript(
        "f038dfe026ec6bad46cbab1915b78b56e5c45c6cb46e67af6199b984b8058293", (),
        "its go test is replay-seed-patch-check's, a verb of stack.sh, which sources it and dispatches "
        "cmd_replay_seed_patch_check only for that verb; no target or workflow runs it. "
        "run-step.test.sh runs stack.sh setup with a stand-in go; start_postgres reads and sets "
        "Postgres preload and compression settings without calling the replay test",
        (("packages/envoy/loadtest/stack.sh",
          "166a6ca007a96c09cf9486fa22e2e86901da4bbc79ec652ebf61e73a72e7c44b"),)),
    "packages/envoy/infra/scripts/quoted-path-control.sh": AuditedScript(
        "e2bab476436802948915954a1b33ebcb816ffc44ee76c42f68a691763fa9fe86",
        (("packages/envoy/infra", 'go test -c -race -o "$test_bin" ./gcp'),),
        'module=$(dirname "$here") is packages/envoy/infra, not packages/envoy; build_args has one '
        'assignment, (-c -race -o "$test_bin" ./gcp), used only by printf and the compile after cd "$module". '
        "The compile runs once; failure exits before any sample. Each of the three samples runs each "
        'named test in its own process through go tool test2json from "$module/gcp" with test_args '
        'and "-test.run=^$test$", with no other Go test, vet or compile'),
    ".github/scripts/check-daemon-api-contract.sh": AuditedScript(
        "5c00f8f8d1bdc363064b68c871666a3950a2168ed67268d905fbb7d670d798bc", (),
        "the matches are its refusal messages, which tell a person to run go test in packages/daemon; "
        "its subprocess calls run git alone"),
    ".github/scripts/go-envoy-race-fill-build.sh": AuditedScript(
        "dc8f959b17845509ce232f8aed8d0eeb8634ec65620ea431471ccea08da4e0ab",
        (("packages/envoy", "go test -count=1 -race -tags testhooks -run '^$' "
          "./internal/dispatch/delivery/... ./internal/dispatch/store/... ./internal/bus/ ./cmd/listener/ "
          "./internal/store/ ./internal/session/ ./internal/kvwatch/... ./natscred/ "
          "./internal/cipher/natscallout/ ./internal/oidc/ ./internal/testnats/ "
          "./internal/dispatch/api/ ./internal/dispatch/docs/"),),
        "ci-caches.yaml's envoy-race step runs it in packages/envoy; its one go test names testhooks "
        "and runs no test, and its only other command runs the connections sizing program",
        ((".github/workflows/ci-caches.yaml",
          "b5c3f8376b059cc52ad7ae79e46aecf865bbb458d3a0ac73b7c0dbc0eedebf8c"),)),
    ".github/scripts/go-envoy-infra-fill-build.sh": AuditedScript(
        "70d2d334befa099ae9f3759f44dc1fcd70edf25e9818d2c1ed58cb67816873bc",
        (("packages/envoy/infra", "go vet -tags pulumilive,natslive ./..."),
         ("packages/envoy/infra", 'GOOS=darwin GOARCH=arm64 GO_VET_TOOL="$tool" go vet '
          '-vettool=../../../.github/scripts/go-vet-tool.sh "$flag" ./...'),
         ("packages/envoy/infra", "go test -c -o /dev/null ./...")),
        "ci-caches.yaml's envoy-infra step runs it in packages/envoy/infra, not packages/envoy. "
        "It vets pulumilive,natslive, then every Darwin flag set go_build_tags.py prints, "
        "and compiles the untagged tests only on RUNNER_ARCH=X64",
        ((".github/workflows/ci-caches.yaml",
          "b5c3f8376b059cc52ad7ae79e46aecf865bbb458d3a0ac73b7c0dbc0eedebf8c"),)),
    ".github/scripts/go_build_tags.py": AuditedScript(
        "daa83a64fe4a6ff633485a2bc670418af0a8673f297a4b890aa6e2167a1ef7e8", (),
        'go() runs ["go", *args] with its three callers\' argv alone: env GOROOT, tool dist list and '
        "list -e -find with optional -race; the go test and go vet matches are its docstring. Its sets "
        "feed the generated Darwin and Linux vets in go_vet_darwin and ci-caches.yaml, and --race feeds "
        "ci-caches.yaml's generated Linux go vet -race loop; those generated vets are exceptions to "
        "packages/envoy's testhooks rule"),
    ".github/scripts/go_legs.py": AuditedScript(
        "b294ff4f55fdf17ffb12a1f39776a017228dd612d6dab43a50a072d7cef1a001",
        (("packages/envoy", "go list -e -find -tags testhooks -f {{.Dir}} ./..."),
         ("packages/envoy", "go test -list . -race -tags=testhooks ./internal/dispatch/docs/")),
        "go_packages lists the module it is given under go_build_tags.BASE_TAGS' tag, and go_tests "
        "lists a split package's tests under base_flags, which joins that tag to the leg's own flags. "
        "Both use go_build_tags.toolchain_go's binary under go_environment() and GOTOOLCHAIN=local; "
        "the resolver runs go env GOROOT alone. The go list is no test, named so its base tag is held "
        "too. The workflows run it in "
        "packages/envoy alone, the one module .github/go-legs.yaml holds (any other exits 2 before a "
        "go command): envoy-go's legs pass no flag and split no package, so they run the go list "
        "alone, and envoy-go-race-docs passes -race -tags=testhooks for internal/dispatch/docs; the "
        "matches are its docstrings and messages"),
    ".github/scripts/go_legs_groups.py": AuditedScript(
        "1177f3883b45d9cfb51577229682556bf0d194771ae25955f707d86a831c73bd", (),
        "the matches are its docstrings: it reads a go test -list listing and go test -json runs "
        "from the files it is given, and starts no process"),
    ".github/scripts/race_memory.py": AuditedScript(
        "de87a2278aeec7eeadaa4e21ae1b377052b4932353ac4fe7228c77b3c8732764", (),
        "the matches are its docstrings: it runs the command it is given, whose go test is its "
        "caller's (envoy-go-race-docs' step line, which this case reads as a step's go test), and "
        "no go of its own"),
    ".github/scripts/go-cpu-exec.py": AuditedScript(
        "0a2e17bfd416f6dfe80e28f19fa8c4ada2994c99944d526646a488f3315d9dc8", (),
        "the matches are its docstring: it runs the binary go test -exec or Bazel's --run_under "
        "hands it, and no go"),
    ".github/scripts/go_cpu_record.py": AuditedScript(
        "9bbeffef50a24656ffaf0520adda199ce8cec4f2acbefd7eda058e1e4d95b50d", (),
        "the match is its docstring; its subprocess calls run gh and git alone"),
    ".github/scripts/testcontainers_links.py": AuditedScript(
        "71f7c2bc4ebbe07d380c776cd3e97442d8ea46666103adb2f0520d30429686b7", (),
        'go() runs ["go", *args] for its four callers, each a go list (-deps, -e, ./...), and no '
        "go test or vet"),
    ".github/scripts/bun_test_steps.test.sh": AuditedScript(
        "fb004fb2ebf26da5b3a5a95801d42bb82214ad477a52b429822c7432bf71da25", (),
        'the match, "$bun" test, is a line of the fixture workflow it writes for check-workflow-files.sh\'s '
        "rule 10 to read as no bun test; it runs no go"),
    ".github/scripts/ci-workflow-rules.test.sh": AuditedScript(
        "9e971a5675eeab9a80d23bb99bf80134e5b770d9624f74e1cee7fb7cd3023256", (),
        "the matches are lines of the fixture workflows it writes for check-workflow-files.sh's rules "
        "18 and 19 to read, and the messages it expects of them; it runs no go"),
    ".github/actions/setup-bazel/remote-cache.test.sh": AuditedScript(
        "fcb2d98f65392530f7ed82b3aafca7a186e21797b1946095083580d0fedc67dd", (),
        "its one go test, of testdata/remote-cache_test.go, runs with GOWORK=off on that file alone, "
        "which imports the standard library alone: it builds outside every module, and no module of "
        "this repository holds it"),
    "bazel/coverage-list.py": AuditedScript(
        "5ad75df0dbe83edbc2997656a5516e8dd545cb790670c5d6d2d5f7909f296cd0", (),
        "the matches are its docstrings; native_command, its one subprocess call, runs a native "
        "step's inventory alone: the go_legs.py lister before the step's pipe (whose reading holds "
        "its commands) and bun run <script> --list, never the step's go test"),
    "bazel/coverage-list.test.sh": AuditedScript(
        "f59b6d7391e3af2f489f8b87d6329160cb4e7a9ee51b96f2e7abffdf3651c2eb", (),
        "the matches are the listing lines it expects; its native cases run coverage-list.py with "
        "PATH=$work/native-bin:$PATH, whose go is a stand-in answering env GOROOT, list -e and "
        "test -list, and no other case reaches a go"),
    "scripts/red-at-base.sh": AuditedScript(
        "c0ef8eb7265f9e597c43e6cd27f0ad86625a66b20586b2d519a8ae8c893ba690", (),
        "its go list and go test runs are in a git worktree of --base, a commit of the checkout it "
        "runs in, at the list's <dir>; red-at-base.test.sh runs it in the scratch git repository it "
        "makes under mktemp -d, whose modules are no module of this repository; on this repository "
        "a person runs it",
        (("scripts/red-at-base.test.sh",
          "7b83ea822f0ca25d614d3aa2a7ad1f1290845496e752a547182eeb87dbf6ef7b"),)),
    "scripts/red-at-base.test.sh": AuditedScript(
        "7b83ea822f0ca25d614d3aa2a7ad1f1290845496e752a547182eeb87dbf6ef7b", (),
        "each go test it runs, its own, scratch-driver.sh's and red-at-base.sh's, runs in the scratch "
        "git repository it makes under mktemp -d or in the tool's worktrees of it, whose modules are "
        "no module of this repository"),
    ".github/scripts/daemon-api-contract-merge-order.test.sh": AuditedScript(
        "d884ff6f0e950e6fc095e49d2d58bdc3a8a682594b0bc37776e5476bd74f67a0",
        (("packages/daemon", "go test -count=1 ./internal/api/ -update"),
         ("packages/daemon", "go test -count=1 ./internal/api/")),
        "each runs in (cd packages/daemon && ...); the other matches are its messages"),
    "scripts/daemon-contract-convert.sh": AuditedScript(
        "1c79e9c9710fa1b1050d84ecdb043f4377118bb5aa448c117aa9f3b34fdef1d2",
        (("packages/daemon", 'go test -count=1 ./internal/api/ -run "$UPDATE_RUN" -update '
          '-entry-requests="$requests"'),),
        "it runs in (cd packages/daemon && ...); the other matches are its messages"),
    "scripts/daemon-contract-convert.test.sh": AuditedScript(
        "5461ee4be297bbc054931cbad8f122fcd9f99fca147d571d8c5aec9bedd83a0d",
        tuple(("packages/daemon", f"go test -count=1 ./internal/api/ {arguments}") for arguments in (
            '-update -run "$goldens"',
            "-run '^TestNoFrozenRowNamesAnEntry$'",
            "-run '^TestEntryFixtures$' \"$update\" -entry-requests=\"$requests\"",
            "-run '^(TestEveryAnswerAtEveryContractIsTheShapeItsRecordDescribes|"
            "TestTheRecordSetIsOneRecordPerAnswerPerContract|TestEntryFixtures)$'",
            "-run '^(TestEntryFixtures|TestEveryRecordedRequestFieldIsReadByName)$'")),
        "each runs in (cd packages/daemon && ...); the other match is its message"),
    "packages/pi-legion/scripts/skill-scenarios/label-texts.sh": AuditedScript(
        "f291e27760ef30604af96a26ae3f44cc6f917e89022f30f326f409b318f5a075",
        (("packages/daemon", 'go test -c -tags e2e -o "$bin/" ./internal/workflow ./internal/daemon ./internal/api'),),
        'compile() runs its only Go command after cd "$daemon", the label checkout\'s packages/daemon. '
        "build invokes compile in a subshell only when the keyed binaries are absent; the run verbs "
        "execute those binaries directly, and key/tree_key run only git, path and hash commands"),
    "scripts/e2e/broker-boot-recovery.sh": AuditedScript(
        "43fb1086a913822a32c533281103fee46107c2eef09973852e98e12b75cb920b",
        (("packages/daemon", 'go -C "$1/packages/daemon" test -c -tags e2e -o "$2" ./internal/daemon/'),),
        "build_driver's -C moves into the given tree's packages/daemon, the daemon module, which "
        "takes no base tag; its other Go command builds envoy's binaries and runs no test or vet"),
    "scripts/e2e/lib/live-daemon-proof.sh": AuditedScript(
        "dff5d4080c0d27143c3061cddf8f724a190d0ca02b732b9aa6eefbea94bfd053",
        (("packages/daemon", 'go -C "$root/packages/daemon" test -c -tags e2e "${ldflags[@]}" -o "$1" '
          "./internal/daemon"),),
        "-C moves into the checkout's packages/daemon"),
}
# These targets live beside the envoy harness but run the daemon module, which stays untagged.
DAEMON_HARNESSES = frozenset({
    "//packages/envoy/scripts:forced_order_daemon_test",
    "//packages/envoy/scripts:forced_order_daemon_v2_15_3_test",
})
# Each starts dispatchd-test through packages/dispatch/e2e/run-server.sh or a harness that does.
HOOK_LAUNCHER_UNITS = frozenset({"docs/docs", "docs/site", "pi-legion/pi-legion"})


def envoy_pattern(pattern):
    return (pattern.startswith("//packages/envoy/") or pattern.startswith("//packages/envoy:")) and not (
        pattern.startswith("//packages/envoy/infra/") or pattern.startswith("//packages/envoy/infra:")
        or pattern in DAEMON_HARNESSES)


def envoy_unit_problems(rows, production=PRODUCTION_UNITS, hook_launchers=HOOK_LAUNCHER_UNITS):
    """The tag rule over the catalog's pattern sets, each row (job, unit, patterns, pattern set,
    configuration) as bazel_patterns.pattern_sets yields it, keyed <job>/<unit> by the set's from:
    a Bazel configuration's flags, with the .bazelrc configs they name, decide whether it selects
    testhooks. A native configuration runs no Bazel, so it passes no flag."""
    found, seen = [], set()
    for job, unit, patterns, _, configuration in rows:
        key = f"{job}/{unit}"
        envoy = any(envoy_pattern(p) for p in patterns if not p.startswith("-"))
        if configuration["execution"] != "bazel" or (
                not envoy and key not in hook_launchers and key not in production):
            continue
        seen.add(key)
        executor = configuration["executor"]
        where = (f'{bazel_patterns.CONFIGURATIONS}: configuration {configuration["name"]}, unit {key}, '
                 f'run by {executor["workflow"]} job {executor["job"]}')
        tagged = has_testhooks(configuration["flags"])
        if key in production and tagged:
            found.append(f"{where}: PRODUCTION_UNITS must not select testhooks")
        elif key not in production and not tagged:
            found.append(f"{where}: envoy tests, vets and test compiles must select testhooks")
    for key in sorted(production - seen):
        found.append(f"PRODUCTION_UNITS names {key}, but no Bazel configuration of "
                     f"{bazel_patterns.CONFIGURATIONS} runs that unit")
    for key in sorted(hook_launchers - seen):
        found.append(f"HOOK_LAUNCHER_UNITS names {key}, but no Bazel configuration of "
                     f"{bazel_patterns.CONFIGURATIONS} runs that unit")
    return found


def openapi_step_problems(documents, pins=OPENAPI_BAZEL_STEPS):
    found = []
    for (path, job, name), (directory, script) in pins.items():
        document = documents.get(path) or {}
        body = (document.get("jobs") or {}).get(job) or {}
        steps = [step for step in body.get("steps", []) if step.get("name") == name]
        where = f'{path}: job {job}, step "{name}"'
        invocations = "; ".join(f"`{line}`" for line in script.splitlines())
        if len(steps) != 1:
            found.append(f"{where}: expected one complete OpenAPI step, found {len(steps)}; "
                         f"lost or ambiguous invocations: {invocations}")
            continue
        step = steps[0]
        actual_directory = step_workdir(document, body, step)
        if actual_directory != directory:
            found.append(f"{where}: working-directory is {actual_directory}, pinned at {directory}; "
                         f"required invocations: {invocations}")
        actual = str(step.get("run", ""))
        difference = pin_difference(actual, script)
        if difference:
            lost = [f"`{line}`" for line in script.splitlines() if line not in actual.splitlines()]
            found.append(f"{where}: complete OpenAPI script differs: {difference}; "
                         + ("lost invocation(s): " + "; ".join(lost) if lost
                            else f"required invocations: {invocations}"))
    return found


GO_TEST_OR_VET = re.compile(r"(?<![\w./-])go\s+(?:-C\s+(\S+)\s+)?(?:test|vet)\b")
TAGS_FLAG = re.compile(r"""(?<![\w-])-tags(?:=|\s+)("[^"]*"|'[^']*'|[^\s'"]+)""")
# The generated vets: a loop over the sets go_build_tags.py prints (go_vet_darwin's Darwin vet and
# ci-caches.yaml's Linux vet), and the Linux vet's loop over the -race lines --race prints.
PLATFORM_TAG_SETS = re.compile(
    r'flags=\$\(python3 \S*\.github/scripts/go_build_tags\.py \. (darwin arm64|linux "\$goarch")\)')
RACE_TAG_SETS = re.compile(
    r'races=\$\(python3 \S*\.github/scripts/go_build_tags\.py --race \. linux "\$goarch"\)')
RACE_VET_LOOP = ['if [ -n "$races" ]; then', "while read -ra line; do",
                 'echo "Vetting for linux under -race with ${line[*]}"',
                 'CGO_ENABLED=1 GOOS=linux GOARCH="$goarch" go vet -race "${line[@]}"',
                 'done <<< "$races"', "fi"]


def line_tags(line):
    """The last -tags wins; a shell-expanded value has unknown tags."""
    command = GO_TEST_OR_VET.search(line)
    found = TAGS_FLAG.findall(line[command.start():] if command else line)
    if not found:
        return frozenset()
    value = found[-1].strip("'\"")
    return None if "$" in value else frozenset(filter(None, re.split(r"[,\s]+", value)))


def moved(directory, destination):
    destination = destination.strip("'\"")
    if directory is None or "$" in destination:
        return None
    return os.path.normpath(os.path.join(directory, destination))


def go_lines_by_directory(directory, script):
    """Each command's directory, including cd, go -C and the generated Darwin and Linux vet loops."""
    lines = script_lines(script)
    generated = set()
    for start, line in enumerate(lines):
        if RACE_TAG_SETS.fullmatch(line) and lines[start + 1:start + 1 + len(RACE_VET_LOOP)] == RACE_VET_LOOP:
            generated.add(start + 4)
        platform = PLATFORM_TAG_SETS.fullmatch(line)
        if not platform or lines[start + 1:start + 2] != ["while IFS= read -r flag; do"]:
            continue
        goos, goarch = platform.group(1).split(" ", 1)
        vet = start + 2
        if lines[vet:vet + 1] == [f'echo "Vetting for {goos} with $flag"']:
            vet += 1
        vet_line = re.fullmatch(rf'GOOS={goos} GOARCH={re.escape(goarch)} (?:GO_VET_TOOL="\$tool" )?'
                                r'go vet (?:-vettool=\S+ )?"\$flag" \./\.\.\.', lines[vet] if vet < len(lines) else "")
        if vet_line and lines[vet + 1:vet + 2] == ['done <<< "$flags"']:
            generated.add(vet)
    for index, line in enumerate(lines):
        whole = re.fullmatch(r"cd\s+(\S+)", line)
        if whole:
            directory = moved(directory, whole.group(1))
            continue
        command = GO_TEST_OR_VET.search(line)
        if not command:
            continue
        where = directory
        prefix = re.match(r"\(?\s*cd\s+(\S+)\s*&&", line)
        if prefix and prefix.end() <= command.start():
            where = moved(where, prefix.group(1))
        if command.group(1):
            where = moved(where, command.group(1))
        yield where, line, index in generated


def module_dir(directory):
    here = Path(os.path.normpath(directory))
    return next((p.as_posix() for p in (here, *here.parents) if (p / "go.mod").is_file()), None)


def go_step_commands(path, text):
    """Literal step_test Go test/vet commands; macro-generated commands are not evaluated."""
    for node in ast.walk(ast.parse(text, filename=str(path))):
        if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Name) or node.func.id != "step_test":
            continue
        arguments = {word.arg: word.value for word in node.keywords}
        try:
            command = ast.literal_eval(arguments.get("command"))
            if not isinstance(command, list) or command[:2] not in (["go", "test"], ["go", "vet"]):
                continue
            name = ast.literal_eval(arguments.get("name"))
            directory = ast.literal_eval(arguments["directory"]) if "directory" in arguments else "."
        except (ValueError, TypeError):
            continue
        yield str(path), f"//{Path(path).parent.as_posix()}:{name}", directory, command


def envoy_step_problems(steps, production=PRODUCTION_STEP_TARGETS):
    found, seen = [], set()
    for path, label, directory, command in steps:
        base = go_build_tags.BASE_TAGS.get(module_dir(directory))
        if not base:
            continue
        seen.add(label)
        text = shlex.join(command)
        tags = line_tags(text)
        where = f"{path}: target {label}, command {text}"
        if label in production:
            if tags is None or base in tags:
                found.append(f"{where}: PRODUCTION_STEP_TARGETS must not pass -tags {base}")
        elif tags is None or base not in tags:
            found.append(f"{where}: envoy go test and go vet must pass -tags {base}")
    for label in sorted(production - seen):
        path = f"{label[2:].partition(':')[0]}/BUILD.bazel"
        found.append(f"{path}: PRODUCTION_STEP_TARGETS names {label}, but no envoy step_test Go command runs it")
    return found


def target_script_sources(path, text):
    """The script names held by a target's literal strings, its src, command, args and data among
    them: a bare file name or a :name of the target's own package is written ./name and a
    //package:name label as its path, so named_paths reads each from the target's package."""
    for node in ast.walk(ast.parse(text, filename=str(path))):
        if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Name) or node.func.id not in (
                "step_test", "harness_test", "job_steps_test"):
            continue
        arguments = {word.arg: word.value for word in node.keywords}
        try:
            name = ast.literal_eval(arguments.get("name"))
        except (ValueError, TypeError):
            name = f"target at line {node.lineno}"
        strings = []
        for part in ast.walk(node):
            if not isinstance(part, ast.Constant) or not isinstance(part.value, str):
                continue
            value = part.value
            if value.startswith("//"):
                value = path_of(value)
            elif value.startswith(":"):
                value = "./" + value[1:]
            elif "/" not in value and value.endswith((".sh", ".py")):
                value = "./" + value
            strings.append(value)
        yield str(path), f"//{Path(path).parent.as_posix()}:{name}", Path(path).parent.as_posix(), "\n".join(strings)


def script_source_paths(text, directory, files=None):
    """The .sh and .py files a text names: named_paths' reading, and the longest end of a path,
    cut at a slash, that is a file beside the text, for a wrapper that builds a script's path from
    a variable holding its own directory ($here/x.sh, $SCRIPT_DIR/x.sh, $envoy/scripts/x.sh)."""
    found = named_paths(text, directory, directory, files)
    for word in re.findall(r"[A-Za-z0-9_.@%+/-]+\.(?:sh|py)\b", text):
        parts = word.split("/")
        for cut in range(len(parts)):
            names = named_paths("./" + "/".join(parts[cut:]), directory, directory, files)
            if names:
                found.update(names)
                break
    return {path for path in found if path.endswith((".sh", ".py"))}


# This file's readings and controls name scripts and hold Go commands as data, so the walk reads
# no script name out of it and holds it to no reading.
GUARD = ".github/scripts/ci-bazel-jobs.test.sh"
# A Go test, vet or test compile at a command's start: after a line's start, a separator, a
# subshell or a command substitution, a keyword or env, exec, xargs or timeout, then options,
# NAME=value assignments and names; go, a path ending in /go, or an expansion standing for it
# ("${go_cmd[@]}", "$GO"); then -C <dir> and test or vet. Python's argv form is ["go", "test" ...]
# or a computed ["go", *args]. A message this matches gets a reading saying so: the pattern only
# finds a script that needs a person's reading, and never decides that a command is absent.
GO_COMMAND = re.compile(
    r"""(?:^|[;&|({!`]|\$\(|(?<![\w-])(?:then|do|else|exec|command|time|nice|xargs|env|timeout))"""
    r"""(?:[ \t]+(?:-[\w-]+(?:=\S*)?|[A-Za-z_]\w*=(?:"[^"\n]*"|'[^'\n]*'|[^\s"'])*|\d+[smh]?|[A-Z_][A-Z0-9_]*))*"""
    r"""[ \t]*(?:\S*/)?(?:go|"?\$\{?\w+(?:\[[@*]\])?\}?"?)[ \t]+(?:-C[ \t]+\S+[ \t]+)?(?:test|vet)\b"""
    r"""|["']go["'][ \t]*,[ \t]*(?:\*|["'](?:test|vet|-C)["'])""",
    re.M)


def go_command_line(text):
    """The first line of a script, comment lines aside, that GO_COMMAND finds a Go test or vet
    in; None where it finds none."""
    text = without_comments(text)
    match = GO_COMMAND.search(text)
    if match is None:
        return None
    end = text.find("\n", match.end())
    return text[text.rfind("\n", 0, match.start()) + 1:None if end < 0 else end].strip()


def reached_scripts(sources, read=None, files=None):
    """{script: (the label of the source the walk reached it from first, every file whose text
    names it, its bytes)} for each .sh and .py file the sources name, and each such file those
    name in turn, comment lines aside (code_text, for a file of the tree)."""
    if read is None:
        read = lambda path: Path(path).read_bytes()
    queue, reached = list(sources), {}
    while queue:
        path, label, directory, text = queue.pop()
        for script in sorted(script_source_paths(text, directory, files) - {path, GUARD}):
            if script in reached:
                reached[script][1].add(path)
                continue
            content = read(script)
            reached[script] = (label, {path}, content)
            named = code_text(script) if Path(script).is_file() else without_comments(content.decode(errors="replace"))
            queue.append((script, label, str(Path(script).parent), named))
    return reached


def audited_go_script_commands(path, label, content, entry):
    """The commands of a script's reading, while its whole text is still the text read."""
    if hashlib.sha256(content).hexdigest() != entry.sha256:
        shown = "; ".join(f"in {directory}: {command}" for directory, command in entry.commands) or (
            f"no Go test or vet ({entry.why})")
        raise ValueError(f"{path}: reached from {label}: script differs from its audited SHA-256; "
                         f"cannot resolve its Go test/vet commands; audited reading: {shown}")
    return [(path, label, directory, shlex.split(command)) for directory, command in entry.commands]


def audited_go_script_problems(sources, audited=None, read=None, files=None):
    """Each reached script GO_COMMAND finds a Go test or vet in needs a reading in audited
    (AUDITED_GO_SCRIPTS), whose script must still hash to its SHA-256; each reading's commands are
    held to their module's base tag, and a reading for named callers alone refuses another."""
    audited = AUDITED_GO_SCRIPTS if audited is None else audited
    if read is None:
        read = lambda path: Path(path).read_bytes()
    commands, found = [], []
    reached = reached_scripts(sources, read, files)
    for script, (label, callers, content) in sorted(reached.items()):
        entry = audited.get(script)
        if entry is None:
            line = go_command_line(content.decode(errors="replace"))
            if line is not None:
                found.append(f"{script}: reached from {label}: `{line}` runs a Go test or vet, and "
                             "AUDITED_GO_SCRIPTS holds no reading of the script pinned by its SHA-256")
            continue
        try:
            commands.extend(audited_go_script_commands(script, label, content, entry))
        except ValueError as error:
            found.append(str(error))
            continue
        held = dict(entry.callers or ())
        for caller in sorted(callers) if entry.callers is not None else ():
            if caller not in held:
                found.append(f"{script}: {caller} names it, and its reading holds only for "
                             f"{', '.join(held)}: {entry.why}")
            elif hashlib.sha256(read(caller)).hexdigest() != held[caller]:
                found.append(f"{script}: its caller {caller} differs from the SHA-256 its reading "
                             f"holds, so the reading may no longer hold: {entry.why}")
    for script in sorted(audited.keys() - reached.keys()):
        found.append(f"AUDITED_GO_SCRIPTS names {script}, but no graph target or workflow names it")
    return found + envoy_step_problems(commands, frozenset())


def build_expression(text):
    """A file's //go:build expression, each ! joined to the name it negates; empty without one."""
    if "//go:build" not in text:
        return ""
    constraint = re.search(r"^//go:build[ \t]+(.+)$", text, re.M)
    return re.sub(r"!\s*", "!", constraint.group(1)) if constraint else ""


def top_level_tests(text):
    """Go's discovered top-level tests; the compiler checks the parameter's type identity."""
    code = re.sub(r"""//[^\n]*|/\*[\s\S]*?\*/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`""",
                  lambda match: re.sub(r"[^\n]", " ", match.group()), text)
    # cmd/go accepts Test itself and a suffix whose first rune is not a lowercase letter. Its
    # signature check accepts *T or *qualifier.T: the latter also covers a renamed testing import,
    # the former a dot import. Reading import spellings would miss valid aliases unnecessarily.
    # Blank comments and all string forms before matching, and require the name right after func
    # so a method's receiver cannot be read as a test. Whitespace may separate every type token.
    names = re.findall(r"\bfunc\s+(Test\w*)\s*\(\s*(?:\w+\s*)?\*\s*(?:\w+\s*\.\s*)?T\s*,?\s*\)\s*\{", code)
    return {name for name in names if name == "Test" or unicodedata.category(name[4]) != "Ll"}


def production_test_names(text, base):
    """Top-level test declarations, not comments or strings, outside a testhooks-only file."""
    if re.search(rf"(?<![!\w.]){re.escape(base)}(?![\w.])", build_expression(text)):
        return set()
    return top_level_tests(text)


def no_hooks_test_names(text, base):
    """Top-level test declarations of a !testhooks file: one whose constraint negates base, alone
    or inside an && or || expression, so the tagged test units do not compile them."""
    if re.search(rf"!{re.escape(base)}(?![\w.])", build_expression(text)):
        return top_level_tests(text)
    return set()


def no_hooks_tests(module, base):
    """(package directory, file, name) of each top-level test of a !testhooks _test.go file that
    the go command walks for the module's ./...: none under testdata, a directory starting with
    . or _, or a nested module such as packages/envoy/infra."""
    return sorted((source.parent, source, name) for source in go_build_tags.go_files(Path(module))
                  if source.name.endswith("_test.go")
                  for name in no_hooks_test_names(source.read_text(), base))


def production_name_problems(run_names, passed_names, declared, no_hooks, packages, required):
    """The run and pass lists against declarations keyed by package; every required name and
    (package, file, name) of no_hooks must be in both lists and its package in packages."""
    found = []
    for name in sorted(run_names - passed_names):
        found.append(f"production pass-check is missing {name} from production_tests -run")
    for name in sorted(passed_names - run_names):
        found.append(f"production pass-check has extra {name}, absent from production_tests -run")
    declared_names = {name for names in declared.values() for name in names}
    for name in sorted((run_names | passed_names) - declared_names):
        found.append(f"production_tests: {name} is no top-level Go test "
                     "in an untagged _test.go file of its listed packages")
    for package, names in sorted(required.items()):
        for name in sorted(names):
            if package not in packages:
                found.append(f"production_tests: required {name} is in package {package}, "
                             "which is not among production_tests' packages")
            elif name not in declared.get(package, set()):
                found.append(f"production_tests: required {name} is no top-level Go test "
                             f"in an untagged _test.go file of package {package}")
            if name not in run_names:
                found.append(f"production_tests -run is missing {name} required in package {package}")
            if name not in passed_names:
                found.append(f"production pass-check is missing {name} required in package {package}")
    for package, source, name in no_hooks:
        where = f"{name} of !testhooks file {source}"
        if package not in packages:
            found.append(f"production_tests: {where} is in package {package}, "
                         "which is not among production_tests' packages")
        if name not in run_names:
            found.append(f"production_tests -run is missing {where} in package {package}")
        if name not in passed_names:
            found.append(f"production pass-check is missing {where} in package {package}")
    return found


def production_test_problems(steps):
    label = "//packages/envoy:production_tests"
    target = next((row for row in steps if row[1] == label), None)
    if target is None:
        return [f"{label}: no step_test Go command supplies the production test names"]
    path, _, directory, command = target
    pattern = bazel_patterns.flag_value(command, "-run") or ""
    names = re.fullmatch(r"\^\((Test\w*(?:\|Test\w*)*)\)\$", pattern)
    if not names:
        return [f"{path}: target {label}, command {shlex.join(command)}: "
                "-run must list the production test names as ^(Name|Name|...)$$"]
    run_names = set(names.group(1).split("|"))
    workflow = ".github/workflows/ci-job-envoy-go.yaml"
    step_name = "Check each test of the production build passed untagged"
    passed_names, seen = set(), False
    for body in load(workflow)["jobs"].values():
        for step in body.get("steps", []):
            if step.get("name") != step_name:
                continue
            words = shlex.split(step.get("run", ""))
            for index in range(len(words) - 2):
                if words[index:index + 2] == ["--arg", "names"]:
                    passed_names.update(words[index + 2].split())
                    seen = True
    if not seen:
        return [f'{workflow}: step "{step_name}" has no --arg names list']
    declared, packages = {}, set()
    module = module_dir(directory)
    base = go_build_tags.BASE_TAGS[module]
    for argument in command:
        if argument.startswith("./"):
            package = Path(directory, argument)
            packages.add(package)
            package_declared = declared.setdefault(package, set())
            for source in sorted(package.glob("*_test.go")):
                package_declared.update(production_test_names(source.read_text(), base))
    # The tagged units compile no !testhooks file, so each test of one runs here or nowhere.
    no_hooks = no_hooks_tests(module, base)
    return [f'{path}: target {label}; {workflow}: step "{step_name}": {problem}'
            for problem in production_name_problems(run_names, passed_names, declared, no_hooks, packages,
                                                    REQUIRED_PRODUCTION_TESTS)]


def envoy_build_tags():
    try:
        problems.extend(envoy_unit_problems(bazel_patterns.pattern_sets(".")))
    except bazel_patterns.ConfigurationsFailed as error:
        problems.append(str(error))
    steps, script_sources = [], []
    for path in sorted(Path("packages/envoy").rglob("BUILD.bazel")):
        if not path.is_relative_to("packages/envoy/infra"):
            text = path.read_text()
            steps.extend(go_step_commands(path, text))
            script_sources.extend(target_script_sources(path, text))
    problems.extend(envoy_step_problems(steps))
    problems.extend(production_test_problems(steps))
    documents = {str(path): load(str(path)) or {} for path in sorted(Path(".github/workflows").glob("*.y*ml"))}
    problems.extend(openapi_step_problems(documents))
    seen_production = set()
    for path, document in documents.items():
        for job, body in (document.get("jobs") or {}).items():
            for step in body.get("steps") or []:
                name = str(step.get("name") or step.get("id") or "run")
                key = (str(path), job, name)
                script = str(step.get("run", ""))
                directory = step_workdir(document, body, step)
                script_sources.append((path, f'{job}, step "{name}"', directory, without_comments(script)))
                for line in script.splitlines():
                    if line.lstrip().startswith("#"):
                        continue
                    if re.search(r"\bbazel\s+(test|build|run|cquery)\b", line) and re.search(
                            r"//(?:packages/envoy|docs/site)(?:/|:)", line):
                        labels = re.findall(r"//(?:packages/envoy|docs/site)[^\s\"'()]*", line)
                        if not any(envoy_pattern(label) or re.match(r"//docs/site(?:/|:)", label) for label in labels):
                            continue
                        flags = re.findall(r"--[^\s\"'()]+", line)
                        tagged = has_testhooks(flags)
                        if key in PRODUCTION_BAZEL_STEPS:
                            seen_production.add(key)
                            if tagged:
                                problems.append(f'{path}: unit {job}/production-openapi, step "{name}": '
                                                "the production build must not select testhooks")
                        elif not tagged:
                            problems.append(f'{path}: unit {job}/direct, step "{name}": '
                                            "envoy tests, vets and test compiles must select testhooks")
                for where, line, generated in go_lines_by_directory(directory, script):
                    bases = ({go_build_tags.BASE_TAGS.get(module_dir(where))} if where is not None
                             else set(go_build_tags.BASE_TAGS.values())) - {None}
                    tags = line_tags(line)
                    for base in sorted(bases):
                        if not generated and (tags is None or base not in tags):
                            problems.append(f'{path}: unit {job}/host-go, step "{name}": '
                                            f"envoy go test and go vet must pass -tags {base}: {line}")
    for key in sorted(PRODUCTION_BAZEL_STEPS - seen_production):
        problems.append(f"PRODUCTION_BAZEL_STEPS names {key}, but no untagged Bazel step builds it")
    problems.extend(audited_go_script_problems(script_sources))
    for model in load("tests/models/manifest.json").get("models", []):
        for test in model.get("go_tests", []):
            base = go_build_tags.BASE_TAGS.get(test.get("module"))
            if base and base not in test.get("tags", []):
                problems.append(f'tests/models/manifest.json: {model["id"]}/{test["name"]} lacks {base}')

    # Controls plant each fault in a scratch catalog, read through bazel_patterns.pattern_sets as
    # the real one is, without mutating the tree or querying Bazel.
    scratch = out_dir / "envoy-build-tags-catalog"

    def catalog_rows(configuration):
        path = scratch / bazel_patterns.CONFIGURATIONS
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({"configurations": [configuration]}))
        return bazel_patterns.pattern_sets(str(scratch))

    fixture = {"name": "envoy-control", "architecture": "amd64", "execution": "bazel", "command": "test",
               "flags": ["--config=testhooks"],
               "executor": {"workflow": "negative-control.yaml", "job": "envoy", "matrix": [{}],
                            "deadline_minutes": 10, "runner": "ubuntu-24.04"},
               "pattern_sets": [{"from": "envoy/test", "patterns": ["//packages/envoy/internal/bus:bus_test"]}]}
    if envoy_unit_problems(catalog_rows(fixture), frozenset(), frozenset()):
        problems.append("testhooks control: the tagged envoy configuration was refused")
    fixture["flags"] = []
    missing = envoy_unit_problems(catalog_rows(fixture), frozenset(), frozenset())
    if not any(bazel_patterns.CONFIGURATIONS in p and "configuration envoy-control" in p and "unit envoy/test" in p
               for p in missing):
        problems.append("testhooks negative control: removing the tag from the catalog's flags did not name "
                        "the catalog, configuration and unit")
    stale = envoy_unit_problems(catalog_rows(fixture), frozenset({"envoy/gone"}), frozenset())
    if not any("PRODUCTION_UNITS names envoy/gone" in p for p in stale):
        problems.append("testhooks negative control: a stale production unit was accepted")
    fixture["flags"] = ["--config=testhooks"]
    if not envoy_unit_problems(catalog_rows(fixture), frozenset({"envoy/test"}), frozenset()):
        problems.append("testhooks negative control: a tagged production unit was accepted")
    if not any("HOOK_LAUNCHER_UNITS names hooks/gone" in p for p in
               envoy_unit_problems(catalog_rows(fixture), frozenset(), frozenset({"hooks/gone"}))):
        problems.append("testhooks negative control: a stale hook-launcher unit was accepted")
    launcher = copy.deepcopy(fixture)
    launcher["pattern_sets"][0]["patterns"] = ["//docs/site:build"]
    launcher["flags"] = []
    if not envoy_unit_problems(catalog_rows(launcher), frozenset(), frozenset({"envoy/test"})):
        problems.append("testhooks negative control: an untagged hook-launcher unit was accepted")

    for key, pin in OPENAPI_BAZEL_STEPS.items():
        path, job, name = key
        directory, script = pin
        step = {"name": name, "working-directory": directory, "run": script}
        fixture = {path: {"jobs": {job: {"steps": [step]}}}}
        pins = {key: pin}
        if openapi_step_problems(fixture, pins):
            problems.append(f'OpenAPI control: the complete step "{name}" was refused')
        for index, invocation in enumerate(script.splitlines()):
            changed = copy.deepcopy(fixture)
            changed[path]["jobs"][job]["steps"][0]["run"] = "\n".join(
                line for number, line in enumerate(script.splitlines()) if number != index)
            if not any(name in p and f"lost invocation(s): `{invocation}`" in p
                       for p in openapi_step_problems(changed, pins)):
                problems.append(f'OpenAPI negative control: step "{name}" lost {invocation!r} without a refusal')
        changed = copy.deepcopy(fixture)
        changed[path]["jobs"][job]["steps"] = []
        if not any(name in p and '"$bin" openapi --check' in p for p in openapi_step_problems(changed, pins)):
            problems.append(f'OpenAPI negative control: the deleted step "{name}" was accepted')
        changed = copy.deepcopy(fixture)
        changed[path]["jobs"][job]["steps"][0]["working-directory"] = "packages/envoy"
        if not any("working-directory" in p for p in openapi_step_problems(changed, pins)):
            problems.append(f'OpenAPI negative control: step "{name}" moved directory without a refusal')
        changed = {path: {"jobs": {"other-job": fixture[path]["jobs"][job]}}}
        if not openapi_step_problems(changed, pins) or not openapi_step_problems({"other.yaml": fixture[path]}, pins):
            problems.append(f'OpenAPI negative control: step "{name}" moved job or workflow without a refusal')

    # AUDITED_GO_SCRIPTS through the real walk: a bare src reaches its wrapper and the helper the
    # wrapper runs, a reached Go test or vet with no reading is refused, a reading holds only for
    # the bytes read, its command is held to its module's base tag, and a reading for a pinned
    # caller refuses another caller or a changed one. The fixtures are bytes, never written or run.
    wrapper, helper = "packages/envoy/scripts/control.test.sh", "packages/envoy/scripts/control.sh"
    driver = b'counter="$here/control.sh"\nbash "$counter"\n'
    label = "//packages/envoy/scripts:control"
    sources = list(target_script_sources("packages/envoy/scripts/BUILD.bazel",
                                         'harness_test(name = "control", src = "control.test.sh")'))

    def walked(helper_text, audited):
        contents = {wrapper: driver, helper: helper_text}
        return (set(reached_scripts(sources, contents.__getitem__, contents.keys())),
                audited_go_script_problems(sources, audited, contents.__getitem__, contents.keys()))

    untagged = b"go test ./...\n"
    reached, refused = walked(untagged, {})
    if reached != {wrapper, helper}:
        problems.append("script walk control: a bare target src or the helper its wrapper runs was not read")
    if not any(helper in p and label in p and "`go test ./...`" in p and "no reading" in p for p in refused):
        problems.append("script walk negative control: an unread script's Go test was accepted, "
                        "or refused without its script, caller and line")
    for form in ("go vet ./...", "go -C packages/envoy test .", '"${go_cmd[@]}" test "${flags[@]}" ./...',
                 "env -u RUNNER_TEMP GOWORK=off go test ./...",
                 '(cd "$tree" && GOWORK=off go test -c -o "$out/x.test" .)',
                 'subprocess.run(["go", "test", "./..."])', 'subprocess.run(["go", *args])'):
        if go_command_line(form) != form:
            problems.append(f"script walk negative control: {form!r} was not read as a Go test or vet")
    content = b'build=(-tags testhooks)\ngo test "${build[@]}" ./...\n'
    reading = "go test -tags testhooks ./..."
    entry = AuditedScript(hashlib.sha256(content).hexdigest(), (("packages/envoy", reading),), "control")
    if walked(content, {helper: entry})[1]:
        problems.append("audited script control: the unchanged tagged reading was refused")
    # A lost tag, a lost use of the tag array, another array and a new command.
    for changed in (content.replace(b"(-tags testhooks)", b"()"), content.replace(b' "${build[@]}"', b""),
                    content.replace(b"build[@]", b"other[@]"), content + b"go vet ./...\n"):
        if not any(helper in p and label in p and "audited SHA-256" in p and reading in p
                   for p in walked(changed, {helper: entry})[1]):
            problems.append(f"audited script negative control: changed Go commands were accepted: {changed!r}")
    envoy = AuditedScript(hashlib.sha256(untagged).hexdigest(), (("packages/envoy", "go test ./..."),), "control")
    if not any(helper in p and "go test ./..." in p and "must pass -tags testhooks" in p
               for p in walked(untagged, {helper: envoy})[1]):
        problems.append("audited script negative control: an Envoy reading without testhooks was accepted")
    daemon = envoy._replace(commands=(("packages/daemon", "go test -tags odatrace -race ./..."),))
    if walked(untagged, {helper: daemon})[1]:
        problems.append("audited script control: a daemon reading without testhooks was refused")
    held = envoy._replace(commands=(), callers=((wrapper, hashlib.sha256(driver).hexdigest()),))
    if walked(untagged, {helper: held})[1]:
        problems.append("audited script control: a reading for its pinned caller was refused")
    for callers, want in ((((wrapper, "0" * 64),), f"its caller {wrapper} differs"),
                          ((("packages/envoy/scripts/other.test.sh", held.callers[0][1]),), f"{wrapper} names it")):
        if not any(want in p for p in walked(untagged, {helper: held._replace(callers=callers)})[1]):
            problems.append("audited script negative control: a reading for a pinned caller held for "
                            f"another caller or a changed one: {want}")
    if not any("names packages/envoy/scripts/gone.sh, but no graph target" in p
               for p in walked(untagged, {helper: daemon, "packages/envoy/scripts/gone.sh": daemon})[1]):
        problems.append("audited script negative control: a reading of a script nothing names was accepted")

    build = 'step_test(name = "tagged", command = ["go", "vet", "-tags", "feature,testhooks", "./..."], directory = "packages/envoy")'
    tagged = list(go_step_commands("packages/envoy/BUILD.bazel", build))
    if len(tagged) != 1 or envoy_step_problems(tagged, frozenset()):
        problems.append("testhooks step control: the tagged step_test was refused or not read")
    untagged = list(go_step_commands("packages/envoy/BUILD.bazel", build.replace("feature,testhooks", "feature")))
    if not any("packages/envoy/BUILD.bazel" in p and "//packages/envoy:tagged" in p
               and "go vet -tags feature ./..." in p for p in envoy_step_problems(untagged, frozenset())):
        problems.append("testhooks step negative control: the untagged step_test did not name its BUILD, target and command")
    stale = envoy_step_problems(tagged, frozenset({"//packages/envoy:gone"}))
    if not any("PRODUCTION_STEP_TARGETS names //packages/envoy:gone" in p for p in stale):
        problems.append("testhooks step negative control: a stale production step target was accepted")
    if not envoy_step_problems(tagged, frozenset({"//packages/envoy:tagged"})):
        problems.append("testhooks step negative control: a tagged production step target was accepted")
    if envoy_step_problems(untagged, frozenset({"//packages/envoy:tagged"})):
        problems.append("testhooks step control: an untagged production step_test was refused")
    for directory in (None, "packages/daemon", "packages/envoy/infra"):
        source = build.replace(', directory = "packages/envoy"', "" if directory is None
                               else f', directory = "{directory}"').replace("feature,testhooks", "feature")
        if envoy_step_problems(list(go_step_commands("packages/envoy/BUILD.bazel", source)), frozenset()):
            problems.append(f"testhooks step control: directory {directory or '.'} was treated as the envoy module")

    declaration = "func TestProduction(t *testing.T) {}\n"
    declared = production_test_names("//go:build !testhooks\n\n" + declaration, "testhooks")
    package = Path("packages/envoy/cmd/dispatch")
    declarations = {package: declared}
    nohooks_file = package / "production_build_test.go"
    listed = [(package, nohooks_file, "TestProduction")]
    if declared != {"TestProduction"} or production_name_problems(declared, declared, declarations, listed, {package}, {}):
        problems.append("production names control: a declared !testhooks test was refused")
    for run, passed, want in [
        ({"TestProduction"}, set(), "missing TestProduction"),
        (set(), {"TestProduction"}, "extra TestProduction"),
        ({"TestGone"}, {"TestGone"}, "TestGone is no top-level"),
    ]:
        if not any(want in p for p in production_name_problems(run, passed, declarations, [], {package}, {})):
            problems.append(f"production names negative control: {want} was accepted")
    # A test added to a !testhooks file and listed nowhere, while both lists still agree.
    unlisted = production_name_problems(declared, declared, declarations,
                                        [(package, nohooks_file, "TestUnlisted")], {package}, {})
    for where in ("production_tests -run", "production pass-check"):
        if not any(f"{where} is missing TestUnlisted of !testhooks file {nohooks_file}" in p for p in unlisted):
            problems.append(f"production names negative control: a !testhooks test absent from {where} "
                            "was accepted, or refused without its name")
    outside = Path("packages/envoy/internal/dispatch/routes")
    elsewhere = [(outside, outside / "router_nohooks_test.go", "TestProduction")]
    if not any(f"in package {outside}, which is not among" in p
               for p in production_name_problems(declared, declared, declarations, elsewhere, {package}, {})):
        problems.append("production names negative control: a !testhooks test outside the run's packages was accepted")
    # The independent inventory keeps an original test even when neither list names it.
    required = REQUIRED_PRODUCTION_TESTS
    required_names = {name for names in required.values() for name in names}
    required_packages = set(required)
    required_declared = {package: set(names) for package, names in required.items()}
    if production_name_problems(required_names, required_names, required_declared, [], required_packages, required):
        problems.append("production names control: the required tests in their declared packages were refused")
    original_package = Path("packages/envoy/internal/dispatch/docs")
    original_name = "TestARolledBackWriteIsNoAuthorOfTheNextVersion"
    omitted = required_names - {original_name}
    for run, passed in ((omitted, required_names), (required_names, omitted), (omitted, omitted)):
        refused = production_name_problems(run, passed, required_declared, [], required_packages, required)
        for where, names in (("production_tests -run", run), ("production pass-check", passed)):
            if original_name not in names and not any(
                    f"{where} is missing {original_name} required in package {original_package}" in p for p in refused):
                problems.append(f"production names negative control: the original test absent from {where} "
                                "was accepted, or refused without its name and package")
    refused = production_name_problems(required_names, required_names, required_declared, [],
                                       required_packages - {original_package}, required)
    if not any(f"{original_name} is in package {original_package}, which is not among" in p for p in refused):
        problems.append("production names negative control: an omitted required package was accepted, "
                        "or refused without its test and package")
    moved = copy.deepcopy(required_declared)
    moved[original_package].remove(original_name)
    moved[outside] = {original_name}
    refused = production_name_problems(required_names, required_names, moved, [], required_packages | {outside}, required)
    if not any(f"required {original_name} is no top-level Go test "
               f"in an untagged _test.go file of package {original_package}" in p for p in refused):
        problems.append("production names negative control: a required declaration in another package was accepted")
    for constraint in ("!testhooks", "linux && ! testhooks", "(!testhooks) || windows"):
        if no_hooks_test_names(f"//go:build {constraint}\n\n{declaration}", "testhooks") != {"TestProduction"}:
            problems.append(f"production names control: a //go:build {constraint} test was not read as !testhooks")
    for text in ("//go:build testhooks\n\n" + declaration, "//go:build !testhooksx\n\n" + declaration, declaration):
        if no_hooks_test_names(text, "testhooks"):
            problems.append("production names negative control: a test outside a !testhooks file was read as one")
    # A !testhooks test listed nowhere is read and refused with its parameter named other or _ or
    # unnamed, and with its signature split by tabs, newlines, a comment and a trailing comma.
    for form in ("func TestUnlisted(other *testing.T) {}", "func TestUnlisted(_ *testing.T) {}",
                 "func TestUnlisted(*testing.T) {}", "func\tTestUnlisted(\n\t_ *testing.T,\n) {\n}",
                 "\tfunc TestUnlisted(\n\tother /* the test */ *testing.T,\n)\t{}"):
        names = no_hooks_test_names(f"//go:build !testhooks\n\npackage main\n\n{form}\n", "testhooks")
        scanned = [(package, nohooks_file, name) for name in names]
        if names != {"TestUnlisted"} or not any(
                "-run is missing TestUnlisted" in p
                for p in production_name_problems(declared, declared, declarations, scanned, {package}, {})):
            problems.append(f"production names negative control: the !testhooks test {form!r} was skipped")
    for imports, form, name in [
        ('import "testing"', "func Test(other *testing.T) {}", "Test"),
        ('import tst "testing"', "func TestAlias(other *tst.T) {}", "TestAlias"),
        ('import (\n tst `testing`\n)', "func TestAlias(\n other *\n tst.\n T,\n) {}", "TestAlias"),
        ('import . "testing"', "func TestDot(_ *T) {}", "TestDot"),
        ('import "testing"', "func Test1(*testing.T) {}", "Test1"),
        ('import "testing"', "func Testǅ(other *testing.T) {}", "Testǅ"),
    ]:
        text = f"//go:build !testhooks\n\npackage main\n\n{imports}\n\n{form}\n"
        names = no_hooks_test_names(text, "testhooks")
        scanned = [(package, nohooks_file, test) for test in names]
        refused = production_name_problems(declared, declared, declarations, scanned, {package}, {})
        if names != {name} or production_test_names(text, "testhooks") != {name} or not all(
                any(f"{where} is missing {name} of !testhooks file" in p for p in refused)
                for where in ("production_tests -run", "production pass-check")):
            problems.append(f"production names negative control: the discovered test {form!r} evaded either list")
    for text in ("func (s *suite) TestHidden(other *testing.T) {}\n",
                 "/*\nfunc TestHidden(\n\t_ *testing.T,\n) {}\n*/\n",
                 "// func TestHidden(other *testing.T) {}\n",
                 'var example = "func TestHidden(_ *testing.T) {}"\n',
                 "func Testlower(other *testing.T) {}\n",
                 "func Testé(other *testing.T) {}\n",
                 "var example = `\nfunc TestHidden(\n\tother *testing.T,\n) {}\n`\n"):
        if no_hooks_test_names("//go:build !testhooks\n\n" + text, "testhooks"):
            problems.append(f"production names negative control: the method or non-code {text!r} was read as a test")
    for text in ("//go:build testhooks\n\n" + declaration, f"/*\n{declaration}*/\n",
                 f"var example = `\n{declaration}`\n"):
        if production_test_names(text, "testhooks"):
            problems.append("production names negative control: a hook-only or non-code declaration was accepted")
    for script, expected in [
        ("(cd packages/envoy && go test -c ./cmd/dispatch)", "packages/envoy"),
        ('go -C "$dir" test .', None),
        ("go -C packages/envoy/infra vet ./...", "packages/envoy/infra"),
    ]:
        rows = list(go_lines_by_directory(".", script))
        if len(rows) != 1 or rows[0][0] != expected:
            problems.append(f"testhooks directory control: {script} did not resolve to {expected}")
    if line_tags("go test -tags testhooks -tags other ./...") != frozenset({"other"}):
        problems.append("testhooks negative control: an earlier Go -tags hid the last value")
    if line_tags('go test -tags "$tags" ./...') is not None:
        problems.append("testhooks negative control: shell-expanded tags were treated as known")
    darwin = """\
flags=$(python3 ../../.github/scripts/go_build_tags.py . darwin arm64)
while IFS= read -r flag; do
  echo "Vetting for darwin with $flag"
  GOOS=darwin GOARCH=arm64 go vet "$flag" ./...
done <<< "$flags"
"""
    linux = darwin.replace("darwin", "linux").replace("arm64", '"$goarch"')
    for platform, script in (("Darwin", darwin), ("Linux", linux)):
        rows = list(go_lines_by_directory("packages/envoy", script))
        if len(rows) != 1 or not rows[0][2]:
            problems.append(f"testhooks {platform} control: the complete generated vet was not read")
        # Filtering the generator down to positive testhooks sets would drop !testhooks files.
        for changed in (script.replace(")", " | grep testhooks)", 1),
                        script.replace('go vet "$flag"', "go vet -tags testhooks")):
            rows = list(go_lines_by_directory("packages/envoy", changed))
            if len(rows) != 1 or rows[0][2]:
                problems.append(f"testhooks {platform} negative control: a vet that lost generated sets kept the exception")
    # A hand-written Linux vet beside the generated loop is a command of its own: the exception
    # covers the loop's vet alone, so the guard names the hand-written one.
    hand = 'GOOS=linux GOARCH="$goarch" go vet ./...'
    rows = list(go_lines_by_directory("packages/envoy", linux + hand + "\n"))
    if [line for _, line, generated in rows if not generated] != [hand]:
        problems.append("testhooks Linux negative control: a hand-written vet beside the generated loop kept the exception")
    # The Darwin vet runs cmd/vet through go-vet-tool.sh (GO_VET_TOOL, -vettool): that loop is the
    # generated vet too, and a hand-written vet of that shape beside it is still named.
    tool = 'GO_VET_TOOL="$tool" go vet -vettool=../../.github/scripts/go-vet-tool.sh'
    darwin_tool = "tool=$(go env GOTOOLDIR)/vet\n" + darwin.replace('go vet "$flag"', tool + ' "$flag"')
    rows = list(go_lines_by_directory("packages/envoy", darwin_tool))
    if len(rows) != 1 or not rows[0][2]:
        problems.append("testhooks Darwin -vettool control: the complete generated vet was not read")
    rows = list(go_lines_by_directory("packages/envoy", darwin_tool.replace(tool + ' "$flag"', tool + " -tags testhooks")))
    if len(rows) != 1 or rows[0][2]:
        problems.append("testhooks Darwin -vettool negative control: a vet that lost generated sets kept the exception")
    hand = "GOOS=darwin GOARCH=arm64 " + tool + " ./..."
    rows = list(go_lines_by_directory("packages/envoy", darwin_tool + hand + "\n"))
    if [line for _, line, generated in rows if not generated] != [hand]:
        problems.append("testhooks Darwin -vettool negative control: a hand-written vet beside the generated loop kept the exception")
    linux_race = """\
races=$(python3 ../../.github/scripts/go_build_tags.py --race . linux "$goarch")
if [ -n "$races" ]; then
  while read -ra line; do
    echo "Vetting for linux under -race with ${line[*]}"
    CGO_ENABLED=1 GOOS=linux GOARCH="$goarch" go vet -race "${line[@]}"
  done <<< "$races"
fi
"""
    rows = list(go_lines_by_directory("packages/envoy", linux_race))
    if len(rows) != 1 or not rows[0][2]:
        problems.append("testhooks Linux race control: the complete generated vet was not read")
    for changed in (linux_race.replace(" --race .", " ."),
                    linux_race.replace('go vet -race "${line[@]}"', "go vet -race -tags testhooks ./...")):
        rows = list(go_lines_by_directory("packages/envoy", changed))
        if len(rows) != 1 or rows[0][2]:
            problems.append("testhooks Linux race negative control: a vet that lost generated sets kept the exception")


# --- what a job's steps read ------------------------------------------------------------------

TOKEN = re.compile(r"[A-Za-z0-9_.@%+/-]+")
# The words a step or script builds a path from its own directory with: an action's
# $GITHUB_ACTION_PATH (or ${{ github.action_path }}), and a script's $script_dir, which every
# script here sets to its own directory (script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)).
OWN_DIRECTORY = re.compile(
    r"\$\{\{\s*github\.action_path\s*\}\}|\$\{GITHUB_ACTION_PATH\}|\$GITHUB_ACTION_PATH\b|\$\{script_dir\}|\$script_dir\b"
)


def named_paths(text, directory=None, working_dir=None, files=None):
    """Each tracked file a text names. A path built from the text's own directory (directory, for
    an action's or a script's own lines) is joined to it, so $GITHUB_ACTION_PATH/../../scripts/x.sh
    in .github/actions/a/action.yml names .github/scripts/x.sh. Where working_dir is given (a step's
    working-directory:), a relative path is also resolved against it (so `gen/differential.sh` in
    packages/envoy/internal/dispatch/pmdoc names packages/envoy/internal/dispatch/pmdoc/gen/differential.sh).
    Any other path-like word names the longest end of it, cut at a slash, that git tracks (so
    ../../.github/scripts/x.py names .github/scripts/x.py), and a tracked dot-file at the root
    named alone names itself."""
    if directory is not None:
        text = OWN_DIRECTORY.sub(lambda _: directory, text)
    tracked_files = tracked() if files is None else files
    found = set()
    for match in TOKEN.finditer(text):
        word = match.group(0).rstrip(".")
        if "/" not in word and not word.startswith("."):
            continue
        candidates = []
        if working_dir:
            candidates.append(os.path.normpath(os.path.join(working_dir, word)))
        candidates.append(os.path.normpath(word))
        candidates += [word[at + 1 :] for at, char in enumerate(word) if char == "/"]
        for candidate in candidates:
            candidate = candidate.removeprefix("./")
            if candidate in tracked_files:
                found.add(candidate)
                break
    return found


def without_comments(text):
    """A shell text less its comment lines: a comment says what a file is for, not what it reads."""
    return "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))


def code_text(path, dockerfile=None):
    """The lines of a script that are code: a comment line says what a file is for, not what it
    reads. Python is read as its string constants, less each docstring, and the module file of
    each import that is a file beside it (bun_test_run.py imports bun_test_record).
    A literal image caller reads only its own BUILT_IMAGES entry in ci_images.py."""
    text = Path(path).read_text(errors="replace")
    if path.endswith(".py"):
        import ast

        try:
            tree = ast.parse(text)
        except SyntaxError:
            return text
        if path == ".github/scripts/ci_images.py" and dockerfile is not None:
            for node in tree.body:
                if (
                    isinstance(node, ast.Assign)
                    and any(isinstance(target, ast.Name) and target.id == "BUILT_IMAGES" for target in node.targets)
                    and isinstance(node.value, ast.Dict)
                ):
                    entries = [
                        (key, value)
                        for key, value in zip(node.value.keys, node.value.values)
                        if not isinstance(key, ast.Constant) or key.value == dockerfile
                    ]
                    node.value.keys = [key for key, _ in entries]
                    node.value.values = [value for _, value in entries]
        docstrings = set()
        imported = []
        for node in ast.walk(tree):
            body = getattr(node, "body", None)
            if isinstance(body, list) and body and isinstance(body[0], ast.Expr):
                docstrings.add(id(body[0].value))
            if isinstance(node, ast.Import):
                imported += [alias.name for alias in node.names]
            elif isinstance(node, ast.ImportFrom) and node.module and not node.level:
                imported.append(node.module)
        modules = [os.path.join(os.path.dirname(path), name.replace(".", "/") + ".py") for name in imported]
        tracked_files = tracked()
        return "\n".join(
            [
                node.value
                for node in ast.walk(tree)
                if isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in docstrings
            ]
            + [module for module in modules if module in tracked_files]
        )
    if path.endswith((".yml", ".yaml")):
        try:
            return step_text(load(path))
        except yaml.YAMLError:
            return text
    if path.endswith((".md", ".txt")):
        return ""
    return without_comments(text)


def step_text(document):
    """The run:, with: and env: values of every step of a workflow or composite action."""
    parts = []
    holders = []
    if isinstance(document, dict):
        holders += [job for job in (document.get("jobs") or {}).values() if isinstance(job, dict)]
        if isinstance(document.get("runs"), dict):
            holders.append(document["runs"])
    for holder_ in holders:
        for step in holder_.get("steps") or []:
            if not isinstance(step, dict):
                continue
            if isinstance(step.get("run"), str):
                parts.append(without_comments(step["run"]))
            if isinstance(step.get("uses"), str):
                parts.append(step["uses"])
            for key in ("with", "env"):
                if isinstance(step.get(key), dict):
                    parts += [str(value) for value in step[key].values()]
    return "\n".join(parts)


def inner_jobs(path, caller):
    """The jobs of a called workflow that run for this caller: a job whose if: compares an input
    with values none of which is the caller's value for that input runs for another caller. A
    value the caller computes (${{ ... }}) may be any of them, so it skips no job."""
    given = {key: str(value) for key, value in (caller.get("with") or {}).items() if "${{" not in str(value)}
    for name, job in (load(path).get("jobs") or {}).items():
        condition = str(job.get("if") or "")
        skip = False
        for key, value in given.items():
            compared = re.findall(rf"inputs\.{re.escape(key)}\s*==\s*'([^']*)'", condition)
            if compared and value not in compared:
                skip = True
        if not skip:
            yield name, job


def job_steps(job):
    """Every step a job of ci.yaml runs, through each local workflow it calls."""
    uses = job.get("uses")
    if isinstance(uses, str) and uses.startswith("./"):
        for _, inner in inner_jobs(uses[2:], job):
            yield from job_steps(inner)
        return
    for step in job.get("steps") or []:
        if isinstance(step, dict):
            yield step


# A test file is the input of the test target that runs it (every-test-file-in-a-target holds each
# to one), not a step file: a step that runs a harness or a bun test runs that target.
TEST_FILE = re.compile(r"(\.test\.(sh|ts|tsx)|_test\.(go|py))$")


@cache
def step_files(name):
    """{file: why} for the files the steps of ci.yaml's job name read, each with its reason."""
    why: dict[str, str] = {}
    queue: list[str] = []

    def add(path, reason):
        if path not in why and not TEST_FILE.search(path):
            why[path] = reason
            if path.startswith((".github/scripts/", ".github/actions/")):
                queue.append(path)

    jobs, _, _ = ci_context()
    tracked_files = tracked()
    caller = jobs[name]
    dockerfile = (caller.get("with") or {}).get("dockerfile")
    if (
        caller.get("uses") != "./.github/workflows/ci-image-build.yaml"
        or not isinstance(dockerfile, str)
        or "${{" in dockerfile
    ):
        dockerfile = None

    def add_action(directory, reason):
        for path in sorted(tracked_files):
            if path.startswith(directory + "/"):
                add(path, reason)

    for step in job_steps(caller):
        uses = step.get("uses")
        if isinstance(uses, str) and uses.startswith("./"):
            add_action(uses[2:].rstrip("/"), f"its steps use {uses}")
        run = step.get("run")
        if isinstance(run, str):
            wd = step.get("working-directory")
            for path in named_paths(without_comments(run), working_dir=wd if isinstance(wd, str) else None):
                add(path, "a step runs or reads it")
        # A with: value that names a file hands it to the action (pull-test-images' consts) or keys
        # a cache on it (hashFiles of a toolchain pin): the step reads it.
        for value in (step.get("with") or {}).values() if isinstance(step.get("with"), dict) else ():
            for path in named_paths(str(value)):
                add(path, f"a step's with: names it ({uses or 'run'})")
    while queue:
        path = queue.pop()
        for named in named_paths(code_text(path, dockerfile), os.path.dirname(path)):
            add(named, f"{path} names it")
        if path.endswith(("action.yml", "action.yaml")):
            for step in (load(path).get("runs") or {}).get("steps") or []:
                uses = step.get("uses") if isinstance(step, dict) else None
                if isinstance(uses, str) and uses.startswith("./"):
                    add_action(uses[2:].rstrip("/"), f"{path} uses {uses}")
    return why


# --- the cases ----------------------------------------------------------------------------------


def every_job_has_a_class():
    envoy_build_tags()
    _, ci_classes, modelled = ci_context()
    native = ci_native()
    units_by_job = ci_units()
    configs = bazelrc_configs()
    named = set()
    # Two queries read every pattern of every unit: the tests and the rules of the whole graph. A
    # pattern they hold nothing for is asked of Bazel on its own, so what this case says of it is
    # what `bazel query` says (a test_suite's tests, a file, an error).
    every_test, every_rule = graph("tests(//...)"), graph("//...")
    for name, outputs in sorted(ci_classes["unclassified"].items()):
        problems.append(f"{name}: ci-ok reads no one class off its if:, which tests the outputs {', '.join(outputs) or 'none'}")
    for name in modelled:
        units = units_by_job.get(name) or {}
        if missing_execution_unit(name, units, native):
            problems.append(f"{name}: the output {ci_classes['selected_by'][name]} of changes selects it, and no configuration in .github/ci/configurations.json names {name}")
            continue
        if not units:
            continue
        steps_target = f"//.github/ci/jobs:{name}_steps"
        for unit, entry in sorted(units.items()):
            steps = [step for run in entry["runs"] for step in run["steps"]]
            for step in steps:
                for flag in expanded_flags(step["flags"]):
                    if flag.startswith("--config="):
                        config = flag.split("=", 1)[1]
                        named.add(config)
                        if config not in configs:
                            problems.append(f"{name}/{unit}: a bazel-test step of it names --config={config}, which is no config of .bazelrc")
            # A unit a bazel test step runs holds tests; one only a build step or no step runs
            # (a step gate's unit) holds targets.
            tested = any(step["command"] == "test" for step in steps)
            for pattern in entry["patterns"]:
                if pattern.startswith("-"):
                    continue
                wants_tests = tested and pattern != steps_target
                universe = every_test if wants_tests else every_rule
                if universe is not None and universe.names(pattern):
                    continue
                found, error = query(f'tests("{pattern}")' if wants_tests else f'"{pattern}"')
                what = "test target" if wants_tests else "target"
                if found is None:
                    problems.append(f"{name}/{unit}: its pattern {pattern} fails: {error}")
                elif not found:
                    problems.append(f"{name}/{unit}: its pattern {pattern} matches no {what}")
    for config in sorted(configs - {"ci"} - named):
        problems.append(f".bazelrc: no bazel-test step of a unit names the config {config} in its flags, so no job runs the tests it builds")


def closures(roots):
    """{root: the labels kind("source file", deps(root)) prints} for each target of roots, read
    off two queries, the graph of deps(roots) and the source files in it, rather than one query a
    root. None when a query fails."""
    if not roots:
        return {}
    run = subprocess.run([BAZEL, "query", "--output=graph", "--nograph:factored", f"deps({' + '.join(roots)})"], capture_output=True, text=True)
    files, _ = query(f'kind("source file", deps({" + ".join(roots)}))')
    if run.returncode != 0 or files is None:
        return None
    edges = {}
    for line in run.stdout.splitlines():
        match = re.match(r'\s*"([^"]+)"\s*->\s*"([^"]+)"', line)
        if match:
            edges.setdefault(match.group(1), []).append(match.group(2))
    files = set(files)
    held = {}
    for root in roots:
        seen, stack = {root}, [root]
        while stack:
            for child in edges.get(stack.pop(), ()):
                if child not in seen:
                    seen.add(child)
                    stack.append(child)
        held[root] = seen & files
    return held


@cache
def jobs_package():
    package, error = query("//.github/ci/jobs:all")
    return set(package or []), error


@cache
def step_closures():
    _, _, modelled = ci_context()
    declared, _ = jobs_package()
    return closures(sorted(f"//.github/ci/jobs:{name}_steps" for name in modelled if f"//.github/ci/jobs:{name}_steps" in declared))


def every_step_file_declared():
    _, _, modelled = ci_context()
    declared, error = jobs_package()
    reached = step_closures()
    for name in modelled:
        target = f"//.github/ci/jobs:{name}_steps"
        if target not in declared:
            problems.append(f"{name}: no target {target} holds the files its own steps read ({error or 'no such target'})")
            continue
        if reached is not None:
            sources = reached[target]
        else:
            sources, query_error = query(f'kind("source file", deps({target}))')
            if sources is None:
                problems.append(f"{name}: bazel query of {target} fails: {query_error}")
                continue
        held = {path_of(label) for label in sources}
        for path, reason in sorted(step_files(name).items()):
            if path not in held:
                problems.append(f"{name}: {path} is no source file of {target} ({reason})")
    # A workflow file is a step file of the jobs it defines or that call it. A _steps target that
    # holds every workflow file (//:github_workflows) makes a change to any one called workflow
    # start that job whole; envoy-go-build's steps read every workflow, and no other job's do.
    whole, error = query("attr(name, '_steps$', rdeps(//.github/ci/jobs:all, //:github_workflows))")
    if whole is None:
        problems.append(f"the query of the _steps targets that hold every workflow file fails: {error}")
        return
    for label in sorted(set(whole) - {"//.github/ci/jobs:envoy-go-build_steps"}):
        problems.append(f"{label} holds every workflow file (//:github_workflows), so a change to any "
                        "called workflow starts its job whole: declare the workflow files its steps read")


@cache
def _bun_targets_raw():
    found, error = query(BUN_TARGETS)
    if found is None:
        return None, f"the Bun test targets cannot be listed: {error}"
    if not found:
        return None, f"no test target runs {BUN_RUNNER}, so no Bun test target exists"
    return found, None


def bun_targets():
    found, error = _bun_targets_raw()
    if error:
        problems.append(error)
    return found


def held_by(inputs, universe, what):
    """Each path of inputs is an input of every target of universe. One query asks it of every
    path at once; only where some target misses one does a query a path say which."""
    tracked_files = tracked()
    matched = []
    for path in inputs:
        if path not in tracked_files:
            problems.append(f"{path}: git tracks no such file")
            continue
        matched.append(path)
    if not matched:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label_of(path)}")' for path in matched)
    missing, _ = query(f"let u = {universe} in $u except ({every})")
    if missing == []:
        return
    for path in matched:
        label = label_of(path)
        missing, error = query(f'({universe}) except rdeps({universe}, "{label}")')
        if missing is None:
            problems.append(f"{path}: rdeps of {label} fails: {error}")
        for target in missing or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def f1(name):
    """Fixture bazel/testdata/f1/<name>: bazel-diff's answer for its change names each test its
    expect lines list, the tests that read the changed file at the commit it was captured at."""
    path = F1 / name
    if not path.is_file():
        problems.append(f"{path}: no such fixture (bazel-diff's answer for a scratch change)")
        return
    lines = path.read_text().splitlines()
    changed = next((line.split(":", 1)[1].strip() for line in lines if line.startswith("# changed:")), None)
    if not changed:
        problems.append(f"{path}: no '# changed: <path>' line says which file its change edits")
        return
    if changed not in tracked():
        problems.append(f"{path}: its change edits {changed}, which git tracks no more: capture it again over a file that is")
    expected = {line.split(":", 1)[1].strip() for line in lines if line.startswith("# expect:")}
    answered = {line.strip() for line in lines if line.strip() and not line.startswith("#")}
    if not expected:
        problems.append(f"{path}: no '# expect: <label>' line names a test the change to {changed} must reach, which tests nothing")
    for target in sorted(expected - answered):
        problems.append(f"{path}: bazel-diff's answer for the change to {changed} does not name {target}")


def workspace_inputs():
    root = json.loads(Path("package.json").read_text())
    inputs = ["bun.lock", "package.json"]
    for workspace in root.get("workspaces") or []:
        manifest = f"{workspace}/package.json"
        inputs.append(manifest)
        data = json.loads(Path(manifest).read_text()) if Path(manifest).is_file() else {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    inputs += sorted(path for path in tracked() if path.startswith("patches/"))
    return inputs


def lock_inputs():
    targets = bun_targets()
    if targets is not None:
        # A target that runs with no install (bun-no-install) reads no manifest or lock file.
        held_by(workspace_inputs(), f'{BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...))', "every Bun test target that installs")
    f1("go-sum.txt")
    f1("module-bazel-lock.txt")


def pin_inputs():
    _, _, modelled = ci_context()
    units_by_job = ci_units()
    native = ci_native()
    held_by([".bazelversion", ".bazelrc"], "tests(//...)", "every test target")
    if bun_targets() is not None:
        held_by([".bun-version"], BUN_TARGETS, "every Bun test target")
    # Each pin's holders among the targets of every unit of the jobs that read it, in one query a
    # pin; each job's targets are its patterns read against the rules of the graph, so a job with
    # a holder costs no query. A job they find none for is asked of Bazel on its own, as the
    # message it gets says.
    rules = graph("//...")
    for pin in shell_pins():
        readers = {}
        for name in modelled:
            if pin not in step_files(name):
                continue
            units = units_by_job.get(name) or {}
            if missing_execution_unit(name, units, native):
                problems.append(f"{name}: its steps read {pin}, and it has no unit whose target could hold it")
                continue
            readers[name] = pin_targets(name, units, native)
        if not readers:
            continue
        holders, _ = query(f'rdeps({" + ".join(readers.values())}, "{label_of(pin)}")')
        holder_set = set(holders) if holders is not None else None
        for name, targets in readers.items():
            held = unit_targets(units_by_job.get(name, {}), rules)
            if name in native and held is not None:
                held.add(f"//.github/ci/jobs:{name}_steps")
            if holder_set is not None and held and held & holder_set:
                continue
            found, error = query(f'({targets}) intersect rdeps({targets}, "{label_of(pin)}")')
            if found is None:
                problems.append(f"{name}: rdeps of {pin} fails: {error}")
            elif not found:
                problems.append(f"{name}: its steps read {pin}, and no target of its units holds it")
    f1("go-work-go-line.txt")


# The test targets no unit holds whose test files a step of a job that runs on every change runs
# itself, each with that job and the file its step names: lint runs them on every change, so no
# unit needs to.
ALWAYS_RUN_STEPS = {
    "//scripts/e2e/lib:bun_test_worker_tar": ("lint", "scripts/e2e/lib/worker-tar.test.ts"),
}


def every_test_target_in_a_unit():
    units = ci_units()
    expressions = [f"tests({expression(entry['patterns'])})" for job in units.values() for entry in job.values()]
    if not expressions:
        problems.append(".github/ci/configurations.json names no configured population")
        return
    # A with_tools_test (bazel/tools/defs.bzl), an sh_test whose one src is with-tools.sh, runs the
    # test in its data, which is tagged manual so that no wildcard runs it alone: a unit that holds
    # the wrapper holds that test. No other test in a held test's data counts as held.
    held = " + ".join(expressions)
    wrappers = r'attr(srcs, "^\[//bazel/tools:with-tools\.sh\]$", $held)'
    unheld, error = query(f"let held = {held} in tests(//...) except ($held + tests(labels(data, {wrappers})))")
    if unheld is None:
        problems.append(f"the query of the test targets no unit holds fails: {error}")
        return
    coverage, checkout, native_rows, native = native_declarations()
    rules = coverage.query_rules("set(" + " ".join(unheld) + ")") if unheld else {}
    for label in sorted(unheld):
        if label in rules and prepared_native_target(label, rules[label], coverage, checkout, native_rows, native):
            continue
        held = ALWAYS_RUN_STEPS.get(label)
        if held is None:
            problems.append(f"{label}: no unit of any job holds it, so no job runs it")
            continue
        job, path = held
        if path not in Path(f".github/workflows/ci-job-{job}.yaml").read_text():
            problems.append(f"{label}: no unit holds it, and {job}'s steps no longer run {path}")
    for label in sorted(set(ALWAYS_RUN_STEPS) - set(unheld)):
        problems.append(f"{label}: a unit holds it now, so ALWAYS_RUN_STEPS names it for nothing")


# The directories a step of envoy-go-build reads whole, each with the step that reads it.
STEP_DIRECTORIES = {
    ".dispatch/architecture/": "its architecture-check step judges the action's default path, .dispatch/architecture",
    ".github/workflows/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ".github/actions/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ".github/scripts/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    "scripts/": "its spec-check guard step reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
}


def step_directories_declared():
    """A step that reads a directory reads every file under it, so a change to one must start the
    job: each file there is a source of the job's step target or of a test of its units.
    envoy-go-build's step "Check this repository's architecture notes" runs
    .github/actions/architecture-check with no path:, so it judges the action's default,
    .dispatch/architecture (action.yml, inputs.path.default), and its step "Check that no CI file
    of this repository compares the spec files" runs spec-check guard, which reads every regular
    file under .github/workflows, .github/actions, .github/scripts and scripts."""
    target = "//.github/ci/jobs:envoy-go-build_steps"
    units = ci_units().get("envoy-go-build") or {}
    holders = [f"tests({expression(entry['patterns'])})" for entry in units.values()] + [target]
    sources, error = query(f'kind("source file", deps({" + ".join(holders)}))')
    if sources is None:
        problems.append(f"envoy-go-build: bazel query of its targets' sources fails: {error}")
        return
    held = {path_of(label) for label in sources}
    files = tracked()
    # A directory REPO.bazel's ignore_directories names is outside the graph: no target can hold
    # its files, and bazel-diff sees no change to them.
    ignored = tuple(f"{entry}/" for entry in re.findall(r'^\s*"([^"*]+)",', Path("REPO.bazel").read_text(), re.M))
    for directory, why in STEP_DIRECTORIES.items():
        under = sorted(path for path in files if path.startswith(directory) and not path.startswith(ignored))
        if not under:
            problems.append(f"{directory}: git tracks no file there, so nothing here can be held")
            continue
        missing = [path for path in under if path not in held]
        for path in missing[:5]:
            problems.append(f"envoy-go-build: {path} is a source of neither {target} nor a test of its units, "
                            f"so a change to it starts no envoy-go-build, which reads it ({why})")
        if len(missing) > 5:
            problems.append(f"envoy-go-build: and {len(missing) - 5} more files under {directory}")


def ignored_directories_untracked():
    """No file git tracks is under a directory REPO.bazel's ignore_directories names: Bazel reads
    no file there, so no target can hold one and bazel-diff sees no change to it, and a step or a
    test that reads it (spec-check guard's walk of scripts, api_repository_walk_test's of every
    tracked Go and TypeScript file) would not start for a change to it. An entry is a glob
    pattern over directories, where ** matches any number of them."""
    entries = re.findall(r'^\s*"([^"]+)",', Path("REPO.bazel").read_text(), re.M)
    if not entries:
        problems.append("REPO.bazel: no ignore_directories entry read, so this case checks nothing")
    files = sorted(tracked())
    for entry in entries:
        pattern = re.compile(re.escape(entry).replace(r"\*\*/", "(?:[^/]+/)*").replace(r"\*", "[^/]*") + "/")
        under = [path for path in files if pattern.match(path)]
        for path in under[:5]:
            problems.append(f"REPO.bazel: ignore_directories names {entry}, and git tracks {path} there, so no "
                            "target holds it and a change to it starts no job: take the entry out, and keep "
                            "Gazelle off a Go module there with a gazelle:exclude directive in //:BUILD.bazel")
        if len(under) > 5:
            problems.append(f"REPO.bazel: and {len(under) - 5} more files git tracks under {entry}")


CASES = {
    "every-job-has-a-class": every_job_has_a_class,
    "envoy-build-tags": envoy_build_tags,
    "every-step-file-declared": every_step_file_declared,
    "every-test-target-in-a-unit": every_test_target_in_a_unit,
    "lock-inputs": lock_inputs,
    "pin-inputs": pin_inputs,
    "step-directories-declared": step_directories_declared,
    "ignored-directories-untracked": ignored_directories_untracked,
}
for mode in modes:
    os.environ["CI_BAZEL_JOBS_CASE"] = mode
    started = monotonic()
    print(f"timing: case {mode} start", file=timing, flush=True)
    try:
        problems.clear()
        CASES[mode]()
        (out_dir / f"{mode}.out").write_text("\n".join(problems) + ("\n" if problems else ""))
        (out_dir / f"{mode}.status").write_text("1" if problems else "0")
    finally:
        print(f"timing: case {mode} elapsed={monotonic() - started:.3f}s", file=timing, flush=True)
PY

# bazel/tree_aggregates.py's nested(), imported and run over a scratch tree in which d holds a
# go.mod (the module whose directory the aggregate is for), d/n holds one (a module of its own
# below d), and d/a/b holds none: each row is a package and its answer.
read -r -d '' NESTED <<'PY' || true
import sys
import tempfile
from pathlib import Path

sys.path[:0] = ["bazel"]
from tree_aggregates import nested  # noqa: E402

ROWS = [
    ("d", False, "the directory itself, whose go.mod is its own module's"),
    ("d/a/b", False, "a package with no go.mod between it and the directory"),
    ("d/n", True, "a package that holds a go.mod of its own"),
    ("d/n/p", True, "a package below a go.mod under the directory"),
]
failed = False
with tempfile.TemporaryDirectory() as root:
    for directory in ("d/a/b", "d/n/p"):
        Path(root, directory).mkdir(parents=True)
    for module in ("d", "d/n"):
        Path(root, module, "go.mod").write_text("module example.com/m\n")
    for package, want, what in ROWS:
        got = nested(f"{root}/d", f"{root}/{package}")
        if got != want:
            print(f"bazel/tree_aggregates.py: nested(d, {package}) is {got}, not {want}: {what}")
            failed = True
sys.exit(1 if failed else 0)
PY

# tree_aggregates_complete: NESTED's rows, then bazel/tree-aggregates.sh --check; fails when either
# fails.
tree_aggregates_complete() {
  local status=0
  env PYTHONDONTWRITEBYTECODE=1 python3 -c "$NESTED" || status=1
  bazel/tree-aggregates.sh --check || status=1
  return "$status"
}

# run_case <case> <command…>: runs one case, prints what it found, and counts it.
run_case() {
  local name=$1 out status started
  shift
  local -x CI_BAZEL_JOBS_CASE=$name
  echo "case: $name"
  started=$(monotonic)
  echo "timing: case $name start" >&2
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  report_duration "case $name" "$started"
  if [ -n "$out" ]; then
    sed 's/^/    /' <<< "$out"
  fi
  check "$name" "$(is "$status" 0)"
}

cases=("$@")
if [ "${#cases[@]}" -eq 0 ]; then
  cases=(every-job-has-a-class every-step-file-declared step-directories-declared ignored-directories-untracked every-test-target-in-a-unit every-test-file-in-a-target tree-aggregates-complete lock-inputs pin-inputs go-name-lists)
fi

py_cases=()
for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target | tree-aggregates-complete | go-name-lists) ;;
    envoy-build-tags | every-job-has-a-class | every-step-file-declared | every-test-target-in-a-unit | ignored-directories-untracked | lock-inputs | pin-inputs | step-directories-declared)
      py_cases+=("$name")
      ;;
    *)
      echo "unknown case: $name" >&2
      exit 2
      ;;
  esac
done

py_dir=$(mktemp -d)
trap 'rm -rf "$py_dir"' EXIT
# A separate pipe keeps timing live even when a reader captures both of Bazel's output streams.
# Keep one writer open until exit, then drain the reader before removing the scratch directory.
export CI_BAZEL_JOBS_TIMING_PIPE="$py_dir/timing"
mkfifo "$CI_BAZEL_JOBS_TIMING_PIPE"
cat "$CI_BAZEL_JOBS_TIMING_PIPE" >&2 &
timing_pid=$!
exec {timing_fd}>"$CI_BAZEL_JOBS_TIMING_PIPE"
trap 'exec {timing_fd}>&-; wait "$timing_pid" || true; rm -rf "$py_dir"' EXIT

# All helpers already honor BAZEL. This temporary wrapper times their calls without buffering or
# changing the real command's stdin, stdout or stderr, and without changing its cache options.
export CI_BAZEL_JOBS_REAL_BAZEL=$BAZEL
cat > "$py_dir/bazel" <<'PY'
#!/usr/bin/env python3
import os
import shlex
import signal
import subprocess
import sys
from pathlib import Path
from time import monotonic

command = [os.environ["CI_BAZEL_JOBS_REAL_BAZEL"], *sys.argv[1:]]
identity = f"bazel[{os.getpid()}] case={os.environ['CI_BAZEL_JOBS_CASE']}"
details = f"command={shlex.join(command)}"
for argument in sys.argv[1:]:
    if argument.startswith("--query_file="):
        details += f" query={Path(argument.split('=', 1)[1]).read_text().strip()!r}"
status = None
with open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1) as timing:
    started = monotonic()
    print(f"timing: {identity} start {details}", file=timing, flush=True)
    try:
        status = subprocess.call(command)
    finally:
        print(f"timing: {identity} elapsed={monotonic() - started:.3f}s exit={status}", file=timing, flush=True)
if status < 0:
    if -status not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(-status, signal.SIG_DFL)
    os.kill(os.getpid(), -status)
sys.exit(status)
PY
chmod +x "$py_dir/bazel"
export BAZEL="$py_dir/bazel"
report_duration startup "$harness_started"
py_err=""
if [ "${#py_cases[@]}" -gt 0 ]; then
  batch_started=$(monotonic)
  echo "timing: shared-python-batch start" >&2
  # All requested Python cases run in one process, sharing tracked files, units, step files and
  # graph queries; PYTHONDONTWRITEBYTECODE leaves no __pycache__ in .github/scripts or bazel.
  py_err=$(env PYTHONDONTWRITEBYTECODE=1 python3 -u -c "$PROGRAM" "$py_dir" "${py_cases[@]}" 2>&1) || true
  report_duration shared-python-batch "$batch_started"
fi

for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target) run_case "$name" bazel/test-inventory.sh ;;
    tree-aggregates-complete) run_case "$name" tree_aggregates_complete ;;
    go-name-lists) run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py ;;
    envoy-build-tags | every-job-has-a-class | every-step-file-declared | every-test-target-in-a-unit | ignored-directories-untracked | lock-inputs | pin-inputs | step-directories-declared)
      echo "case: $name"
      if [ -f "$py_dir/$name.status" ]; then
        out=$(cat "$py_dir/$name.out")
        status=$(cat "$py_dir/$name.status")
      else
        out=$py_err
        status=1
      fi
      if [ -n "$out" ]; then
        sed 's/^/    /' <<< "$out"
      fi
      check "$name" "$(is "$status" 0)"
      ;;
  esac
done

report_duration total "$harness_started"
summary "ci-bazel-jobs: the jobs of ci.yaml and the inputs of their Bazel targets"
