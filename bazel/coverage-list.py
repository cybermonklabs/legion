#!/usr/bin/env python3
"""The tests one run of ci.yaml ran, the tests the head's Bazel targets hold, and whether each test
of the first list is in the second (the check that no test is lost when the jobs choose their work
through Bazel).

    coverage-list.py --from-run <dir> [--root <checkout>]
    coverage-list.py --from-bep <dir> --run <id> [--root <checkout>] [--units <file>]
    coverage-list.py --from-graph [--root <checkout>] [--units <file>]
    coverage-list.py --compare <run list> <head list> [--root <checkout>]

Each list is one test a line, four tab-separated fields: its kind, the test, where it ran or is
held, and a detail. A test is, by kind:

    go       a Go package with its tag set and race flag: `<dir> tags=<a,b or -> race=<on|off>`,
             <dir> the package's directory from the root of the checkout
    bun      a Bun test file, its path from the root
    browser  a Playwright spec file and project: `<path> project=<project>`
    harness  a shell harness, or another file a job's harness pool ran, by its path
    python   a Python unittest test, `<module>.<Class>.<test>`
    lake     a Lake build target, by its name in the lakefile
    step     a step of a job, by its name (the job's other steps, and the steps no shape below reads)

In a run's list the third field is the ci.yaml job id of the job that ran the test, and the fourth
the job's name or the file that recorded the test. In the head's list the third field is the
`<job>/<unit>` that runs the target, the test job of its class and the class (test-arm64/arm64,
test-x86_64/x86_64, test-browser/browser, as .github/scripts/ci-targets/targets.py names them), or
the job id of a job whose own steps run the test, and the fourth the target's label; a `job` line
names each job of the head's ci.yaml that runs in a merge group, with why (its units, or its own
steps). A test target that no unit names runs in no job: --from-graph lists it on a `target` line,
and each test it holds, with `no-unit` as the third field, which holds nothing in --compare.

--from-run <dir>: the run's list, from what `gh run download` and `gh api` put in <dir> (the five
output shapes of the CI before Bazel chose the jobs' work):
  (a) jobs-steps.json, `gh api 'repos/<repo>/actions/runs/<id>/jobs?filter=latest&per_page=100'
      --paginate` (one JSON page after another): every step that ran, as a `step` test of its job.
      A step the runner names itself (Set up job, Complete job, Initialize and Stop containers,
      Post ..., Run <action>@<ref>, Run ./.github/actions/...) is the runner's work, not the job's,
      and is left out. A job's id in ci.yaml is its name up to ` / ` (a job of a workflow ci.yaml
      calls is `<caller> / <callee>`), less a ` (...)` its name: adds (`pr-title (schedule)`).
      A step is held at the head by its job: a step's work has no file the comparison can follow,
      so its job holds it, and the shapes below hold the tests inside the steps one by one.
  (b) go-test-events-<job id>/*.jsonl, `-p 'go-test-events-*'` (`go test -json`): each package
      that ran a test, or failed with none (a build failure). A package whose only event is a skip
      ran nothing (`[no test files]`) and is left out. The import path is read as a directory of
      the checkout through the go.mod files under --root (the longest module path that prefixes
      it); one no module holds stays an import path, which the head deleted. `go test -json`
      records neither the tags nor -race, so both are read off what else says so:
        tags  the tags the `//go:build` line of the checkout's test file declaring a test the
              package ran names un-negated (a test declared in two files counts the tags both
              name), but the names the toolchain sets itself (GOOS, GOARCH, unix, cgo, race, ...:
              GO_OWN_NAMES): a tagged file's tests run under that tag only, so a test of it ran
              under the tag; and the tags the script that wrote the file passes whichever tests
              ran (STEM_TAGS: forced-order.sh's odatrace). Every tag is in the key, so a run under
              a tag no go_test of the head runs with, as odatrace is, is held only by a harness
              that runs go test with flags of its own (--compare).
        race  from the names the old workflows gave the files, since a race build writes the same
              events: the stems the -race runs wrote (RACE_STEMS; forced-order.sh always passes
              -race), and any other file of a job whose name has the word race but those whose stem
              starts with race-impossible (what the race build cannot run, run plain).
  (c) bun-test-reports-<job id>/, `-p 'bun-test-reports-*'`: each JUnit report <path>/<name>.xml
      (bun_test_run.py), whose <path> is the directory bun ran in, and each `file` of a testsuite
      is a test file from there. Its `<name>.xml.run` marker holds the command and its
      `<name>.xml.exit` the status and error count: bun's report leaves out a file that did not
      load, so a report with no .exit, an error count other than 0, no XML or an XML that does not
      parse is an unreadable record, and the list is incomplete.
  (d) harness-times-<job id>/, `-p 'harness-times-*'` (the old harness pool): each entry NNN's
      NNN.name holds the name the pool started it under, the file it ran from the job's working
      directory, and its part; a TypeScript file there (bun_test_run.py ran it) is a Bun test
      file, any other file a harness. An entry that names a directory (`scripts/approve/`) is a
      `bun test` of the directory, whose report (c) names each of its files, so it is no test of
      its own. The directory's `judged` holds the number of entries, and a count that differs is
      an unreadable record.
  (e) each `*.log` at the top of <dir>, every job's log, `gh run view <id> --job <job id> --log`
      (`<job>\\t<step>\\t<time> <line>`), a step at a time from its `##[group]Run` line: the
      script its cyan lines show and its env's GOFLAGS, then its output.
        python3 -m unittest  each `<test> (<module>.<Class>.<test>) ...` line, a python test, its
              outcome (ok, FAIL, ERROR, skipped, expected failure, unexpected success) on that
              line or after the test's own output, and `Ran <n> tests in`, which the tests and
              their outcomes must both count;
        lake build  each `Built «<name>»:exe` line (or Replayed), the Lake executable it built,
              and each `Built <module>` of a module that is a lean_lib's name in a lakefile of
              the checkout, that library (its root module, by Lake's default; Lake prints no
              line of a library itself);
        go test without -json, which writes no events file  each package of its `ok`/`FAIL`
              lines, under the -tags and -race its command and GOFLAGS give; a step whose go
              test commands differ in those, or one that also writes -json, is an unreadable
              record;
        bun_test_run.py <name>  each `##[group]<file>:` header bun printed, a Bun test file
              from the directory of the job's report <name>.xml (c), which leaves out a file
              with no test case;
        and each *.test.sh file the script runs by its path (a command of its own, or the
              script bash or sh runs; not one it only names, as the old pool's arguments
              do), a harness, by its path from the step's working directory, as the pool's are.
      A harness the pool's entries name, or a file a report names, keeps that record's line.
  It exits 1, after the list, when a record is unreadable.

--from-bep <dir> --run <id>: the head's list from a run under Bazel, from what `gh run download
<id> -p 'bazel-bep-*' -p ci-targets` put in <dir>: ci-targets/selection.json, the targets job's
manifest, which says which legs that run's route started (.github/scripts/leg_selection.py), and
each started leg's bazel-bep-<job>-<leg> artifact, its ordinary/bep.json and, where the leg ran
the daily fresh pair, its fresh/bep.json, its job read against the units (a job id holds dashes)
and its unit the job's one unit. The manifest must name the run `--run` names. Every started leg
owes its artifact and, in it, its ordinary invocation, with a test result for each label of its
part, or the empty-part record of a leg that ran no test; a leg short of any of these, and an
artifact of a leg the run did not start, are refused as UNKNOWN rather than left out, since the
list would be partial. Its testResult events are the targets the leg ran; its canonical
command line, which holds the build settings each --config expands to
(`--@@rules_go+//go/config:race=true`), says the tags and race those Go targets ran under, with
each target's own gotags and race. The tests each target holds are read from the head's graph, as
--from-graph reads them (`bazel query` of those labels and of the inner tests in their data).

--from-graph: the head's list from its graph, in one query: `bazel query
--output=streamed_jsonproto 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))'`
(each test target's srcs, data, args, tags, gotags and race), without the test executables a
rig_binaries collector gives the skill-scenario rig, which runs them with its own selection and CI's
selection leaves out. Each test but a wrapper's inner test (tagged ci-inner, which only its public
test runs) and a service owner's internal tests (tagged ci-service-inner) is in the unit of its
class: browser, x86_64 without browser, and arm64 the rest, each run by the test job of that class
with no flags of its own.
A target holds what it runs. A wrapper whose data holds an inner test that its args name
($(rootpath <inner>): a Go wrapper of bazel/go/defs.bzl, a two-build scenario of
packages/envoy/scripts/defs.bzl) runs that inner; a test given a deadline runs the src its args name
after the seconds, with the args after it (bazel/sh/defs.bzl, deadline_test); a service owner (a
service_test, or a timed_service_test with a deadline) runs the one inner test its data holds (a Go
test with services), or else the harness runner its data holds with its args (a harness_test with
services), and one with neither fails the list. Then, by its rule:
  go_test              its package, under each tag set and race flag its unit's steps give it
                       (the configurations of .bazelrc its --config flags name, --config=ci among
                       them), its own gotags added, and its own race where it sets on or off;
  bun_test             (bazel/bun/runner.sh with --junit) the test files of its data its `bun test`
                       picks, as bun does: the words after `bun test`, through the package.json
                       script `bun run <script>` runs, are path filters from its directory;
  bun_script_test      (the runner without --junit: a build, typecheck or lint, which runs no test
                       file) each *.sh of its data its command or script runs, a harness;
  python-unittest.sh   each module its args name, in the directory they name;
  harness.sh,          the harness its args name (a *.test.ts there is a Bun file), and as `go-run`
  checkout.sh          each Go package its args name (`-C <module> ./<dir>/`, forced-order.sh's
                       form), which the harness tests with flags of its own; a step_test
                       (checkout.sh --in <dir> -- <command>) each *.sh, *.ts or *.py file its
                       command's words name from <dir>, and each browser test its Playwright
                       script lists;
  job-steps.sh         each test file among its job's step files, which run when the job does;
  any other sh_test    its srcs, the harness itself;
and any test target, each lean_exe and lean_lib of a lakefile in its data.
Each job of ci.yaml that runs in a merge group (its `if:` holds in a merge group's context, or
reads what this reader cannot settle) and runs no unit also holds the tests its own steps run,
through local workflow calls with their typed inputs.
Native Go-leg commands run their real go_legs.py lister for every full-inventory leg, with the
command's build flags; a projected matrix uses the command's explicit full manifest count.
This includes packages the lister assigns to the last leg at run time.
Native Bun commands use their package.json script and path filters.
A native Playwright script runs `bun run <script> --list --reporter=json` to read its files and
projects from Playwright itself, listed as `browser` tests.
--units reads the units from a JSON file instead ({job: {unit: {patterns, runs: [{steps:
[{flags}]}]}}}).

--compare <run list> <head list>: each test of the run, one a line: `held` with the head's holders
(`<job>/<unit> <label>`, or the job), `deleted` with the reason, where the head has no such file,
Go test package, python test or Lake target (a test the head deleted is not lost),
or `MISSING` with the reason: a test that no target of a unit holds and no job that runs in every
merge group runs, one held only by a target no unit names among them, and a step whose job the
head does not run. A harness the pool named from its working directory is held by a head
harness whose path ends in it. A Go package that no go_test of a unit runs under the run's tags
and race is held by a harness that tests it with flags of its own (`go-run`), as forced-order.sh's
runs were and are. A python test is held by a target that runs its module, and deleted where no
module of that name in the checkout declares its class and test. Then one line of counts; exit 1
when any test is MISSING.

Both lists read the checkout at --root (default: the root this script is in), which is the head the
comparison is about. BAZEL names the Bazel command (default: bazel). Its harnesses are
bazel/coverage-list.test.sh and, for --from-bep and the graph's wrappers,
bazel/coverage-list-bep.test.sh; how to run it on a scheduled run is in
.github/ci-notes/ci-job-targets.md#reading-a-scheduled-runs-coverage.
"""

import argparse
import json
import os
import re
import shlex
import subprocess
import sys
import xml.etree.ElementTree as ElementTree
from fnmatch import fnmatch
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parent / ".github" / "scripts")]
import bazel_patterns  # noqa: E402  (beside this script)
import leg_selection  # noqa: E402  (in .github/scripts, on the path above)
from bazel_patterns import Graph, expression, path_of  # noqa: E402

DEFAULT_ROOT = HERE.parent

# The stems of the events files the old workflows wrote from a -race run: go_legs.py's daemon and
# envoy race legs, race-unit.sh, race_memory.py, and forced-order.sh, which passes -race itself.
RACE_STEMS = ("daemon-race", "envoy-race", "race-unit", "race-memory", "forced-order")
RACE_IMPOSSIBLE = "race-impossible"
# The tags the script that wrote a stem's events passes go test itself, whichever test files ran:
# forced-order.sh's -tags odatrace.
STEM_TAGS = {"forced-order": ("odatrace",)}
# The names of a //go:build line the toolchain sets by itself, which no -tags gives: the target's
# GOOS and GOARCH (go/build's lists), unix, cgo, the compiler, -race and the sanitizers, a release,
# an experiment.
GO_OWN_NAMES = re.compile(
    r"aix|android|darwin|dragonfly|freebsd|hurd|illumos|ios|js|linux|nacl|netbsd|openbsd|plan9|solaris"
    r"|wasip1|windows|zos|386|amd64|amd64p32|arm|armbe|arm64|arm64be|loong64|mips|mipsle|mips64"
    r"|mips64le|mips64p32|mips64p32le|ppc|ppc64|ppc64le|riscv|riscv64|s390|s390x|sparc|sparc64|wasm"
    r"|unix|cgo|gc|gccgo|race|msan|asan|go1\.\d+|goexperiment\.\w+"
)

# The steps the runner names itself, around the job's own.
RUNNER_STEP = re.compile(
    r"Set up job|Complete job|Initialize containers|Stop containers|Post .+"
    r"|Run [\w.-]+/[\w./-]+@\S+|Run \./\.github/actions/\S+"
)

# rules_go's race and tags build settings, as .bazelrc writes them (`--@rules_go//...`) and as a
# BEP file's canonical command line does (`--@@rules_go+//...=true`).
GO_SETTING = re.compile(r"--@@?rules_go\+?//go/config:(race|tags)(?:=(.*))?")
BUN_RUNNER = "//bazel/bun:runner.sh"
PYTHON_UNITTEST = "//bazel/sh:python-unittest.sh"
HARNESS_RUNNER = "//bazel/sh:harness.sh"
CHECKOUT_RUNNER = "//bazel/sh:checkout.sh"
JOB_STEPS = "//bazel/sh:job-steps.sh"
# The src of a test given a deadline, which runs the src its args name (bazel/sh/defs.bzl), and the
# runner of a tagged or checked Go wrapper, which runs its inner test (bazel/go/defs.bzl).
DEADLINE_RUNNER = "//bazel/sh:deadline.sh"
GO_WRAPPER = "//bazel/go:wrapper.sh"
# The src of the sh_test `<name>_run` that a Go service owner runs its inner test through
# (bazel/go/defs.bzl): it carries no test of its own.
SERVICE_TEST_RUN = "//bazel/go:service-test-run.sh"
# The src of a with_tools_test (bazel/tools/defs.bzl), which execs what its env's
# LEGION_WRAPPED_TEST names with its args: an inner test, or a runner (a Bun target's, a harness's).
WITH_TOOLS = "//bazel/tools:with-tools.sh"
RUNNERS = {BUN_RUNNER, PYTHON_UNITTEST, HARNESS_RUNNER, CHECKOUT_RUNNER, JOB_STEPS, DEADLINE_RUNNER, GO_WRAPPER,
           SERVICE_TEST_RUN, WITH_TOOLS}
# The tag of a wrapper's inner test, which only the wrapper's public test runs.
INNER = "ci-inner"
# A service owner's public test (bazel/go/defs.bzl's go_test, bazel/sh/defs.bzl's harness_test, with
# services): a service_test, or a timed_service_test where it has a deadline, whose args come after
# the seconds and the $(rootpath) of its service_test. The owner's own service_test (where timed),
# runner and shell inner are tagged SERVICE_INNER and run only under it.
SERVICE_KINDS = {"service_test": 0, "timed_service_test": 2}
SERVICE_INNER = "ci-service-inner"
# Every test of the graph but the rig's test executables (packages/daemon/rig_binaries.bzl), which
# the skill-scenario rig runs with its own -test.run selection and CI's selection leaves out.
ALL_TESTS = 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))'
# A label a test's args name by a make variable, as $(rootpath <label>) and its kin write it.
LABEL_VARIABLE = re.compile(r"\$\((?:rootpaths?|locations?|execpaths?|rlocationpaths?) ([^)\s]+)\)")
# The test job of ci.yaml that runs each class, as .github/scripts/ci-targets/targets.py's JOBS
# names them.
CLASS_JOBS = {"arm64": "test-arm64", "x86_64": "test-x86_64", "browser": "test-browser"}

BUN_FILE = re.compile(r"\.test\.tsx?$")
# The files `bun test` finds by itself (bun's test file patterns).
BUN_DISCOVERED = re.compile(r"[._](test|spec)\.[cm]?[jt]sx?$")
# A file the harness pool ran with bun (bun_test_run.py), a Bun test file however it is named.
POOL_BUN_FILE = re.compile(r"\.[cm]?[jt]sx?$")
# bun test's flags whose value is the next word, which is then no path filter.
BUN_VALUE_FLAGS = {"--timeout", "-t", "--test-name-pattern", "--preload", "--rerun-each", "--reporter",
                   "--reporter-outfile", "--coverage-reporter", "--coverage-dir", "--max-concurrency",
                   "--seed", "--retry", "--path-ignore-patterns"}
SHELL_OPERATORS = {"&&", "||", ";", "|", "&"}
TEST_FILE = re.compile(r"\.test\.(sh|ts|tsx)$")
STEP_WORD_FILE = re.compile(r"\.(sh|ts|tsx|py)$")
GO_TEST_DECL = re.compile(r"^func ((?:Test|Fuzz|Example|Benchmark)\w*)\(", re.M)
GO_BUILD = re.compile(r"^//go:build\s+(.*)$")
GO_NAME = re.compile(r"(!?)\s*([A-Za-z0-9_.]+)")
# A target or module a `lake build` printed: `Built «airlock-model»:exe`, `Built Airlock (183ms)`,
# `Built Airlock.Model:c.o` (a facet of a module).
LAKE_BUILT = re.compile(r"(?:Built|Replayed) «?([^«»\s:]+)»?(:\S+)?")
LAKE_DECL_TOML = re.compile(r"^\s*\[\[lean_(exe|lib)\]\]\s*$")
LAKE_NAME_TOML = re.compile(r"^\s*name\s*=\s*\"([^\"]+)\"")
LAKE_DECL_LEAN = re.compile(r"^\s*lean_(exe|lib)\s+«?([^«»\s]+)»?", re.M)
UNITTEST_TEST = re.compile(r"(\w+) \(((?:\w+\.)+\w+)\)(.*)")
UNITTEST_OUTCOME = re.compile(r"(?:.* \.\.\. )?(?:ok|FAIL|ERROR|skipped\b.*|expected failure|unexpected success)")
UNITTEST_RAN = re.compile(r"Ran (\d+) tests? in ")
LOG_TIME = re.compile(r"^\ufeff?\d{4}-\d\d-\d\dT[0-9:.]+Z ?")
# A line of a step's script, as the log shows it in cyan below `##[group]Run` (gh writes the escape
# character as `^[`).
LOG_SCRIPT = re.compile(r"(?:\x1b|\^\[)\[36;1m(.*?)(?:(?:\x1b|\^\[)\[0m)?")
# go test's summary of a package that ran (cmd/go: `ok  \t<pkg>\t<time>`, `FAIL\t<pkg>\t<time>`,
# `FAIL\t<pkg> [build failed]`).
GO_RESULT = re.compile(r"(ok  |FAIL)\t([^\t ]+)[\t ](.*)")
GO_FLAG = re.compile(r"--?(tags|race|json)(?:=(.*))?")
# The header bun prints in a GitHub job before a test file's results.
BUN_HEADER = re.compile(r"##\[group\](.+):")
STEP_HARNESS = re.compile(r"[\w./-]+\.test\.sh")
# The words after which a script's next word is still a command, and the shells whose next
# operand is a script.
COMMAND_PREFIXES = {"if", "then", "else", "elif", "do", "while", "until", "!", "time", "exec", "command", "env", "{"}
SHELLS = {"bash", "sh"}
SHELL_ASSIGNMENT = re.compile(r"[A-Za-z_]\w*=.*", re.S)
SHELL_PUNCTUATION = set("();<>|&")
PRUNE = {".git", ".jj", "node_modules", ".lake"}
# The third field of a head line of a test target no unit names: no job runs it.
NO_UNIT = "no-unit"


class Failed(Exception):
    """A list cannot be made: the message says why."""


def clean(text):
    return re.sub(r"[\t\r\n]+", " ", str(text)).strip()


class Listing:
    """The rows of a list, one per (kind, test, where), each with the least of its details."""

    def __init__(self):
        self.rows = {}
        self.problems = []

    def add(self, kind, test, where, detail):
        key = (kind, clean(test), clean(where))
        detail = clean(detail)
        if key not in self.rows or detail < self.rows[key]:
            self.rows[key] = detail

    def add_missing(self, kind, test, where, detail):
        """add, where no row of a record read before (a pool entry, a report) has the test."""
        if (kind, clean(test), clean(where)) not in self.rows:
            self.add(kind, test, where, detail)

    def write(self, out=sys.stdout):
        for (kind, test, where), detail in sorted(self.rows.items()):
            out.write(f"{kind}\t{test}\t{where}\t{detail}\n")


def read_list(path):
    rows = []
    with open(path, encoding="utf-8") as handle:
        for number, line in enumerate(handle, 1):
            line = line.rstrip("\n")
            if not line:
                continue
            fields = line.split("\t")
            if len(fields) != 4:
                raise Failed(f"{path}:{number}: a list line is four tab-separated fields, this one has {len(fields)}")
            rows.append(tuple(fields))
    return rows


# ----------------------------------------------------------------------- the checkout at the head


class Checkout:
    """What the lists read of the checkout at --root: its files, its Go modules and test files, its
    .bazelrc, its lakefiles. Each is read once."""

    def __init__(self, root):
        self.root = Path(root)
        self._files = None
        self._by_name = None
        self._texts = {}
        self._modules = None
        self._declarations = {}
        self._rc = None
        self._libs = None
        self._native = {}

    def files(self):
        """Every file under the root but the ones no test is (.git, .jj, node_modules, .lake), as
        paths from the root; a symbolic link to a directory is not followed."""
        if self._files is None:
            found = set()
            for directory, dirs, names in os.walk(self.root):
                dirs[:] = [name for name in dirs if name not in PRUNE]
                relative = os.path.relpath(directory, self.root)
                for name in names:
                    found.add(name if relative == "." else f"{relative}/{name}")
            self._files = found
        return self._files

    def ending_in(self, path):
        """The files, sorted, whose path is <path> or ends in /<path>."""
        if self._by_name is None:
            self._by_name = {}
            for file in self.files():
                self._by_name.setdefault(os.path.basename(file), []).append(file)
        return sorted(file for file in self._by_name.get(os.path.basename(path), [])
                      if file == path or file.endswith("/" + path))

    def text(self, path):
        if path not in self._texts:
            self._texts[path] = (self.root / path).read_text(errors="replace")
        return self._texts[path]

    def exists(self, path):
        return (self.root / path).is_file()

    def modules(self):
        """(module path, directory) of each go.mod, the longest module path first."""
        if self._modules is None:
            found = []
            for path in self.files():
                if path == "go.mod" or path.endswith("/go.mod"):
                    text = (self.root / path).read_text(errors="replace")
                    match = re.search(r"^module\s+(\S+)", text, re.M)
                    if match:
                        found.append((match.group(1), os.path.dirname(path)))
            self._modules = sorted(found, key=lambda pair: -len(pair[0]))
        return self._modules

    def go_dir(self, import_path):
        for module, directory in self.modules():
            if import_path == module or import_path.startswith(module + "/"):
                rest = import_path[len(module):].lstrip("/")
                return os.path.normpath(os.path.join(directory, rest)) if (directory or rest) else "."
        return None

    def go_test_files(self, directory):
        path = self.root / directory
        if not path.is_dir():
            return []
        return sorted(name for name in os.listdir(path) if name.endswith("_test.go") and (path / name).is_file())

    def declarations(self, directory):
        """{test name: [the tags its file's //go:build line holds un-negated]} of a package's
        test files, one list per file that declares it; a name the toolchain sets itself
        (GO_OWN_NAMES) is no tag."""
        if directory not in self._declarations:
            found = {}
            for name in self.go_test_files(directory):
                text = (self.root / directory / name).read_text(errors="replace")
                positive = set()
                for line in text.splitlines():
                    if line.startswith("package "):
                        break
                    match = GO_BUILD.match(line)
                    if match:
                        positive = {word for bang, word in GO_NAME.findall(match.group(1))
                                    if not bang and not GO_OWN_NAMES.fullmatch(word)}
                for test in GO_TEST_DECL.findall(text):
                    found.setdefault(test, []).append(positive)
            self._declarations[directory] = found
        return self._declarations[directory]

    def bazelrc(self):
        """{config: [options]} of the root's .bazelrc, '' for the lines of no config; build,
        test and common lines alike, since a test command reads all three."""
        if self._rc is None:
            rc = {}
            path = self.root / ".bazelrc"
            if path.is_file():
                for line in path.read_text().splitlines():
                    words = shlex.split(line, comments=True)
                    if not words:
                        continue
                    command, _, config = words[0].partition(":")
                    if command in ("build", "test", "common"):
                        rc.setdefault(config, []).extend(words[1:])
            self._rc = rc
        return self._rc

    def expand(self, flags):
        """The options a test command with these flags reads: the lines of no config, then
        --config=ci's (bazel-test always passes it) and each --config's in its place."""
        out = []
        seen = set()

        def config(name):
            if name in seen:
                return
            seen.add(name)
            for option in self.bazelrc().get(name, []):
                word(option)

        def word(option):
            if option.startswith("--config="):
                config(option[len("--config="):])
            else:
                out.append(option)

        config("")
        config("ci")
        for flag in flags:
            word(flag)
        return out

    def lakefiles(self):
        return sorted(path for path in self.files() if os.path.basename(path) in ("lakefile.toml", "lakefile.lean"))

    def lake_targets(self, lakefile, kinds=("exe", "lib")):
        """The names of the lakefile's lean_exe and lean_lib targets of these kinds."""
        path = self.root / lakefile
        if not path.is_file():
            return []
        text = path.read_text(errors="replace")
        if lakefile.endswith(".lean"):
            return [name for kind, name in LAKE_DECL_LEAN.findall(text) if kind in kinds]
        names = []
        kind = None
        for line in text.splitlines():
            if line.lstrip().startswith("["):
                declaration = LAKE_DECL_TOML.match(line)
                kind = declaration.group(1) if declaration else None
                continue
            match = LAKE_NAME_TOML.match(line)
            if kind and match:
                if kind in kinds:
                    names.append(match.group(1))
                kind = None
        return names

    def lake_libs(self):
        """The names of every lakefile's lean_lib targets."""
        if self._libs is None:
            self._libs = {name for lakefile in self.lakefiles() for name in self.lake_targets(lakefile, ("lib",))}
        return self._libs


def go_test(directory, tags, race):
    return f"{directory} tags={','.join(sorted(tags)) or '-'} race={'on' if race else 'off'}"


def go_mode(options):
    """(tags, race) of a Go test run under these options, expanded: the last tags option wins, as
    a build setting flag given twice does."""
    tags = ()
    race = False
    for option in options:
        setting = GO_SETTING.fullmatch(option)
        if not setting:
            continue
        if setting.group(1) == "tags":
            tags = tuple(sorted(tag for tag in (setting.group(2) or "").split(",") if tag))
        else:
            race = setting.group(2) in (None, "true", "True", "1", "yes")
    return tags, race


# --------------------------------------------------------------------------------- --from-run


def read_pages(path):
    """The jobs of every page of `gh api --paginate`, by id."""
    text = path.read_text()
    decoder = json.JSONDecoder()
    jobs = {}
    at = 0
    while True:
        while at < len(text) and text[at].isspace():
            at += 1
        if at >= len(text):
            return jobs
        page, at = decoder.raw_decode(text, at)
        for job in page.get("jobs", []):
            jobs[str(job["id"])] = job


def job_id(name):
    return re.sub(r" \(.*\)$", "", name.split(" / ", 1)[0])


def words(text):
    return set(re.split(r"[^a-z0-9]+", text.lower()))


def is_race(stem, job_name):
    if stem.startswith(RACE_STEMS):
        return True
    return not stem.startswith(RACE_IMPOSSIBLE) and "race" in words(job_name)


def artifact_jobs(directory, prefix, jobs, listing):
    """(job's full name, its id in ci.yaml, the artifact's directory) of each <prefix><job id>."""
    for path in sorted(directory.glob(prefix + "*")):
        if not path.is_dir():
            continue
        number = path.name[len(prefix):]
        job = jobs.get(number)
        if job is None:
            listing.problems.append(f"{path.name}: jobs-steps.json has no job {number}")
            continue
        yield job["name"], job_id(job["name"]), path


def go_packages(path, listing):
    """{import path: top-level tests run} of one `go test -json` file, read a line at a time."""
    packages = {}
    with open(path, encoding="utf-8", errors="replace") as handle:
        for number, line in enumerate(handle, 1):
            if '"Action":"run"' not in line and '"Action":"fail"' not in line:
                continue
            try:
                event = json.loads(line)
            except ValueError:
                listing.problems.append(f"{path}:{number}: a line that is no go test -json event")
                continue
            package = event.get("Package")
            test = event.get("Test")
            if not package:
                continue
            if event.get("Action") == "run" and test and "/" not in test:
                packages.setdefault(package, set()).add(test)
            elif event.get("Action") == "fail" and not test:
                packages.setdefault(package, set())
    return packages


def go_tags(checkout, directory, tests):
    declared = checkout.declarations(directory)
    tags = set()
    for test in tests:
        files = declared.get(test)
        if files:
            tags |= set.intersection(*(set(names) for names in files))
    return tags


def from_go_events(directory, jobs, checkout, listing):
    for name, job, path in artifact_jobs(directory, "go-test-events-", jobs, listing):
        for events in sorted(path.rglob("*.jsonl")):
            race = is_race(events.stem, name)
            script_tags = {tag for stem, tags in STEM_TAGS.items() if events.stem.startswith(stem) for tag in tags}
            for import_path, tests in go_packages(events, listing).items():
                where = checkout.go_dir(import_path)
                if where is None:
                    listing.add("go", go_test(import_path, script_tags, race), job, f"{name}: {events.relative_to(directory)}")
                    continue
                tags = go_tags(checkout, where, tests) | script_tags
                listing.add("go", go_test(where, tags, race), job, f"{name}: {events.relative_to(directory)}")


def bun_report_files(path):
    files = set()
    for event, element in ElementTree.iterparse(path, events=("start", "end")):
        if event == "start" and element.tag == "testsuite" and element.get("file"):
            files.add(element.get("file"))
        elif event == "end" and element.tag in ("testsuite", "testcase"):
            element.clear()
    return files


def from_bun_reports(directory, jobs, listing):
    """Lists each report's files, and returns {(job's full name, report name): the directory bun
    ran in} for the log's reader."""
    found = {}
    for name, job, path in artifact_jobs(directory, "bun-test-reports-", jobs, listing):
        markers = sorted(path.rglob("*.xml.run"))
        reports = {report for report in path.rglob("*.xml")}
        for marker in markers:
            report = marker.with_suffix("")
            shown = report.relative_to(directory)
            command = marker.read_text(errors="replace").strip()
            base = os.path.dirname(report.relative_to(path))
            found[(name, report.name[:-len(".xml")])] = base
            exit_marker = report.with_name(report.name + ".exit")
            if not exit_marker.is_file():
                listing.problems.append(f"{shown}: no .exit beside its .run ({command}): the run never ended")
                continue
            try:
                ended = json.loads(exit_marker.read_text())
            except ValueError:
                listing.problems.append(f"{shown}.exit: not the JSON bun_test_run.py writes")
                continue
            if ended.get("errors") != 0:
                listing.problems.append(
                    f"{shown}: bun counted {ended.get('errors')} errors ({command}), and its report leaves out a file that did not load"
                )
            if report not in reports:
                listing.problems.append(f"{shown}: no report beside its .run ({command})")
                continue
            reports.discard(report)
            try:
                files = bun_report_files(report)
            except ElementTree.ParseError as error:
                listing.problems.append(f"{shown}: {error}")
                continue
            for file in files:
                listing.add("bun", os.path.normpath(os.path.join(base, file)), job, command)
        for report in sorted(reports):
            listing.problems.append(f"{report.relative_to(directory)}: a report with no .run marker")
    return found


def from_harness_times(directory, jobs, listing):
    for name, job, path in artifact_jobs(directory, "harness-times-", jobs, listing):
        entries = sorted(path.glob("[0-9][0-9][0-9].name"))
        judged = path / "judged"
        count = judged.read_text().strip() if judged.is_file() else None
        if count != str(len(entries)):
            listing.problems.append(f"{path.name}: judged says {count}, and {len(entries)} entries hold a name")
        for entry in entries:
            ran = entry.read_text(errors="replace").split()
            if not ran:
                listing.problems.append(f"{entry.relative_to(directory)}: empty")
                continue
            if ran[0].endswith("/"):
                continue
            kind = "bun" if POOL_BUN_FILE.search(ran[0]) else "harness"
            part = " ".join(ran[1:])
            listing.add(kind, os.path.normpath(ran[0]), job, f"{name}: pool entry {entry.stem}" + (f", part {part}" if part else ""))


def command_words(line):
    """The words of one line of a shell script, each operator ((, ), ;, |, &&, ...) a word of its
    own; a line whose quotes do not close there (a string that goes on) is split at whitespace."""
    lexer = shlex.shlex(line, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    try:
        return list(lexer)
    except ValueError:
        return line.split()


def is_operator(word):
    return bool(word) and set(word) <= SHELL_PUNCTUATION


def step_harnesses(words):
    """The shell harnesses a line of a step's script runs by their path, given its lexed words: a
    command that is a *.test.sh file, or the *.test.sh file bash or sh runs
    (`bash scripts/e2e-local.test.sh`, `parts=$(bash x.test.sh --parts)`); never one the line only
    names, as the old workflows' pool start command named the files the pool ran."""
    found = []
    start, shell = True, False
    for word in words:
        if is_operator(word):
            start, shell = True, False
        elif start and (word in COMMAND_PREFIXES or SHELL_ASSIGNMENT.fullmatch(word)):
            continue
        elif shell and word.startswith("-"):
            continue
        elif start or shell:
            if STEP_HARNESS.fullmatch(word):
                found.append(os.path.normpath(word))
            shell = start and os.path.basename(word) in SHELLS
            start = False
    return found


def go_flags(words):
    """(tags, race, json) of go test's flags among these words, GOFLAGS's first: the last -tags
    wins, as go's flag parsing does."""
    tags, race, events = (), False, False
    for at, word in enumerate(words):
        flag = GO_FLAG.fullmatch(word)
        if not flag:
            continue
        name, value = flag.groups()
        if name == "tags":
            if value is None:
                value = words[at + 1] if at + 1 < len(words) else ""
            tags = tuple(sorted(tag for tag in re.split(r"[\s,]+", value) if tag))
        elif name == "race":
            race = value in (None, "true", "1")
        else:
            events = value in (None, "true", "1")
    return tags, race, events


class LogStep:
    """One step of a job's log (e), read a line at a time from its `##[group]Run` line: the script
    its cyan lines show (or the header's command where none does) and its env's GOFLAGS up to
    `##[endgroup]`, then its output. close() lists the tests the step ran."""

    def __init__(self, log, name, header, checkout, reports, listing):
        self.log, self.name, self.job = log, name, job_id(name)
        self.header = header
        self.checkout, self.reports, self.listing = checkout, reports, listing
        self.script = []
        self.goflags = []
        self.output = False
        self.unittest = self.lake = False
        self.tests, self.outcomes, self.pending = [], 0, False
        self.built, self.succeeded = [], False
        self.go = None  # (tags, race, the script's line) of the step's go test without -json
        self.packages = set()
        self.bun = []  # the report names its bun_test_run.py runs take
        self.headers = set()

    def read(self, text):
        if not self.output:
            script = LOG_SCRIPT.fullmatch(text)
            if script:
                self.script.append(script.group(1))
            elif text.startswith("  GOFLAGS: "):
                self.goflags = text[len("  GOFLAGS: "):].split()
            elif text == "##[endgroup]":
                self.output = True
                self.start()
            return
        if self.unittest:
            self.read_unittest(text)
        if self.lake:
            built = LAKE_BUILT.search(text)
            if built:
                target, facet = built.groups()
                # Lake prints no line of a library: its root module, the lib's name by default,
                # is built when the library is.
                if facet == ":exe" or (facet is None and target in self.checkout.lake_libs()):
                    self.built.append(target)
            elif text.startswith("Build completed successfully"):
                self.succeeded = True
        if self.go:
            result = GO_RESULT.fullmatch(text)
            if result and "[no tests to run]" not in result.group(3):
                self.packages.add(result.group(2))
        if self.bun:
            header = BUN_HEADER.fullmatch(text)
            if header and POOL_BUN_FILE.search(header.group(1)):
                self.headers.add(header.group(1))

    def start(self):
        """What the script runs, read once its whole text is in."""
        lines = "\n".join(self.script or [self.header]).replace("\\\n", " ").splitlines()
        self.unittest = any(re.search(r"\bpython3? -m unittest\b", line) for line in lines)
        self.lake = any(re.match(r"\s*lake build\b", line) for line in lines)
        plain, events = [], 0
        for line in lines:
            words = command_words(line)
            for at in range(len(words) - 1):
                program = os.path.basename(words[at])
                if program == "go" and words[at + 1] == "test":
                    args = []
                    for word in words[at + 2:]:
                        if is_operator(word):
                            break
                        args.append(word)
                    tags, race, json_out = go_flags(self.goflags + args)
                    if json_out:
                        events += 1
                    else:
                        plain.append((tags, race, line.strip()))
                elif program == "bun_test_run.py":
                    self.bun.append(words[at + 1])
            for harness in step_harnesses(words):
                self.listing.add_missing("harness", harness, self.job, f"{self.name}: its step's `{line.strip()}`")
        if len({(tags, race) for tags, race, _ in plain}) > 1 or (plain and events):
            self.listing.problems.append(
                f"{self.log}: a step of {self.name} whose go test commands differ in -tags, -race or -json, "
                f"so its log's results cannot be told apart ({plain[0][2]})"
            )
        elif plain:
            self.go = plain[0]

    def read_unittest(self, text):
        ran = UNITTEST_RAN.match(text)
        if ran:
            if not (len(self.tests) == self.outcomes == int(ran.group(1))):
                self.listing.problems.append(
                    f"{self.log}: unittest ran {ran.group(1)} tests, the log names {len(self.tests)} and {self.outcomes} outcomes"
                )
            for test in self.tests:
                self.listing.add("python", test, self.job, f"{self.name}: python3 -m unittest")
            self.unittest = False
            return
        started = UNITTEST_TEST.fullmatch(text)
        if started and started.group(2).rsplit(".", 1)[-1] == started.group(1):
            self.tests.append(started.group(2))
            rest = started.group(3)
            self.pending = not (rest.startswith(" ... ") and UNITTEST_OUTCOME.fullmatch(rest[5:].strip()))
            self.outcomes += 0 if self.pending else 1
        elif self.pending and UNITTEST_OUTCOME.fullmatch(text.strip()):
            self.pending = False
            self.outcomes += 1

    def close(self):
        listing = self.listing
        if self.unittest:
            listing.problems.append(f"{self.log}: a python3 -m unittest step with no `Ran <n> tests` line")
        if self.lake and self.succeeded and not self.built:
            listing.problems.append(f"{self.log}: a lake build that names no target it built")
        for target in self.built:
            listing.add("lake", target, self.job, f"{self.name}: lake build")
        if self.go:
            tags, race, line = self.go
            for package in self.packages:
                where = self.checkout.go_dir(package) or package
                listing.add("go", go_test(where, tags, race), self.job, f"{self.name}: its log of `{line}`")
        if self.headers:
            bases = {self.reports.get((self.name, report)) for report in self.bun}
            if len(bases) != 1 or None in bases:
                listing.problems.append(
                    f"{self.log}: the Bun files of {self.name}'s step that runs bun_test_run.py {', '.join(self.bun)} "
                    f"cannot be placed: the job's bun-test-reports hold no report of each of those names in one directory"
                )
                return
            base = bases.pop()
            for file in self.headers:
                path = os.path.normpath(os.path.join(base, file))
                listing.add_missing("bun", path, self.job, f"{self.name}: its log, a file bun's report {', '.join(self.bun)} leaves out")


def from_logs(directory, checkout, reports, listing):
    for log in sorted(directory.glob("*.log")):
        step = None
        with open(log, encoding="utf-8", errors="replace") as handle:
            for line in handle:
                fields = line.rstrip("\r\n").split("\t", 2)
                if len(fields) != 3:
                    continue
                text = LOG_TIME.sub("", fields[2], count=1)
                if text.startswith("##[group]Run "):
                    if step:
                        step.close()
                    step = LogStep(log.name, fields[0], text[len("##[group]Run "):], checkout, reports, listing)
                elif step:
                    step.read(text)
        if step:
            step.close()


def from_run(directory, checkout):
    directory = Path(directory)
    pages = directory / "jobs-steps.json"
    if not pages.is_file():
        raise Failed(f"{directory} holds no jobs-steps.json (gh api .../runs/<id>/jobs --paginate)")
    jobs = read_pages(pages)
    listing = Listing()
    for job in jobs.values():
        if job.get("conclusion") == "skipped":
            continue
        for step in job.get("steps") or []:
            if step.get("conclusion") in ("success", "failure") and not RUNNER_STEP.fullmatch(step["name"]):
                listing.add("step", step["name"], job_id(job["name"]), job["name"])
    from_go_events(directory, jobs, checkout, listing)
    reports = from_bun_reports(directory, jobs, listing)
    from_harness_times(directory, jobs, listing)
    from_logs(directory, checkout, reports, listing)
    return listing


# ------------------------------------------------------------------- --from-graph, --from-bep


def query_rules(text):
    """{label: {kind, srcs, data, args, tags, gotags, race, wrapped}} of the rules a query names, from
    bazel query --output=streamed_jsonproto read a line at a time (a line is a rule with all its
    attributes; the whole graph's output is tens of megabytes). race is a go_test's race attribute
    (on, off or auto), and '' for a rule with none; wrapped is its env's LEGION_WRAPPED_TEST, which a
    with_tools_test (bazel/tools/defs.bzl) names its wrapped test by, and '' for a rule with none."""
    lists = ("srcs", "data", "args", "tags", "gotags")
    rules = {}
    try:
        for line in bazel_patterns.query_lines(text, output="streamed_jsonproto"):
            target = json.loads(line)
            rule = target.get("rule")
            if target.get("type") != "RULE" or not rule:
                continue
            attributes = {a["name"]: a for a in rule.get("attribute", [])}
            env = {entry.get("key"): entry.get("value", "")
                   for entry in attributes.get("env", {}).get("stringDictValue", [])}
            rules[rule["name"]] = {"kind": rule.get("ruleClass"),
                                   **{k: attributes.get(k, {}).get("stringListValue", []) for k in lists},
                                   "race": attributes.get("race", {}).get("stringValue", ""),
                                   "wrapped": env.get("LEGION_WRAPPED_TEST", "")}
    except bazel_patterns.QueryFailed as error:
        raise Failed(error.reason if isinstance(error.__cause__, OSError) else str(error)) from error
    return rules


def class_of(tags):
    """A test's class, from its tags: browser; x86_64 without browser; arm64 the rest."""
    if "browser" in tags:
        return "browser"
    return "x86_64" if "x86_64" in tags else "arm64"


def load_units(units_file, tests):
    """{job: {unit: {patterns, runs}}}: the --units file; else each test of `tests` (the rules of the
    one graph query, without the inner tests) in the unit of its class, the class's test job's one
    unit, whose legs pass no flags of their own (.github/scripts/ci-leg.sh)."""
    if units_file:
        return json.loads(Path(units_file).read_text())
    units = {job: {klass: {"patterns": [], "runs": []}} for klass, job in CLASS_JOBS.items()}
    for label in sorted(tests):
        klass = class_of(tests[label]["tags"])
        units[CLASS_JOBS[klass]][klass]["patterns"].append(label)
    return units


def file_kind(path):
    """Whether a test file a target holds is a Bun file or a shell harness, by its name."""
    return "bun" if BUN_FILE.search(path) else "harness"


def unit_modes(checkout, entry):
    """The (tags, race) of each bazel-test step that runs the unit, read through .bazelrc."""
    modes = set()
    for run in entry.get("runs", []):
        for step in run.get("steps", []):
            modes.add(go_mode(checkout.expand(step.get("flags", []))))
    return modes or {go_mode(checkout.expand([]))}


def checkout_command(rule):
    """The (directory, command) of a step_test's checkout runner, or None for another rule: the
    words after `--` as Bazel splits a test's args, as a Bourne shell does (step_test quotes each
    word)."""
    args = rule["args"]
    if rule["srcs"] != [CHECKOUT_RUNNER] or args[:1] != ["--in"] or len(args) < 3 or "--" not in args:
        return None
    try:
        command = tuple(token for word in args[args.index("--") + 1:] for token in shlex.split(word))
    except ValueError as error:
        raise Failed(f"step_test args {args} do not split as a shell's words: {error}") from error
    return os.path.normpath(args[1]), command


def absolute(label, package):
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
    if label.startswith("@"):
        return label
    if label.startswith("//"):
        path, colon, name = label[2:].partition(":")
        return f"//{path}:{name if colon else path.rsplit('/', 1)[-1]}"
    return f"//{package}:{label.removeprefix(':')}"


def runs_as(label, rule, rules):
    """(label, rule) of what a test target runs. A wrapper whose data holds an inner test (tagged
    ci-inner) that its args name as $(rootpath <inner>) runs that inner: a Go wrapper
    (bazel/go/defs.bzl), a two-build scenario (packages/envoy/scripts/defs.bzl). So does a
    with_tools_test with nothing between it and the inner (bazel/tools/defs.bzl), which names the
    inner in its env as LEGION_WRAPPED_TEST=$(rlocationpath <inner>), with or without a deadline. A
    test whose src is deadline.sh runs the src its args name after the seconds, with the args after
    it (bazel/sh/defs.bzl, deadline_test). A with_tools_test whose env names no inner runs the
    runner LEGION_WRAPPED_TEST names with its own args (a Bun target or a harness given tools). A
    service owner (SERVICE_KINDS) runs the one inner test its data holds (a Go owner), or else,
    with its own args, the harness runner its data holds (a harness_test with services); one that
    holds neither cannot be read, which fails the list. Any other test runs itself."""
    package = label[2:].partition(":")[0]
    for word in rule["args"] + [rule.get("wrapped", "")]:
        variable = LABEL_VARIABLE.fullmatch(word)
        inner = absolute(variable.group(1), package) if variable else None
        if inner in rule["data"] and INNER in rules.get(inner, {}).get("tags", []):
            return inner, rules[inner]
    args = rule["args"]
    if rule["kind"] in SERVICE_KINDS:
        inners = [item for item in rule["data"] if INNER in rules.get(item, {}).get("tags", [])]
        runners = [item for item in rule["data"] if item in (HARNESS_RUNNER, CHECKOUT_RUNNER)]
        if len(inners) == 1:
            return inners[0], rules[inners[0]]
        if not inners and len(runners) == 1:
            return label, {**rule, "kind": "sh_test", "srcs": runners, "args": args[SERVICE_KINDS[rule["kind"]]:]}
        raise Failed(f"{label}: its {rule['kind']} holds {len(inners)} inner tests the graph has and "
                     f"{len(runners)} harness runners in its data, so what it runs cannot be read")
    if rule["srcs"] == [DEADLINE_RUNNER] and len(args) > 1 and (variable := LABEL_VARIABLE.fullmatch(args[1])):
        rule = {**rule, "srcs": [absolute(variable.group(1), package)], "args": args[2:]}
    if rule["srcs"] == [WITH_TOOLS] and (variable := LABEL_VARIABLE.fullmatch(rule.get("wrapped", ""))):
        rule = {**rule, "srcs": [absolute(variable.group(1), package)]}
    return label, rule


def holds(label, rule, modes, checkout, rules):
    """(kind, test) of each test the target holds, under each (tags, race) its unit runs it: what
    it runs (runs_as; rules holds the inner tests), by that rule. A go_test's own gotags join each
    mode's tags, and its own race, where it sets on or off, is its race."""
    public = rule
    label, rule = runs_as(label, rule, rules)
    kind = rule["kind"]
    srcs, data, args = rule["srcs"], rule["data"], rule["args"]
    files = {path for path in (path_of(item) for item in public["srcs"] + public["data"] + srcs + data) if path}
    held = set()
    if kind == "go_test":
        package = label[2:].partition(":")[0] or "."
        race = {"on": True, "off": False}.get(rule.get("race"))
        held |= {("go", go_test(package, set(tags) | set(rule.get("gotags", [])), mode_race if race is None else race))
                 for tags, mode_race in modes}
    elif srcs == [BUN_RUNNER]:
        split = args.index("--") if "--" in args else len(args)
        directory = os.path.normpath(args[2]) if len(args) > 2 else "."
        command = args[split + 1:]
        if "--junit" in args[3:split]:
            held |= {("bun", path) for path in bun_tests(directory, bun_words(checkout, directory, command), files)}
        else:
            for word in script_words(checkout, directory, command):
                path = os.path.normpath(os.path.join(directory, word))
                if path.endswith(".sh") and path in files:
                    held.add(("harness", path))
    elif srcs == [PYTHON_UNITTEST]:
        if args:
            held |= {("python", module) for module in args[1:]}
    elif srcs == [HARNESS_RUNNER] or (srcs == [CHECKOUT_RUNNER] and args[:1] != ["--in"]):
        rest = list(args)
        while rest[:1] in (["--parts"], ["--deadline"]):
            rest = rest[2:]
        if rest:
            held.add((file_kind(rest[0]), os.path.normpath(rest[0])))
            held |= {("go-run", package) for package in harness_go_packages(checkout, rest[1:])}
    elif srcs == [CHECKOUT_RUNNER]:
        directory, command = checkout_command(rule) or (".", ())
        command = list(command)
        if script_words(checkout, directory, command)[:2] == ["playwright", "test"]:
            held |= playwright_tests(checkout, directory, command)
        for word in command:
            try:
                tokens = shlex.split(word)
            except ValueError:
                tokens = [word]
            for token in tokens:
                for part in re.split(r"[\s;&|()<>]+", token):
                    path = os.path.normpath(os.path.join(directory, part))
                    if part and STEP_WORD_FILE.search(part) and checkout.exists(path):
                        held.add((file_kind(path), path))
    elif srcs == [JOB_STEPS]:
        held |= {(file_kind(path), path) for path in files if TEST_FILE.search(path)}
    elif kind == "sh_test":
        held |= {("harness", path_of(item)) for item in srcs if path_of(item) and item not in RUNNERS}
    for path in files:
        if os.path.basename(path) in ("lakefile.toml", "lakefile.lean"):
            held |= {("lake", name) for name in checkout.lake_targets(path)}
    return held


def script_words(checkout, directory, command):
    """The words a Bun target's command runs: those of the package.json script `bun run <script>`
    names, up to its first shell operator, then the command's own; else the command itself."""
    if command[:2] != ["bun", "run"] or len(command) < 3:
        return list(command)
    try:
        script = json.loads(checkout.text(os.path.join(directory, "package.json")))["scripts"][command[2]]
        words = shlex.split(script)
    except (OSError, ValueError, KeyError, TypeError):
        return list(command)
    for at, word in enumerate(words):
        if word in SHELL_OPERATORS:
            words = words[:at]
            break
    return words + command[3:]


def bun_words(checkout, directory, command):
    """The words after `bun test` that a Bun test target runs, or None where its command runs no
    `bun test` this reads (bun_test's script must be one `bun test` command)."""
    words = script_words(checkout, directory, command)
    for at in range(len(words) - 1):
        if words[at] == "bun" and words[at + 1] == "test":
            return words[at + 2:]
    return None


def bun_tests(directory, words, files):
    """The test files of the data a `bun test` run in directory with these words runs, as bun
    picks them: a file the words name by its path, and each file bun's own patterns find
    (BUN_DISCOVERED) under the directory whose path from there holds one of the words that are
    no flag (a filter), or every such file with none; --path-ignore-patterns takes some out."""
    base = "" if directory == "." else directory + "/"
    filters, ignores, pending = [], [], None
    for word in words or []:
        if pending:
            if pending == "--path-ignore-patterns":
                ignores.append(word)
            pending = None
        elif word.startswith("-"):
            flag, equals, value = word.partition("=")
            if flag == "--path-ignore-patterns" and equals:
                ignores.append(value)
            elif flag in BUN_VALUE_FLAGS and not equals:
                pending = flag
        else:
            filters.append(word)
    named = {os.path.normpath(os.path.join(directory, word)) for word in filters}
    held = set()
    for path in files:
        if not path.startswith(base):
            continue
        relative = path[len(base):]
        if any(fnmatch(relative, pattern) or fnmatch(path, pattern) for pattern in ignores):
            continue
        if path in named or (BUN_DISCOVERED.search(path) and (
                not filters or any(word.removeprefix("./") in relative for word in filters))):
            held.add(path)
    return held


def harness_go_packages(checkout, args):
    """The Go packages a harness's args name (`./<dir>/`, from its `-C <module>` or the root),
    which the harness runs go test on with flags of its own (forced-order.sh's -race -tags
    odatrace): each a directory of the checkout that holds a Go test file."""
    base = "."
    packages = set()
    for at, word in enumerate(args):
        if word == "-C" and at + 1 < len(args):
            base = args[at + 1]
        elif word.startswith("./") and "..." not in word:
            directory = os.path.normpath(os.path.join(base, word))
            if checkout.go_test_files(directory):
                packages.add(directory)
    return packages


def native_command(checkout, command, directory):
    """Run a native framework's inventory command, never its test execution."""
    key = (directory, tuple(command))
    if key in checkout._native:
        return checkout._native[key]
    try:
        done = subprocess.run(command, cwd=checkout.root / directory, capture_output=True, text=True)
    except OSError as error:
        raise Failed(f"native inventory {shlex.join(command)} in {directory}: {error}") from error
    if done.returncode:
        raise Failed(f"native inventory {shlex.join(command)} in {directory} exits {done.returncode}: "
                     f"{done.stderr.strip() or done.stdout.strip()}")
    checkout._native[key] = done.stdout
    return done.stdout


def suites(entries):
    """Each Playwright suite, including its nested suites."""
    for suite in entries:
        yield suite
        yield from suites(suite.get("suites", []))


def playwright_tests(checkout, directory, command):
    """The files and projects of a Playwright command, from its native JSON listing."""
    text = native_command(checkout, command + ["--list", "--reporter=json"], directory)
    try:
        report = json.loads(text)
    except ValueError as error:
        raise Failed(f"native Playwright listing is not JSON in {directory}: {error}") from error
    if report.get("errors"):
        raise Failed(f"native Playwright listing reports errors: {report['errors']}")
    test_dir = (report.get("config") or {}).get("rootDir", directory)
    tests = set()
    for suite in suites(report.get("suites", [])):
        for spec in suite.get("specs", []):
            path = os.path.relpath(Path(test_dir, spec["file"]), checkout.root)
            for test in spec.get("tests", []):
                tests.add(("browser", f"{path} project={test['projectName']}"))
    if not tests:
        raise Failed(f"native Playwright listing names no test in {directory}")
    return tests


def native_step_tests(checkout, step):
    """The tests a step of a job runs itself: the harnesses, Go packages (through the go_legs.py
    lister it runs), Python modules, Bun files and Playwright tests its script names."""
    run = step.get("run")
    if not isinstance(run, str):
        return set()
    base = step.get("working-directory") or "."
    held = set()
    for word in re.split(r"[\s'\"`;|&()<>=]+", run):
        if STEP_HARNESS.fullmatch(word):
            path = os.path.normpath(os.path.join(base, word))
            if checkout.exists(path):
                held.add(("harness", path))
    for line in run.replace("\\\n", " ").splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if "go_legs.py" in line:
            legs = (step.get("_matrix") or {}).get("leg") or []
            if not isinstance(legs, list) or not legs:
                # A PR projection is not the complete native inventory. The lister still takes
                # its full manifest count, which it validates against the manifest at run time.
                command = shlex.split(re.sub(r"\$\{\{\s*matrix\.leg\s*\}\}", "1", line))
                at = next((at for at, word in enumerate(command) if os.path.basename(word) == "go_legs.py"), None)
                count = command[at + 4] if at is not None and len(command) > at + 4 else ""
                if not count.isdigit() or int(count) < 1:
                    raise Failed(f"native go_legs.py command has no static full leg count: {line}")
                legs = range(1, int(count) + 1)
            for leg in legs:
                expanded = re.sub(r"\$\{\{\s*matrix\.leg\s*\}\}", str(leg), line)
                expanded = re.sub(r"\$\{\{\s*strategy\.job-total\s*\}\}", str(len(legs)), expanded)
                command = shlex.split(expanded)
                pipe = command.index("|") if "|" in command else len(command)
                lister = command[:pipe]
                if "${{" in " ".join(lister):
                    raise Failed(f"unresolved native go_legs.py inventory: {line}")
                packages = shlex.split(native_command(checkout, lister, base))
                tags, race, _ = go_flags(shlex.split(str((step.get("_env") or {}).get("GOFLAGS", ""))) + command)
                for package in packages:
                    if not package.startswith("-"):
                        path = os.path.normpath(os.path.join(base, package))
                        if checkout.go_test_files(path):
                            held.add(("go", go_test(path, tags, race)))
            continue
        command = command_words(line)
        if command and command[0].endswith(".sh"):
            path = os.path.normpath(os.path.join(base, command[0]))
            if checkout.exists(path):
                held.add(("harness", path))
        for at in range(len(command)):
            if command[at:at + 3] in (["python3", "-m", "unittest"], ["python", "-m", "unittest"]):
                held |= {("python", module) for module in command[at + 3:]
                         if not module.startswith("-") and not is_operator(module)}
            if command[at] != "bun":
                continue
            words = command[at:]
            expanded = script_words(checkout, base, words)
            if expanded[:2] == ["playwright", "test"]:
                held |= playwright_tests(checkout, base, words)
            else:
                tests = bun_words(checkout, base, words)
                if tests is not None:
                    held |= {("bun", path) for path in bun_tests(base, tests, checkout.files())}
    return held


def merge_group_context(document):
    """The context a merge group's run of the workflow reads its jobs' conditions in, as
    .github/scripts/ci-route.test.sh gives it: the event's fields, and each workflow_dispatch input
    unset."""
    triggers = document.get("on", document.get(True)) or {}
    declared = ((triggers.get("workflow_dispatch") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    return {"github": {"event_name": "merge_group", "ref": "refs/heads/gh-readonly-queue/main/pr-1",
                       "triggering_actor": "", "event": {"pull_request": {"draft": None}}},
            "inputs": {str(name): None for name in declared}}


def head_jobs(checkout, units, listing):
    """A job line for each job of the head's ci.yaml that runs in a merge group: its `if:` holds in
    a merge group's context, or reads what this reader cannot settle, which cannot leave it out. A
    job of the units is held by its units; each other job by its own steps, which hold the tests
    they run (native_step_tests)."""
    import yaml
    from workflow_expressions import Evaluator, Refused, runs

    workflow = checkout.root / ".github" / "workflows" / "ci.yaml"
    document = yaml.safe_load(workflow.read_text())
    context = merge_group_context(document)
    for job, definition in (document.get("jobs") or {}).items():
        try:
            if not runs(definition, Evaluator(context), f"ci.yaml job {job}"):
                continue
            why = "it runs in every merge group"
        except Refused as error:
            why = f"this reader cannot settle its if: ({error}), so it may run in a merge group"
        if job in units:
            listing.add("job", job, job, "units " + ", ".join(sorted(units[job])))
            continue
        listing.add("job", job, job, f"its own steps; {why}")
        for source, step in job_steps(checkout, document, job, ".github/workflows/ci.yaml", set()):
            held = native_step_tests(checkout, step)
            if not held:
                continue
            detail = f"its step \"{step.get('name') or step['run'].splitlines()[0]}\" of {source}"
            for kind, test in held:
                listing.add(kind, test, job, detail)


def job_steps(checkout, document, job, source, seen, inputs=None):
    """Steps through local calls with known typed inputs and defaults; unknown gates remain
    possible."""
    definition = document.get("jobs", {}).get(job) or {}
    uses = definition.get("uses")
    if isinstance(uses, str) and uses.startswith("./"):
        import yaml
        from workflow_expressions import Evaluator, Refused, runs, workflow_inputs

        called = uses[2:]
        if called in seen:
            return
        seen = seen | {called}
        inner = yaml.safe_load((checkout.root / called).read_text())
        given = workflow_inputs(inner, definition.get("with") or {}, {"inputs": inputs or {}})
        for name, entry in inner.get("jobs", {}).items():
            try:
                if not runs(entry, Evaluator({"inputs": given}), f"{called} job {name}"):
                    continue
            except Refused:
                pass
            yield from job_steps(checkout, inner, name, called, seen, given)
        return
    env = {**(document.get("env") or {}), **(definition.get("env") or {})}
    default = ((definition.get("defaults") or document.get("defaults") or {}).get("run") or {}).get("working-directory")
    for step in definition.get("steps") or []:
        if default and "working-directory" not in step:
            step = {**step, "working-directory": default}
        yield source, {**step, "_env": {**env, **(step.get("env") or {})},
                       "_matrix": (definition.get("strategy") or {}).get("matrix") or {}}


def held_by_units(units, tests, rules, checkout, listing):
    """Each unit's tests, from its patterns read against the test targets `tests`
    (bazel_patterns.Graph), or bazel query where a pattern is of a shape Graph cannot read; rules
    also holds the inner tests the wrappers run. Returns the labels some unit holds."""
    graph = Graph(tests)
    covered = set()
    for job, job_units in units.items():
        for unit, entry in job_units.items():
            named = graph.evaluate(entry["patterns"], every_positive_names=True)
            if named is None:
                try:
                    named = set(bazel_patterns.query(f"tests({expression(entry['patterns'])})"))
                except bazel_patterns.QueryFailed as error:
                    raise Failed(str(error)) from error
            modes = unit_modes(checkout, entry)
            for label in sorted(named):
                if label in tests:
                    covered.add(label)
                    for kind, test in holds(label, rules[label], modes, checkout, rules):
                        listing.add(kind, test, f"{job}/{unit}", label)
    return covered


def from_graph(checkout, units_file):
    rules = query_rules(ALL_TESTS)
    # An inner test and a service owner's internal tests run only under their public test.
    tests = {label: rule for label, rule in rules.items() if not {INNER, SERVICE_INNER} & set(rule["tags"])}
    units = load_units(units_file, tests)
    listing = Listing()
    covered = held_by_units(units, tests, rules, checkout, listing)
    # A test target no unit names runs in no job: it is listed, and so is each test it holds, under
    # NO_UNIT, which --compare counts as no holder, so the gap shows in the comparison.
    plain = unit_modes(checkout, {})
    for label in sorted(set(tests) - covered):
        listing.add("target", label, NO_UNIT, "a test target in no job's unit")
        for kind, test in holds(label, rules[label], plain, checkout, rules):
            listing.add(kind, test, NO_UNIT, label)
    head_jobs(checkout, units, listing)
    return listing


def bep_legs(directory, units, started):
    """((job, unit, leg number), the leg_selection.Leg) of each leg the run started, which
    `started` gives. The job is read against the units, since a job's id holds dashes, and the unit
    is the job's one unit. An artifact of a leg the run did not start is refused: the directory is
    not that run's. What each started leg owes is the caller's one decision (Leg.short_of)."""
    prefixes = {f"bazel-bep-{job}-": job for job in units}
    held = {path.name for path in Path(directory).glob("bazel-bep-*") if path.is_dir()}
    for name in leg_selection.unowed(started, held):
        raise Failed(f"UNKNOWN: {leg_selection.unowed_why(name)}")
    for leg in started:
        found = [job for prefix, job in prefixes.items()
                 if leg.artifact.startswith(prefix) and leg.artifact[len(prefix):].isdigit()]
        if len(found) != 1:
            raise Failed(f"{leg.artifact}: {'no' if not found else 'more than one'} job of the head is "
                         f"bazel-bep-<job>-<leg> of it")
        job = found[0]
        if len(units[job]) != 1:
            raise Failed(f"{leg.artifact}: the job {job} has {len(units[job])} units, and a leg's artifact names none of them")
        yield (job, next(iter(units[job])), int(leg.number)), leg


def read_bep(path):
    """(the options of the command as Bazel ran it, the canonical command line, which holds the
    build settings a --config expands to; the labels of its testResult events)."""
    options = []
    labels = set()
    with open(path, encoding="utf-8") as handle:
        for line in handle:
            if '"canonical"' not in line and '"testResult"' not in line:
                continue
            event = json.loads(line)
            ids = event.get("id", {})
            if ids.get("structuredCommandLine", {}).get("commandLineLabel") == "canonical":
                options = [option.get("combinedForm", "")
                           for section in event.get("structuredCommandLine", {}).get("sections", [])
                           for option in (section.get("optionList") or {}).get("option", [])]
            elif "testResult" in ids:
                labels.add(ids["testResult"]["label"])
    return options, labels


def from_bep(directory, run_id, checkout, units_file):
    units = load_units(units_file, {})
    held = {path.name for path in Path(directory).glob("bazel-bep-*") if path.is_dir()}
    try:
        started, older = leg_selection.legs(directory, run_id, held)
    except leg_selection.Unreadable as error:
        raise Failed(f"UNKNOWN: {error}") from error
    if older:
        print(f"coverage-list: {older}", file=sys.stderr)
    legs = []
    for where, leg in bep_legs(directory, units, started):
        path = Path(directory) / leg.artifact
        ordinary, fresh = path / "ordinary" / "bep.json", path / "fresh" / "bep.json"
        reads = {}
        for run, bep in (("ordinary", ordinary), ("fresh", fresh)):
            try:
                reads[run] = read_bep(bep) if bep.is_file() else None
            except (OSError, UnicodeError, ValueError) as error:
                raise Failed(f"UNKNOWN: {leg_selection.unreadable_why(leg.artifact, error, run)}") from error
        read, ran_fresh = reads["ordinary"], reads["fresh"]
        # The one decision every reader of the run's evidence makes (leg_selection.Leg.short_of):
        # the artifact, its ordinary/bep.json or empty-part record, a result there for each label.
        why = leg.short_of(directory, None if read is None else read[1])
        if why is not None:
            raise Failed(f"UNKNOWN: {why}")
        if read is not None:
            legs.append((where, *read))
        if ran_fresh is not None:
            legs.append((where, *ran_fresh))
    if not legs:
        raise Failed(f"{directory} holds no bazel-bep-*/ordinary/bep.json")
    labels = sorted({label for _, _, ran in legs for label in ran})
    # The labels the legs ran, and the inner tests in their data that the wrappers among them run.
    rules = (query_rules(f'let ran = set({" ".join(labels)}) in $ran + attr(tags, "\\b{INNER}\\b", labels(data, $ran))')
             if labels else {})
    listing = Listing()
    for (job, unit, leg), options, ran in legs:
        mode = go_mode(options)
        for label in sorted(ran):
            if label not in rules:
                listing.problems.append(f"bazel-bep-{job}-{leg}: the head's graph has no {label}")
                continue
            for kind, test in holds(label, rules[label], {mode}, checkout, rules):
                listing.add(kind, test, f"{job}/{unit}", f"{label} (leg {leg})")
    head_jobs(checkout, units, listing)
    return listing


# --------------------------------------------------------------------------------- --compare


def compare(run_path, head_path, checkout, out=sys.stdout):
    running = {}
    idle = {}
    for kind, test, where, detail in read_list(head_path):
        if kind == "job":
            running.setdefault((kind, test), []).append(f"job {where} ({detail})")
        elif where == NO_UNIT:
            idle.setdefault((kind, test), []).append(detail)
        else:
            running.setdefault((kind, test), []).append(f"{where} {detail}")
    counts = {"held": 0, "deleted": 0, "MISSING": 0}
    for kind, test, where, _ in read_list(run_path):
        holders = holders_of(running, kind, test, where)
        unrun = holders_of(idle, kind, test, where)
        if kind == "python":
            verdict, reason = python_verdict(test, holders, unrun, checkout)
        elif holders:
            verdict, reason = "held", None
        elif unrun:
            verdict, reason = "MISSING", only_unrun(unrun)
        else:
            verdict, reason = gone(kind, test, where, running, checkout)
        counts[verdict] += 1
        shown = reason if verdict != "held" else ", ".join(holders[:3]) + (
            f" (+{len(holders) - 3} more)" if len(holders) > 3 else "")
        out.write(f"{verdict}\t{kind}\t{test}\t{where}\t{shown}\n")
    total = sum(counts.values())
    out.write(
        f"coverage-list: {total} tests of the run: {counts['held']} held at the head, {counts['deleted']} deleted "
        f"by the head, {counts['MISSING']} held by no target and run by no job that runs in every merge group\n"
    )
    return 1 if counts["MISSING"] else 0


def holders_of(index, kind, test, where):
    """The head's holders of a test of the run, sorted: a step's by its job, a python test's by its
    module, a harness's by its path or a head path that ends in it."""
    if kind == "step":
        return sorted(index.get(("job", where), []))
    if kind == "python":
        return sorted(index.get(("python", test.rsplit(".", 2)[0]), []))
    found = list(index.get((kind, test), []))
    if kind == "harness" and not found:
        found = [holder for (other_kind, path), holders in index.items()
                 if other_kind == "harness" and path.endswith("/" + test) for holder in holders]
    if kind == "go" and not found:
        found = [f"{holder}, a harness that runs go test on it with flags of its own"
                 for holder in index.get(("go-run", test.split(" ", 1)[0]), [])]
    return sorted(found)


def only_unrun(labels):
    return f"held only by {', '.join(labels)}, which no job's unit names"


def python_verdict(test, holders, unrun, checkout):
    module, cls, name = test.rsplit(".", 2)
    candidates = checkout.ending_in(module.replace(".", "/") + ".py")
    declares = [path for path in candidates if declares_test(checkout, path, cls, name)]
    if not candidates:
        return "deleted", f"the head has no module {module}.py"
    if not declares:
        return "deleted", f"no {module}.py of the head declares {cls}.{name} ({', '.join(candidates)})"
    if holders:
        return "held", None
    if unrun:
        return "MISSING", only_unrun(unrun)
    return "MISSING", f"no target runs the module {module} ({', '.join(declares)})"


def declares_test(checkout, path, cls, test):
    text = checkout.text(path)
    return bool(re.search(rf"^class {re.escape(cls)}\b", text, re.M) and re.search(rf"^\s+def {re.escape(test)}\(", text, re.M))


def gone(kind, test, where, head, checkout):
    """A test no head line holds: deleted by the head, with the reason, or MISSING."""
    if kind == "step":
        return "MISSING", f"the head's ci.yaml has no job {where} that a unit or every merge group runs"
    if kind == "go":
        directory = test.split(" ", 1)[0]
        if not checkout.go_test_files(directory):
            return "deleted", f"the head has no Go test file in {directory}"
        runs = sorted(other for (other_kind, other) in head if other_kind == "go" and other.split(" ", 1)[0] == directory)
        return "MISSING", f"no unit runs {directory} so; the head runs it as: {'; '.join(runs) or 'nothing'}"
    if kind in ("bun", "harness"):
        if checkout.exists(test):
            return "MISSING", f"no target holds {test}"
        if kind == "harness":
            matches = checkout.ending_in(test)
            if matches:
                return "MISSING", f"no target holds {', '.join(matches)}"
        return "deleted", f"the head has no file {test}"
    if kind == "lake":
        declared = [path for path in checkout.lakefiles() if test in checkout.lake_targets(path)]
        if declared:
            return "MISSING", f"no target holds {', '.join(declared)}, which declares {test}"
        return "deleted", f"no lakefile of the head declares {test}"
    return "MISSING", f"no head line is of kind {kind}"


# ------------------------------------------------------------------------------------- main


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0], formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--from-run", metavar="DIR")
    mode.add_argument("--from-bep", metavar="DIR")
    parser.add_argument("--run", help="--from-bep: the run whose artifacts DIR holds, which its selection must name")
    mode.add_argument("--from-graph", action="store_true")
    mode.add_argument("--compare", nargs=2, metavar=("RUN_LIST", "HEAD_LIST"))
    parser.add_argument("--root", default=str(DEFAULT_ROOT), help="the checkout at the head (default: this script's)")
    parser.add_argument("--units", help="the units as JSON (default: each test's class, from the head's graph)")
    args = parser.parse_args(argv)
    checkout = Checkout(args.root)
    try:
        if args.compare:
            return compare(args.compare[0], args.compare[1], checkout)
        if args.from_run:
            listing = from_run(args.from_run, checkout)
        elif args.from_bep:
            if not args.run:
                parser.error("--from-bep takes --run <id>, the run whose artifacts it reads")
            listing = from_bep(args.from_bep, args.run, checkout, args.units)
        else:
            listing = from_graph(checkout, args.units)
    except Failed as error:
        print(f"coverage-list: {error}", file=sys.stderr)
        return 2
    listing.write()
    for problem in listing.problems:
        print(f"coverage-list: unreadable record: {problem}", file=sys.stderr)
    return 1 if listing.problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
