#!/usr/bin/env bash
# Every test of this repository runs in a CI job that `ci-ok` needs. This search reads the
# workflows and the tree, runs no `go`, `bun` or build command, and fails on each of the nine ways
# a test can be left out of every such job while each job stays green:
#
#   1. tag: a `_test.go` file whose `//go:build` constraint names a tag that no required step's
#      `go test` passes for that file's package. A name go_build_tags.py's is_tag reads as no tag
#      passes, negated or not: a GOOS or GOARCH name (`linux` among them), an architecture
#      feature (`amd64.v1`), `goN.M`, a `goexperiment.` name, and `unix`, `cgo`, `gc`, `gccgo`,
#      `race`, `msan`, `asan`, `ignore`, `boringcrypto` and `odatrace`;
#   2. skip: a test one required step's `-skip` leaves out and no other required step runs;
#   3. variable: a variable gate - a Go function, or a Bun `skip`/`skipIf`/`if` condition or a
#      choice between `test` and `test.skip` (`const maybe = process.env.X ? test : test.skip`),
#      that reads an environment variable (by a literal name, through a constant of its own
#      package or of another package of the module it imports, in that package's non-test source,
#      through a local or a package-level variable that holds the read, or through a function of
#      its package - its non-test source among them - that returns it) and on that value, or on the
#      error a value package's parse of it returns (`_, err := time.ParseDuration(os.Getenv(X))`
#      and `if err != nil`), skips the test, guards an assertion (`t.Error*`, `t.Fatal*`,
#      `t.Fail*`, `expect(`), or ends its block before one (a bare `return`, a `continue`, and in
#      TestMain an `os.Exit` before `m.Run()`),
#      or hands that value to a function, in any file of the module that imports `testing`, that
#      skips on it (`benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))`) - whose variable no row
#      of .github/test-variables.yaml names, or whose
#      row's class does not hold for it; a gate outside a tool that keeps its test or its
#      assertion from running wherever CI or GITHUB_ACTIONS is set, whatever its row, since
#      GitHub sets both in every job; and a row that names a job that does not set its variable,
#      a job ci-ok does not need, a script that does not set it, or a variable no gate reads. A
#      row names one variable and its class, and the search checks the class against each gate:
#        set and selector: each job the row names sets the variable (a workflow, job or step
#          `env:`, an inline `NAME=value command`, an `export`, an action that writes it into
#          $GITHUB_ENV), and some named job runs the gate's test in a step whose environment
#          holds it; or, where the row names `set_by_script`, that script assigns it or hands it
#          to a container (`docker run -e NAME=…`), and a step of a named job runs the script,
#          itself or through a repository script that runs it from the step's directory or
#          sources it by its path from the checkout's root (`. "$root/lib/x.sh"`, where the
#          sourcing script sets `root=$(cd "$(dirname "$0")/../.." && pwd)` for its own depth, or
#          `root=$GITHUB_WORKSPACE`);
#        prerequisite: the gate calls testprereq.Require, requireOrSkip or skipWithout, or reads
#          GITHUB_ACTIONS and fails there - a Bun `skipIf` among them whose condition holds on
#          GitHub Actions only through terms that read no variable (`notLinux || (omp ===
#          undefined && !onActions)`), and whose test throws or asserts where each other
#          variable the gate reads is missing, before it uses it (`if (omp === undefined)
#          throw …`);
#        tool: the gate is in a `Benchmark…` function or a file that carries the tool line;
#        opt-out: a person's opt-out, a variable whose gate skips where it is set (which way the
#          gate skips is not read): some required job runs the gate's test, and no required step
#          that runs it sets the variable.
#      A gate in a tool holds under any row. A variable a test only sets is no gate, and neither
#      is one its package's own tests pass to a child process (`"NAME=value"`, `NAME + "="`) or a
#      test that its package's tests start again as a child (`-test.run=^TestXHelper$`) reads,
#      or assigns to a package-level variable: the value is the test's own, and the variable
#      keeps its own in every other test. A comparison of one read with one value the test holds,
#      or of a value the test holds with the value a read gave it, whose branches only assert
#      (`if c.Env["PATH"] != os.Getenv("PATH") { t.Fatal(…) }`, `if len(got) != 1 || got[0] !=
#      want { t.Fatal(…) }`), is an assertion on that value and no gate;
#   4. script: a script (a `.sh`, `.bash` or `.py` file, or one that starts with `#!`) whose first
#      15 lines use the words proof, smoke, check or test, or a `*.test.sh` harness whatever its
#      words, that no required step runs - directly, through a script, an action or a
#      `package.json` script it runs, through a test it runs, or as a module a `python3 -m
#      unittest` it runs names - and whose first 15 lines carry neither the tool line (a comment
#      that starts `legion: tool - `) nor the not-a-test line (`legion: not a test - `); and a
#      `*.test.sh` harness, or a script whose header's first line of prose calls it a test or a
#      proof (`A proof that…`, `Tests for…`, `The smoke test of…`), that carries the not-a-test
#      line, which marks only a script that acts on GitHub, a release or a deployment and judges
#      no code;
#   5. schedule: a step of a workflow, of a job, or of its own `if:`, that runs only on `schedule`
#      or `workflow_dispatch` and runs a test command (`go test`, a gotestsum command, `bun test`,
#      `playwright test`, a `bun run` script that comes to one, through a tool's runs lines too, a
#      `.test.sh` harness, or a script whose header's first line of prose calls it a test, a
#      proof, a smoke test or a check, `Checks the packed tarball…`, and that carries no tool
#      line) that no required job runs with the same text in the same directory, unless its
#      workflow carries the tool line and a required job runs each test it runs in the same mode
#      (rule 7);
#   6. unrun: a Go test function (Test, Fuzz, Example) that no required step's go test runs: no
#      step's packages hold its package (a Go module no step runs, a package `go list ./... |
#      grep -Ev` leaves out), no step that runs its package builds its file under that step's
#      GOOS, GOARCH, -tags and -race (a `//go:build` constraint or a `_GOOS`/`_GOARCH` file-name
#      suffix no test step meets; a go vet or a build for a platform is no run), or each step that
#      builds it leaves it out by its -run or -skip. A test that reads raceEnabled counts as run
#      only by a step without -race, and a `//go:build !race` file is built by such a step alone,
#      so either needs a plain step whose -run and -skip select it; a `//go:build race` file needs
#      a -race step. And a Bun test file or a Playwright spec (a test file that imports bun:test or
#      @playwright/test) that no required step's `bun test` or `playwright test` runs;
#   7. outside: a step of a workflow ci-ok does not need (one run on a pull request only when its
#      own files change, on a push, by another event, or a workflow of this repository such a
#      workflow calls) that runs a test command no required job runs with the same text in the
#      same directory; where its workflow carries the tool line, it passes when a required job
#      runs each test it runs in the same mode (a Bun file with the same `--preload`s, a Go test
#      under the same -race, a harness or another script read as a test), so a repeat count
#      passes and a preload no required job passes fails; and the go test step that runs the
#      program checks of a spec directory (`spec-check … checks --dir <dir> --job <job>` fills the
#      `$names` its `go … test -run "^($names)\$"` runs) passes when each test a go check names
#      (`<import path> <test>`) runs in a required job, in the same package and under the step's
#      -tags and -race, a name this search cannot read as a package and a test reported;
#   8. release: a step of a release workflow (.github/workflows/release*.yaml) that runs a test
#      command and that .github/release-checks.yaml does not list with the artifact it checks,
#      a `go test` over the tree's source above all; an entry of that list that names no step of
#      a release workflow; and a listed step running `go test` whose environment holds no
#      variable an earlier step of its own job built (wrote into $GITHUB_ENV, or named in its
#      `with:` or run:, as a build step names the image tag it loads);
#   9. runs: a tool (a source file a package script runs as `bun <file>`) that a workflow step
#      reaches through `bun run`, whose source names in a string a script of that package.json
#      that no `legion: runs - <script> [<argument>…]` line of its first 15 lines names: what a
#      tool runs is read through those lines. A string in either of two places reads a key and
#      names no script: the whole left operand of `in` (`"typecheck" in scripts`), and the whole
#      key of a computed member access (`scripts["typecheck"]`, `scripts?.["typecheck"]`,
#      `scripts!["typecheck"]`, `x.of["typecheck"]`). Every other string still names one: a
#      value, a run's argument, a string in an array (`["bun", "run", "typecheck"]`,
#      `of ["typecheck"]`, `!["typecheck"]`), and a string inside a longer operand of `in`
#      (`x + "typecheck" in scripts`).
#
# A shell step that runs no test command - a release step that checks a version it stamped, a
# scheduled step that reads the runner's disk - is not read.
#
# Each finding is one line, `check-test-reach: <kind>: <path>[:<line>]: <test, tag or variable>:
# <reason>`. It exits 1 when there is one, 0 when there is none, and 2 when it cannot read an
# input: a workflow, the registry, the list of release checks, a step whose `go test` it cannot
# read, a `-skip` or `-run` it cannot read.
#
# A required job is one that the ci-ok job of ci.yaml needs, and ci-ok and pr-title themselves; a job of
# a workflow such a job calls (ci.yaml's jobs call their .github/workflows/ci-job-<id>.yaml) is a
# part of it, whatever its own filter: ci-ok needs it, and a merge group runs it. A part whose
# `if:` admits only `schedule` or `workflow_dispatch`, a step whose own `if:` does, and a step
# that carries `continue-on-error`, run no required test.
#
# A finding .github/test-reach-unhomed.yaml names passes: a test the interim list gives
# a home the tree does not give it yet. An entry of that list that names no finding is a finding of
# its own, `listed`: a required job runs the test now, or it is gone.
#
# How it reads a step. Each job is read once for each leg of its matrix, with each
# `${{ matrix.<name> }}` its steps write replaced by the leg's value, and each job of a workflow
# of this repository a job calls under the inputs that job's `with:` gives, each
# `${{ inputs.<name> }}` replaced; a step that `uses:` a local composite action is read through
# the action's own run: steps, under the inputs its `with:` gives them. A job's GOOS and GOARCH
# are its runner's (darwin on a macos runner, arm64 on an arm one), and a step's env: or its
# command's own `GOOS=`/`GOARCH=` overrides them. A `go test` step is read with
# .github/scripts/go_test_steps.py in any Go module of the tree: its packages, `./...` and
# `go list | grep -Ev` (piped into `xargs` or assigned first, resolved here from the tree, the
# import paths the module's go.mod gives each directory), the packages a legs job's
# `.github/scripts/go_legs.py <module> <job> <leg> <legs>` lister prints (the union of the packages
# .github/go-legs.yaml lists for every leg of that job, each read whole), `for` loops, `-tags`,
# `-race`, `-run`, `-skip`, `-exec`, a gotestsum command (its `--packages`, and the `go test`
# flags after its `--`), a go command behind .github/scripts/go-test.sh, a script the step runs
# whose lines the reader reads, and the scripts .github/scripts/audited_scripts.py's
# AUDITED_SCRIPTS reads (database-skips.sh, backend-count.sh, race-unit.sh, natslive.sh,
# forced-order.sh and its test, by their arguments); a -run of the pattern
# .github/scripts/go-tagged-tests.sh prints is the alternation that script prints, read off the
# source as it reads it. A script of TEST_BINARY_SCRIPTS (pmdoc's
# differential.sh) is read by each `<binary> -test.run '<pattern>'` it runs, with the variables it
# sets for that run. A test file is in a step's build when its constraint and its file name hold
# for the step's GOOS and GOARCH, with `cgo`, the step's `-tags` and, under `-race`, `race`. A
# `-run` and a `-skip` are matched against a test's name level by level, as `go test` splits
# them; only the top level decides whether the test runs. `bun test` reads its paths (a `./` path
# is a file or a directory, any other word a part of the path), `--path-ignore-patterns` and its
# `--preload`s; `-t` narrows the tests of a file it runs and is read as running the file.
# `bun run <script>` is read through the `package.json` of the step's directory, a tool a package
# script runs (`bun <file>`) through the package scripts its `legion: runs - ` lines name, and a
# shell script of the repository the step runs by its path (from the step's directory, or from the
# root through `$GITHUB_WORKSPACE`) through that script's own commands, with the variables it
# exports. A command these read is read past the words that only start it: the variables set
# before it, `env`, `exec`, coreutils `timeout` with its options and duration
# (dispatch-unit-repeat.yaml's lane step runs `exec timeout … bun run test:repeat …`), and
# `.github/scripts/harness-pool.sh start` with its `--minutes` and the name it gives the command,
# which the pool runs in the step's directory (envoy-go-checks runs
# `harness-pool.sh start scripts/approve/ bun test scripts/approve/`), and
# `.github/scripts/bun_test_run.py <name>`, which runs the `bun test` or `bun run` command behind
# it and keeps its JUnit report (every Bun test step of ci.yaml's run wraps its command in it).
# The text of a here-document (`cat > ci.yaml <<'YAML'`) is no command: a harness's fixture runs
# nothing. A step's `"${NAME[@]}"` word is the words a `read -ra NAME <<< "$VAR"` before it read
# from the value its env: blocks give VAR, split at blanks, as ci-job-dispatch-ui.yaml's steps
# run `bun run "${web[@]}"`; an array whose variable no env: block gives a value stays the one
# word. A bare `"$NAME"` or `"${NAME}"` word is the value of a `NAME=<literal>` command earlier
# in the same step (ci-job-envoy-client.yaml runs `main=test:main`, then
# `bun_test_run.py test bun run "$main"`). A `playwright test` runs every spec under its
# `--config`'s directory that its file filters keep: its `--project`s and `--grep` choose among
# those specs and are not read, so a spec counts as run by every Playwright step of its config.
# The Go reader (go_test_steps.py) refuses a line that starts a `go` through such a word by name,
# rather than reading it as no command.
#
# How it reads a gate. A Go file of a test (a `_test.go` file, or one that imports `testing`) is
# read token by token: each function's reads of os.Getenv and os.LookupEnv, the names that hold a
# read (a local; a field assigned one, `r.evidence = …`, which a read of that field, of one under
# it or of r whole holds, and a read of another field, `r.st`, does not; the root of an element
# assigned one, and a container written at a key that holds one, `only[name] = true`; a
# package-level variable a declaration initialises with one, `var dsn = os.Getenv(X)`, or a
# function of the package assigns one to with a plain `=`, but for one that only a test its
# package's tests start again as a child process (`-test.run=^TestXHelper$`), which first skips
# where its own helper variable is unset, assigns one to, itself or through a function only it
# calls: in the test process the variable keeps the value it starts with; a call of a function
# that returns one as a plain value, a function of the package's own non-test source among them,
# as a `liveEnabled() bool` beside the tests), counted where the expression holds the value
# itself or a reshaping of it (strings, strconv, filepath, os.Stat) and not where it is the
# argument of another call; and each `if`, `switch` and `case` whose condition holds one (read
# for its init statement's right side, and not for the names that statement assigns: `if r.st,
# err = open(…); err != nil` reads `open(…)` and `err != nil`, not `r.st` or `err`), with
# the calls its branches make. An `if` whose branch ends the rest of its block - a bare `return`,
# a `continue`, and in TestMain an `os.Exit` - before that rest asserts (in TestMain, before it
# runs `m.Run()`) is a gate on the same terms as one that skips. A call of testprereq.Require
# whose condition holds one is a gate too, and so is each call that names a variable to a
# function that reads the one its caller names and skips or asserts on it, and each call that
# hands a function a value that holds one, where that function - of the caller's package or of
# another package of the module, in any file that imports `testing` - skips on that parameter,
# calls testprereq.Require on it or ends before an assertion on it, itself or through such a
# call of its own (benchtime.Open and benchtime.Timing skip where the value is empty): what the
# function returns carries no variable, and an assertion it makes on what it is handed (`if err
# := op(value); err != nil { t.Fatal(…) }`) is its own check of that value. testprereq.Require is
# no such function: a call of it is read as the gate it is, never also as a call that hands its
# condition to a function whose `if present { return }` ends before its own t.Fatalf. Two shapes
# are no gate: an `if` that is itself an assertion about the environment or on a value the test
# holds (its condition names nothing but reads, their holders, an error and constants, is one
# comparison, `==` or `!=`, of one read with one value that holds none, or uses each read it
# holds only as the value a comparison with a value of the test's own expects, its other terms
# holding none, and its branches only assert: `if _, set := os.LookupEnv(X); set { t.Fatal(…) }`,
# `if len(got) != 1 || got[0] != want { t.Fatal(…) }` with want read off X, `if c.Env["PATH"] !=
# os.Getenv("PATH") { t.Fatal(…) }`), and, inside a block a read guards, an `if err != nil` or
# such a check of the value, which is the block's own reading or writing of what the
# variable names. A read of a variable its package's TestMain sets for the whole test process
# (`os.Setenv(NAME, …)`) is no gate either: the test binary hands itself that value, from what its
# own reads gave it. A Bun or Playwright test file (one that imports `bun:test` or
# `@playwright/test`) is read for its `skipIf`, `if`, `skip` and `fixme` conditions, the condition
# of a choice between a test function and its skip (`cond ? test : test.skip`), the `if` blocks
# that hold an `expect(` or a skip, and an `if` that returns before an `expect(` of the rest of
# its block (`if (!process.env.X) return;`), each resolved through the file's own declarations and
# functions and those of a module of the same package it imports. Which way a gate keeps its test
# out is read for CI and GITHUB_ACTIONS alone: its condition is read with the variable `true` and
# every other unknown (`||`, `&&`, `!`, parentheses, `==` and `!=` or `===` and `!==` between
# reads and strings, and the names that hold a read as it is), and a gate whose skip (or early
# return) is then taken, or whose assertion is then not reached, keeps it out wherever that
# variable is set. A Go gate's test is its `Test` function, or each test of its package (and, for
# a helper package, of each package whose tests import it; for TestMain, every test of its
# package); a Bun gate's test is its file.
#
# How it reads a script's reach. A script counts as run when a required step names it, or a text
# a required step runs names it - an action, a `package.json` script, a script already counted,
# a Go file a required go test builds (a test file only where it runs one of the file's tests, or
# the file holds none), a Bun test file a required step runs, or a module of the same package
# such a Bun test imports - by
# a path whose end is the script's path or by its bare name; a module a required step's `python3
# -m unittest [options] <module>…` names is run in the step's directory, a dotted name as its path
# (`python3 -m unittest -v pg_test stream_test` runs pg_test.py and stream_test.py); a Python
# script reaches another only through an import. A shell text reaches each script a path pattern
# of it names
# (`"$dir"/rows/test-rows-*.sh`) only where a command of the same text sources or runs a script
# of that directory by a path whose variables, read as `*`, match the script too
# (`. "$dir/rows/test-rows-$name.sh"`), as operator-token-minters.test.sh runs its row files.
#
# What it cannot see there: a mention is not a run. A test file that names a script counts as
# running it, so a test that reads a script or lifts its functions out without running the script
# makes the script read as reached. scripts/e2e/lib/nats-callout-omp-pin.test.ts is one: it reads
# nats-callout-sessions.sh's functions through script-functions.ts and starts no run of the script,
# whose own reach is the agent-harness job's nats-callout-sessions part. A Go test file whose
# tests no required step runs names no script that runs: ci-job-plugin-pack.yaml's
# step-models-chain builds packages/daemon/internal/daemon's `//go:build e2e` drivers and runs
# its own tests alone, so the script a driver names in a skip message (`scripts/e2e/x.sh starts a
# nats-server and sets it`) or hands its rig as a label is not reached through the driver.
#
# Files are read from `git ls-files` (tracked and untracked files git does not ignore) where the
# tree is a git checkout, and by a walk of the tree otherwise.
#
# Run from anywhere: .github/scripts/check-test-reach.sh
# CI runs it in ci.yaml's test-reach job, and its tests in ci-job-test.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

# The step reader is .github/scripts/go_test_steps.py, beside this script in the repository it
# checks, which PYTHONPATH names, with audited_scripts.py, which it imports, and the modules this
# search imports: go_build_tags.py, workflow_paths.py for a workflow's events and
# bun_test_record.py for the wrapper a Bun test step runs under. PYTHONDONTWRITEBYTECODE keeps the
# imports from leaving a __pycache__ in the tree.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 <<'PY'
from __future__ import annotations

import fnmatch
import json
import os
import re
import shlex
import subprocess
import sys
from collections import Counter, defaultdict
from collections.abc import Iterator
from dataclasses import dataclass, field
from pathlib import Path

import yaml

import go_test_steps as steps
from bun_test_record import WRAPPER as BUN_TEST_WRAPPER
from go_test_steps import script_lines, squash, step_workdir
from go_build_tags import EXTRA_ARCH, EXTRA_OS, go_skips_dir, is_tag
from workflow_paths import events

ROOT = Path.cwd()
WORKFLOWS = ".github/workflows"
CI = steps.WORKFLOW
REGISTRY = ".github/test-variables.yaml"
RELEASE_CHECKS = ".github/release-checks.yaml"
# The tests the interim list gives a home the tree does not give them yet: each passes while the
# search finds it, and fails once it does not.
UNHOMED = ".github/test-reach-unhomed.yaml"
VERDICT = "ci-ok"
# The jobs main's ruleset requires that ci-ok does not need: the verdict itself, and pr-title.
ALSO_REQUIRED = (VERDICT, "pr-title")
CLASSES = ("set", "selector", "prerequisite", "tool", "opt-out")
JOB_CLASSES = ("set", "selector")
TOOL_LINE = re.compile(r"^\s*(?:#|//|--|;|\*|/\*)\s*legion: tool - \S")
NOT_A_TEST_LINE = re.compile(r"^\s*(?:#|//|--|;|\*|/\*)\s*legion: not a test - \S")
# The words of rule 4, with their inflections and not inside a longer word: `check-…` and
# `_test` count, `checkout`, `latest` and `testdata` do not.
TEST_WORDS = re.compile(r"(?<![A-Za-z])(?:proof|smoke|check|test)(?:s|es|ed|ing|er|ers)?(?![A-Za-z])",
                        re.IGNORECASE)
HEAD_LINES = 15


class Unreadable(Exception):
    """An input this search cannot read, which it will not guess at: exit 2."""


@dataclass(frozen=True)
class Finding:
    kind: str
    path: str
    line: int
    subject: str
    reason: str

    def __str__(self) -> str:
        where = f"{self.path}:{self.line}" if self.line else self.path
        return f"check-test-reach: {self.kind}: {where}: {self.subject}: {self.reason}"


# ------------------------------------------------------------------------------------ the tree
SKIPPED_DIRS = {".git", ".jj", "node_modules"}


def tree_files() -> list[str]:
    if (ROOT / ".git").exists():
        done = subprocess.run(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                              cwd=ROOT, capture_output=True)
        if done.returncode == 0:
            names = {name for name in os.fsdecode(done.stdout).split("\0") if name}
            return sorted(name for name in names
                          if not SKIPPED_DIRS.intersection(name.split("/")) and (ROOT / name).is_file())
    found = []
    for directory, subdirectories, files in os.walk(ROOT):
        subdirectories[:] = sorted(d for d in subdirectories if d not in SKIPPED_DIRS)
        for name in files:
            found.append(os.path.relpath(os.path.join(directory, name), ROOT).replace(os.sep, "/"))
    return sorted(found)


_texts: dict[str, str] = {}


def read_text(path: str) -> str:
    if path not in _texts:
        try:
            _texts[path] = (ROOT / path).read_text(encoding="utf-8", errors="replace")
        except OSError as error:
            raise Unreadable(f"{path}: {error.strerror}") from error
    return _texts[path]


def head(path: str) -> list[str]:
    return read_text(path).splitlines()[:HEAD_LINES]


def carries_tool_line(path: str) -> bool:
    return any(TOOL_LINE.match(line) for line in head(path))


def norm(path: str) -> str:
    return os.path.normpath(path).replace(os.sep, "/").removeprefix("./")


def join(directory: str, path: str) -> str:
    return norm(os.path.join(directory, path)) if directory not in ("", ".") else norm(path)


# The line breaks str.splitlines splits a text at.
LINE_BREAK = re.compile(r"\r\n|[\n\r\v\f\x1c\x1d\x1e\x85\u2028\u2029]")


def lines_of(text: str) -> Iterator[str]:
    """The lines of a text as str.splitlines gives them, one at a time, so that a reader that
    stops at a file's first lines splits no more of it."""
    start = 0
    for match in LINE_BREAK.finditer(text):
        yield text[start:match.start()]
        start = match.end()
    if start < len(text):
        yield text[start:]


class LineCounter:
    """The line of each offset of one text, asked in increasing order: each answer counts only
    the text since the offset asked before it."""

    def __init__(self, text: str):
        self.text, self.at, self.line = text, 0, 1

    def line_of(self, offset: int) -> int:
        self.line += self.text.count("\n", self.at, offset)
        self.at = offset
        return self.line


# --------------------------------------------------------------------------------- the workflows
class LineLoader(yaml.SafeLoader):
    """SafeLoader that keeps each mapping's line, so a finding names where to look."""


class Mapping(dict):
    line = 0


def construct_mapping(loader, node):
    mapping = Mapping(yaml.SafeLoader.construct_mapping(loader, node, deep=True))
    mapping.line = node.start_mark.line + 1
    return mapping


LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, construct_mapping)
_loaded: dict[str, dict] = {}


def load_yaml(path: str) -> dict:
    if path not in _loaded:
        try:
            document = yaml.load(read_text(path), Loader=LineLoader) or {}
        except yaml.YAMLError as error:
            raise Unreadable(f"{path} is not valid YAML: {error}") from error
        if not isinstance(document, dict):
            raise Unreadable(f"{path} is not a mapping")
        _loaded[path] = document
    return _loaded[path]


SCHEDULED = {"schedule", "workflow_dispatch"}
EVENT_TERM = re.compile(r"github\.event_name\s*==\s*'([a-z_]+)'")


def scheduled_only(condition) -> bool:
    """Whether a job's or a step's `if:` admits only schedule and workflow_dispatch runs: a
    disjunction of `github.event_name == '…'` terms, each naming one of the two."""
    if condition is None:
        return False
    text = str(condition).strip()
    text = text.removeprefix("${{").removesuffix("}}").strip()
    terms = [term.strip().strip("()").strip() for term in text.split("||")]
    matched = [EVENT_TERM.fullmatch(term) for term in terms]
    return all(matched) and {m.group(1) for m in matched} <= SCHEDULED


# What GitHub sets in every job's environment.
RUNNER_ENV = frozenset({
    "CI", "GITHUB_ACTION", "GITHUB_ACTIONS", "GITHUB_ACTOR", "GITHUB_API_URL", "GITHUB_BASE_REF",
    "GITHUB_ENV", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_GRAPHQL_URL", "GITHUB_HEAD_REF",
    "GITHUB_JOB", "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_REF", "GITHUB_REF_NAME", "GITHUB_REPOSITORY",
    "GITHUB_REPOSITORY_OWNER", "GITHUB_RUN_ATTEMPT", "GITHUB_RUN_ID", "GITHUB_RUN_NUMBER",
    "GITHUB_SERVER_URL", "GITHUB_SHA", "GITHUB_STEP_SUMMARY", "GITHUB_WORKFLOW", "GITHUB_WORKSPACE",
    "HOME", "PATH", "RUNNER_ARCH", "RUNNER_NAME", "RUNNER_OS", "RUNNER_TEMP", "RUNNER_TOOL_CACHE",
})
# The variables GitHub sets in every job, each to `true`: a gate that keeps its test (or its
# assertion) from running wherever one of them is set keeps it out of every job, whatever its row.
ALWAYS_SET = {"CI": "true", "GITHUB_ACTIONS": "true"}
GITHUB_ENV_WRITE = re.compile(r">>\s*\"?\$\{?GITHUB_ENV\b")
ENV_ENTRY = re.compile(r"(?:echo|printf)\s+(?:-[a-z]+\s+)?[\"']?([A-Za-z_][A-Za-z0-9_]*)(?:=|<<)")
EXPORT = re.compile(r"(?:^|[;&|]\s*)export\s+((?:[A-Za-z_][A-Za-z0-9_]*(?:=\S*)?\s*)+)")
INLINE = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)=")


def env_written(script: str) -> set[str]:
    """The variables a run: script writes into $GITHUB_ENV, which every later step of its job
    inherits."""
    names = set()
    for line in script_lines(script):
        if GITHUB_ENV_WRITE.search(line):
            names.update(ENV_ENTRY.findall(line))
    return names


def exported(script: str) -> set[str]:
    names = set()
    for line in script_lines(script):
        for match in EXPORT.finditer(line):
            names.update(INLINE.match(word).group(1) if "=" in word else word
                         for word in match.group(1).split() if re.match(r"[A-Za-z_]", word))
    return names


@dataclass
class Part:
    job: str  # ci.yaml's job id, or the id of the job of another workflow it starts from
    workflow: str  # the file holding the part's steps
    name: str  # the part's own job id in that file
    body: dict
    document: dict
    required: bool
    arch: str
    goos: str = "linux"  # the runner's: darwin on a macos runner, windows on a windows one
    leg: dict = field(default_factory=dict)  # the matrix values of this leg of the job
    inputs: dict = field(default_factory=dict)  # what the job that calls its workflow gives it

    @property
    def contexts(self) -> dict[str, dict[str, str]]:
        return {"matrix": self.leg, "inputs": self.inputs}


@dataclass
class RunStep:
    part: Part
    name: str
    line: int
    workdir: str
    script: str
    env: frozenset[str]
    exported: frozenset[str]
    skipped: bool  # continue-on-error
    scheduled: bool  # its own `if:`, or its action step's, admits only schedule and workflow_dispatch
    values: dict = field(default_factory=dict)  # its env: blocks' variables, with their values
    own_name: str = ""  # the workflow step's own name, an action's step under it included
    keys: frozenset[str] = frozenset()  # the workflow step's name, id and uses, as a list names it

    @property
    def label(self) -> str:
        return f"{self.part.workflow}'s {self.part.name} / {self.name}"


def runner_platform(runs_on: str) -> tuple[str, str]:
    """The GOOS and GOARCH a job's `runs-on` gives its steps."""
    goos = "darwin" if "macos" in runs_on else "windows" if "windows" in runs_on else "linux"
    return goos, "arm64" if "arm" in runs_on else "amd64"


def parts_of(job_id: str, workflow: str, name: str, body: dict, document: dict, required: bool,
             seen: frozenset, inputs: dict | None = None) -> list[Part]:
    """The parts one job is: itself, once for each leg of its matrix, or each part of the
    workflow of this repository it calls, under the inputs its `with:` gives that workflow."""
    required = required and not scheduled_only(body.get("if"))
    inputs = inputs or {}
    uses = str(body.get("uses") or "")
    if uses.startswith(steps.LOCAL_WORKFLOW):
        path = uses.removeprefix("./")
        if not (ROOT / path).is_file():
            raise Unreadable(f"{workflow}'s {name} calls {path}, which is not in the repository")
        if path in seen:
            return []
        called = load_yaml(path)
        found = []
        for leg in steps.matrix_legs(body):
            given = {**steps.input_defaults(called),
                     **{str(k): steps.substitute(steps.context_text(v), {"matrix": leg, "inputs": inputs})
                        for k, v in (body.get("with") or {}).items()}}
            for part, part_body in (called.get("jobs") or {}).items():
                found += parts_of(job_id, path, part, part_body or {}, called, required, seen | {path}, given)
        return found
    if uses:
        return []
    found = []
    for leg in steps.matrix_legs(body):
        goos, arch = runner_platform(steps.substitute(str(body.get("runs-on") or ""), {"matrix": leg, "inputs": inputs}))
        found.append(Part(job=job_id, workflow=workflow, name=name, body=body, document=document,
                          required=required, arch=arch, goos=goos, leg=leg, inputs=inputs))
    return found


def step_keys(step: dict) -> frozenset[str]:
    """The names a list gives a workflow step by: its name, its id and its uses."""
    return frozenset(str(step[key]) for key in ("name", "id", "uses") if step.get(key))


def run_steps(part: Part) -> list[RunStep]:
    contexts = part.contexts
    values = {**steps.env_text(part.document.get("env"), contexts), **steps.env_text(part.body.get("env"), contexts)}
    base = set(RUNNER_ENV) | set(values)
    written: set[str] = set()
    found = []
    for index, step in enumerate(part.body.get("steps") or []):
        name = str(step.get("name") or f"step {index + 1}")
        keys = step_keys(step)
        step_values = {**values, **steps.env_text(step.get("env"), contexts)}
        skipped = bool(step.get("continue-on-error"))
        scheduled = scheduled_only(step.get("if"))
        line = getattr(step, "line", 0)
        # Each step of a composite action sees what the action's earlier steps wrote into
        # $GITHUB_ENV, as each later step of the job does.
        for run in step_runs(part, step):
            run_scheduled = scheduled or scheduled_only(run.condition)
            env = frozenset(base | written | set(step_values) | set(run.values))
            found.append(RunStep(part, f"{name} ({run.action})" if run.action else name, line, run.workdir,
                                 run.script, env, frozenset(exported(run.script)), skipped, run_scheduled,
                                 {**step_values, **run.values}, name, keys))
            if not run_scheduled:
                written |= env_written(run.script)
    return found


@dataclass
class StepRun:
    script: str
    workdir: str
    values: dict  # the variables an action's step's own env: sets
    action: str = ""  # the action file the step is of, or "" for a workflow's own run: step
    condition: object = None  # an action's step's own `if:`


def step_runs(part: Part, step: dict) -> list[StepRun]:
    """What one workflow step runs, with the leg's matrix values and the caller's inputs read in:
    its own run:, or the run: of each step of the local composite action it uses, under the
    inputs its `with:` gives them."""
    contexts = part.contexts
    if step.get("run"):
        return [StepRun(steps.substitute(str(step["run"]), contexts),
                        steps.substitute(step_workdir(part.document, part.body, step), contexts), {})]
    given = {str(k): steps.substitute(steps.context_text(v), contexts) for k, v in (step.get("with") or {}).items()}
    found = []
    for path, inner, inputs in steps.local_action_steps(str(step.get("uses") or ""), given):
        inner_contexts = {"inputs": inputs}
        found.append(StepRun(steps.substitute(str(inner["run"]), inner_contexts), steps.action_workdir(inner, inputs),
                             steps.env_text(inner.get("env"), inner_contexts), path, inner.get("if")))
    return found


@dataclass
class Workflows:
    parts: list[Part]
    steps: list[RunStep]
    required_jobs: set[str]


def workflows() -> Workflows:
    ci = load_yaml(CI)
    jobs = ci.get("jobs") or {}
    if VERDICT not in jobs:
        raise Unreadable(f"{CI} has no {VERDICT} job")
    needs = jobs[VERDICT].get("needs") or []
    required = set([needs] if isinstance(needs, str) else needs) | set(ALSO_REQUIRED)
    parts = []
    for job_id, body in jobs.items():
        parts += parts_of(job_id, CI, job_id, body or {}, ci, job_id in required, frozenset())
    found = [step for part in parts for step in run_steps(part)]
    return Workflows(parts, found, required)


def required_steps(flows: Workflows) -> list[RunStep]:
    return [step for step in flows.steps if step.part.required and not step.skipped and not step.scheduled]


# --------------------------------------------------------------------------------- the Go tree
GOOS = frozenset({"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux",
                  "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows"}) | EXTRA_OS
GOARCH = frozenset({"386", "amd64", "arm", "arm64", "loong64", "mips", "mipsle", "mips64", "mips64le",
                    "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}) | EXTRA_ARCH
GO_RELEASES = frozenset(f"go1.{minor}" for minor in range(1, 40))


CONSTRAINT_TOKEN = re.compile(r"\s*(\(|\)|!|&&|\|\||[^\s()!&|]+)")


def constraint_names(expression: str) -> list[str]:
    return [token for token in CONSTRAINT_TOKEN.findall(expression) if token not in ("(", ")", "!", "&&", "||")]


def evaluate(expression: str, true: set[str]) -> bool:
    tokens = CONSTRAINT_TOKEN.findall(expression)
    position = 0

    def peek():
        return tokens[position] if position < len(tokens) else None

    def take():
        nonlocal position
        position += 1
        return tokens[position - 1]

    def disjunction():
        value = conjunction()
        while peek() == "||":
            take()
            value = conjunction() or value
        return value

    def conjunction():
        value = unary()
        while peek() == "&&":
            take()
            value = unary() and value
        return value

    def unary():
        token = take()
        if token == "!":
            return not unary()
        if token == "(":
            value = disjunction()
            take()
            return value
        return token in true

    return disjunction()


def filename_holds(name: str, goos: str, goarch: str) -> bool:
    stem = name.removesuffix(".go").removesuffix("_test")
    parts = stem.split("_")[1:]
    if len(parts) >= 2 and parts[-2] in GOOS and parts[-1] in GOARCH:
        return parts[-2] == goos and parts[-1] == goarch
    if parts and parts[-1] in GOOS:
        return parts[-1] == goos
    if parts and parts[-1] in GOARCH:
        return parts[-1] == goarch
    return True


GO_TEST_FUNC = re.compile(r"^func\s+((?:Test|Fuzz|Example|Benchmark)[A-Za-z0-9_]*)\s*\(", re.M)
CONSTRAINT_LINE = re.compile(r"^//go:build\s+(.+?)\s*$")


@dataclass(eq=False)
class GoFile:
    path: str
    directory: str
    is_test: bool
    constraint: str | None
    constraint_line: int
    tests: list[tuple[str, int]]
    text: str
    _builds: dict = field(default_factory=dict, repr=False)

    def builds(self, true: frozenset[str], goos: str, goarch: str) -> bool:
        key = (true, goos, goarch)
        if key not in self._builds:
            self._builds[key] = (filename_holds(Path(self.path).name, goos, goarch)
                                 and (self.constraint is None or evaluate(self.constraint, true)))
        return self._builds[key]

    @property
    def tool(self) -> bool:
        return carries_tool_line(self.path)


def go_header(text: str) -> tuple[str | None, int]:
    """The `//go:build` expression of a file's leading comments, and its line."""
    constraint, line = None, 0
    in_block = False
    for number, raw in enumerate(lines_of(text), start=1):
        stripped = raw.strip()
        if in_block:
            if "*/" in stripped:
                in_block = False
            continue
        if not stripped or stripped.startswith("//"):
            found = CONSTRAINT_LINE.match(stripped)
            if found and constraint is None:
                constraint, line = found.group(1), number
            continue
        if stripped.startswith("/*"):
            in_block = "*/" not in stripped
            continue
        break
    return constraint, line


@dataclass
class GoTree:
    files: dict[str, GoFile]  # path -> file
    by_directory: dict[str, list[GoFile]]
    modules: dict[str, str]  # module directory -> module path

    def import_path(self, directory: str) -> str | None:
        module = self.module_of(directory)
        if module is None:
            return None
        relative = directory[len(module):].lstrip("/") if module != "." else directory
        return self.modules[module] + (f"/{relative}" if relative else "")

    def module_of(self, directory: str) -> str | None:
        best = None
        for module in self.modules:
            if directory == module or directory.startswith(f"{module}/") or module == ".":
                if best is None or len(module) > len(best):
                    best = module
        return best

    def directory_of(self, import_path: str) -> str | None:
        best = None
        for module, path in self.modules.items():
            if import_path == path or import_path.startswith(f"{path}/"):
                if best is None or len(path) > len(self.modules[best]):
                    best = module
        if best is None:
            return None
        rest = import_path[len(self.modules[best]):].lstrip("/")
        return join(best, rest) if rest else best


def go_tree(files: list[str]) -> GoTree:
    modules = {}
    for path in files:
        if Path(path).name == "go.mod":
            found = re.search(r"^module\s+(\S+)", read_text(path), re.M)
            if found:
                modules[norm(str(Path(path).parent))] = found.group(1)
    tree = GoTree({}, defaultdict(list), modules)
    for path in files:
        if not path.endswith(".go"):
            continue
        parts = path.split("/")
        if any(part == "testdata" or part == "vendor" or part.startswith((".", "_")) for part in parts):
            continue
        directory = "/".join(parts[:-1]) or "."
        if tree.module_of(directory) is None:
            continue
        text = read_text(path)
        constraint, line = go_header(text)
        is_test = path.endswith("_test.go")
        tests = []
        if is_test:
            lines = LineCounter(text)
            for match in GO_TEST_FUNC.finditer(text):
                name = match.group(1)
                if name == "TestMain":
                    continue
                suffix = re.sub(r"^(Test|Fuzz|Example|Benchmark)", "", name)
                if suffix and suffix[0].islower():
                    continue
                tests.append((name, lines.line_of(match.start())))
        go_file = GoFile(path, directory, is_test, constraint, line, tests, text)
        tree.files[path] = go_file
        tree.by_directory[directory].append(go_file)
    return tree


# The GOOS values the `unix` constraint holds for.
UNIX = frozenset({"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "linux",
                  "netbsd", "openbsd", "solaris"})


def truths(tags: str, race: bool, goos: str, goarch: str) -> frozenset[str]:
    """The names a constraint reads as true in a step's build: its GOOS (linux unless the runner
    or the step says otherwise) and its architecture, cgo, every release, the step's -tags and,
    under -race, race."""
    true = {goos, goarch, "gc", "cgo"} | GO_RELEASES | ({"unix"} if goos in UNIX else set())
    true |= {tag for tag in re.split(r"[,\s]+", tags) if tag}
    if race:
        true.add("race")
    return frozenset(true)


@dataclass(eq=False)
class GoRun:
    """One `go test` of a step: the package directories it builds and how, and the variables in
    its environment."""

    step: RunStep
    directories: list[str]
    tags: str
    race: bool
    run: str
    skip: list[str]
    goos: str
    goarch: str
    env: frozenset[str]

    def __post_init__(self) -> None:
        self.true = truths(self.tags, self.race, self.goos, self.goarch)
        self.directory_set = set(self.directories)
        self._files: dict[str, list[GoFile]] = {}
        self._pattern = None
        if self.run:
            try:
                self._pattern = re.compile(split_levels(self.run)[0])
            except re.error as error:
                raise Unreadable(f"{self.step.label}: -run {self.run!r} is no pattern this search reads: {error}")

    def files(self, tree: GoTree, directory: str) -> list[GoFile]:
        if directory not in self._files:
            self._files[directory] = [f for f in tree.by_directory.get(directory, [])
                                      if f.builds(self.true, self.goos, self.goarch)]
        return self._files[directory]

    def builds(self, go_file: GoFile) -> bool:
        return go_file.directory in self.directory_set and go_file.builds(self.true, self.goos, self.goarch)

    def runs(self, name: str) -> bool:
        if name.startswith("Benchmark") or name in self.skip:
            return False
        return self._pattern is None or self._pattern.search(name) is not None

    def runs_file(self, go_file: GoFile) -> bool:
        """Whether a file it builds runs here: a file that is no test, a test file of no Test,
        Fuzz or Example function (a file of helpers), or one that holds a test this run runs."""
        tests = [name for name, _ in go_file.tests if not name.startswith("Benchmark")]
        return not go_file.is_test or not tests or any(self.runs(name) for name in tests)


def split_levels(pattern: str) -> list[str]:
    """A -run or -skip pattern split at each `/` outside brackets and parentheses, as `go test`
    splits it into one pattern per level of subtests."""
    levels, current, depth, bracket, escaped = [], "", 0, False, False
    for char in pattern:
        if escaped:
            current += char
            escaped = False
            continue
        if char == "\\":
            current += char
            escaped = True
            continue
        if bracket:
            bracket = char != "]"
        elif char == "[":
            bracket = True
        elif char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
        elif char == "/" and depth == 0:
            levels.append(current)
            current = ""
            continue
        current += char
    levels.append(current)
    return levels


def buildable_directory(tree: GoTree, directory: str, true: set[str], goos: str, goarch: str) -> bool:
    return any(f.builds(true, goos, goarch) for f in tree.by_directory.get(directory, []))


def expand_pattern(tree: GoTree, workdir: str, argument: str, true: set[str], goos: str,
                   goarch: str) -> list[str]:
    """The package directories one argument of a go command names, from its directory."""
    if argument.endswith("/...") or argument == "...":
        base = argument[:-4].rstrip("/") if argument != "..." else "."
        if base.startswith((".", "/")):
            top = join(workdir, base)
        else:
            top = tree.directory_of(base)
            if top is None:
                raise Unreadable(f"{argument} names no package of this tree's modules")
        found = []
        for directory in sorted(tree.by_directory):
            if directory == top or directory.startswith(f"{top}/") or top == ".":
                relative = directory[len(top):].lstrip("/") if top != "." else directory
                parent, skipped = ROOT / top, False
                for part in [p for p in relative.split("/") if p]:
                    if go_skips_dir(parent, part):
                        skipped = True
                        break
                    parent = parent / part
                if not skipped and buildable_directory(tree, directory, true, goos, goarch):
                    found.append(directory)
        return found
    if argument.startswith((".", "/")):
        return [join(workdir, argument.rstrip("/") or ".")]
    directory = tree.directory_of(argument)
    if directory is None:
        raise Unreadable(f"{argument} names no package of this tree's modules")
    return [directory]


def tagged_tests(tree: GoTree, tag: str, directory: str) -> str:
    """What .github/scripts/go-tagged-tests.sh prints for a tag and a directory, read the way it
    reads the source, with its refusals."""
    names = set()
    tagged = 0
    for go_file in sorted(tree.by_directory.get(directory, []), key=lambda f: f.path):
        if not go_file.is_test:
            continue
        constraint = (go_file.constraint or "").strip()
        if constraint == tag:
            tagged += 1
            names |= {name for name, _ in go_file.tests if not name.startswith("Benchmark")}
        elif constraint and tag in constraint_names(constraint):
            raise steps.Refused(f"go-tagged-tests.sh refuses {go_file.path}: '//go:build {constraint}' "
                                f"names '{tag}' in a shape it will not read")
    if not tagged:
        raise steps.Refused(f"go-tagged-tests.sh refuses {directory}: no *_test.go file in it is "
                            f"constrained by '//go:build {tag}' alone")
    if not names:
        raise steps.Refused(f"go-tagged-tests.sh refuses {directory}: its '//go:build {tag}' files "
                            "declare no Test, Fuzz or Example function")
    return "^(" + "|".join(sorted(names)) + ")$"


GREP = re.compile(r"^grep\s+(?P<flags>-[A-Za-z]+)\s+(?P<pattern>.+)$")


def shell_parts(text: str, operators: tuple[str, ...] = ("&&", "||", ";", "|")) -> list[tuple[str, str]]:
    """A line split at each operator outside quotes: each part, stripped, and the same part less
    its quoted and escaped characters, so the parentheses and braces left in it are the shell's
    own."""
    parts, current, bare, index, quote = [], "", "", 0, None
    while index < len(text):
        char = text[index]
        if quote:
            current += char
            if char == "\\" and quote == '"' and index + 1 < len(text):
                current += text[index + 1]
                index += 2
                continue
            if char == quote:
                quote = None
            index += 1
            continue
        if char in "'\"":
            quote = char
            current += char
            index += 1
            continue
        if char == "\\" and index + 1 < len(text):
            current += text[index:index + 2]
            index += 2
            continue
        operator = next((o for o in operators if text.startswith(o, index)), None)
        if operator:
            parts.append((current.strip(), bare.strip()))
            current = bare = ""
            index += len(operator)
            continue
        current += char
        bare += char
        index += 1
    parts.append((current.strip(), bare.strip()))
    return parts


def split_shell(text: str, operators: tuple[str, ...]) -> list[str]:
    """A line split at each operator outside quotes, each part stripped."""
    return [part for part, _ in shell_parts(text, operators)]


def static_answer(tree: GoTree, goos: str, goarch: str):
    """The answer go_test_steps.read_block asks for, read off the tree: the alternation
    go-tagged-tests.sh prints, the packages a legs job's go_legs.py lister stands for (the union
    of the job's legs, go_test_steps.legs_packages), and the import paths `go list … | grep …`
    prints."""

    def answer(step: steps.Step, text: str) -> str:
        if steps.TAGGED_TESTS in text:
            words = shlex.split(text)
            at = next(i for i, word in enumerate(words) if word.endswith(steps.TAGGED_TESTS.split("/")[-1]))
            if len(words) != at + 3:
                raise steps.Refused(f"{step.label}: `{text}` is no call of go-tagged-tests.sh this search reads")
            return tagged_tests(tree, words[at + 1], join(step.workdir, words[at + 2].rstrip("/")))
        legs = steps.legs_packages(step, text)
        if legs is not None:
            return "\n".join(legs)
        stages = split_shell(text, ("|",))
        words = shlex.split(stages[0])
        if words[:2] != ["go", "list"] or any(word.startswith("-") for word in words[2:]):
            raise steps.Refused(f"{step.label}: `{text}` is no package lister this search reads")
        true = truths("", False, goos, goarch)
        directories = []
        for argument in words[2:] or ["."]:
            directories += expand_pattern(tree, step.workdir, argument, true, goos, goarch)
        paths = [tree.import_path(d) or d for d in dict.fromkeys(directories)]
        for stage in stages[1:]:
            grep = GREP.match(stage)
            if not grep or set(grep.group("flags")[1:]) - set("Ev"):
                raise steps.Refused(f"{step.label}: `{stage}` is no filter this search reads")
            pattern = shlex.split(grep.group("pattern"))[0]
            keep = "v" not in grep.group("flags")
            paths = [p for p in paths if (re.search(pattern, p) is not None) == keep]
        return "\n".join(paths)

    return answer


def go_runs(flows: Workflows, tree: GoTree) -> list[GoRun]:
    runs = []
    for step in required_steps(flows):
        runs += step_go_runs(tree, step)
        for line in commands(step.script):
            runs += binary_runs(tree, step, line)
    return runs


def step_go_runs(tree: GoTree, step: RunStep) -> list[GoRun]:
    """The `go test` commands one step starts, read by go_test_steps.step_of in any Go module of
    the tree: in its own run:, in the script it runs, through the composite action it is a step
    of, and with its matrix leg's values and its caller's inputs read in."""
    shared = steps.step_of(step.part.workflow, step.part.name, step.own_name, step.workdir, step.script,
                           tuple(sorted(tree.modules)))
    if shared is None:
        return []
    goos, goarch = platform(step, {})
    return [go_run(tree, step, command) for command in steps.commands_of(shared, static_answer(tree, goos, goarch))]


def platform(step: RunStep, command_env: dict) -> tuple[str, str]:
    """The GOOS and GOARCH a command builds for: its own line's, else its step's env:, else its
    runner's."""
    return (command_env.get("GOOS") or step.values.get("GOOS") or step.part.goos,
            command_env.get("GOARCH") or step.values.get("GOARCH") or step.part.arch)


def go_run(tree: GoTree, step: RunStep, command: steps.GoTest, extra: frozenset = frozenset()) -> GoRun:
    goos, goarch = platform(step, command.env)
    true = truths(command.tags, command.race, goos, goarch)
    directories = []
    for argument in command.packages:
        directories += expand_pattern(tree, command.step.workdir, argument, true, goos, goarch)
    return GoRun(step, list(dict.fromkeys(directories)), command.tags, command.race,
                 command.run, steps.skip_names(command.skip) or [], goos, goarch,
                 frozenset(step.env | step.exported | inline_env(step.script) | set(command.env) | extra))


# The scripts that build one package's test binary with `go test -c` and run tests of it with
# `-test.run`, read by their own text: each `<binary> -test.run '<pattern>'` line, with the
# variables it sets before it, is a run of that package's tests matching the pattern.
TEST_BINARY_SCRIPTS = {
    "packages/envoy/internal/dispatch/pmdoc/gen/differential.sh": "packages/envoy/internal/dispatch/pmdoc",
}
TEST_BINARY_RUN = re.compile(r"^\s*((?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*)\S+\.test\"?\s+-test\.run\s+'([^']+)'", re.M)


def binary_runs(tree: GoTree, step: RunStep, line: str) -> list[GoRun]:
    words = words_of(line)
    while words and INLINE.match(words[0]):
        words = words[1:]
    script = repository_script(step.workdir, words) or ""
    if script not in TEST_BINARY_SCRIPTS:
        return []
    text = re.sub(r"\\\n\s*", " ", read_text(script))
    if "go test -c" not in text:
        raise Unreadable(f"{script} no longer builds its test binary with `go test -c`, as this search reads it")
    found = []
    for match in TEST_BINARY_RUN.finditer(text):
        names = frozenset(INLINE.match(word).group(1) for word in match.group(1).split())
        command = steps.GoTest(steps.Step(step.part.workflow, step.part.name, step.name, TEST_BINARY_SCRIPTS[script], line),
                               match.group(0), ["."], run=match.group(2))
        found.append(go_run(tree, step, command, names))
    if not found:
        raise Unreadable(f"{script} runs no `<binary> -test.run '<pattern>'` this search reads")
    return found


# ------------------------------------------------------------------------- rule 1: build tags
def tag_findings(tree: GoTree, runs: list[GoRun]) -> list[Finding]:
    found = []
    for go_file in tree.files.values():
        if not go_file.is_test or go_file.constraint is None:
            continue
        tags = [name for name in constraint_names(go_file.constraint) if is_tag(name, (GOOS, GOARCH))]
        if not tags:
            continue
        if any(run.builds(go_file) for run in runs):
            continue
        found.append(Finding("tag", go_file.path, go_file.constraint_line, ",".join(dict.fromkeys(tags)),
                             f"no required step's go test builds {go_file.directory} with "
                             f"`//go:build {go_file.constraint}` true"))
    return found


# ------------------------------------------------------------------------------- rule 2: -skip
def skip_findings(tree: GoTree, runs: list[GoRun]) -> list[Finding]:
    found = []
    for run in runs:
        for directory in run.directories:
            for go_file in run.files(tree, directory):
                for name, line in go_file.tests:
                    if name not in run.skip:
                        continue
                    if any(other.step is not run.step and other.builds(go_file) and other.runs(name)
                           for other in runs):
                        continue
                    found.append(Finding("skip", go_file.path, line, name,
                                         f"{run.step.label} skips it and no other required step runs it"))
    return found


# ------------------------------------------------------------------------------ rule 6: unrun
def race_readers(tree: GoTree) -> set[tuple[str, str]]:
    """The (file, test) pairs whose test function reads raceEnabled: a test that changes what it
    does under the race detector, so a -race step does not run it whole."""
    found = set()
    for go_file in tree.files.values():
        if not go_file.is_test or "raceEnabled" not in go_file.text:
            continue
        for function in go_functions(go_file, go_tokens(go_file.text)):
            if not function.receiver and any(t.kind == "ident" and t.text == "raceEnabled" for t in function.body):
                found.add((go_file.path, function.name))
    return found


def unrun_findings(tree: GoTree, runs: list[GoRun], reported: set) -> list[Finding]:
    """Each test function (Test, Fuzz, Example) that no required step's go test runs: no step's
    packages hold its package, no step that runs its package builds its file under that step's
    GOOS, GOARCH, -tags and -race, or each step that builds it leaves it out by its -run or
    -skip. A test that reads raceEnabled counts as run only by a step without -race. A file the
    tag rule names, and a test the skip rule names, are theirs (`reported`)."""
    by_directory: dict[str, list[GoRun]] = defaultdict(list)
    for run in runs:
        for directory in run.directory_set:
            by_directory[directory].append(run)
    readers = race_readers(tree)
    found = []
    for go_file in tree.files.values():
        if not go_file.is_test or go_file.path in reported:
            continue
        candidates = by_directory.get(go_file.directory, [])
        building = [run for run in candidates if run.builds(go_file)]
        for name, line in go_file.tests:
            if name.startswith("Benchmark") or (go_file.path, name) in reported:
                continue
            race_impossible = (go_file.path, name) in readers
            if any(run.runs(name) and not (race_impossible and run.race) for run in building):
                continue
            found.append(Finding("unrun", go_file.path, line, name,
                                 unrun_reason(go_file, name, candidates, building, race_impossible)))
    return found


def unrun_reason(go_file: GoFile, name: str, candidates: list[GoRun], building: list[GoRun],
                 race_impossible: bool) -> str:
    def labels(runs: list[GoRun]) -> str:
        named = sorted({run.step.label for run in runs})
        return ", ".join(named[:3]) + (f" and {len(named) - 3} more" if len(named) > 3 else "")

    if not candidates:
        return f"no required step's go test runs its package, {go_file.directory}"
    if not building:
        shape = (f"`//go:build {go_file.constraint}`" if go_file.constraint is not None
                 else f"its file name's `{Path(go_file.path).stem.removesuffix('_test').rsplit('_', 1)[-1]}`")
        return (f"{shape} holds for none of the GOOS, GOARCH, -tags and -race of the required steps that run "
                f"its package ({labels(candidates)}), and a go vet or a build is no run")
    if race_impossible and any(run.runs(name) for run in building):
        return (f"it reads raceEnabled, so only a step without -race runs it whole, and each required step "
                f"that runs it ({labels([run for run in building if run.runs(name)])}) runs it under -race")
    kept_out = " (its `//go:build " + go_file.constraint + "` keeps it out of each -race build)" if (
        go_file.constraint and "race" in constraint_names(go_file.constraint)
        and not any(run.race for run in building)) else ""
    return f"each required step that builds it{kept_out} ({labels(building)}) leaves it out by its -run or -skip"


def go_runners(tree: GoTree, runs: list[GoRun], go_file: GoFile, test: str | None) -> list[GoRun]:
    """The required go tests that run `test` of `go_file`, or any test of its package (and of each
    package whose tests import it, for a helper package) where `test` is None."""
    if test is not None:
        return [run for run in runs if run.builds(go_file) and run.runs(test)]
    directories = {go_file.directory}
    if not go_file.is_test:
        target = tree.import_path(go_file.directory)
        for other in tree.files.values():
            if other.is_test and target and f'"{target}"' in other.text:
                directories.add(other.directory)
    found = []
    for run in runs:
        for directory in directories & run.directory_set:
            if any(run.runs(name) for f in run.files(tree, directory) for name, _ in f.tests):
                found.append(run)
                break
    return found


# ------------------------------------------------------------------------- rule 3: Go gates
GO_TOKEN = re.compile(r"""
    (?P<nl>\n)
  | (?P<ws>[ \t\r\f]+)
  | (?P<comment>//[^\n]*|/\*.*?\*/)
  | (?P<raw>`[^`]*`)
  | (?P<str>"(?:[^"\\\n]|\\.)*")
  | (?P<rune>'(?:[^'\\\n]|\\.)*')
  | (?P<ident>[A-Za-z_][A-Za-z0-9_]*)
  | (?P<num>[0-9][A-Za-z0-9_.]*)
  | (?P<op>:=|==|!=|<=|>=|&&|\|\||<-|\+\+|--|\.\.\.|[-+*/%&|^<>=!(){}\[\],;.:~])
  | (?P<other>.)
""", re.S | re.X)


@dataclass(frozen=True)
class Tok:
    kind: str
    text: str
    line: int


def go_tokens(text: str) -> list[Tok]:
    return list(go_token_stream(text))


def go_token_stream(text: str, start: int = 0) -> Iterator[Tok]:
    """The tokens of a Go text from offset `start`, read as they are asked for, each line counted
    from that offset."""
    line = 1
    for match in GO_TOKEN.finditer(text, start):
        kind = match.lastgroup
        value = match.group()
        if kind == "nl" or (kind == "comment" and "\n" in value):
            yield Tok("nl", "\n", line)
        elif kind not in ("ws", "comment", "other"):
            yield Tok(kind, value, line)
        if kind in ("nl", "comment", "raw"):
            line += value.count("\n")


def declaration_tokens(text: str, start: int) -> list[Tok]:
    """The tokens of the package-level `var` declaration at offset `start`: to the `)` that closes
    its block, or to its line's end outside brackets."""
    tokens, depth = [], 0
    for token in go_token_stream(text, start):
        tokens.append(token)
        if token.text in ("(", "[", "{"):
            depth += 1
        elif token.text in (")", "]", "}"):
            depth -= 1
            if depth == 0 and tokens[1].text == "(":
                break
        elif token.kind == "nl" and depth == 0:
            break
    return tokens


def go_string(text: str) -> str | None:
    if text.startswith('"') and text.endswith('"') and len(text) >= 2:
        try:
            return json.loads(text)
        except ValueError:
            return text[1:-1]
    if text.startswith("`") and text.endswith("`") and len(text) >= 2:
        return text[1:-1]
    return None


CLOSING = {"(": ")", "[": "]", "{": "}"}


def match_close(tokens: list[Tok], start: int) -> int:
    """The index of the bracket that closes tokens[start]."""
    opening = tokens[start].text
    closing = CLOSING[opening]
    depth = 0
    for index in range(start, len(tokens)):
        text = tokens[index].text
        if text == opening:
            depth += 1
        elif text == closing:
            depth -= 1
            if depth == 0:
                return index
    return len(tokens) - 1


@dataclass(eq=False)
class GoFunc:
    file: GoFile
    name: str  # the function's name (methods: the method's)
    receiver: bool
    params: list[str]
    body: list[Tok]
    results: list[str]  # the result type's tokens


def go_params(tokens: list[Tok]) -> list[str]:
    parts = split_commas(tokens)
    named = any(len(part) >= 2 and part[0].kind == "ident" and part[1].text != "." for part in parts)
    return [part[0].text if part and part[0].kind == "ident" else "" for part in parts] if named else []


def go_functions(go_file: GoFile, tokens: list[Tok]) -> list[GoFunc]:
    found, index, depth = [], 0, 0
    while index < len(tokens):
        token = tokens[index]
        if token.text in ("(", "{", "["):
            depth += 1
        elif token.text in (")", "}", "]"):
            depth -= 1
        elif token.text == "func" and depth == 0 and token.kind == "ident":
            cursor, receiver = index + 1, False
            if cursor < len(tokens) and tokens[cursor].text == "(":
                receiver = True
                cursor = match_close(tokens, cursor) + 1
            if cursor + 1 < len(tokens) and tokens[cursor].kind == "ident":
                name = tokens[cursor].text
                cursor += 1
                if tokens[cursor].text == "[":  # type parameters
                    cursor = match_close(tokens, cursor) + 1
                if cursor < len(tokens) and tokens[cursor].text == "(":
                    close = match_close(tokens, cursor)
                    params = go_params(tokens[cursor + 1:close])
                    body_start = close + 1
                    while (body_start < len(tokens) and tokens[body_start].text != "{"
                           and tokens[body_start].kind != "nl"):
                        if tokens[body_start].text in ("(", "["):
                            body_start = match_close(tokens, body_start)
                        body_start += 1
                    if body_start < len(tokens) and tokens[body_start].text == "{":
                        body_end = match_close(tokens, body_start)
                        found.append(GoFunc(go_file, name, receiver, params,
                                            tokens[body_start + 1:body_end],
                                            [t.text for t in tokens[close + 1:body_start] if t.kind != "nl"]))
                        index = body_end + 1
                        continue
        index += 1
    return found


GO_STRING = r'"(?:[^"\\\n]|\\.)*"|`[^`]*`'
CONST_SINGLE = re.compile(rf"^\s*(?:const|var)\s+([A-Za-z_]\w*)\s*(?:[A-Za-z_][\w.]*\s*)?=\s*({GO_STRING})\s*(?://.*)?$", re.M)
CONST_BLOCK = re.compile(r"^\s*(?:const|var)\s*\((.*?)^\s*\)", re.S | re.M)
CONST_ENTRY = re.compile(rf"^\s*([A-Za-z_]\w*)\s*(?:[A-Za-z_][\w.]*\s*)?=\s*({GO_STRING})\s*(?://.*)?$", re.M)
IMPORT_LINE = re.compile(r'^\s*(?:([A-Za-z_][A-Za-z0-9_]*|\.)\s+)?"([^"]+)"\s*$')
# What a package's own code hands a child process's environment: a whole `"NAME=value"` string,
# `NAME + "=…"`, and a `"%s=…"` format given NAME. An entry holds no space, so a message that
# names a variable and the value that turns it on (`t.Skip("runs only where " + NAME + "=1: …")`,
# launcher's TestControllerPodMemoryGuardLiveSandbox) hands no child anything and hides no gate.
CHILD_LITERAL = re.compile(r'"([A-Z_][A-Z0-9_]*)=[^"\s%]*"')
CHILD_CONCAT = re.compile(r'\b((?:[A-Za-z_]\w*\.)?[A-Za-z_]\w*)\s*\+\s*"=[^"\s]*"')
CHILD_FORMAT = re.compile(r'"%s=[^"\s]*"\s*,\s*((?:[A-Za-z_]\w*\.)?[A-Za-z_]\w*)')
ENV_READ_TEXT = re.compile(r"\bos\.(?:Getenv|LookupEnv)\(|\btestprereq\.Require\(")
# A test a test of its own package starts again as a child process, `-test.run=^TestXHelper$`:
# what it reads is what its parent hands the child.
RERUN = re.compile(r"-test\.run[= ]\W{0,3}(Test[A-Za-z0-9_]+)")
# The name of each function (no method) a Go file declares.
FUNC_DECLARED = re.compile(r"^func\s+([A-Za-z_]\w*)", re.M)


def go_constants(text: str) -> dict[str, str]:
    found = {}
    for match in CONST_SINGLE.finditer(text):
        found[match.group(1)] = go_string(match.group(2))
    for block in CONST_BLOCK.finditer(text):
        for match in CONST_ENTRY.finditer(block.group(1)):
            found[match.group(1)] = go_string(match.group(2))
    return found


def go_imports(text: str) -> dict[str, str]:
    found = {}
    block = re.search(r"^import\s*\((.*?)^\)", text, re.S | re.M)
    lines = block.group(1).splitlines() if block else []
    lines += [m.group(1) for m in re.finditer(r"^import\s+((?:[A-Za-z_]\w*\s+)?\"[^\"]+\")", text, re.M)]
    for line in lines:
        match = IMPORT_LINE.match(line.split("//")[0])
        if match:
            alias = match.group(1) or match.group(2).rsplit("/", 1)[-1]
            found[alias] = match.group(2)
    return found


SKIP_CALLS = frozenset({"Skip", "Skipf", "SkipNow"})
ASSERT_CALLS = frozenset({"Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow"})
ENV_READS = ("Getenv", "LookupEnv")
# The calls whose result still holds the value a read gave them: they reshape it (trim, parse,
# clean a path) or ask after what it names (a file, a program), and do nothing else with it.
VALUE_BUILTINS = frozenset({"len", "string", "bool", "int"})
VALUE_PACKAGES = frozenset({"strings", "strconv", "path/filepath", "path", "time", "net/url"})
VALUE_CALLS = frozenset({("os", "Stat"), ("os", "Lstat"), ("os/exec", "LookPath")})


@dataclass
class Gate:
    language: str
    path: str
    line: int
    variables: frozenset[str]
    file: GoFile | None  # a Go gate's file
    test: str | None  # a Go gate's Test function, None for a helper's gate
    prerequisite: bool  # calls testprereq.Require, requireOrSkip or skipWithout
    fails_on_actions: bool  # reads GITHUB_ACTIONS and fails there
    tool: bool  # in a Benchmark, or in a file that carries the tool line
    # The variables of ALWAYS_SET where the gate always keeps its test or its assertion from
    # running: it skips (or returns) wherever the variable is set, or asserts only where it is not.
    excluded_where_set: frozenset[str] = frozenset()
    holder: str = ""  # a Go gate's function


@dataclass
class HelperGate:
    param: int
    prerequisite: bool
    fails_on_actions: bool
    field: str = ""  # the struct-literal field a caller sets to the variable name, for a gate on `<param>.<field>`


class GoGates:
    """Every variable gate of the Go tree. Only the files that read a variable, call
    testprereq.Require, or call a function that gates on or returns a read are read token by
    token, and the file that declares a function a call hands a read to, when that call is read;
    a package's constants, imports and child-process variables are read off its text the first
    time a gate asks for them."""

    def __init__(self, tree: GoTree):
        self.tree = tree
        self._constants: dict[tuple[str, bool], dict[str, str]] = {}
        self._imports: dict[str, dict[str, str]] = {}
        self._child: dict[str, set[str]] = {}
        self._main: dict[str, set[str]] = {}
        self._package_taint: dict[str, dict[str, set]] = {}
        self._declarations: dict[str, list[tuple[GoFunc, list[str], list[Tok]]]] = {}
        self._reruns: dict[str, set[str]] = {}
        self._functions: dict[str, list[GoFunc]] = {}
        self._taint: dict[GoFunc, dict[str, set]] = {}
        self._gates: dict[GoFunc, list] = {}
        self._value_helpers: dict[tuple[str, str, bool], list[HelperGate]] = {}
        self._declaring: dict[str, dict[str, list[GoFile]]] = {}
        self.helpers: dict[tuple[str, str], list[HelperGate]] = defaultdict(list)
        self.returning: dict[tuple[str, str], frozenset[str]] = {}
        self.gates: list[Gate] = []

    def functions(self, go_file: GoFile) -> list[GoFunc]:
        if go_file.path not in self._functions:
            self._functions[go_file.path] = go_functions(go_file, go_tokens(go_file.text))
        return self._functions[go_file.path]

    def constants(self, directory: str, tests: bool = True) -> dict[str, str]:
        """The string constants and variables a package's files declare, by name: every file's, as
        the package's own files see them, or its non-test source's alone (`tests` False), as a
        package that imports it from another directory sees them: a test file builds into no
        package that imports its own."""
        key = (directory, tests)
        if key not in self._constants:
            constants: dict[str, str] = {}
            for go_file in self.tree.by_directory.get(directory, []):
                if tests or not go_file.is_test:
                    constants.update(go_constants(go_file.text))
            self._constants[key] = constants
        return self._constants[key]

    def imports(self, path: str) -> dict[str, str]:
        """The packages a Go file imports, by the name the file calls each."""
        if path not in self._imports:
            go_file = self.tree.files.get(path)
            self._imports[path] = go_imports(go_file.text) if go_file else {}
        return self._imports[path]

    def constant(self, directory: str, path: str, spelled: str) -> str | None:
        """The string a literal, a name or a `pkg.Name` names, through a constant of its own
        package or of the package an import names: that package's non-test source where it is
        another directory's (`os.Getenv(benchtime.TimingEnv)`)."""
        literal = go_string(spelled)
        if literal is not None:
            return literal
        if "." not in spelled:
            return self.constants(directory).get(spelled)
        alias, _, name = spelled.partition(".")
        imported = self.imports(path).get(alias)
        target = self.tree.directory_of(imported) if imported else None
        return self.constants(target, tests=target == directory).get(name) if target else None

    def child_env(self, directory: str) -> set[str]:
        if directory not in self._child:
            names = set()
            for go_file in self.tree.by_directory.get(directory, []):
                text = go_file.text
                if '=' not in text:
                    continue
                names.update(CHILD_LITERAL.findall(text))
                for marker, pattern in (('"=', CHILD_CONCAT), ('"%s=', CHILD_FORMAT)):
                    if marker not in text:
                        continue
                    for spelled in pattern.findall(text):
                        name = self.constant(directory, go_file.path, spelled)
                        if name:
                            names.add(name)
            self._child[directory] = names
        return self._child[directory]

    def main_env(self, directory: str) -> set[str]:
        """The variables a TestMain of the package sets for its whole test process, by
        `os.Setenv(NAME, …)` with NAME a literal or a constant."""
        if directory not in self._main:
            names = set()
            for go_file in self.tree.by_directory.get(directory, []):
                if not go_file.is_test or "TestMain" not in go_file.text:
                    continue
                for function in self.functions(go_file):
                    if function.name != "TestMain" or function.receiver:
                        continue
                    tokens = [t for t in function.body if t.kind != "nl"]
                    for index in range(len(tokens) - 3):
                        if not (tokens[index].text == "os" and tokens[index + 1].text == "."
                                and tokens[index + 2].text == "Setenv" and tokens[index + 3].text == "("):
                            continue
                        arguments = split_commas(tokens[index + 4:match_close(tokens, index + 3)])
                        name = self.constant(directory, go_file.path, self.spelled(arguments[0])) if arguments else None
                        if name:
                            names.add(name)
            self._main[directory] = names
        return self._main[directory]

    def spelled(self, tokens: list[Tok]) -> str:
        return "".join(t.text for t in tokens if t.kind != "nl")

    def read(self, function: GoFunc, tokens: list[Tok], index: int) -> tuple[set, int] | None:
        """At `os.Getenv(`/`os.LookupEnv(` the variables it reads and the index past it."""
        if not (tokens[index].text == "os" and index + 3 < len(tokens) and tokens[index + 1].text == "."
                and tokens[index + 2].text in ENV_READS and tokens[index + 3].text == "("):
            return None
        close = match_close(tokens, index + 3)
        argument = self.spelled(tokens[index + 4:close])
        # A parameter shadows a name of the package: the read is of what each caller hands it,
        # a field of a parameter (`os.Getenv(proof.keyFileEnv)`) the value each caller's struct
        # literal sets that field to.
        if argument in function.params:
            return {("param", function.params.index(argument))}, close + 1
        root, dot, field = argument.partition(".")
        if dot and "." not in field and root in function.params:
            return {("param-field", function.params.index(root), field)}, close + 1
        name = self.constant(function.file.directory, function.file.path, argument)
        if name is not None:
            return {name}, close + 1
        return set(), close + 1

    def reads_in(self, function: GoFunc, tokens: list[Tok], tainted: dict) -> set:
        """The variables an expression holds: a read in it, a local or a field path that holds one
        (held_at), a call of a function that returns one, each at its own level or inside a call
        that only reshapes the value (VALUE_CALLS: strings.TrimSpace, strconv.Atoi, os.Stat, …). An
        argument of any other call is that call's, and the result holds what the call made of it,
        not the read: a store opened on a URL a variable names holds no variable."""
        found = set()
        index = 0
        imports = self.imports(function.file.path)
        fields = held_fields(tainted)
        while index < len(tokens):
            read = self.read(function, tokens, index)
            if read is not None:
                found |= read[0]
                index = read[1]
                continue
            token = tokens[index]
            if token.kind == "ident":
                after_dot = index > 0 and tokens[index - 1].text == "."
                calls = index + 1 < len(tokens) and tokens[index + 1].text == "("
                if not after_dot and not calls:
                    found |= held_at(tainted, tokens, index, fields)
                if calls and not after_dot:
                    found |= self.returning.get((function.file.directory, token.text), frozenset())
                    if token.text not in VALUE_BUILTINS:
                        index = match_close(tokens, index + 1) + 1
                        continue
                if (index + 3 < len(tokens) and tokens[index + 1].text == "." and tokens[index + 3].text == "("
                        and not after_dot):
                    qualified = (imports.get(token.text, token.text), tokens[index + 2].text)
                    target = self.tree.directory_of(imports[token.text]) if token.text in imports else None
                    if target:
                        found |= self.returning.get((target, tokens[index + 2].text), frozenset())
                    if qualified not in VALUE_CALLS and qualified[0] not in VALUE_PACKAGES:
                        index = match_close(tokens, index + 3) + 1
                        continue
                    index += 4
                    continue
            index += 1
        return found

    def taint(self, function: GoFunc) -> dict[str, set]:
        """The names that hold a read, with the variables each holds: the function's own locals,
        and the package-level variables a function of its package assigns a read to (a snapshot
        TestMain takes)."""
        if function not in self._taint:
            tainted = {name: set(held) for name, held in self.package_taint(function.file.directory).items()}
            self._taint[function] = self.local_taint(function, tainted)
        return self._taint[function]

    def local_taint(self, function: GoFunc, tainted: dict[str, set], assigned: set[str] | None = None) -> dict[str, set]:
        """The names and field paths of a function that hold a read, added to `tainted`; `assigned`
        collects the names a plain `=` assigns (no `:=`, no `var`), a field's by its root, which a
        name of the package can be."""
        statements = split_statements(function.body)
        for _ in range(3):
            for statement in statements:
                assign = next((i for i, t in enumerate(statement) if t.text in (":=", "=")), None)
                if assign is None:
                    continue
                left = statement[:assign]
                if left and left[0].text == "var":
                    left = left[1:2]
                elif left and left[0].text in ("if", "for", "switch"):
                    left = left[1:]
                paths, keys = [], []
                for operand in split_commas(left):
                    # `x` or a field of it, `x.y.z`, holds the read itself, and another field of x
                    # (`x.w`) holds none; an element, `x.y[k].z`, marks its root, which is where a
                    # key holds one (`only[name] = true`).
                    found = operand_path(operand)
                    if found is None:
                        paths = []
                        break
                    paths.append(found[0])
                    keys += found[1]
                if not paths:
                    continue
                if (assigned is not None and statement[assign].text == "="
                        and statement[0].text not in ("var", "if", "for", "switch")):
                    assigned.update(path.partition(".")[0] for path in paths)
                held = self.reads_in(function, statement[assign + 1:], tainted) | self.reads_in(function, keys, tainted)
                for path in paths:
                    if held and path not in ("_", "err"):
                        tainted.setdefault(path, set()).update(held)
        return tainted

    def parsed_before(self, function: GoFunc, tokens: list[Tok], index: int, header: list[Tok],
                      tainted: dict) -> set:
        """The variables whose parse the `if` at tokens[index] tests the error of: where the
        statement on the line right before it assigns `err` the result of one call of a value
        package on a read (`wait, err := time.ParseDuration(os.Getenv(X))`) and the header reads
        that `err` without assigning one of its own, the error says whether X holds a value of
        that form. The name `err` is held to that one statement and its `if`, never to the
        function: every other `err` of the function is another call's."""
        parts = split_tokens(header, ";")
        init = parts[0] if len(parts) > 1 else []
        assign = next((i for i, t in enumerate(init) if t.text == "="), 0)
        if (not any(t.text == "err" for t in header) or any(t.text == ":=" for t in header)
                or any(t.text == "err" for t in init[:assign])):
            return set()
        start = index
        while start > 0 and tokens[start - 1].kind != "nl":
            start -= 1
        end = start - 1
        if end < 0:
            return set()
        begin = end
        while begin > 0 and tokens[begin - 1].kind != "nl":
            begin -= 1
        statement = tokens[begin:end]
        assign = next((i for i, t in enumerate(statement) if t.text in (":=", "=")), None)
        if assign is None or not any(t.text == "err" for t in statement[:assign]):
            return set()
        return self.value_call_reads(function, statement[assign + 1:], tainted)

    def value_call_reads(self, function: GoFunc, tokens: list[Tok], tainted: dict) -> set:
        """The variables a right-hand side that is one call of a value package (VALUE_PACKAGES,
        VALUE_CALLS: time.ParseDuration, strconv.Atoi, …) parses: the reads its arguments hold.
        Empty for any other right-hand side, a call whose arguments hold no read among them."""
        tokens = [t for t in tokens if t.kind != "nl"]
        if not (len(tokens) >= 5 and tokens[0].kind == "ident" and tokens[1].text == "."
                and tokens[2].kind == "ident" and tokens[3].text == "("
                and match_close(tokens, 3) == len(tokens) - 1):
            return set()
        imports = self.imports(function.file.path)
        qualified = (imports.get(tokens[0].text, tokens[0].text), tokens[2].text)
        if qualified not in VALUE_CALLS and qualified[0] not in VALUE_PACKAGES:
            return set()
        return self.reads_in(function, tokens[4:-1], tainted)

    def declarations(self, directory: str) -> list[tuple[GoFunc, list[str], list[Tok]]]:
        """The package-level `var` declarations of a package, `var dsn = os.Getenv(X)`, `var dsn
        string` and each entry of a `var ( … )` block alike: each with a function that stands for
        its file (no name, no parameters), the names it declares and the tokens of its value (none
        where it gives none)."""
        if directory not in self._declarations:
            found = []
            for go_file in self.tree.by_directory.get(directory, []):
                standing = GoFunc(go_file, "", False, [], [], [])
                for match in PACKAGE_DECLARATION.finditer(go_file.text):
                    found += [(standing, names, value)
                              for names, value in var_declarations(declaration_tokens(go_file.text, match.start()))]
            self._declarations[directory] = found
        return self._declarations[directory]

    def package_taint(self, directory: str) -> dict[str, set]:
        """The package-level variables that hold a read, with the variables each holds: those a
        declaration initialises with one (`var dsn = os.Getenv(X)`), and those a function of the
        package assigns one to with a plain `=` (a snapshot TestMain takes), a field of one by its
        path (`cfg.dsn = os.Getenv(X)`); a `:=` of the same name declares a local of its own. A
        function that runs only in a child process the package's tests start (child_only) assigns
        the child's variable, not the test process's: what it assigns counts only where another
        function or the declaration also gives that variable a read, and otherwise the variable
        keeps the value it starts with in every other test."""
        if directory not in self._package_taint:
            declared = self.declarations(directory)
            globals_ = {name for _, names, _ in declared for name in names}
            found: dict[str, set] = {}
            for standing, names, value in declared:
                held = self.reads_in(standing, value, found) if value else set()
                for name in names:
                    if held and name != "_":
                        found.setdefault(name, set()).update(held)
            children = self.child_only(directory) if globals_ else set()
            child: dict[str, set] = {}
            for go_file in self.tree.by_directory.get(directory, []):
                if go_file.path not in self._functions or not globals_:
                    continue
                for function in self._functions[go_file.path]:
                    # Only a function that names one of them and makes a plain `=` can assign one.
                    if not (any(t.text == "=" for t in function.body)
                            and any(t.kind == "ident" and t.text in globals_ for t in function.body)):
                        continue
                    into = child if function.name in children and not function.receiver else found
                    assigned: set[str] = set()
                    for name, held in self.local_taint(function, {}, assigned).items():
                        root = name.partition(".")[0]
                        if root in globals_ and root in assigned:
                            into.setdefault(name, set()).update(held)
            roots = {name.partition(".")[0] for name in found}
            for name, held in child.items():
                if name.partition(".")[0] in roots:
                    found.setdefault(name, set()).update(held)
            self._package_taint[directory] = found
        return self._package_taint[directory]

    def child_only(self, directory: str) -> set[str]:
        """The functions (no method) of a package that run only in a child process its tests start:
        each Test of a test file that a test of the package starts again (`-test.run=^TestXHelper$`,
        reruns) and whose first statement skips where its own helper variable is unset
        (skips_unless_helper), and each function that only such functions name. It looks in the
        files read token by token, as package_taint does."""
        reruns = self.reruns(directory)
        if not reruns:
            return set()
        files = self.tree.by_directory.get(directory, [])
        functions = [function for go_file in files if go_file.path in self._functions
                     for function in self._functions[go_file.path] if not function.receiver]
        only = [function for function in functions
                if function.name in reruns and function.file.is_test
                and any(name == function.name for name, _ in function.file.tests)
                and self.skips_unless_helper(function, files)]
        while only:
            names = {function.name for function in only}
            inside = Counter(t.text for caller in only for t in caller.body if t.kind == "ident")
            # Its declaration is its one mention outside them; one in a comment or a string counts.
            added = [function for function in functions
                     if function.name not in names and inside[function.name]
                     and sum(len(re.findall(rf"\b{re.escape(function.name)}\b", go_file.text)) for go_file in files)
                     == inside[function.name] + 1]
            if not added:
                break
            only += added
        return {function.name for function in only}

    def skips_unless_helper(self, function: GoFunc, files: list[GoFile]) -> bool:
        """Whether a test's first statement is an `if` that reads one variable and skips where it
        is unset, `if os.Getenv(HELPER) == "" { t.Skip(…) }`, HELPER being the test's own helper
        variable: one a file of the package hands a child (`HELPER=`)."""
        tokens = [t for t in function.body if t.kind != "nl"]
        if not tokens or tokens[0].text != "if":
            return False
        open_at = header_close(tokens, 1)
        if open_at >= len(tokens):
            return False
        header = tokens[1:open_at]
        read = [variable for variable in self.header_reads(function, header, {}) if isinstance(variable, str)]
        branch = tokens[open_at + 1:match_close(tokens, open_at)]
        if len(read) != 1 or not calls_in(branch, frozenset(self.imports(function.file.path))) & SKIP_CALLS:
            return False
        condition, values = self.condition_of(function, header)
        return (self.go_truth(function, condition, {read[0]: ""}, values) is True
                and any(f"{read[0]}=" in go_file.text for go_file in files))

    def analyse(self) -> None:
        """Functions that return a plain value read off a variable (a bool, a string, a number: a
        `liveEnabled() bool`), then helpers that gate on a parameter, then every gate: two passes
        over the files that read a variable, so a function another file or another package calls
        is known before its callers are read. A function returning anything else - a store, a
        server - carries no variable to its callers: what it does with the read is a gate of its
        own, read where it is. The returns of a package's own non-test source are read too (a
        `liveEnabled()` there, which a test skips on), and only its returns: a gate is a test's.
        A helper that gates on the value its caller reads and hands it is read at each call that
        hands it a read (value_helpers), in any file that imports `testing`, another package's
        non-test source among them: such a file reads no variable itself."""
        testing = [f for f in self.tree.files.values() if f.is_test or "testing" in self.imports(f.path).values()]
        readers = [f for f in testing if ENV_READ_TEXT.search(f.text)]
        everything = [function for go_file in readers for function in self.functions(go_file)]
        testing_paths = {f.path for f in testing}
        sources = [f for f in self.tree.files.values() if f.path not in testing_paths and ENV_READ_TEXT.search(f.text)]
        returners = everything + [function for go_file in sources for function in self.functions(go_file)]
        for _ in range(2):
            self._taint.clear()
            self._package_taint.clear()
            for function in returners:
                if function.receiver or not plain_result(function.results):
                    continue
                tainted = self.taint(function)
                returned = set()
                for statement in split_statements(function.body):
                    if statement and statement[0].text == "return":
                        returned |= self.reads_in(function, statement[1:], tainted)
                returned = {v for v in returned if isinstance(v, str)}
                if returned:
                    self.returning[(function.file.directory, function.name)] = frozenset(returned)
        self._taint.clear()
        self._package_taint.clear()
        for function in everything:
            for variables, _, prerequisite, fails, _ in self.function_gates(function):
                for value in variables:
                    if isinstance(value, tuple) and value[0] in ("param", "param-field"):
                        self.helpers[(function.file.directory, function.name)].append(
                            HelperGate(value[1], prerequisite, fails, value[2] if value[0] == "param-field" else ""))
        # The files that can call such a function: those of its own package that name it, and
        # those that import its package and name it.
        targets = {f.path: f for f in readers}
        by_package: dict[str, set[str]] = defaultdict(set)
        for directory, name in set(self.helpers) | set(self.returning):
            by_package[directory].add(name)
        for directory, names in by_package.items():
            calling = re.compile(r"\b(?:" + "|".join(sorted(map(re.escape, names))) + r")\s*\(")
            path = self.tree.import_path(directory)
            for go_file in testing:
                if go_file.directory != directory:
                    continue
                if calling.search(go_file.text):
                    targets[go_file.path] = go_file
            if path:
                for go_file in testing:
                    if f'"{path}"' in go_file.text and calling.search(go_file.text):
                        targets[go_file.path] = go_file
        # And the files that name a package-level variable of their own package that holds a read:
        # `var dsn = os.Getenv(X)` in one file, `if dsn == "" { t.Skip(…) }` in another.
        for directory in {f.directory for f in readers + sources}:
            held = self.package_taint(directory)
            if not held:
                continue
            naming = re.compile(r"\b(?:" + "|".join(sorted({re.escape(name.partition(".")[0]) for name in held}))
                                + r")\b")
            for go_file in testing:
                if go_file.directory == directory and naming.search(go_file.text):
                    targets[go_file.path] = go_file
        for go_file in targets.values():
            for function in self.functions(go_file):
                for variables, line, prerequisite, fails, where_set in self.function_gates(function):
                    names = frozenset(v for v in variables if isinstance(v, str))
                    if names:
                        self.add(function, line, names, prerequisite, fails, where_set)
                for variables, line, prerequisite, fails in self.helper_calls(function):
                    names = frozenset(v for v in variables if isinstance(v, str))
                    if names:
                        self.add(function, line, names, prerequisite, fails)

    def reruns(self, directory: str) -> set[str]:
        if directory not in self._reruns:
            self._reruns[directory] = {name for go_file in self.tree.by_directory.get(directory, [])
                                       for name in RERUN.findall(go_file.text)}
        return self._reruns[directory]

    def add(self, function: GoFunc, line: int, names: frozenset[str], prerequisite: bool, fails: bool,
            where_set: frozenset[str] = frozenset()) -> None:
        go_file = function.file
        if function.name in self.reruns(go_file.directory):
            return  # a helper process its own package's test starts, with the environment it hands it
        names = frozenset(n for n in names
                          if n not in self.child_env(go_file.directory) and n not in self.main_env(go_file.directory)
                          and n not in self.own_env(function))
        if not names:
            return
        test = function.name if (go_file.is_test and not function.receiver
                                 and any(name == function.name for name, _ in go_file.tests)) else None
        self.gates.append(Gate("go", go_file.path, line, names, go_file, test, prerequisite,
                               fails and "GITHUB_ACTIONS" in names,
                               function.name.startswith("Benchmark") or go_file.tool,
                               where_set & names, function.name))

    def setenv_names(self, function: GoFunc) -> set[str]:
        """The variables a function's own body sets with `<t>.Setenv(NAME, …)` or `os.Setenv(NAME,
        …)`, NAME a literal or a constant."""
        tokens = [t for t in function.body if t.kind != "nl"]
        names = set()
        for index in range(1, len(tokens) - 2):
            if not (tokens[index].text == "." and tokens[index + 1].text == "Setenv" and tokens[index + 2].text == "("):
                continue
            arguments = split_commas(tokens[index + 3:match_close(tokens, index + 2)])
            name = self.constant(function.file.directory, function.file.path, self.spelled(arguments[0])) if arguments else None
            if name:
                names.add(name)
        return names

    def own_env(self, function: GoFunc) -> set[str]:
        """The variables a test sets for itself before it reads them: those its own body sets, and
        those a function of its package it calls by name sets in its body (a fixture that writes a
        credentials file and points the variable at it with t.Setenv). The read is of the test's own
        value, so it gates on nothing a job must give."""
        names = self.setenv_names(function)
        called = {t.text for i, t in enumerate(function.body[:-1])
                  if t.kind == "ident" and function.body[i + 1].text == "(" and (i == 0 or function.body[i - 1].text != ".")}
        for go_file in self.tree.by_directory.get(function.file.directory, []):
            if ".Setenv(" not in go_file.text:
                continue
            for other in self.functions(go_file):
                if other.name in called and not other.receiver:
                    names |= self.setenv_names(other)
        return names

    def helper_calls(self, function: GoFunc, tainted: dict | None = None) -> list[tuple[set, int, bool, bool]]:
        """(variables, line, prerequisite, fails there) of each call in a function's body of a
        helper that gates on a parameter: one that reads the variable its argument names (a
        literal or a constant), and one that gates on the value its argument holds
        (value_helpers), where the argument holds a read: a read in it, or a name that holds one.
        `tainted` is the names that hold a read, the function's own (taint) unless given."""
        if tainted is None:
            tainted = self.taint(function)
        tokens = [t for t in function.body if t.kind != "nl"]
        imports = self.imports(function.file.path)
        found = []
        for index, token in enumerate(tokens):
            if token.kind != "ident" or index + 1 >= len(tokens):
                continue
            key, open_at = None, None
            if tokens[index + 1].text == "(" and (index == 0 or tokens[index - 1].text != "."):
                key, open_at = (function.file.directory, token.text), index + 1
            elif (tokens[index + 1].text == "." and index + 3 < len(tokens) and tokens[index + 3].text == "("
                  and token.text in imports):
                if token.text == "testprereq" and tokens[index + 2].text == "Require":
                    continue  # the prerequisite gate itself, which function_gates reads
                key, open_at = (self.tree.directory_of(imports[token.text]), tokens[index + 2].text), index + 3
            if key is None or key[0] is None:
                continue
            arguments = split_commas(tokens[open_at + 1:match_close(tokens, open_at)])
            for helper in self.helpers.get(key, ()):
                if helper.param >= len(arguments):
                    continue
                argument = arguments[helper.param]
                if helper.field:
                    argument = struct_field_value(argument, helper.field)
                    if argument is None:
                        continue
                name = self.constant(function.file.directory, function.file.path, self.spelled(argument))
                if name is not None:
                    found.append(({name}, token.line, helper.prerequisite, helper.fails_on_actions))
            held = [self.reads_in(function, argument, tainted) for argument in arguments]
            if not any(held):
                continue
            for helper in self.value_helpers(key[0], key[1], key[0] == function.file.directory):
                if helper.param < len(held) and held[helper.param]:
                    found.append((held[helper.param], token.line, helper.prerequisite, helper.fails_on_actions))
        return found

    def declaring(self, directory: str) -> dict[str, list[GoFile]]:
        """The files of a package that import `testing`, by each function (no method) they
        declare: where value_helpers looks for a function a call names."""
        if directory not in self._declaring:
            found: dict[str, list[GoFile]] = defaultdict(list)
            for go_file in self.tree.by_directory.get(directory, []):
                if "testing" in self.imports(go_file.path).values():
                    for name in dict.fromkeys(FUNC_DECLARED.findall(go_file.text)):
                        found[name].append(go_file)
            self._declaring[directory] = found
        return self._declaring[directory]

    def value_helpers(self, directory: str, name: str, tests: bool) -> list[HelperGate]:
        """The parameters the function `name` of the package in `directory` gates on the value of:
        the value its caller reads and hands it, as benchtime.Timing(t testing.TB, value string)
        skips where value is empty, called `benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))`.
        It is read in each file of the package that imports `testing`, its non-test source among
        them, or in that source alone (`tests` False) for a caller of another directory, with each
        parameter holding the value its caller hands it, for the gates that keep the caller's test
        from running: a skip, a testprereq.Require, an end before an assertion (function_gates'
        `skips`), and its own call that hands such a value to another such helper. An assertion it
        makes on what it is handed (`if err := op(value); err != nil { t.Fatal(…) }`, a comparison
        of what it built from the value) is its own check of that value, as such an `if` is inside
        a block a read guards, and gates nothing. What it returns does not matter: a function that
        skips before it returns a runner (benchtime.Open) gates its caller all the same."""
        key = (directory, name, tests)
        if key in self._value_helpers:
            return self._value_helpers[key]
        self._value_helpers[key] = []  # what a call of itself gates on is what it gates on
        found = []
        for go_file in self.declaring(directory).get(name, []):
            if go_file.is_test and not tests:
                continue
            for function in self.functions(go_file):
                if function.name != name or function.receiver or not any(function.params):
                    continue
                # A parameter shadows a name of the package.
                tainted = {held_name: set(held) for held_name, held in self.package_taint(directory).items()}
                tainted.update({param: {("value", index)} for index, param in enumerate(function.params)
                                if param not in ("", "_")})
                self.local_taint(function, tainted)
                gates = [(variables, prerequisite, fails)
                         for variables, _, prerequisite, fails, _ in self.function_gates(function, tainted, skips=True)]
                gates += [(variables, prerequisite, fails)
                          for variables, _, prerequisite, fails in self.helper_calls(function, tainted)]
                found += [HelperGate(value[1], prerequisite, fails) for variables, prerequisite, fails in gates
                          for value in variables if isinstance(value, tuple) and value[0] == "value"]
        self._value_helpers[key] = found
        return found

    def function_gates(self, function: GoFunc, tainted: dict | None = None,
                       skips: bool = False) -> list[tuple[set, int, bool, bool, frozenset[str]]]:
        """(variables, line, prerequisite, fails there, excluded where set) of each gate in a
        function's body: an `if` whose condition holds a read and one of whose branches skips,
        asserts or calls testprereq.Require, or ends the function (a bare `return`, and in TestMain
        an `os.Exit`) before an assertion of the rest of its block (in TestMain, before `m.Run()`);
        a `switch` case the same; and a testprereq.Require whose condition holds a read. The last
        member names each variable of ALWAYS_SET (excluded_where_set) where an `if` always keeps the
        test or the assertion from running. `tainted` is the names that hold a read: the
        function's own (taint), whose gates are kept, unless given (value_helpers' parameters).
        `skips` keeps only the gates that keep the test from running: a branch that skips, calls
        testprereq.Require or ends before an assertion, and testprereq.Require itself."""
        if tainted is None:
            if function not in self._gates:
                self._gates[function] = self.function_gates(function, self.taint(function))
            return self._gates[function]
        tokens = function.body
        found = []
        packages = frozenset(self.imports(function.file.path))
        constants = self.constants(function.file.directory)
        fails = bool(calls_in(tokens, packages) & ASSERT_CALLS)
        index = 0
        while index < len(tokens):
            token = tokens[index]
            if token.kind == "ident" and token.text == "if":
                header_end = header_close(tokens, index + 1)
                if header_end >= len(tokens):
                    break
                close = match_close(tokens, header_end)
                branches = [tokens[header_end + 1:close]]
                after = close + 1
                if after + 1 < len(tokens) and tokens[after].text == "else" and tokens[after + 1].text == "{":
                    branches.append(tokens[after + 2:match_close(tokens, after + 1)])
                header = tokens[index + 1:header_end]
                variables = (self.header_reads(function, header, tainted)
                             | self.parsed_before(function, tokens, index, header, tainted))
                if variables:
                    each = [self.branch_calls(function, branch, packages, tainted) for branch in branches]
                    calls = set().union(*each)
                    # A branch that ends the function skips the rest of its block, where that rest
                    # asserts.
                    ends = [self.ends_early(function, branch) for branch in branches]
                    ends_before = any(ends) and self.asserts_after(function, tokens, if_end(tokens, index), packages)
                    roles = ["skip" if branch_calls & (SKIP_CALLS | {"Require"}) or (ended and ends_before)
                             else "guard" if branch_calls & ASSERT_CALLS else None
                             for branch_calls, ended in zip(each, ends)]
                    if (self.is_gate(function, calls, header, branches, tainted, packages, constants)
                            or ends_before) and (not skips or "skip" in roles):
                        found.append((variables, token.line, "Require" in calls, fails,
                                      self.where_set(function, header, roles, variables)))
            elif token.kind == "ident" and token.text == "switch":
                open_at = header_close(tokens, index + 1)
                if open_at >= len(tokens):
                    break
                tag_variables = self.header_reads(function, tokens[index + 1:open_at], tainted)
                for case_header, case_body in switch_cases(tokens[open_at + 1:match_close(tokens, open_at)]):
                    variables = tag_variables | self.reads_in(function, case_header, tainted)
                    calls = self.branch_calls(function, case_body, packages, tainted)
                    if variables and self.is_gate(function, calls, tokens[index + 1:open_at] + case_header,
                                                  [case_body], tainted, packages, constants) and (
                            not skips or calls & (SKIP_CALLS | {"Require"})):
                        found.append((variables, token.line, "Require" in calls, fails, frozenset()))
            elif (token.text == "testprereq" and index + 3 < len(tokens) and tokens[index + 1].text == "."
                    and tokens[index + 2].text == "Require" and tokens[index + 3].text == "("):
                arguments = split_commas(tokens[index + 4:match_close(tokens, index + 3)])
                if len(arguments) >= 2:
                    variables = self.reads_in(function, arguments[1], tainted)
                    if variables:
                        found.append((variables, token.line, True, False, frozenset()))
            index += 1
        return found

    @staticmethod
    def ends_early(function: GoFunc, branch: list[Tok]) -> bool:
        """Whether a block ends the rest of the block it is in at its own level: a `return` with
        no value (any `return` of a function with no results), a `continue`, which ends its loop's
        pass (a dial that narrows the rows a loop drives), or, in TestMain, an `os.Exit`, which runs
        no test."""
        depth = 0
        for index, token in enumerate(branch):
            if token.text in ("(", "[", "{"):
                depth += 1
            elif token.text in (")", "]", "}"):
                depth -= 1
            elif depth == 0 and token.kind == "ident" and token.text == "continue":
                return True
            elif depth == 0 and token.kind == "ident" and token.text == "return":
                following = branch[index + 1] if index + 1 < len(branch) else None
                if not function.results or following is None or following.kind == "nl" or following.text == ";":
                    return True
            elif (depth == 0 and function.name == "TestMain" and not function.receiver and token.text == "os"
                    and index + 3 < len(branch) and branch[index + 1].text == "." and branch[index + 2].text == "Exit"
                    and branch[index + 3].text == "("):
                return True
        return False

    @staticmethod
    def asserts_after(function: GoFunc, tokens: list[Tok], start: int, packages: frozenset) -> bool:
        """Whether the rest of the block from `start` asserts, or, in TestMain, runs the tests
        (`m.Run()`)."""
        depth, end = 0, start
        while end < len(tokens):
            text = tokens[end].text
            if text in ("(", "[", "{"):
                depth += 1
            elif text in (")", "]", "}"):
                if depth == 0:
                    break
                depth -= 1
            end += 1
        calls = calls_in(tokens[start:end], packages)
        return bool(calls & ASSERT_CALLS) or (function.name == "TestMain" and "Run" in calls)

    def where_set(self, function: GoFunc, header: list[Tok], roles: list[str | None], variables: set) -> frozenset[str]:
        """The variables of ALWAYS_SET under whose value an `if` always keeps its test or its
        assertion from running: a branch that skips (or ends the function) is taken, or every
        branch that asserts is not. Its condition is read by go_truth, with each other variable
        unknown."""
        always = [v for v in variables if isinstance(v, str) and v in ALWAYS_SET]
        if not always:
            return frozenset()
        found = set()
        condition, values = self.condition_of(function, header)
        for variable in always:
            truth = self.go_truth(function, condition, {variable: ALWAYS_SET[variable]}, values)
            if truth is None:
                continue
            taken = [truth, not truth][:len(roles)]
            if any(role == "skip" and went for role, went in zip(roles, taken)) or (
                    "guard" in roles and not any(role == "guard" and went for role, went in zip(roles, taken))):
                found.add(variable)
        return frozenset(found)

    def header_reads(self, function: GoFunc, header: list[Tok], tainted: dict) -> set:
        """The variables an `if` or `switch` header holds: those of its condition (or its tag) and
        of the right side of its init statement. `if r.st, err = store.Open(…); err != nil` reads
        `store.Open(…)` and `err != nil`: the names its init statement assigns are written, not
        read."""
        found = set()
        for part in split_tokens(header, ";"):
            assign = next((i for i, t in enumerate(part) if t.text in (":=", "=")), None)
            found |= self.reads_in(function, part if assign is None else part[assign + 1:], tainted)
        return found

    def condition_of(self, function: GoFunc, header: list[Tok]) -> tuple[list[Tok], dict[str, tuple[str, str]]]:
        """An `if` header's condition, after its init statement, and the names that hold a read as
        it is: the package's declarations, the function's assignments and the init statement's."""
        parts = split_tokens([t for t in header if t.kind != "nl"], ";")
        values = dict(self.package_values(function.file.directory))
        for statement in split_statements(function.body):
            values.update(self.assigned_read(function, statement))
        if len(parts) > 1:
            values.update(self.assigned_read(function, parts[-2]))
        return parts[-1], values

    def package_values(self, directory: str) -> dict[str, tuple[str, str]]:
        found = {}
        for standing, names, value in self.declarations(directory):
            found.update(self.assigned_read(standing, [Tok("ident", name, 0) for name in names[:1]]
                                            + [Tok("op", "=", 0)] + value, names))
        return found

    def assigned_read(self, function: GoFunc, statement: list[Tok],
                      names: list[str] | None = None) -> dict[str, tuple[str, str]]:
        """The names one assignment gives a read as it is: `v := os.Getenv(X)` the value of X,
        `v, ok := os.LookupEnv(X)` its value and whether it is set (`set`)."""
        tokens = [t for t in statement if t.kind != "nl"]
        if tokens and tokens[0].text == "var":
            tokens = tokens[1:]
        assign = next((i for i, t in enumerate(tokens) if t.text in (":=", "=")), None)
        if assign is None or assign == 0:
            return {}
        if names is None:
            left = tokens[:assign]
            names = [t.text for t in left[::2]]
            if not all(t.kind == "ident" for t in left[::2]) or not all(t.text == "," for t in left[1::2]):
                names = [left[0].text] if left[0].kind == "ident" else []
        value = tokens[assign + 1:]
        read = self.read(function, value, 0) if value else None
        if read is None or read[1] != len(value) or len(read[0]) != 1:
            return {}
        variable = next(iter(read[0]))
        if not isinstance(variable, str):
            return {}
        found = {}
        if names:
            found[names[0]] = ("value", variable)
        if value[2].text == "LookupEnv" and len(names) > 1:
            found[names[1]] = ("set", variable)
        return found

    def go_truth(self, function: GoFunc, tokens: list[Tok], assumed: dict[str, str],
                 values: dict[str, tuple[str, str]]) -> bool | None:
        """What a condition is where the variables of `assumed` hold their values and every other
        is unknown: True, False, or None where it cannot be read. It reads `||`, `&&`, `!`,
        parentheses, `==` and `!=` between reads and strings, and the names that hold a read."""
        tokens = [t for t in tokens if t.kind != "nl"]
        while tokens and tokens[0].text == "(" and match_close(tokens, 0) == len(tokens) - 1:
            tokens = tokens[1:-1]
        if not tokens:
            return None
        parts = split_tokens(tokens, "||")
        if len(parts) > 1:
            truths = [self.go_truth(function, part, assumed, values) for part in parts]
            return True if True in truths else False if all(t is False for t in truths) else None
        parts = split_tokens(tokens, "&&")
        if len(parts) > 1:
            truths = [self.go_truth(function, part, assumed, values) for part in parts]
            return False if False in truths else True if all(t is True for t in truths) else None
        for operator in ("==", "!="):
            parts = split_tokens(tokens, operator)
            if len(parts) == 2:
                left, right = (self.go_value(function, part, assumed, values) for part in parts)
                return None if left is None or right is None else (left == right) == (operator == "==")
        if tokens[0].text == "!":
            inner = self.go_truth(function, tokens[1:], assumed, values)
            return None if inner is None else not inner
        if len(tokens) == 1:
            if tokens[0].text in ("true", "false"):
                return tokens[0].text == "true"
            held = values.get(tokens[0].text)
            if held and held[0] == "set" and held[1] in assumed:
                return True
        return None

    def go_value(self, function: GoFunc, tokens: list[Tok], assumed: dict[str, str],
                 values: dict[str, tuple[str, str]]) -> str | None:
        """The string an operand is: a literal, an os.Getenv of a variable of `assumed`, or a name
        that holds one; None for any other."""
        if len(tokens) == 1:
            literal = go_string(tokens[0].text)
            if literal is not None:
                return literal
            held = values.get(tokens[0].text)
            return assumed.get(held[1]) if held and held[0] == "value" else None
        read = self.read(function, tokens, 0)
        if read is None or read[1] != len(tokens) or tokens[2].text != "Getenv" or len(read[0]) != 1:
            return None
        variable = next(iter(read[0]))
        return assumed.get(variable) if isinstance(variable, str) else None

    def is_gate(self, function: GoFunc, calls: set[str], condition: list[Tok], branches: list[list[Tok]],
                tainted: dict, packages: frozenset, constants: dict) -> bool:
        """Whether an `if` or a `case` whose condition holds a read gates, by the calls its branches
        make: one skips or calls testprereq.Require, or one asserts and the block is no assertion
        about the environment or on a value the test holds (checks_the_environment)."""
        return bool(calls & (SKIP_CALLS | {"Require"})) or (
            bool(calls & ASSERT_CALLS)
            and not self.checks_the_environment(function, condition, branches, tainted, packages, constants))

    def checks_the_environment(self, function: GoFunc, condition: list[Tok], branches: list[list[Tok]],
                               tainted: dict, packages: frozenset, constants: dict) -> bool:
        """Whether an `if` (or a `case`) is itself an assertion about the environment, or on a
        value the test holds, rather than a gate on one: its condition names nothing but reads,
        the names that hold them, an error and constants (names_only_reads), is one comparison of
        one read with one value the test holds (compares_one_read), or uses each read it holds
        only as the value a comparison expects (expects_reads), and its branches do nothing but
        assert (and return). `if _, set := os.LookupEnv(X); set { t.Fatal(…) }` checks that X is
        unset in every run, `if err != nil || n < 1 { t.Fatalf(…) }` after `n, err :=
        strconv.Atoi(os.Getenv(X))` that its value is a count, `if c.Env["PATH"] !=
        os.Getenv("PATH") { t.Fatal(…) }` that the environment c holds hands on PATH, and `if
        len(got) != 1 || got[0] != want { t.Fatalf(…) }` that got is the one value want, built
        from a read, expects; `if os.Getenv(X) == "1" && elapsed > bound { t.Errorf(…) }` asserts
        on elapsed only where X is set, which is a gate, and a branch that skips gates whatever
        its condition (is_gate)."""
        if not (self.names_only_reads(condition, tainted, packages, constants)
                or self.compares_one_read(function, condition, tainted)
                or self.expects_reads(function, condition, tainted, packages, constants)):
            return False
        for branch in branches:
            for statement in split_statements(branch):
                if statement[0].text == "return":
                    continue
                if not (len(statement) >= 4 and statement[0].kind == "ident" and statement[1].text == "."
                        and statement[2].text in ASSERT_CALLS and statement[3].text == "("
                        and match_close(statement, 3) == len(statement) - 1):
                    return False
        return True

    @staticmethod
    def names_only_reads(condition: list[Tok], tainted: dict, packages: frozenset, constants: dict) -> bool:
        """Whether a condition names nothing but reads, the names that hold them, an error and
        constants (GO_NEUTRAL_WORDS, a package's qualifier, a constant of the package)."""
        tokens = [t for t in condition if t.kind != "nl"]
        index = 0
        while index < len(tokens):
            token = tokens[index]
            if (token.text == "os" and index + 3 < len(tokens) and tokens[index + 1].text == "."
                    and tokens[index + 2].text in ENV_READS and tokens[index + 3].text == "("):
                index = match_close(tokens, index + 3) + 1
                continue
            if token.kind == "ident" and not (index > 0 and tokens[index - 1].text == "."):
                if token.text in packages and index + 1 < len(tokens) and tokens[index + 1].text == ".":
                    index += 1
                    continue
                if (not held_at(tainted, tokens, index) and token.text not in GO_NEUTRAL_WORDS
                        and token.text not in constants):
                    return False
            index += 1
        return True

    def compares_one_read(self, function: GoFunc, condition: list[Tok], tainted: dict) -> bool:
        """Whether a condition, after its init statement, is one comparison of one read with one
        value that holds none (compared_value). A condition that joins the comparison with another
        term (`&&`, `||`, a `case` list's `,`) is none."""
        parts = split_tokens(condition, ";")
        tokens = parts[-1] if parts else []
        if any(len(split_tokens(tokens, joint)) > 1 for joint in ("&&", "||", ",")):
            return False
        return self.compared_value(function, tokens, tainted) is not None

    def expects_reads(self, function: GoFunc, condition: list[Tok], tainted: dict, packages: frozenset,
                      constants: dict) -> bool:
        """Whether a condition, after its init statement, uses the reads it holds only as the value
        a comparison expects: each of its terms, joined by `&&` or `||`, holds no read, or compares
        one read with a value the test holds that names more than constants (compared_value, and
        not names_only_reads), as `got[0]` in `len(got) != 1 || got[0] != want` after `want :=
        strings.TrimSpace(os.Getenv(X))`. A read compared with a constant (`os.Getenv(X) == "1"`
        in `os.Getenv(X) == "1" && elapsed > bound`) is what the condition tests, and gates."""
        parts = split_tokens(condition, ";")
        tokens = parts[-1] if parts else []
        if len(split_tokens(tokens, ",")) > 1:
            return False
        expected = False
        for part in split_tokens(tokens, "||"):
            for term in split_tokens(part, "&&"):
                if not self.reads_in(function, term, tainted):
                    continue
                value = self.compared_value(function, term, tainted)
                if value is None or self.names_only_reads(value, {}, packages, constants):
                    return False
                expected = True
        return expected

    def compared_value(self, function: GoFunc, term: list[Tok], tainted: dict) -> list[Tok] | None:
        """The value a term compares one read with, where it is one comparison (`==` or `!=`) of
        one read (one_read) with one value that holds no read (reads_in): a value the test holds,
        as `c.Env["PATH"]` in `c.Env["PATH"] != os.Getenv("PATH")`. None for any other term."""
        compared = [sides for sides in (split_tokens(term, "=="), split_tokens(term, "!=")) if len(sides) > 1]
        if len(compared) != 1 or len(compared[0]) != 2:
            return None
        left, right = compared[0]
        return next((value for read, value in ((left, right), (right, left))
                     if self.one_read(function, read, tainted) and value
                     and not self.reads_in(function, value, tainted)), None)

    def one_read(self, function: GoFunc, operand: list[Tok], tainted: dict) -> bool:
        """Whether an operand is one read and nothing else: `os.Getenv(X)`, or a name or a field
        path that holds a read (held_at)."""
        if (operand and all(t.kind == "ident" for t in operand[::2])
                and all(t.text == "." for t in operand[1::2]) and len(operand) % 2 == 1):
            return bool(held_at(tainted, operand, 0))
        read = self.read(function, operand, 0) if operand else None
        return read is not None and read[1] == len(operand) and operand[2].text == "Getenv"

    def branch_calls(self, function: GoFunc, branch: list[Tok], packages: frozenset, tainted: dict) -> set[str]:
        """The calls a guarded block makes (calls_in), less those of an `if` inside it that only
        checks an operation's error (`if err != nil`, `if err := os.WriteFile(out, …); err != nil`)
        or checks the variable's own value, or a value the test holds against it
        (checks_the_environment): such a check is the block's own reading or writing of what the
        variable names, and asserts nothing of what the test proves."""
        constants = self.constants(function.file.directory)
        kept: list[Tok] = []
        index = 0
        while index < len(branch):
            token = branch[index]
            if token.kind == "ident" and token.text == "if":
                header_end = header_close(branch, index + 1)
                if header_end < len(branch):
                    header = [t for t in branch[index + 1:header_end] if t.kind != "nl"]
                    last = [t.text for t in header]
                    last = last[len(last) - 1 - last[::-1].index(";") + 1:] if ";" in last else last
                    close = match_close(branch, header_end)
                    if last == ["err", "!=", "nil"] or self.checks_the_environment(
                            function, header, [branch[header_end + 1:close]], tainted, packages, constants):
                        index = close + 1
                        continue
            kept.append(token)
            index += 1
        return calls_in(kept, packages)


GO_NEUTRAL_WORDS = frozenset({"nil", "true", "false", "_", "len", "iota", "err", "ok"})


def header_close(tokens: list[Tok], index: int) -> int:
    """The index of the `{` that opens the block of an `if` or `switch` whose header starts at
    index: the first one outside parentheses and brackets."""
    depth = 0
    while index < len(tokens):
        text = tokens[index].text
        if text in ("(", "["):
            depth += 1
        elif text in (")", "]"):
            depth -= 1
        elif text == "{" and depth == 0:
            return index
        index += 1
    return index


def if_end(tokens: list[Tok], index: int) -> int:
    """The index past the `if` statement at tokens[index], its `else` and `else if` blocks among
    it."""
    header_end = header_close(tokens, index + 1)
    if header_end >= len(tokens):
        return len(tokens)
    after = match_close(tokens, header_end) + 1
    if after + 1 < len(tokens) and tokens[after].text == "else":
        if tokens[after + 1].text == "{":
            return match_close(tokens, after + 1) + 1
        if tokens[after + 1].text == "if":
            return if_end(tokens, after + 1)
    return after


# The start of a package-level `var` declaration, alone or a block: gofmt puts it at a line's start.
PACKAGE_DECLARATION = re.compile(r"^var\b", re.M)


def var_declarations(tokens: list[Tok]) -> list[tuple[list[str], list[Tok]]]:
    """The entries of one package-level `var` declaration (declaration_tokens), each as the names
    it declares and the tokens of its value (none where it gives none): `var dsn = os.Getenv(X)`,
    `var a, b string`, and each entry of a `var ( … )` block, each entry running to its line's end
    outside brackets."""
    body = tokens[2:-1] if tokens[1:2] and tokens[1].text == "(" else tokens[1:]
    found, at = [], 0
    while at < len(body):
        start, level = at, 0
        while at < len(body) and not (level == 0 and (body[at].kind == "nl" or body[at].text == ";")):
            if body[at].text in ("(", "[", "{"):
                level += 1
            elif body[at].text in (")", "]", "}"):
                level -= 1
            at += 1
        entry = [t for t in body[start:at] if t.kind != "nl"]
        at += 1
        if entry and entry[0].kind == "ident":
            assign = next((i for i, t in enumerate(entry) if t.text == "="), len(entry))
            names, name_at = [entry[0].text], 1
            while name_at + 1 < assign and entry[name_at].text == "," and entry[name_at + 1].kind == "ident":
                names.append(entry[name_at + 1].text)
                name_at += 2
            found.append((names, entry[assign + 1:]))
    return found


PLAIN_TYPES = frozenset({"bool", "string", "int", "int64", "uint64", "float64"})


def plain_result(results: list[str]) -> bool:
    names = [text for text in results if text not in ("(", ")", ",")]
    return bool(names) and all(name in PLAIN_TYPES for name in names)


def split_statements(tokens: list[Tok]) -> list[list[Tok]]:
    """The statements of a block, a function literal's body inside a call split into its own
    statements too (`t.Cleanup(func() { v, set := os.LookupEnv(X); … })`)."""
    statements, current, depth, outer = [], [], 0, []
    for token in tokens:
        text = token.text
        if text in ("(", "["):
            depth += 1
        elif text in (")", "]"):
            depth -= 1
        elif text == "{":
            outer.append(depth)
            depth = 0
        elif text == "}":
            depth = outer.pop() if outer else 0
        if text in ("{", "}") or (depth == 0 and (token.kind == "nl" or text == ";")):
            if current and token.kind == "nl" and current[-1].text in (",", "+", "&&", "||", "(", "=", ":="):
                continue
            if current:
                statements.append(current)
            current = []
            continue
        if token.kind != "nl":
            current.append(token)
    if current:
        statements.append(current)
    return statements


def operand_path(operand: list[Tok]) -> tuple[str, list[Tok]] | None:
    """What an assignment's operand writes - the name `x`, the field path `x.y.z`, or the root `x`
    of an element, `x[k].y` - with the tokens of the keys it indexes by; None for any other operand
    (`*p`, `f().x`)."""
    if not operand or operand[0].kind != "ident":
        return None
    names, keys, indexed, index = [operand[0].text], [], False, 1
    while index < len(operand):
        if operand[index].text == "." and index + 1 < len(operand) and operand[index + 1].kind == "ident":
            names.append(operand[index + 1].text)
            index += 2
        elif operand[index].text == "[":
            close = match_close(operand, index)
            keys += operand[index + 1:close]
            indexed = True
            index = close + 1
        else:
            return None
    return (operand[0].text if indexed else ".".join(names)), keys


def held_fields(tainted: dict) -> list[str]:
    """The field paths among the names that hold a read (`r.evidence`, as local_taint writes one)."""
    return [name for name in tainted if "." in name]


def held_at(tainted: dict, tokens: list[Tok], index: int, fields: list[str] | None = None) -> set:
    """What the value whose name is tokens[index] holds: what its name holds, and what each field
    path among the names that hold a read (held_fields) holds where the selector the name starts
    is that path, is under it or holds it: `r.evidence`, `r.evidence.x` and `r` hold what
    `r.evidence` holds, and `r.st` does not. A call's method is no part of the selector: `r.st.m(…)`
    reads `r.st`. The caller reads the set and leaves it as it is."""
    own = tainted.get(tokens[index].text)
    if fields is None:
        fields = held_fields(tainted)
    if not fields:
        return own or set()
    names, at = [tokens[index].text], index + 1
    while at + 1 < len(tokens) and tokens[at].text == "." and tokens[at + 1].kind == "ident":
        names.append(tokens[at + 1].text)
        at += 2
    if len(names) > 1 and at < len(tokens) and tokens[at].text == "(":
        names.pop()
    path = ".".join(names)
    found = set(own or ())
    for field in fields:
        if field == path or field.startswith(path + ".") or path.startswith(field + "."):
            found |= tainted[field]
    return found


def split_commas(tokens: list[Tok]) -> list[list[Tok]]:
    return split_tokens(tokens, ",")


def struct_field_value(tokens: list[Tok], field: str) -> list[Tok] | None:
    """The value tokens a composite literal's `field:` entry holds, `sessionsProof{keyFileEnv: X,
    …}` the tokens of X, or None where it names no such field: a positional literal, a value this
    search cannot read through, or a field the literal sets to a value the caller cannot read."""
    tokens = [t for t in tokens if t.kind != "nl"]
    open_at = next((i for i, t in enumerate(tokens) if t.text == "{"), None)
    if open_at is None:
        return None
    for element in split_commas(tokens[open_at + 1:match_close(tokens, open_at)]):
        if len(element) > 2 and element[0].kind == "ident" and element[0].text == field and element[1].text == ":":
            return element[2:]
    return None


def split_tokens(tokens: list[Tok], operator: str) -> list[list[Tok]]:
    """`tokens` split at each `operator` outside brackets, their newlines dropped."""
    parts, current, depth = [], [], 0
    for token in tokens:
        if token.kind == "nl":
            continue
        if token.text in ("(", "[", "{"):
            depth += 1
        elif token.text in (")", "]", "}"):
            depth -= 1
        if token.text == operator and depth == 0:
            parts.append(current)
            current = []
        else:
            current.append(token)
    if current:
        parts.append(current)
    return parts


def switch_cases(tokens: list[Tok]) -> list[tuple[list[Tok], list[Tok]]]:
    starts, colons, depth, pending = [], {}, 0, None
    for index, token in enumerate(tokens):
        text = token.text
        if text in ("(", "[", "{"):
            depth += 1
        elif text in (")", "]", "}"):
            depth -= 1
        elif depth == 0 and text in ("case", "default"):
            starts.append(index)
            pending = index
        elif depth == 0 and text == ":" and pending is not None:
            colons[pending] = index
            pending = None
    cases = []
    for number, start in enumerate(starts):
        end = starts[number + 1] if number + 1 < len(starts) else len(tokens)
        colon = colons.get(start, end)
        cases.append((tokens[start + 1:colon], tokens[colon + 1:end]))
    return cases


def calls_in(tokens: list[Tok], packages: frozenset = frozenset()) -> set[str]:
    """The method names `x.Name(` calls in tokens, `x` no imported package (`fmt.Errorf` is no
    assertion) and `x.Error()` with no argument (an error's text) left out."""
    found = set()
    for index, token in enumerate(tokens):
        if (token.text == "." and index + 2 < len(tokens) and tokens[index + 1].kind == "ident"
                and tokens[index + 2].text == "(" and not (index > 0 and tokens[index - 1].text in packages)
                and not (tokens[index + 1].text == "Error" and index + 3 < len(tokens)
                         and tokens[index + 3].text == ")")):
            found.add(tokens[index + 1].text)
    return found


# ------------------------------------------------------------------------ the Bun and Playwright tree
BUN_TEST = re.compile(r"(\.test|_test|\.spec|_spec)\.(ts|tsx|js|jsx|mjs|cjs|mts|cts)$")
SPEC = re.compile(r"\.(e2e|spec|test)\.(ts|tsx|js|mjs)$")
TS_SOURCE = re.compile(r"\.(ts|tsx|js|jsx|mjs|cjs|mts|cts)$")
TS_LEXEME = re.compile(r"\"(?:[^\"\\\n]|\\.)*\"|'(?:[^'\\\n]|\\.)*'|`(?:[^`\\]|\\.)*`|//[^\n]*|/\*.*?\*/", re.S)


def strip_comments(text: str) -> str:
    """The text with its // and /* */ comments blanked, strings and template literals kept, and
    each line where it was."""
    return TS_LEXEME.sub(lambda m: m.group() if m.group()[0] in "\"'`" else "\n" * m.group().count("\n"), text)


def balanced(text: str, start: int) -> int:
    """The index just past the bracket that closes text[start], strings skipped."""
    stack, index = [], start
    while index < len(text):
        char = text[index]
        if char in "\"'`":
            index = _string_end(text, index)
            continue
        if char in CLOSING:
            stack.append(CLOSING[char])
        elif char in ")]}":
            if stack and stack[-1] == char:
                stack.pop()
                if not stack:
                    return index + 1
        index += 1
    return len(text)


TS_ENV = re.compile(r"""(?:process\.env|Bun\.env|import\.meta\.env)(?:\??\.([A-Za-z_][A-Za-z0-9_]*)|\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\])""")
TS_DESTRUCTURE = re.compile(r"(?:const|let|var)\s*\{([^}]*)\}\s*=\s*(?:process\.env|Bun\.env)\b")
TS_DECLARATION = re.compile(r"(?:^|[\s;])(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=;]+)?=(?![=>])")
TS_FUNCTION = re.compile(r"(?:^|[\s;])(?:export\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)\s*[<(]")
TS_IMPORT = re.compile(r"import\s+(?:type\s+)?(?:[\w$]+\s*,\s*)?\{([^}]*)\}\s*from\s*[\"']([^\"']+)[\"']")
TS_WORD = re.compile(r"[A-Za-z_$][\w$]*")
TS_RETURN = re.compile(r"\breturn\b")
TS_STRING = re.compile(r"\"(?:[^\"\\\n]|\\.)*\"|'(?:[^'\\\n]|\\.)*'|`(?:[^`\\]|\\.)*`", re.S)
TS_PREREQUISITE = re.compile(r"\b(requireOrSkip|skipWithout)\s*\(")
TS_KEYWORDS = frozenset({"true", "false", "null", "undefined", "typeof", "new", "await", "async", "void",
                         "process", "Bun", "import", "return", "function", "const", "let", "var", "in",
                         "of", "instanceof", "this", "Number", "String", "Boolean", "JSON", "Object",
                         "Array", "Math", "Date", "RegExp", "Error", "Promise", "Set", "Map", "expect",
                         "test", "it", "describe", "as", "satisfies"})
# The calls whose result still holds the value a read gave them, read through: the gate helpers
# of @legion/test-fixtures/host-tools, the conversions, and the string and list methods that ask
# after the value. An argument of any other call is that call's.
TS_VALUE_CALLS = frozenset({"requireOrSkip", "skipWithout", "Number", "String", "Boolean", "parseInt",
                            "parseFloat", "existsSync", "statSync", "hostTool", "which", "trim", "trimStart",
                            "trimEnd", "includes", "startsWith", "endsWith", "toLowerCase", "toUpperCase",
                            "split", "test", "match", "has", "some", "every", "filter", "map", "join"})


def blank_strings(text: str) -> str:
    """The text with each string's contents blanked, quotes and length kept: what a scan of the
    code reads, so that no `if (` or name inside a string is taken for code."""
    return TS_STRING.sub(lambda m: m.group()[0] + re.sub(r"[^\n]", " ", m.group()[1:-1]) + m.group()[-1], text)


def statement_end(text: str, start: int) -> int:
    """The end of the TypeScript statement that starts at text[start]: a `;`, or a line end
    that no operator carries over, outside brackets and strings."""
    index = start
    while index < len(text):
        char = text[index]
        if char in "([{":
            index = balanced(text, index)
            continue
        if char in "\"'`":
            index = _string_end(text, index)
            continue
        if char in ";\n":
            # A line that ends in an operator continues.
            before = text[start:index].rstrip()
            if char == "\n" and before.endswith(("&&", "||", "??", "=", "?", ":", ",", "+", "(", "!")):
                index += 1
                continue
            if char == "\n" and text[index + 1:].lstrip().startswith(("&&", "||", "??", "?", ":", ".")):
                index += 1
                continue
            return index
        index += 1
    return len(text)


def _string_end(text: str, start: int) -> int:
    quote = text[start]
    index = start + 1
    while index < len(text) and text[index] != quote:
        index += 2 if text[index] == "\\" else 1
    return index + 1


@dataclass
class TsModule:
    text: str  # comments stripped
    blank: str  # comments stripped and strings blanked, at the same offsets
    declarations: dict[str, tuple[int, int]]  # name -> span of its value
    functions: dict[str, tuple[int, int]]  # name -> span of its body
    imports: dict[str, tuple[str, str]]  # local name -> (source file, exported name)
    destructured: dict[str, str]  # local name -> variable


def package_root(path: str, packages: set[str]) -> str:
    directory = str(Path(path).parent)
    while directory not in ("", "."):
        if directory in packages:
            return directory
        directory = str(Path(directory).parent)
    return "."


class TsTree:
    def __init__(self, files: list[str]):
        self.files = set(files)
        self.packages = {str(Path(f).parent) for f in files if Path(f).name == "package.json"}
        self.modules: dict[str, TsModule] = {}

    def module(self, path: str) -> TsModule:
        if path not in self.modules:
            text = strip_comments(read_text(path))
            blank = blank_strings(text)
            declarations, functions, imports, destructured = {}, {}, {}, {}
            for match in TS_DECLARATION.finditer(blank):
                declarations.setdefault(match.group(1), (match.end(), statement_end(blank, match.end())))
            for match in TS_FUNCTION.finditer(blank):
                brace = blank.find("{", match.end())
                if brace >= 0:
                    functions.setdefault(match.group(1), (brace, balanced(blank, brace)))
            for match in TS_DESTRUCTURE.finditer(text):
                for entry in match.group(1).split(","):
                    entry = entry.strip()
                    if not entry:
                        continue
                    variable, _, local = entry.partition(":")
                    local = (local or variable).split("=")[0].strip()
                    destructured[local] = variable.strip()
            root = package_root(path, self.packages)
            for match in TS_IMPORT.finditer(text):
                source = match.group(2)
                if not source.startswith("."):
                    continue
                resolved = self.resolve(str(Path(path).parent), source)
                if resolved is None or package_root(resolved, self.packages) != root:
                    continue
                for entry in match.group(1).split(","):
                    entry = entry.strip().removeprefix("type ").strip()
                    if not entry:
                        continue
                    exported, _, local = entry.partition(" as ")
                    imports[(local or exported).strip()] = (resolved, exported.strip())
            self.modules[path] = TsModule(text, blank, declarations, functions, imports, destructured)
        return self.modules[path]

    def resolve(self, directory: str, source: str) -> str | None:
        base = join(directory, source)
        for candidate in (base, *(base + ext for ext in (".ts", ".tsx", ".js", ".mjs")),
                          *(f"{base}/index{ext}" for ext in (".ts", ".tsx", ".js"))):
            if candidate in self.files:
                return candidate
        if base.endswith(".js") and base[:-3] + ".ts" in self.files:
            return base[:-3] + ".ts"
        return None

    def chain(self, path: str, span: tuple[int, int], seen: set | None = None) -> tuple[set[str], str]:
        """The variables an expression of a module holds - a read in it, a name declared from one,
        the return of a function of the module that holds one, through the module's own
        declarations and those of the same package it imports - each at its own level or inside
        a call of TS_VALUE_CALLS, and the text it read them from."""
        seen = seen if seen is not None else set()
        module = self.module(path)
        start, end = span
        text, blank = module.text[start:end], module.blank[start:end]
        skipped: list[tuple[int, int]] = []
        words: list[tuple[str, bool]] = []  # (name, called)
        for match in TS_WORD.finditer(blank):
            if any(a <= match.start() < b for a, b in skipped):
                continue
            word = match.group()
            back = match.start() - 1
            while back >= 0 and blank[back] in " \t\n":
                back -= 1
            ahead = match.end()
            while ahead < len(blank) and blank[ahead] in " \t\n":
                ahead += 1
            member = back >= 0 and blank[back] == "."
            following = blank[ahead:ahead + 2]
            if following[:1] == "(":
                if word not in TS_VALUE_CALLS:
                    skipped.append((ahead, balanced(blank, ahead)))
                if not member and word not in TS_KEYWORDS:
                    words.append((word, True))
                continue
            key = following[:1] == ":" and back >= 0 and blank[back] in "{,"
            if not member and word not in TS_KEYWORDS and not key and following != "=>":
                words.append((word, False))
        names = {m.group(1) or m.group(2) for m in TS_ENV.finditer(text)
                 if not any(a <= m.start() < b for a, b in skipped)}
        texts = [text]
        for word, called in words:
            if (path, word) in seen:
                continue
            seen.add((path, word))
            found, inner = self.resolve_word(path, module, word, called, seen)
            names |= found
            texts.append(inner)
        return names, "\n".join(texts)

    def resolve_word(self, path: str, module: TsModule, word: str, called: bool, seen: set) -> tuple[set[str], str]:
        if word in module.destructured:
            return {module.destructured[word]}, ""
        if not called and word in module.declarations:
            return self.chain(path, module.declarations[word], seen)
        if called and word in module.functions:
            return self.returns(path, module, module.functions[word], seen)
        if called and word in module.declarations:
            return self.returns(path, module, module.declarations[word], seen)
        if word in module.imports:
            source, exported = module.imports[word]
            other = self.module(source)
            if exported in other.destructured:
                return {other.destructured[exported]}, ""
            if not called and exported in other.declarations:
                return self.chain(source, other.declarations[exported], seen)
            if called and exported in other.functions:
                return self.returns(source, other, other.functions[exported], seen)
        return set(), ""

    def returns(self, path: str, module: TsModule, span: tuple[int, int], seen: set) -> tuple[set[str], str]:
        """What a function's `return`s hold (an arrow function's body is its return)."""
        start, end = span
        blank = module.blank[start:end]
        arrow = blank.find("=>")
        if module.blank[start:start + 1] != "{" and arrow >= 0 and not blank[arrow + 2:].lstrip().startswith("{"):
            return self.chain(path, (start + arrow + 2, end), seen)
        names, texts = set(), []
        for match in TS_RETURN.finditer(blank):
            at = start + match.end()
            found, text = self.chain(path, (at, statement_end(module.blank, at)), seen)
            names |= found
            texts.append(text)
        return names, "\n".join(texts)


TS_GATE_CALL = re.compile(r"\b(?:test|it|describe)(?:\.(?:only|concurrent|serial|todo|failing))*\.(skipIf|if|skip|fixme)\s*\(")
TS_IF = re.compile(r"\bif\s*\(")
TS_THROW_ON_ACTIONS = re.compile(r"GITHUB_ACTIONS[\s\S]{0,200}?\bthrow\b")
# An assertion, and a skip of the test a block is in. A block an `if` guards that asserts or skips
# holds either.
TS_EXPECT = re.compile(r"\bexpect\s*\(")
TS_SKIP_SELF = re.compile(r"\.skip\s*\(\s*\)|\.skip\s*\(\s*true\b")
TS_GUARDED = re.compile(f"{TS_EXPECT.pattern}|{TS_SKIP_SELF.pattern}")
# A conditional whose arms are a test function and its skip, `cond ? test : test.skip` (or the
# reverse): the arms' members, read against TS_SKIP_MEMBERS.
TS_TERNARY = re.compile(r"\?\s*(?:test|it|describe)((?:\.[A-Za-z]+)*)\s*:\s*(?:test|it|describe)((?:\.[A-Za-z]+)*)(?![\w$.(])")
TS_SKIP_MEMBERS = frozenset({"skip", "todo", "fixme"})

# A term of a gate's condition that reads only whether this run is GitHub Actions: `!onActions`
# where `onActions` (in the file or a module of its package it imports) is declared as
# `process.env.GITHUB_ACTIONS === "true"`, and that read itself, written out (`!==` for the
# negation). A `skipIf` whose condition holds such a negated term as one of its `&&` conjuncts, or
# a `test.if` that holds the read itself as one of its `||` disjuncts, never skips on GitHub
# Actions: there the test runs and fails without what it needs, which is the prerequisite's rule.
TS_ACTIONS_READ = r"""(?:process|Bun)\.env(?:\??\.GITHUB_ACTIONS|\[\s*["']GITHUB_ACTIONS["']\s*\])"""
TS_ON_ACTIONS = re.compile(rf"""^{TS_ACTIONS_READ}\s*===\s*["']true["']$""")
TS_OFF_ACTIONS = re.compile(rf"""^(?:{TS_ACTIONS_READ}\s*!==\s*["']true["']|!\s*{TS_ACTIONS_READ})$""")


def split_operator(text: str, operator: str) -> list[str]:
    """`text` split at each `operator` outside brackets and strings."""
    parts, depth, current, index = [], 0, "", 0
    while index < len(text):
        char = text[index]
        if char in "\"'`":
            end = _string_end(text, index)
            current += text[index:end]
            index = end
            continue
        if char in "([{":
            depth += 1
        elif char in ")]}":
            depth -= 1
        if depth == 0 and text.startswith(operator, index):
            parts.append(current)
            current = ""
            index += len(operator)
            continue
        current += char
        index += 1
    parts.append(current)
    return parts


def unwrap(term: str) -> str:
    term = term.strip()
    while term.startswith("(") and term.endswith(")") and balanced(term, 0) == len(term):
        term = term[1:-1].strip()
    return term


def declared_span(tree: "TsTree", path: str, name: str) -> tuple[str, tuple[int, int]] | None:
    """The module and the span of the value `name` is declared with, in the module at `path` or
    one of its package it imports, or None."""
    module = tree.module(path)
    if name in module.imports:
        path, name = module.imports[name]
        module = tree.module(path)
    span = module.declarations.get(name)
    return (path, span) if span else None


def declaration(tree: "TsTree", path: str, name: str) -> tuple[str, str] | None:
    """The module and the value text `name` is declared with, in the module at `path` or one of
    its package it imports, or None."""
    declared = declared_span(tree, path, name)
    if declared is None:
        return None
    path, (start, end) = declared
    return path, unwrap(tree.module(path).text[start:end].strip().rstrip(";"))


TS_NAME = re.compile(r"[A-Za-z_$][\w$]*")


def never_skips_on_actions(tree: "TsTree", path: str, condition: str, kind: str, depth: int = 0) -> bool:
    """Whether a gate of `kind` (skipIf or if) with this condition text runs its test whenever
    GITHUB_ACTIONS is `true`. A condition that is one name is read through its declaration
    (`const skipped = omp === undefined && !onActions`)."""
    def on(term: str) -> bool:
        term = unwrap(term)
        if TS_ON_ACTIONS.match(term):
            return True
        declared = declaration(tree, path, term) if TS_NAME.fullmatch(term) else None
        return declared is not None and bool(TS_ON_ACTIONS.match(declared[1]))

    def off(term: str) -> bool:
        term = unwrap(term)
        return bool(TS_OFF_ACTIONS.match(term)) or (term.startswith("!") and on(term[1:]))

    condition = unwrap(condition)
    if TS_NAME.fullmatch(condition) and depth < 4:
        declared = declaration(tree, path, condition)
        if declared is not None and not TS_ON_ACTIONS.match(declared[1]):
            return never_skips_on_actions(tree, declared[0], declared[1], kind, depth + 1)
    if kind == "skipIf":
        return any(off(term) for term in split_operator(condition, "&&"))
    if kind == "if":
        return any(on(term) for term in split_operator(condition, "||"))
    return False


# The block of the function a `skipIf(…)` call's test runs, `("name", async () => { … })`: an
# arrow's block or a `function`'s.
TS_TEST_BLOCK = re.compile(r"=>\s*\{|\bfunction\b[^{]*\{")
# A statement an `if` guards that throws at once: `throw …`, or a block whose first statement is.
TS_THROWS = re.compile(r"(?:\{\s*)?throw\b")
# The rest of an assertion that fails where its value is missing, after the value:
# `expect(omp).toBeDefined()`.
TS_EXPECT_DEFINED = re.compile(r"\)\s*\.\s*(?:toBeDefined|toBeTruthy|not\s*\.\s*toBeUndefined)\s*\(\s*\)")


def test_block(blank: str, close: int) -> tuple[int, int] | None:
    """The span, its braces in it, of the block of the test function that the call after a gate
    call's `)` at `close` hands its test (`test.skipIf(cond)("name", async () => { … })`), or
    None."""
    start = skip_space(blank, close + 1)
    if blank[start:start + 1] != "(":
        return None
    match = TS_TEST_BLOCK.search(blank, start, balanced(blank, start))
    if match is None:
        return None
    return match.end() - 1, balanced(blank, match.end() - 1)


def bare_span(blank: str, span: tuple[int, int]) -> tuple[int, int]:
    """A span with its blanks and the parentheses around the whole of it taken off."""
    start, end = span
    while True:
        while start < end and blank[start] in " \t\n\r":
            start += 1
        while end > start and blank[end - 1] in " \t\n\r":
            end -= 1
        if blank[start:start + 1] != "(" or balanced(blank, start) != end:
            return start, end
        start, end = start + 1, end - 1


def skips_on_actions_by_no_variable(tree: "TsTree", path: str, span: tuple[int, int], depth: int = 0) -> bool:
    """Whether a `skipIf` condition, at this span of its module, can hold where GITHUB_ACTIONS is
    `true` only through `||` terms that read no variable: each of its terms that reads one
    (tree.chain) is false there (`notLinux || (omp === undefined && !onActions)`), so on GitHub
    Actions no variable keeps the test out, whatever it holds. A condition that is one name is
    read through its declaration."""
    module = tree.module(path)
    start, end = bare_span(module.blank, span)
    if TS_NAME.fullmatch(module.blank[start:end]) and depth < 4:
        declared = declared_span(tree, path, module.blank[start:end])
        if declared is not None:
            return skips_on_actions_by_no_variable(tree, declared[0], declared[1], depth + 1)
    for term in split_operator(module.blank[start:end], "||"):
        term_span, start = (start, start + len(term)), start + len(term) + 2
        if tree.chain(path, term_span)[0] and ts_truthy(ts_eval(
                tree, path, module.text[term_span[0]:term_span[1]], {"GITHUB_ACTIONS": "true"})) is not False:
            return False
    return True


def at_block_level(blank: str, at: int, block: tuple[int, int]) -> bool:
    """Whether the statement that starts at `at` is at its block's own level, with no `else`
    leading it."""
    back = at - 1
    while back > block[0] and blank[back] in " \t\n\r":
        back -= 1
    return block_end(blank, at) == block[1] - 1 and not blank.endswith("else", 0, back + 1)


def fails_where_missing(tree: "TsTree", path: str, block: tuple[int, int], variables: set[str]) -> bool:
    """Whether a test's block fails where each of these variables is missing, before it uses it.
    Its first mention of the variable - the read, or a name declared as the read (`const omp =
    process.env.LEGION_TEST_OMP`, in the file or a module of its package it imports) - is, at the
    block's own level, in the condition of an `if` that throws at once and that holds with the
    variable TS_UNDEFINED (`if (omp === undefined) throw …`), or the value of an assertion that
    fails on a missing value (`expect(omp).toBeDefined()`)."""
    module = tree.module(path)
    blank, text = module.blank, module.text
    start, end = block
    for variable in variables:
        mention = next(((m.start(), m.end()) for m in TS_ENV.finditer(text, start, end)
                        if variable in (m.group(1), m.group(2))), (end, end))
        for match in TS_WORD.finditer(blank, start, mention[0]):
            back = match.start() - 1
            while blank[back] in " \t\n":
                back -= 1
            declared = declaration(tree, path, match.group()) if blank[back] != "." else None
            read = TS_ENV.fullmatch(declared[1]) if declared else None
            if read and variable in (read.group(1), read.group(2)):
                mention = (match.start(), match.end())
                break
        at, after = mention
        if at == end:
            return False
        guards = [m for m in TS_IF.finditer(blank, start, at) if balanced(blank, m.end() - 1) > at]
        if guards:
            guard = guards[-1]
            close = balanced(blank, guard.end() - 1)
            if not (at_block_level(blank, guard.start(), block) and TS_THROWS.match(blank, skip_space(blank, close))
                    and ts_truthy(ts_eval(tree, path, text[guard.end():close - 1], {variable: TS_UNDEFINED})) is True):
                return False
            continue
        back = at - 1
        while blank[back] in " \t\n":
            back -= 1
        name_end = back - 1
        while blank[name_end] in " \t\n":
            name_end -= 1
        called = name_end + 1 - len("expect")
        if not (blank[back] == "(" and blank.startswith("expect", called)
                and not (blank[called - 1].isalnum() or blank[called - 1] in "_$.")
                and at_block_level(blank, called, block)
                and TS_EXPECT_DEFINED.match(blank, skip_space(blank, after))):
            return False
    return True


# What a TypeScript condition's operand is where it names no defined value: `undefined`, `null`.
TS_UNDEFINED = object()


def ts_eval(tree: "TsTree", path: str, text: str, assumed: dict[str, str], depth: int = 0):
    """What a condition (or an operand of one) is where the variables of `assumed` hold their
    values and every other is unknown: a string, a bool, TS_UNDEFINED, or None where it cannot be
    read. It reads `||`, `&&`, `!`, parentheses, `===`, `!==`, `==` and `!=`, reads of a variable,
    strings, `true`, `false`, `undefined`, `null`, and a name through its declaration (in the file or
    a module of its package it imports)."""
    text = unwrap(text)
    if not text or depth > 6:
        return None
    parts = split_operator(text, "||")
    if len(parts) > 1:
        truths = [ts_truthy(ts_eval(tree, path, part, assumed, depth + 1)) for part in parts]
        return True if True in truths else False if all(t is False for t in truths) else None
    parts = split_operator(text, "&&")
    if len(parts) > 1:
        truths = [ts_truthy(ts_eval(tree, path, part, assumed, depth + 1)) for part in parts]
        return False if False in truths else True if all(t is True for t in truths) else None
    for operator in ("===", "!==", "==", "!="):
        parts = split_operator(text, operator)
        if len(parts) == 2:
            left, right = (ts_eval(tree, path, part, assumed, depth + 1) for part in parts)
            if left is None or right is None:
                return None
            return (left == right) == (operator in ("===", "=="))
    if text.startswith("!"):
        inner = ts_truthy(ts_eval(tree, path, text[1:], assumed, depth + 1))
        return None if inner is None else not inner
    read = TS_ENV.fullmatch(text)
    if read:
        return assumed.get(read.group(1) or read.group(2))
    if len(text) >= 2 and text[0] in "\"'`" and text[-1] == text[0] and "${" not in text:
        return text[1:-1]
    if text in ("true", "false"):
        return text == "true"
    if text in ("undefined", "null"):
        return TS_UNDEFINED
    if TS_NAME.fullmatch(text):
        declared = declaration(tree, path, text)
        if declared is not None:
            return ts_eval(tree, declared[0], declared[1], assumed, depth + 1)
    return None


def ts_truthy(value) -> bool | None:
    if value is None:
        return None
    if value is TS_UNDEFINED:
        return False
    return bool(value)


def skip_space(text: str, index: int) -> int:
    while index < len(text) and text[index] in " \t\n\r":
        index += 1
    return index


def block_end(text: str, index: int) -> int:
    """The index of the bracket that closes the block text[index] is in, strings skipped; the
    text's end at its top level."""
    while index < len(text):
        char = text[index]
        if char in "([{":
            index = balanced(text, index)
            continue
        if char in "\"'`":
            index = _string_end(text, index)
            continue
        if char in ")]}":
            return index
        index += 1
    return len(text)


def returns_at_once(body: str) -> bool:
    """Whether a statement an `if` guards (strings blanked) is a `return`, or a block that
    returns at its own level."""
    if re.match(r"return\b", body):
        return True
    if not body.startswith("{"):
        return False
    index = 1
    while index < len(body):
        if body[index] in "([{":
            index = balanced(body, index)
            continue
        if re.match(r"return\b", body[index:]) and not (body[index - 1].isalnum() or body[index - 1] in "_$."):
            return True
        index += 1
    return False


def expression_start(text: str, at: int) -> int:
    """The start of the expression that ends at text[at] (strings blanked): back past brackets to
    an assignment, a `return`, an open bracket, a `,`, a `;`, or another `?` or `:`."""
    index, depth = at - 1, 0
    while index >= 0:
        char = text[index]
        if char in ")]}":
            depth += 1
        elif char in "([{":
            if depth == 0:
                break
            depth -= 1
        elif depth == 0:
            if char in ";,?:":
                break
            if char == "=" and text[index - 1:index] not in ("=", "!", "<", ">") and text[index + 1:index + 2] not in ("=", ">"):
                break
            if text.endswith("return", 0, index + 1) and not (index >= 6 and (text[index - 6].isalnum() or text[index - 6] in "_$")):
                break
        index -= 1
    return index + 1


def bun_test_files(files: list[str]) -> list[str]:
    return [f for f in files if TS_SOURCE.search(f) and (BUN_TEST.search(f) or SPEC.search(f))]


TS_ENV_TEXT = re.compile(r"\b(?:process\.env|Bun\.env|import\.meta\.env)\b")
TS_RELATIVE_IMPORT = re.compile(r"""from\s*["'](\.[^"']*)["']""")
# A file Bun or Playwright runs as a test: one that imports its test functions.
TS_TEST_IMPORT = re.compile(r"""from\s+["'](?:bun:test|@playwright/test)["']""")


def ts_gates(tree: TsTree, files: list[str]) -> list[Gate]:
    """The gates of the test files that read a variable, or import a module of their own that
    does: no other file can hold one. A gate fails on GitHub Actions (Gate.fails_on_actions) where
    it reads GITHUB_ACTIONS and its chained text throws on it, or its condition cannot hold there
    (never_skips_on_actions), or, for a `skipIf` call, its condition holds there only through terms
    that read no variable (skips_on_actions_by_no_variable) and its test's block fails where each
    other variable the gate reads is missing, before it uses it (fails_where_missing)."""
    gates = []
    # Whether a module a test file imports reads a variable, asked once for each module.
    reads_env: dict[str, bool] = {}

    def reads_a_variable(source: str | None) -> bool:
        if not source:
            return False
        if source not in reads_env:
            reads_env[source] = TS_ENV_TEXT.search(read_text(source)) is not None
        return reads_env[source]

    for path in files:
        raw = read_text(path)
        if not TS_TEST_IMPORT.search(raw):
            continue
        if not TS_ENV_TEXT.search(raw) and not any(
                reads_a_variable(tree.resolve(str(Path(path).parent), imported))
                for imported in TS_RELATIVE_IMPORT.findall(raw)):
            continue
        module = tree.module(path)
        blank = module.blank
        # Each site: the span of its condition, its line, its kind, which way the condition keeps
        # the test (or its assertion) from running - True where it holds, False where it does
        # not, None where the search does not read which - and, for a `skipIf` call, the span of
        # its test function's block, or None.
        sites: list[tuple[tuple[int, int], int, str, bool | None, tuple[int, int] | None]] = []
        lines = LineCounter(blank)
        for match in TS_GATE_CALL.finditer(blank):
            open_at = match.end() - 1
            close = balanced(blank, open_at) - 1
            span = (open_at + 1, close)
            if match.group(1) in ("skip", "fixme"):
                first = split_operator(blank[open_at + 1:close], ",")[0]
                begin = open_at + 1 + len(first) - len(first.lstrip())
                head_text = first.strip()
                if (not head_text or head_text[0] in "\"'`" or "=>" in head_text.split("\n")[0]
                        or head_text.startswith(("async", "function", "{"))):
                    continue
                span = (begin, open_at + 1 + len(first))
            sites.append((span, lines.line_of(match.start()), match.group(1), match.group(1) != "if",
                          test_block(blank, close) if match.group(1) == "skipIf" else None))
        lines = LineCounter(blank)
        for match in TS_IF.finditer(blank):
            open_at = match.end() - 1
            close = balanced(blank, open_at)
            start = skip_space(blank, close)
            end = balanced(blank, start) if blank[start:start + 1] == "{" else statement_end(blank, start)
            body = then = blank[start:end]
            follow = skip_space(blank, end)
            otherwise = blank.startswith("else", follow)
            if otherwise:
                tail = skip_space(blank, follow + 4)
                if blank[tail:tail + 1] == "{":
                    body += blank[tail:balanced(blank, tail)]
            if TS_GUARDED.search(body):
                direction = None if otherwise else bool(TS_SKIP_SELF.search(then))
                sites.append(((open_at + 1, close - 1), lines.line_of(match.start()), "block", direction, None))
            elif not otherwise and returns_at_once(then) and TS_EXPECT.search(blank, end, block_end(blank, end)):
                # An early return: the rest of its block asserts only where the test goes on.
                sites.append(((open_at + 1, close - 1), lines.line_of(match.start()), "return", True, None))
        # A test chosen between test and test.skip: `const maybe = process.env.X ? test : test.skip`.
        for match in TS_TERNARY.finditer(blank):
            arms = [set(match.group(arm).split(".")) & TS_SKIP_MEMBERS for arm in (1, 2)]
            if bool(arms[0]) == bool(arms[1]):
                continue
            begin = expression_start(blank, match.start())
            sites.append(((begin, match.start()), blank.count("\n", 0, match.start()) + 1,
                          "skipIf" if arms[0] else "if", bool(arms[0]), None))
        tool = carries_tool_line(path)
        for span, line, kind, direction, block in sites:
            variables, chained = tree.chain(path, span)
            if not variables:
                continue
            condition = module.text[span[0]:span[1]]
            others = variables - {"GITHUB_ACTIONS"}
            on_actions = "GITHUB_ACTIONS" in variables and (
                bool(TS_THROW_ON_ACTIONS.search(chained))
                or never_skips_on_actions(tree, path, condition, "skipIf" if kind == "return" else kind)
                or (block is not None and bool(others) and skips_on_actions_by_no_variable(tree, path, span)
                    and fails_where_missing(tree, path, block, others)))
            where_set = frozenset(
                variable for variable in variables if variable in ALWAYS_SET and direction is not None
                and ts_truthy(ts_eval(tree, path, condition, {variable: ALWAYS_SET[variable]})) is direction)
            gates.append(Gate("bun", path, line, frozenset(variables), None, None,
                              bool(TS_PREREQUISITE.search(chained)), on_actions, tool, where_set))
    return gates


# --------------------------------------------------------------------- what a Bun step runs
@dataclass
class BunRun:
    step: RunStep
    files: set[str]
    env: frozenset[str]
    # The modules its `--preload`s load before each file: a flag that changes what the files
    # judge, so two runs of one file are one mode only where they preload the same.
    preloads: frozenset[str] = frozenset()


# A source file `bun` runs as a program, not a test: a tool, whose `legion: runs - <script>`
# lines name the package scripts it runs, `<script> [<argument>…]`.
TOOL_SOURCE = re.compile(r"\.(?:ts|tsx|js|mjs|cjs|mts|cts)$")
RUNS_LINE = re.compile(r"^\s*(?:#|//|--|;|\*|/\*\*?)\s*legion: runs - (\S+)(.*?)\s*(?:\*/)?\s*$")


def runs_lines(path: str) -> list[tuple[str, list[str], int]]:
    """The package scripts a tool's first 15 lines name in `legion: runs - ` lines, each with the
    arguments the line gives it and its line."""
    found = []
    for number, line in enumerate(head(path), start=1):
        match = RUNS_LINE.match(line)
        if match:
            found.append((match.group(1), words_of(match.group(2)), number))
    return found


BUN_VALUE_FLAGS = {"--timeout", "--preload", "-t", "--test-name-pattern", "--rerun-each", "--max-concurrency",
                   "--reporter", "--reporter-outfile", "--seed", "--coverage-reporter", "--coverage-dir", "-r",
                   "--path-ignore-patterns"}
PLAYWRIGHT_VALUE_FLAGS = {"--config", "-c", "--project", "--grep", "-g", "--grep-invert", "--workers", "-j",
                          "--reporter", "--shard", "--timeout", "--retries", "--repeat-each", "--output",
                          "--max-failures", "--tsconfig"}
GH_EXPRESSION = re.compile(r"\$\{\{.*?\}\}")

# Each script's commands, each with the subshells it runs in, and each command's words, split
# once: the readers of a step split the same texts again and again. Each call of commands and of
# words_of returns a list of its own, which its caller may extend.
_commands: dict[str, tuple[tuple[str, tuple[int, ...]], ...]] = {}
_words: dict[str, tuple[str, ...]] = {}


# A here-document a line opens (`cat > file <<'YAML'`, `<<-EOF`), and its delimiter: the lines up
# to the delimiter's are the document's text, not commands.
HEREDOC = re.compile(r"(?<!<)<<-?(?!<)\s*(['\"]?)([A-Za-z_][A-Za-z0-9_]*)\1")
# A `case <word> in` command: up to its `esac`, a `)` with no `(` of its own ends a pattern.
CASE = re.compile(r"case\s.*\sin(?:\s|$)")


def scoped_commands(script: str) -> tuple[tuple[str, tuple[int, ...]], ...]:
    """The simple commands of a script's lines, split at `&&`, `||`, `;` and `|`, the braces and
    parentheses at their ends dropped, continuation lines joined, and the text of each
    here-document left out: a harness's fixture (`run: bun test` in the YAML it writes) is no
    command it runs. Each command comes with the subshells it runs in, outermost first, each a
    number no other subshell of the script has. A `(` that starts a command opens a subshell,
    and the `)` that matches it closes it; a brace opens none, since a group `{ … }` runs in the
    shell that holds it. Every other parenthesis outside quotes (a `$(…)`'s, which is read as no
    subshell, a function's `()`) is matched too, so that its `)` closes no subshell, and the `)`
    that ends a `case` pattern closes nothing. Quotes are read line by line, as the split reads
    them, so a parenthesis of a quoted text that runs over several lines (a jq program) may read
    as the shell's own."""
    if script not in _commands:
        lines, delimiter = [], None
        for line in script_lines(script):
            if delimiter is not None:
                delimiter = None if line == delimiter else delimiter
                continue
            lines.append(line)
            heredoc = HEREDOC.search(line)
            delimiter = heredoc.group(2) if heredoc else None
        text = GH_EXPRESSION.sub("GHEXPR", "\n".join(lines)).replace("\\\n", " ")
        found: list[tuple[str, tuple[int, ...]]] = []
        # What is open at the place the split has reached, innermost last: a subshell, by its
        # number; any other parenthesis, 0; a `case`, None. And how many subshells opened so far.
        inside: list[int | None] = []
        opened = 0

        def cross(parentheses: str, starts_command: bool) -> None:
            nonlocal opened
            for char in parentheses:
                if char == "(" and starts_command:
                    opened += 1
                    inside.append(opened)
                elif char == "(":
                    inside.append(0)
                elif char == ")" and inside and inside[-1] is not None:
                    inside.pop()

        for line in text.split("\n"):
            for part, bare in shell_parts(line):
                # The braces and parentheses a part starts with stand before its command, and
                # every other one of its own after the command's first word.
                lead = len(part) - len(part.lstrip("{}() \t"))
                command = part.strip("{}()").strip()
                cross(bare[:lead], True)
                if command:
                    found.append((command, tuple(number for number in inside if number)))
                    if CASE.match(command):
                        inside.append(None)
                    elif command.split()[0] == "esac" and None in inside:
                        # The `case` ends, and with it whatever the split read as open in it.
                        while inside.pop() is not None:
                            pass
                cross(bare[lead:], False)
        _commands[script] = tuple(found)
    return _commands[script]


def commands(script: str) -> list[str]:
    """The simple commands of a script's lines, as scoped_commands splits them, each without the
    subshells it runs in: for a reader that follows no `cd`. One that does reads placed, which
    gives each command the directory it runs in."""
    return [command for command, _ in scoped_commands(script)]


def words_of(command: str) -> list[str]:
    if command not in _words:
        try:
            _words[command] = tuple(shlex.split(command))
        except ValueError:
            _words[command] = tuple(command.split())
    return list(_words[command])


# The checkout's root as a step's own script names it: a step that runs a repository script from
# another working directory names it `"$GITHUB_WORKSPACE/.github/scripts/<name>.sh"`.
WORKSPACE_PREFIXES = ("$GITHUB_WORKSPACE/", "${GITHUB_WORKSPACE}/")


def repository_script(cwd: str, words: list[str]) -> str | None:
    """The repository's shell script a command runs by its path - from the step's directory, or
    from the checkout's root through $GITHUB_WORKSPACE - alone or after `bash` or `sh`, or None."""
    if words[:1] in (["bash"], ["sh"]):
        words = words[1:]
    if not words:
        return None
    word = words[0]
    path = next((norm(word[len(prefix):]) for prefix in WORKSPACE_PREFIXES if word.startswith(prefix)), None)
    if path is None:
        if word.startswith("$") or "/" not in word:
            return None
        path = join(cwd, word)
    return path if path.endswith((".sh", ".bash")) and (ROOT / path).is_file() else None


# coreutils timeout's options whose value is the next word (`-s TERM`, `-k 60`). Each other option
# of it is one word: --foreground, --preserve-status, -v, and the `--signal=TERM` and
# `--kill-after=60` forms.
TIMEOUT_VALUE_OPTIONS = {"-s", "--signal", "-k", "--kill-after"}
# The pool a job queues its harnesses in: `harness-pool.sh start [--minutes <n>] <name> <command>
# [<argument>...]` runs the command in the step's directory and environment, and the job's wait
# step is its verdict.
HARNESS_POOL = "harness-pool.sh"
# The wrapper every Bun test step of ci.yaml's run runs its `bun test` or `bun run` under to keep
# its JUnit report, by its file name, since a step writes its path from its own directory:
# `bun_test_run.py <name> bun test|run ...` runs that command unchanged. bun_test_record.py names
# the wrapper.
BUN_TEST_RUN = Path(BUN_TEST_WRAPPER).name


def unwrapped(words: list[str], env: set[str]) -> list[str]:
    """The command a command's words run, after the words that only start it: the variables set
    before it (`NAME=value`, each name added to env), `env`, `exec`, coreutils `timeout` with its
    options and its duration, `harness-pool.sh start` with its --minutes and the name it gives
    the command, and `bun_test_run.py <name>` before `bun test` or `bun run`, in any order.
    dispatch-unit-repeat.yaml's lane step runs `exec timeout
    --foreground --signal=TERM --kill-after=60 <seconds> bun run test:repeat …`, so a reader that
    reads only words that start with `bun` reads that step as no test command; envoy-go-checks
    runs `harness-pool.sh start scripts/approve/ bun test scripts/approve/`, and every Bun test
    step of ci.yaml's run runs `bun_test_run.py <name> bun test|run …`."""
    while words:
        assignment = INLINE.match(words[0])
        if assignment:
            env.add(assignment.group(1))
            words = words[1:]
        elif words[0] in ("env", "exec"):
            words = words[1:]
        elif words[0] == "timeout":
            index = 1
            while index < len(words) and words[index].startswith("-"):
                index += 2 if words[index] in TIMEOUT_VALUE_OPTIONS else 1
            words = words[index + 1:]
        elif Path(words[0]).name == HARNESS_POOL and words[1:2] == ["start"]:
            index = 2
            while index < len(words) and words[index].startswith("--minutes"):
                index += 1 if "=" in words[index] else 2
            words = words[index + 1:]
        elif Path(words[0]).name == BUN_TEST_RUN and len(words) >= 3 and words[2] == "bun":
            words = words[2:]
        else:
            break
    return words


# A step that reads a variable of its env: blocks into an array and hands the array on as a
# command's words, `read -ra lane <<< "$LANE"` and then `bun run "${lane[@]}"`: the steps of
# ci-job-dispatch-ui.yaml run each command of packages/dispatch's `test` script so, from the
# workflow's env:.
ARRAY_WORD = re.compile(r"^\$\{([A-Za-z_][A-Za-z0-9_]*)\[@\]\}$")
HERE_VARIABLE = re.compile(r"^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$")


def read_array(words: list[str], values: dict) -> tuple[str, list[str] | None] | None:
    """The array a `read -a NAME <<< "$VAR"` command fills (`-ra NAME` too), with the words it
    holds: VAR's value in the step's env: blocks, split at blanks as read splits it; None for the
    words where no env: block gives VAR a value, or where the here-string is anything but that one
    variable. None for any other command."""
    if words[:1] != ["read"]:
        return None
    name, index = None, 1
    while index < len(words) and words[index].startswith("-"):
        option = words[index]
        index += 1
        if option.endswith("a") and index < len(words):
            name = words[index]
            index += 1
    rest = words[index:]
    if rest[:1] == ["<<<"] and len(rest) == 2:
        here = rest[1]
    elif len(rest) == 1 and rest[0].startswith("<<<"):
        here = rest[0][3:]
    else:
        return None
    if name is None:
        return None
    variable = HERE_VARIABLE.match(here)
    value = values.get(variable.group(1) or variable.group(2)) if variable else None
    return name, (str(value).split() if value is not None else None)


def step_words(step: RunStep) -> list[list[str]]:
    """The words of each command of a step's script, each `"${NAME[@]}"` word replaced by the
    words a `read -a NAME <<< "$VAR"` before it read from the step's env: blocks (read_array). An
    array read from a variable no env: block sets, or never read, stays the one word it is, so the
    command that hands it on runs no package script and no file this search can name. A standalone
    `NAME=value` command sets a literal scalar (when value contains no `$`) that expands a bare
    `"$NAME"` or `"${NAME}"` word in later commands of the same step (ci-job-envoy-client.yaml sets
    `main=test:main` and `long=test:long` and runs `bun_test_run.py test bun run "$main"`)."""
    arrays: dict[str, list[str]] = {}
    scalars: dict[str, str] = {}
    found = []
    for command in commands(step.script):
        words = words_of(command)
        if len(words) == 1:
            assigned = INLINE.match(words[0])
            if assigned:
                value = words[0][assigned.end():]
                if "$" not in value:
                    scalars[assigned.group(1)] = value
        read = read_array(words, step.values)
        if read is not None:
            name, held = read
            if held is None:
                arrays.pop(name, None)
            else:
                arrays[name] = held
        expanded = []
        for word in words:
            array = ARRAY_WORD.match(word)
            if array and array.group(1) in arrays:
                expanded += arrays[array.group(1)]
                continue
            scalar = HERE_VARIABLE.match(word)
            if scalar and (scalar.group(1) or scalar.group(2)) in scalars:
                expanded.append(scalars[scalar.group(1) or scalar.group(2)])
                continue
            expanded.append(word)
        found.append(expanded)
    return found


def placed(cwd: str, script: str, words: list[list[str]] | None = None) -> Iterator[tuple[str, list[str]]]:
    """Each command of a script that is no `cd <directory>`, as its words, with the directory it
    runs in: `cwd`, as each `cd` before the command in the same shell moved it. A subshell starts
    in the directory of the shell that opens it, and its `cd` moves it and the subshells inside
    it alone: after its `)` the directory is the one before its `(`. A group `{ … }` is no
    subshell (scoped_commands), so its `cd` stays in force after it. `words` is each command's
    words where the caller read them itself (step_words), one list for each command of the
    script in its order, and words_of gives them otherwise."""
    scoped = scoped_commands(script)
    if words is None:
        words = [words_of(command) for command, _ in scoped]
    # The directory of each shell: the script's own, and each subshell a command ran in.
    directory: dict[tuple[int, ...], str] = {(): cwd}
    for (_, subshells), each in zip(scoped, words, strict=True):
        for depth in range(1, len(subshells) + 1):
            directory.setdefault(subshells[:depth], directory[subshells[:depth - 1]])
        if each[:1] == ["cd"] and len(each) == 2:
            directory[subshells] = join(directory[subshells], each[1])
        else:
            yield directory[subshells], each


class BunReader:
    def __init__(self, files: list[str]):
        self.files = files
        self.file_set = set(files)
        self.tests = bun_test_files(files)
        self.packages: dict[str, dict] = {}
        # Each tool a package script runs (`bun <file>`), reached through `bun run` from a
        # workflow step, with the directory whose package.json holds that script.
        self.tools: dict[str, str] = {}

    def scripts(self, directory: str) -> dict[str, str]:
        path = join(directory, "package.json")
        if path not in self.packages:
            try:
                self.packages[path] = (json.loads(read_text(path)).get("scripts") or {}) if (ROOT / path).is_file() else {}
            except ValueError as error:
                raise Unreadable(f"{path} is not JSON: {error}") from error
        return self.packages[path]

    def runs(self, step: RunStep) -> list[BunRun]:
        found = []
        for cwd, words in placed(step.workdir, step.script, step_words(step)):
            found += self.command(step, cwd, words, frozenset(), set())
        return found

    def command(self, step: RunStep, cwd: str, words: list[str], inline: frozenset, seen: set) -> list[BunRun]:
        env = set(inline)
        words = unwrapped(words, env)
        environment = frozenset(step.env | step.exported | env)
        if words[:2] == ["bun", "test"]:
            files, preloads = self.bun_test(cwd, words[2:])
            return [BunRun(step, files, environment, preloads)]
        playwright = self.playwright_at(words)
        if playwright is not None:
            return [BunRun(step, self.playwright(cwd, words[playwright:]), environment)]
        tool = self.tool_at(cwd, words)
        if tool is not None and ("tool", tool) not in seen:
            # A tool a package script runs: what it runs is the package scripts its runs lines
            # name, each run as `bun run <script> <arguments>` from the same directory.
            if any(entry[0] not in ("script", "tool") for entry in seen):
                self.tools.setdefault(tool, cwd)
            found = []
            for script, arguments, _ in runs_lines(tool):
                found += self.command(step, cwd, ["bun", "run", script, *arguments], frozenset(env),
                                      seen | {("tool", tool)})
            return found
        if words[:2] == ["bun", "run"] and len(words) > 2:
            name, extra = words[2], words[3:]
            if extra[:1] == ["--"]:
                extra = extra[1:]
            script = self.scripts(cwd).get(name)
            if script is None or (cwd, name) in seen:
                return []
            found = []
            parts = commands(script)
            for index, part in enumerate(parts):
                inner = words_of(part)
                if index == len(parts) - 1:
                    inner += extra
                found += self.command(step, cwd, inner, frozenset(env), seen | {(cwd, name)})
            return found
        path = repository_script(cwd, words)
        if path is not None and ("script", path) not in seen:
            # A repository script the step runs by its path: its own Bun and Playwright commands
            # run in the step, in the step's directory until the script moves, under the
            # variables the script exports beside the step's own.
            text = read_text(path)
            inner_env = frozenset(env | exported(text))
            found = []
            for inner_cwd, inner in placed(cwd, text):
                found += self.command(step, inner_cwd, inner, inner_env, seen | {("script", path)})
            return found
        return []

    @staticmethod
    def playwright_at(words: list[str]) -> int | None:
        for start in range(min(len(words), 3)):
            if words[start:start + 2] == ["playwright", "test"]:
                return start + 2
        return None

    def tool_at(self, cwd: str, words: list[str]) -> str | None:
        """The source file a `bun <file>` command runs as a program, or None."""
        if words[:1] != ["bun"] or len(words) < 2 or not TOOL_SOURCE.search(words[1]):
            return None
        path = join(cwd, words[1])
        return path if path in self.file_set else None

    def bun_test(self, cwd: str, arguments: list[str]) -> tuple[set[str], frozenset[str]]:
        filters, ignored, preloads, index = [], [], set(), 0
        while index < len(arguments):
            word = arguments[index]
            index += 1
            if word.startswith("-"):
                flag, _, value = word.partition("=")
                if flag in BUN_VALUE_FLAGS and not value:
                    value = arguments[index] if index < len(arguments) else ""
                    index += 1
                if flag == "--path-ignore-patterns":
                    ignored.append(value)
                elif flag == "--preload":
                    preloads.add(join(cwd, value))
                continue
            filters.append(word)
        under = [f for f in self.tests if cwd in (".", "") or f.startswith(f"{cwd}/")]
        chosen = set()
        if not filters:
            chosen = set(under)
        for word in filters:
            if word.startswith(("./", "/", "../")):
                target = join(cwd, word)
                if target in self.file_set:
                    chosen.add(target)
                else:
                    chosen |= {f for f in under if f.startswith(f"{target}/")}
            else:
                chosen |= {f for f in under if word in os.path.relpath(f, cwd if cwd else ".")}
        return {f for f in chosen
                if not any(fnmatch.fnmatch(os.path.relpath(f, cwd or "."), pattern.removeprefix("./")) for pattern in ignored)}, frozenset(preloads)

    def playwright(self, cwd: str, arguments: list[str]) -> set[str]:
        config, filters, index = None, [], 0
        while index < len(arguments):
            word = arguments[index]
            index += 1
            if word.startswith("-"):
                flag, _, value = word.partition("=")
                if flag in PLAYWRIGHT_VALUE_FLAGS and not value:
                    value = arguments[index] if index < len(arguments) else ""
                    index += 1
                if flag in ("--config", "-c"):
                    config = value
                continue
            filters.append(word)
        directory = join(cwd, str(Path(config).parent)) if config else cwd
        specs = [f for f in self.files if SPEC.search(f) and f.startswith(f"{directory}/")]
        if filters:
            specs = [f for f in specs if any(re.search(re.escape(word), f) for word in filters)]
        return set(specs)


def bun_unrun_findings(reader: BunReader, bun: list[BunRun]) -> list[Finding]:
    """Rule 6 for Bun and Playwright: each test file (bun_test_files, that imports bun:test or
    @playwright/test) that no required step's `bun test` or `playwright test` runs. A Bun package
    and a Playwright project are packages, and a test of a package no required step runs is one no
    merge waits for."""
    run = {path for each in bun for path in each.files}
    return [Finding("unrun", path, 0, Path(path).name,
                    "no required step's bun test or playwright test runs it")
            for path in reader.tests if path not in run and TS_TEST_IMPORT.search(read_text(path))]


# -------------------------------------------------------------------------------- the registry
@dataclass
class Row:
    variable: str
    klass: str
    jobs: list[str]
    script: str  # set_by_script: the script a named job runs that sets the variable, or ""
    line: int


def registry() -> dict[str, Row]:
    if not (ROOT / REGISTRY).is_file():
        raise Unreadable(f"{REGISTRY} is missing: it is the registry of each gate's variable")
    document = load_yaml(REGISTRY)
    variables = document.get("variables")
    if not isinstance(variables, dict):
        raise Unreadable(f"{REGISTRY} has no `variables:` mapping")
    rows = {}
    for variable, row in variables.items():
        line = getattr(row, "line", 0)
        if not isinstance(row, dict):
            raise Unreadable(f"{REGISTRY}:{line}: {variable}'s row is not a mapping")
        klass = row.get("class")
        if klass not in CLASSES:
            raise Unreadable(f"{REGISTRY}:{line}: {variable}'s class is {klass!r}, not one of {', '.join(CLASSES)}")
        jobs = row.get("jobs") or []
        script = str(row.get("set_by_script") or "")
        if klass in JOB_CLASSES and (not isinstance(jobs, list) or not jobs):
            raise Unreadable(f"{REGISTRY}:{line}: {variable} is of class {klass} and names no job")
        if klass not in JOB_CLASSES and (jobs or script):
            raise Unreadable(f"{REGISTRY}:{line}: {variable} is of class {klass}, which names no job and no script")
        if not str(row.get("why") or "").strip():
            raise Unreadable(f"{REGISTRY}:{line}: {variable}'s row says no `why`")
        unknown = set(row) - {"class", "jobs", "set_by_script", "why"}
        if unknown:
            raise Unreadable(f"{REGISTRY}:{line}: {variable}'s row holds {', '.join(sorted(unknown))}")
        rows[str(variable)] = Row(str(variable), klass, [str(job) for job in jobs], script, line)
    return rows


# What sets a variable in a set_by_script script: an assignment (`NAME=…`, `export NAME=…`), or
# its hand-on to a container, `docker run -e NAME=…` or `-e "NAME=…"`, which sets it for the
# command the container runs. `-e NAME` with no value forwards the caller's own and sets nothing.
SCRIPT_ASSIGNS = r"(?:^|[\s\"'])(?:export\s+)?{name}="


# A variable a script assigns the checkout's root to: `root=$GITHUB_WORKSPACE`, or `root=$(cd
# "$(dirname "$0")/../.." && pwd)` (`${BASH_SOURCE[0]}` for `$0` too) with one `..` for each
# directory the script is below the root.
ROOT_FROM_WORKSPACE = re.compile(r"""^\s*(?:export\s+)?([A-Za-z_]\w*)="?\$(?:GITHUB_WORKSPACE|\{GITHUB_WORKSPACE\})"?\s*$""",
                                 re.M)
ROOT_FROM_SCRIPT = re.compile(r"""^\s*(?:export\s+)?([A-Za-z_]\w*)=\$\(\s*cd\s+"\$\(dirname\s+"(?:\$0|\$\{BASH_SOURCE\[0\]\})"\)"""
                              r"""((?:/\.\.)*)/?"\s*&&\s*pwd\s*\)\s*$""", re.M)


def root_variables(text: str, program: str | None) -> frozenset[str]:
    """The variables a script's text assigns the checkout's root to (ROOT_FROM_WORKSPACE, and
    ROOT_FROM_SCRIPT where `program`, the repository script its `$0` names, is that many
    directories below the root), GITHUB_WORKSPACE among them."""
    names = {"GITHUB_WORKSPACE", *ROOT_FROM_WORKSPACE.findall(text)}
    if program is not None:
        depth = len(Path(program).parent.parts)
        names |= {name for name, ups in ROOT_FROM_SCRIPT.findall(text) if ups.count("..") == depth}
    return frozenset(names)


def sourced_script(words: list[str], roots: frozenset[str]) -> str | None:
    """The repository's shell script a `.` or `source` command reads by its path from the
    checkout's root, through a variable of `roots` (`. "$root/scripts/e2e/lib/live-rig.sh"`), or
    None: a path through any other variable, or one a variable holds alone, names no script here."""
    if len(words) < 2 or words[0] not in (".", "source"):
        return None
    name = re.match(r"\$(?:([A-Za-z_]\w*)|\{([A-Za-z_]\w*)\})/", words[1])
    if name is None or (name.group(1) or name.group(2)) not in roots:
        return None
    path = norm(words[1][name.end():])
    return path if path.endswith((".sh", ".bash")) and (ROOT / path).is_file() else None


def script_runners(flows: Workflows, script: str) -> set[str]:
    """The required jobs a step of which runs `script`, by its path from the step's directory or
    from the checkout's root through $GITHUB_WORKSPACE (repository_script), or inside a repository
    script the step runs that runs it in turn, from the directory the wrapper runs it in (placed):
    dispatch-browser.yaml's visual step runs .github/scripts/dispatch-browser-visual-suite.sh,
    which runs e2e/visual-run.sh from packages/dispatch. A script that such a script sources by
    its path from the checkout's root (sourced_script) runs in that script's shell, where it runs
    and sets what it sets: live-rig-smoke.sh sets `root=$(cd "$(dirname "$0")/../.." && pwd)` and
    runs `. "$root/scripts/e2e/lib/live-rig.sh"`."""
    def runs(text: str, cwd: str, seen: frozenset, program: str | None, roots: frozenset[str]) -> bool:
        roots = roots | root_variables(text, program)
        for directory, words in placed(cwd, text):
            while words and INLINE.match(words[0]):
                words = words[1:]
            path = repository_script(directory, words)
            # A script it runs is a process of its own, with its own `$0`; one it sources is not.
            inner = (path, frozenset())
            if path is None:
                path, inner = sourced_script(words, roots), (program, roots)
            if path is None or path in seen:
                continue
            if path == script or runs(read_text(path), directory, seen | {path}, *inner):
                return True
        return False

    return {step.part.job for step in required_steps(flows)
            if runs(step.script, step.workdir, frozenset(), None, frozenset())}


def variable_findings(rows: dict[str, Row], gates: list[Gate], flows: Workflows, tree: GoTree,
                      go: list[GoRun], bun: list[BunRun]) -> list[Finding]:
    found = []
    setters: dict[str, set[str]] = defaultdict(set)
    for step in required_steps(flows):
        for variable in step.env | step.exported | env_written(step.script) | inline_env(step.script):
            setters[variable].add(step.part.job)
    for run in [*bun, *go]:
        for variable in run.env:
            setters[variable].add(run.step.part.job)
    for row in rows.values():
        by_script = set()
        if row.script:
            if not (ROOT / row.script).is_file():
                found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                     f"its row's set_by_script names {row.script}, which is not in the repository"))
            elif not re.search(SCRIPT_ASSIGNS.format(name=re.escape(row.variable)), read_text(row.script), re.M):
                found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                     f"its row's set_by_script names {row.script}, which does not set it"))
            else:
                by_script = script_runners(flows, row.script)
                if not by_script & set(row.jobs):
                    found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                         f"no step of a job its row names runs {row.script}, which sets it"))
        for job in row.jobs:
            if job not in flows.required_jobs:
                found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                     f"its row names {job}, which is no job ci-ok needs"))
            elif job not in setters[row.variable] and row.variable not in RUNNER_ENV and job not in by_script:
                found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                     f"its row names {job}, which does not set it"))
    read = set()
    for gate in gates:
        for variable in sorted(gate.variables):
            read.add(variable)
            row = rows.get(variable)
            if row is None:
                found.append(Finding("variable", gate.path, gate.line, variable,
                                     f"{what(gate)} gates on it and no row of {REGISTRY} names it"))
                continue
            if variable in gate.excluded_where_set and not gate.tool:
                found.append(Finding("variable", gate.path, gate.line, variable,
                                     f"the gate keeps {what(gate)} from running wherever {variable} is set, and GitHub "
                                     f"sets {variable} in every job, so no job ci-ok needs runs it, whatever its row's "
                                     "class"))
                continue
            reason = class_fails(row, gate, variable, tree, go, bun)
            if reason:
                found.append(Finding("variable", gate.path, gate.line, variable, reason))
    for row in rows.values():
        if row.variable not in read:
            found.append(Finding("variable", REGISTRY, row.line, row.variable,
                                 "its row names a variable no gate of the tree reads"))
    return found


def inline_env(script: str) -> set[str]:
    """The variables a script's commands set before themselves, `NAME=value command`."""
    names = set()
    for command in commands(script):
        for word in words_of(command):
            match = INLINE.match(word)
            if not match:
                break
            names.add(match.group(1))
    return names


def what(gate: Gate) -> str:
    if gate.language == "go":
        if gate.test is None and gate.holder == "TestMain":
            return "the TestMain of its package"
        return gate.test or "a helper of its package's tests"
    return "the file's tests"


def gate_runners(gate: Gate, tree: GoTree, go: list[GoRun], bun: list[BunRun]) -> list[tuple[RunStep, frozenset[str]]]:
    """Each required run of a gate's test: its step, and the variables in its environment."""
    if gate.language == "go":
        return [(r.step, r.env) for r in go_runners(tree, go, gate.file, gate.test)]
    return [(r.step, r.env) for r in bun if gate.path in r.files]


def class_fails(row: Row, gate: Gate, variable: str, tree: GoTree, go: list[GoRun], bun: list[BunRun]) -> str:
    """Why the row's class does not hold for this gate, or "". A gate in a tool (a Benchmark, a
    file that carries the tool line) holds under any row: a tool reads what its runner hands it,
    and the row says what the variable is to the tests that read it too (DISPATCH_TOKEN_CORPUS is
    a CI job's input of one test and a person's input of two benchmarks). So does a gate that fails
    on GitHub Actions without what it needs (ts_gates): one that fails there, one whose condition
    cannot hold there (never_skips_on_actions), and a `skipIf` whose condition holds there only
    through terms that read no variable and whose test fails where the variable is missing: there
    the test runs whatever the variable holds, and fails without it."""
    if gate.tool or gate.fails_on_actions:
        return ""
    if row.klass == "opt-out":
        runners = gate_runners(gate, tree, go, bun)
        if not runners:
            return f"its row's class is opt-out, and no required job runs {what(gate)}"
        setting = sorted({step.part.job for step, env in runners if variable in env})
        if setting:
            return (f"its row's class is opt-out, and {', '.join(setting)} runs {what(gate)} with it set, "
                    "which opts that run out")
        return ""
    if row.klass in JOB_CLASSES:
        if row.script:
            # The variable is set inside the script, which the row's job runs; the check of the
            # script is the row's own (variable_findings).
            return ""
        runners = gate_runners(gate, tree, go, bun)
        if any(step.part.job in row.jobs and variable in env for step, env in runners):
            return ""
        ran = sorted({step.part.job for step, _ in runners})
        return (f"its row's class is {row.klass}, and no job it names ({', '.join(row.jobs)}) runs "
                f"{what(gate)} with it set" + (f"; {', '.join(ran)} runs it" if ran else "; no required job runs it"))
    if row.klass == "prerequisite":
        if gate.prerequisite:
            return ""
        return ("its row's class is prerequisite, and this gate neither calls testprereq.Require, "
                "requireOrSkip or skipWithout nor reads GITHUB_ACTIONS and fails there")
    return "its row's class is tool, and this gate is in no Benchmark and in no file that carries the tool line"


# ------------------------------------------------------------------------------ rule 4: scripts
SCRIPT_EXTENSIONS = (".sh", ".bash", ".py")
PY_IMPORT = re.compile(r"^\s*(?:from\s+([A-Za-z_][\w]*)\s+import|import\s+([A-Za-z_][\w]*(?:\s*,\s*[A-Za-z_][\w]*)*))", re.M)
PATH_CHARS = frozenset("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_./-")
# The computed filters' declarations: each file of GATES_DIR binds one GATE or EXCLUDED, and no
# file runs on its own. A Python module that calls load_gate_files at its top level (ci_job_reads.py
# calls ci_filter_sources.py's) runs every one of them; the line that defines the function calls
# nothing.
GATES_DIR = ".github/ci-gates"
LOADS_GATE_FILES = re.compile(r"^(?!def\s)\S.*\bload_gate_files\(", re.M)


def is_script(path: str) -> bool:
    if any(part in ("testdata", "node_modules") for part in path.split("/")):
        return False
    if path.endswith(SCRIPT_EXTENSIONS):
        return True
    if path in _texts:
        return _texts[path].startswith("#!")
    try:
        with open(ROOT / path, "rb") as handle:
            return handle.read(2) == b"#!"
    except OSError:
        return False


def comment_free(path: str, text: str) -> str:
    if path.endswith((".go", ".ts", ".tsx", ".js", ".mjs", ".cjs")):
        return "\n".join(line for line in text.splitlines() if not line.lstrip().startswith(("//", "*", "/*")))
    return "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#") or line.startswith("#!"))


# A path pattern a shell text names, `"$script_dir"/rows/test-rows-*.sh`: a word of path characters
# holding a `*`, `?` or `[` and ending in a script's extension.
GLOB_PATH = re.compile(r"(?<![A-Za-z0-9_./*?\[\]-])[A-Za-z0-9_./*?\[\]-]*[*?\[][A-Za-z0-9_./*?\[\]-]*"
                       r"\.(?:sh|bash|py)(?![A-Za-z0-9_-])")
# A command that sources or runs a script by a path, `. "$script_dir/rows/test-rows-$name.sh"`: `.`,
# `source`, `bash` or `sh` at the start of a command, then the path, quoted or not.
SOURCED_PATH = re.compile(r"(?:^|[;&|({]|\bthen|\bdo|\belse)\s*(?:\.|source|bash|sh)\s+\"?([^\s\"'`;|&<>()]+)", re.M)
SHELL_VARIABLE = re.compile(r"\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[^}]*\})")


class Mentions:
    """The scripts a text names: by a path whose end is the script's path from the repository
    root (`../../.github/scripts/x.sh`, `"$script_dir/lib/x.sh"` for lib/x.sh), or by its bare
    name; by a path pattern a shell text runs its scripts from (globbed); and the Python modules a
    text imports."""

    def __init__(self, by_name: dict[str, list[str]]):
        self.by_name = by_name
        self.scripts = sorted(path for paths in by_name.values() for path in paths)
        self.gate_files = sorted(path for path in self.scripts
                                 if path.startswith(f"{GATES_DIR}/") and path.endswith(".py"))
        # Most names end in .sh, .bash or .py: one pattern finds every such word and the name set
        # keeps the scripts; the few other names (a shebang file with no extension, or a .ts one)
        # are spelled out.
        others = sorted((n for n in by_name if not n.endswith(SCRIPT_EXTENSIONS)), key=len, reverse=True)
        alternatives = [r"[A-Za-z0-9_-][A-Za-z0-9_.-]*\.(?:sh|bash|py)"] + [re.escape(n) for n in others]
        self.pattern = re.compile(r"(?<![A-Za-z0-9_.-])(" + "|".join(alternatives) + r")(?![A-Za-z0-9_-])")

    @staticmethod
    def segments(spelled: str) -> list[str]:
        """A path's segments from the first one it names: the segments that hold a variable before
        it (`$dir/x.sh`, `${dir}/x.sh`) say nothing of the directories the variable holds, and a
        leading `./` or `../` nothing of which directory it is in."""
        parts = [part for part in re.sub(r"^(?:\.\.?/)+", "", spelled.lstrip("/")).split("/") if part]
        while parts and "$" in parts[0]:
            parts = parts[1:]
        return parts

    def globbed(self, text: str) -> set[str]:
        """The scripts a shell text runs through a path pattern: each script of the tree whose
        path ends, segment by segment, in both a pattern the text names (GLOB_PATH) and the path of
        a command of the same text that sources or runs a script (SOURCED_PATH), each variable of
        that path read as `*`, the two in one directory. operator-token-minters.test.sh lists
        `"$script_dir"/operator-token-minters/test-rows-*.sh` and sources
        `"$script_dir/operator-token-minters/test-rows-$name.sh"` for each. A pattern no command
        of the text sources or runs a script from - an `ls`, a `find` - names no run here, and
        neither does a path that is a variable alone (`. "$file"`)."""
        sourced = []
        for match in SOURCED_PATH.finditer(text):
            parts = self.segments(match.group(1))
            if parts and "$" not in "/".join(parts[:-1]):
                sourced.append(parts[:-1] + [SHELL_VARIABLE.sub("*", parts[-1])])
        found = set()
        if not sourced:
            return found
        for match in GLOB_PATH.finditer(text):
            spelled = match.group()
            start = match.start()
            # A pattern that starts at a variable's name (`$dir/x-*.sh`) says nothing of its directory.
            if start > 0 and text[start - 1] in "${" and not spelled.startswith("/"):
                spelled = spelled.split("/", 1)[1] if "/" in spelled else ""
            pattern = self.segments(spelled)
            runs = [run for run in sourced if pattern and run[:-1] == pattern[:-1]]
            for candidate in self.scripts if runs else ():
                parts = candidate.split("/")
                if len(parts) < len(pattern):
                    continue
                tail = parts[len(parts) - len(pattern):]
                if all(fnmatch.fnmatchcase(part, glob) for part, glob in zip(tail, pattern)) and \
                        any(fnmatch.fnmatchcase(tail[-1], run[-1]) for run in runs):
                    found.add(candidate)
        return found

    def of(self, path: str, text: str) -> set[str]:
        found = set()
        for match in PY_IMPORT.finditer(text):
            for module in re.split(r"\s*,\s*", match.group(1) or match.group(2)):
                found.update(self.by_name.get(f"{module}.py", []))
        if path.endswith(".py"):
            if LOADS_GATE_FILES.search(text):
                found.update(self.gate_files)
            return found  # a Python script reaches another script only through an import here
        for match in self.pattern.finditer(text):
            name = match.group(1)
            if name not in self.by_name:
                continue
            start = match.start()
            while start > 0 and text[start - 1] in PATH_CHARS:
                start -= 1
            spelled = text[start:match.end()]
            # A path that starts at a variable (`$dir/x.sh`, `${dir}/x.sh`, `$(dirname "$0")/x.sh`)
            # says nothing of the directories the variable holds.
            if start > 0 and text[start - 1] in "${}()" and not spelled.startswith("/"):
                spelled = spelled.split("/", 1)[1] if "/" in spelled else name
            tail = re.sub(r"^(?:\.\.?/)+", "", spelled.lstrip("/"))
            for candidate in self.by_name[name]:
                if tail == name or candidate == tail or candidate.endswith(f"/{tail}"):
                    found.add(candidate)
        if not path.endswith((".go", ".ts", ".tsx", ".js", ".mjs", ".cjs")):
            found |= self.globbed(text)
        return found


def script_findings(files: list[str], flows: Workflows, tree: GoTree, go: list[GoRun],
                    bun_reader: BunReader, bun: list[BunRun]) -> list[Finding]:
    candidates = [f for f in files if is_script(f)]
    by_name: dict[str, list[str]] = defaultdict(list)
    for path in candidates:
        by_name[Path(path).name].append(path)
    mentions = Mentions(by_name)
    texts: list[tuple[str, str]] = []
    file_set = set(files)
    modules: set[str] = set()
    for step in required_steps(flows):
        texts.append((step.part.workflow, step.script))
        for words in step_words(step):
            texts += [(f"{step.workdir}/package.json", text)
                      for text in package_script_texts(bun_reader, step.workdir, words, set())]
        modules |= unittest_modules(step, file_set)
    # The Go files a required go test runs: each file it builds, a test file only where it runs one
    # of the file's tests or the file holds none (a file of helpers). A test file whose tests it
    # leaves out by its -run or -skip runs nothing, and a script it names (a skip message's
    # `scripts/e2e/x.sh starts a nats-server and sets it`) is not run by it.
    reached_files = set()
    for go_run in go:
        for directory in go_run.directories:
            reached_files.update(f.path for f in go_run.files(tree, directory) if go_run.runs_file(f))
    # A Bun test's own modules (its relative imports, and theirs) run in its process too: a helper
    # module that spawns a script is that test spawning it.
    resolver = TsTree(files)
    pending_modules = [path for run in bun for path in run.files]
    while pending_modules:
        path = pending_modules.pop()
        if path in reached_files:
            continue
        reached_files.add(path)
        for source in TS_RELATIVE_IMPORT.findall(read_text(path)):
            resolved = resolver.resolve(str(Path(path).parent), source)
            if resolved and TS_SOURCE.search(resolved):
                pending_modules.append(resolved)
    # Each file is read, its comments dropped, only when the walk takes it off the queue.
    pending: list[tuple[str, str | None]] = [*texts, *((path, None) for path in sorted(reached_files | modules))]
    reached: set[str] = set(modules)
    while pending:
        path, text = pending.pop()
        if text is None:
            text = comment_free(path, read_text(path))
        for found in mentions.of(path, text):
            if found not in reached:
                reached.add(found)
                pending.append((found, None))
    found = []
    for path in candidates:
        if path in reached:
            continue
        lines = head(path)
        harness = steps.HARNESS_NAME.search(path)
        if not harness and not any(TEST_WORDS.search(line) for line in lines):
            continue
        if any(TOOL_LINE.match(line) or NOT_A_TEST_LINE.match(line) for line in lines):
            continue
        found.append(Finding("script", path, 1, Path(path).name,
                             ("it is a harness (*.test.sh)" if harness else "it uses the words proof, smoke, check or test")
                             + ", no required step runs it, and it carries neither `legion: tool - ` nor "
                             "`legion: not a test - ` in its first 15 lines"))
    return found + marker_findings(candidates)


# `python3 -m unittest`'s options that take the next word as their value.
UNITTEST_VALUE_OPTIONS = frozenset({"-k", "--durations"})


def unittest_modules(step: RunStep, file_set: set[str]) -> set[str]:
    """The files each `python3 -m unittest [options] <module>…` command of a step runs, each from
    the directory its command runs in (placed): the step's, as each `cd` before the command in the
    same shell moved it, so a `cd` inside a subshell moves no command after that subshell. A
    module's dotted name is its path, `pg_test` pg_test.py and `lib.row_test` lib/row_test.py (the
    longest of its prefixes that is a file, so `row_test.RowTest.test_one` is row_test.py), and a
    word that ends in .py is that file. `unittest discover` names no module, and is not read."""
    found = set()
    for cwd, words in placed(step.workdir, step.script, step_words(step)):
        words = unwrapped(words, set())
        if not words or Path(words[0]).name not in ("python", "python3") or words[1:3] != ["-m", "unittest"]:
            continue
        index = 3
        while index < len(words):
            word = words[index]
            index += 1
            if word == "discover":
                break
            if word.startswith("-"):
                index += word in UNITTEST_VALUE_OPTIONS
                continue
            if word.endswith(".py"):
                candidates = [join(cwd, word)]
            else:
                parts = word.split(".")
                candidates = [join(cwd, "/".join(parts[:end]) + ".py") for end in range(len(parts), 0, -1)]
            path = next((path for path in candidates if path in file_set), None)
            if path is not None:
                found.add(path)
    return found


# A header's first line of prose that says the script is a test or a proof (`A proof that…`,
# `Tests for…`, `The smoke test of…`), where the word is what the script is, not what a thing it
# starts or reads is (`A smoke stack.`, `Starts the stack the smoke checks run on.`).
CALLS_ITSELF = re.compile(r"^(?:(?:a|an|the|this(?:\s+script)?(?:\s+is)?(?:\s+an?)?)\s+)?(?:[\w-]+\s+){0,2}?"
                          r"(?:tests?|proofs?)\b|^(?:proves|smoke-tests)\b", re.IGNORECASE)
# The same for a check (`Checks the packed tarball…`, `A check that…`). A word that names another
# script (`Runs check-private-names.sh over…`) is no check.
CALLS_ITSELF_A_CHECK = re.compile(r"^(?:(?:a|an|the|this(?:\s+script)?(?:\s+is)?(?:\s+an?)?)\s+)?"
                                  r"(?:[\w-]+\s+){0,2}?checks?(?![\w.-])", re.IGNORECASE)
COMMENT_MARK = re.compile(r"^\s*(?:#!.*|#+|//+|/\*+|\*+/?|--|;)\s*")


def header_prose(lines: list[str]) -> str:
    """A header's first line of prose, its shebang and its legion: lines aside."""
    for line in lines:
        if line.startswith("#!") or TOOL_LINE.match(line) or NOT_A_TEST_LINE.match(line) or RUNS_LINE.match(line):
            continue
        prose = COMMENT_MARK.sub("", line, count=1).strip()
        if prose:
            return prose
    return ""


def calls_itself_a_test(lines: list[str]) -> bool:
    """Whether a header's first line of prose calls the script a test, a proof or a smoke test."""
    return bool(CALLS_ITSELF.match(header_prose(lines)))


def marker_findings(candidates: list[str]) -> list[Finding]:
    """Each `*.test.sh` harness, and each script whose header calls it a test, a proof or a smoke
    test, that carries `legion: not a test - `: that line marks only a script that acts on
    GitHub, a release or a deployment and judges no code, so on a test it hides the test from
    rule 4 whether a job runs it or not."""
    found = []
    for path in candidates:
        lines = head(path)
        marked = next((number for number, line in enumerate(lines, start=1) if NOT_A_TEST_LINE.match(line)), 0)
        if not marked:
            continue
        if steps.HARNESS_NAME.search(path):
            what = "it is a harness (*.test.sh)"
        elif calls_itself_a_test(lines):
            what = "its header calls it a test, a proof or a smoke test"
        else:
            continue
        found.append(Finding("script", path, marked, Path(path).name,
                             f"{what}, and it carries `legion: not a test - `, which marks only a script that acts "
                             "on GitHub, a release or a deployment and judges no code: give it the tool line, or "
                             "run it in a job ci-ok needs"))
    return found


def package_script_texts(reader: BunReader, cwd: str, words: list[str], seen: set) -> list[str]:
    """The text of the package script a `bun run <script>` command runs, and of each package
    script it runs in turn, a tool's runs lines' scripts among them."""
    words = unwrapped(words, set())
    tool = reader.tool_at(cwd, words)
    if tool is not None and ("tool", tool) not in seen:
        texts = []
        for script, arguments, _ in runs_lines(tool):
            texts += package_script_texts(reader, cwd, ["bun", "run", script, *arguments], seen | {("tool", tool)})
        return texts
    if words[:2] != ["bun", "run"] and words[:2] != ["npm", "run"] or len(words) < 3:
        return []
    script = reader.scripts(cwd).get(words[2])
    if script is None or (cwd, words[2]) in seen:
        return []
    texts = [script]
    for command in commands(script):
        texts += package_script_texts(reader, cwd, words_of(command), seen | {(cwd, words[2])})
    return texts


# ---------------------------------------------------- rules 5, 7 and 8: steps no merge waits for
# A `go test` is a test command unless it builds its binary alone (`-c`) or runs none of its tests
# (`-run '^$'`, as ci-caches.yaml's fill starts each test binary to link and cache it). So is a
# gotestsum command (by the last part of the word that names it, as go_test_steps.py reads one),
# which runs the go test its words after `--` give.
GO_RUNS_NONE = r"(?!.*\s-c\b)(?!.*\s-run[= ]?[\"']?\^\$[\"']?(?:\s|$))"
GO_TEST = rf"\bgo\s+(?:-C\s+\S+\s+)?test\b{GO_RUNS_NONE}"
TEST_COMMAND = re.compile(rf"{GO_TEST}|\bbun\s+test\b|\bplaywright\s+test\b|\.test\.sh\b|_test\.sh\b")
GO_TEST_COMMAND = re.compile(GO_TEST)
RELEASE_WORKFLOW = re.compile(rf"^{re.escape(WORKFLOWS)}/release[^/]*\.ya?ml$")
# The words that run a script as their argument, before its path.
INTERPRETERS = ("bash", "sh", "python", "python3")


def line_commands(line: str) -> list[list[str]]:
    """The words of each command of one line, after the words that only start it (unwrapped). A
    `${{ }}` left in the line (a timeout's duration among them) is one word, as BunReader reads it
    (commands)."""
    return [unwrapped(words_of(command.strip()), set())
            for command in re.split(r"&&|\|\||;|\|", GH_EXPRESSION.sub("GHEXPR", line))]


def runs_go_test(line: str) -> bool:
    """Whether a line runs a go test that runs tests: `go test`, or a gotestsum command."""
    return bool(GO_TEST_COMMAND.search(line)) or any(
        words and Path(words[0]).name in steps.GOTESTSUM_COMMANDS and re.match(GO_RUNS_NONE, " " + " ".join(words))
        for words in line_commands(line))


def script_run(cwd: str, words: list[str]) -> str | None:
    """The script of the repository a command runs by its path - from the step's directory, or
    from the checkout's root through $GITHUB_WORKSPACE - alone or after an interpreter, or None."""
    if words[:1] and Path(words[0]).name in INTERPRETERS:
        words = words[1:]
    if not words:
        return None
    word = words[0]
    path = next((norm(word[len(prefix):]) for prefix in WORKSPACE_PREFIXES if word.startswith(prefix)), None)
    if path is None:
        if word.startswith("$") or "/" not in word:
            return None
        path = join(cwd, word)
    return path if (ROOT / path).is_file() and is_script(path) else None


def reads_as_test(path: str) -> bool:
    """Whether a script a step runs is a test there: a `*.test.sh` harness, or a script whose
    header's first line of prose calls it a test, a proof, a smoke test or a check (`Checks the
    packed tarball…`); in either case one that carries no tool line, and no not-a-test line unless
    it is a harness or calls itself a test (marker_findings). A word of the header that names what
    the script does or runs (the `check-built` command of release-push.sh) makes no test of it:
    rule 4's wider reading of the four words asks only that a script be reached or say what it is."""
    lines = head(path)
    if any(TOOL_LINE.match(line) for line in lines):
        return False
    harness = bool(steps.HARNESS_NAME.search(path))
    tested = calls_itself_a_test(lines)
    if any(NOT_A_TEST_LINE.match(line) for line in lines) and not (harness or tested):
        return False
    return harness or tested or bool(CALLS_ITSELF_A_CHECK.match(header_prose(lines)))


def is_test_command(reader: BunReader, cwd: str, line: str) -> bool:
    if TEST_COMMAND.search(line) or runs_go_test(line):
        return True
    for words in line_commands(line):
        if any(TEST_COMMAND.search(text) for text in package_script_texts(reader, cwd, words, set())):
            return True
        path = script_run(cwd, words)
        if path is not None and reads_as_test(path):
            return True
    return False


def test_scripts(cwd: str, script: str) -> set[str]:
    """The scripts rule 4 reads as tests (reads_as_test) a step's script runs by their paths."""
    found = set()
    for command in commands(script):
        path = script_run(cwd, unwrapped(words_of(command), set()))
        if path is not None and reads_as_test(path):
            found.add(path)
    return found


@dataclass
class Outside:
    """A step no required job runs, with the workflow it starts in and how it is read."""
    top: str  # the workflow file a trigger starts, which holds the part or calls its workflow
    step: RunStep
    kind: str  # schedule (it runs only on schedule or workflow_dispatch), release, or outside


def outside_steps(files: list[str], flows: Workflows) -> list[Outside]:
    """Every step that runs in no job ci-ok needs: each step of ci.yaml's other jobs and of each
    other workflow (through each workflow of this repository its jobs call, but one a required
    job calls, whose steps are ci-ok's), and each step of a required job whose own `if:` admits
    only schedule and workflow_dispatch. A workflow that runs only when another calls it is read
    through its callers."""
    called_by_required = {part.workflow for part in flows.parts if part.required}
    found = []
    for step in flows.steps:
        if not step.part.required or step.scheduled:
            scheduled = step.scheduled or scheduled_only(step.part.body.get("if"))
            found.append(Outside(CI, step, "schedule" if scheduled else "outside"))
    for path in sorted(f for f in files if f.startswith(f"{WORKFLOWS}/") and f.endswith((".yaml", ".yml"))):
        if path == CI or path in called_by_required:
            continue
        document = load_yaml(path)
        triggers = set(events(document))
        if not triggers or triggers == {"workflow_call"}:
            continue
        scheduled_workflow = triggers <= SCHEDULED
        for name, body in (document.get("jobs") or {}).items():
            body = body or {}
            uses = str(body.get("uses") or "")
            if uses.removeprefix("./") in called_by_required:
                continue
            job_scheduled = scheduled_workflow or scheduled_only(body.get("if"))
            for part in parts_of(name, path, name, body, document, False, frozenset()):
                for step in run_steps(part):
                    if RELEASE_WORKFLOW.match(path):
                        kind = "release"
                    elif job_scheduled or step.scheduled or scheduled_only(part.body.get("if")):
                        kind = "schedule"
                    else:
                        kind = "outside"
                    found.append(Outside(path, step, kind))
    return found


def uncovered(step: RunStep, reader: BunReader, tree: GoTree, go: list[GoRun], bun: list[BunRun],
              scripts: set[str]) -> list[str]:
    """What a step no merge waits for runs that no required job runs in the same mode: each test
    file of its Bun and Playwright runs that no required run runs with the same preloads, each Go
    test it runs that no required go test runs under the same -race (builds and selects), and each
    script rule 4 reads as a test (a harness among them) it runs that no required step runs. A step
    whose test commands this search reads as no run at all is uncovered too: nothing it read is
    what a required job runs."""
    missing, read = [], 0
    for run in reader.runs(step):
        read += 1
        for path in sorted(run.files):
            if not any(path in other.files and other.preloads == run.preloads for other in bun):
                missing.append(path + (f" with --preload {' '.join(sorted(run.preloads))}" if run.preloads else ""))
    try:
        outside_go = step_go_runs(tree, step)
    except (steps.Refused, Unreadable) as refusal:
        return missing + [f"a go test this search cannot read ({refusal})"]
    for run in outside_go:
        read += 1
        for directory in run.directories:
            for go_file in run.files(tree, directory):
                for name, _ in go_file.tests:
                    if run.runs(name) and not any(other.race == run.race and other.builds(go_file) and other.runs(name)
                                                  for other in go):
                        missing.append(f"{name} of {directory}" + (" under -race" if run.race else ""))
    for path in test_scripts(step.workdir, step.script):
        read += 1
        if path not in scripts:
            missing.append(path)
    if not read:
        missing.append("test commands this search reads as no run a required job makes")
    return missing


# The go test step of ci-results.yaml runs the program checks of .dispatch/spec that name its job,
# each a `<import path> <test>` selector of a spec document (a file directly in the directory whose
# name ends .yaml; a document with `type: check`, `procedure: program` and a test mapping with a
# job and the runner go), as check-ci-filters.sh's rule 27 (m) reads them. Its
# `go -C "$dir" test -run "^($names)\$" .` names the shell variable the checks fill, in a job that
# runs `spec-check … checks --dir <dir> --job <job>`. The step reads as reached (rule 7) when each
# named test runs in a job ci-ok needs, in the same package and under the step's -tags and -race,
# applying R3 part 5 test by test; a selector this search cannot read as a package and a test is
# reported.
SPEC_NAMES_RUN = re.compile(r"-run\s+[\"']?\^\(\$\{?names\}?\)")
SPEC_CHECK_DIR = re.compile(r"--dir(?:=|\s+)(\S+)")
SPEC_CHECK_JOB = re.compile(r"--job(?:=|\s+)(\S+)")


def spec_report(entry: Outside) -> tuple[str, str, str, bool] | None:
    """If the step runs the program checks of a spec directory - a `go test` whose -run names the
    `$names` the checks fill, in a job that runs `spec-check … checks --dir <dir> --job <job>` -
    the spec directory, the job its checks name, and the step's go test -tags and -race; else
    None."""
    mode = None
    for line in script_lines(entry.step.script):
        if GO_TEST_COMMAND.search(line) and SPEC_NAMES_RUN.search(line):
            mode = spec_test_mode(line)
            break
    if mode is None:
        return None
    for sibling in run_steps(entry.step.part):
        for line in script_lines(sibling.script):
            if "spec-check" not in line or "checks" not in line:
                continue
            directory, job = SPEC_CHECK_DIR.search(line), SPEC_CHECK_JOB.search(line)
            if directory and job:
                return directory.group(1), job.group(1), mode[0], mode[1]
    return None


def spec_test_mode(line: str) -> tuple[str, bool]:
    """The -tags and whether -race one go test line runs under."""
    tags, race, words = "", False, words_of(line)
    for index, word in enumerate(words):
        if word in ("-race", "--race"):
            race = True
        elif word in ("-tags", "--tags") and index + 1 < len(words):
            tags = words[index + 1].strip("'\"")
        elif word.startswith(("-tags=", "--tags=")):
            tags = word.split("=", 1)[1].strip("'\"")
    return tags, race


def spec_go_checks(spec_dir: str, job: str) -> list[str]:
    """The selector each program check of the spec files names, `<import path> <test>`: a document
    of a `.yaml` file directly in spec_dir with `type: check`, `procedure: program` and a test
    mapping whose job is this one and whose runner is go, as the step's jq keeps (`select(.runner
    == "go")`). check-ci-filters.sh's rule 27 (m) refuses a spec file this cannot parse, so one is
    skipped here."""
    directory = ROOT / spec_dir
    found = []
    if not directory.is_dir():
        return found
    for path in sorted(directory.iterdir()):
        if path.is_symlink() or not path.is_file() or not path.name.endswith(".yaml"):
            continue
        try:
            documents = list(yaml.safe_load_all(path.read_text(encoding="utf-8", errors="replace")))
        except yaml.YAMLError:
            continue
        for document in documents:
            test = document.get("test") if isinstance(document, dict) else None
            if (isinstance(test, dict) and document.get("type") == "check"
                    and document.get("procedure") == "program"
                    and str(test.get("job")) == job and str(test.get("runner")) == "go"):
                found.append(str(test.get("selector") or ""))
    return found


def spec_findings(entry: Outside, spec_dir: str, job: str, tags: str, race: bool,
                  tree: GoTree, go: list[GoRun]) -> list[Finding]:
    """A finding for each named test of the spec directory's go checks that no required job runs in
    its package under the step's -tags and -race (rule 7, test by test), and for each selector this
    search cannot read as a package and a test of this tree."""
    step = entry.step
    found = []
    for selector in spec_go_checks(spec_dir, job):
        parts = selector.split()
        if len(parts) != 2:
            found.append(Finding(entry.kind, step.part.workflow, step.line, step.name,
                                 f"it runs the go checks of {spec_dir}, one of whose selectors, `{selector}`, "
                                 "this search cannot read as a package and a test"))
            continue
        import_path, test = parts
        directory = tree.directory_of(import_path)
        if directory is None:
            found.append(Finding(entry.kind, step.part.workflow, step.line, step.name,
                                 f"it runs the go check {test} of {import_path}, which names no package of this "
                                 "tree's modules, so this search cannot read it"))
            continue
        files = [f for f in tree.by_directory.get(directory, [])
                 if f.is_test and any(name == test for name, _ in f.tests)]
        if not any(other.race == race and other.builds(go_file) and other.runs(test)
                   for go_file in files for other in go):
            found.append(Finding(entry.kind, step.part.workflow, step.line, step.name,
                                 f"it runs the go check {test} of {import_path}" + (" under -race" if race else "")
                                 + f", which no required job runs in {import_path} with the same build tags and -race"))
    return found


def outside_findings(outside: list[Outside], flows: Workflows, reader: BunReader, tree: GoTree,
                     go: list[GoRun], bun: list[BunRun], listed: set[tuple[str, str, str]]) -> list[Finding]:
    """Rules 5, 7 and 8: each step no merge waits for that runs a test command (`go test`, `bun
    test`, `playwright test`, a `*.test.sh` harness, a `bun run` script that comes to one,
    through a tool's runs lines too). A release step passes where .github/release-checks.yaml
    lists it. Any other passes where a required job runs that very line in that very directory,
    or where its workflow carries the tool line and every test it runs a required job runs in the
    same mode. A step that runs no test command is not read."""
    required_lines, scripts = set(), set()
    for step in required_steps(flows):
        required_lines |= {(step.workdir, squash(line)) for line in script_lines(step.script)}
        scripts |= test_scripts(step.workdir, step.script)
    found = []
    for entry in outside:
        step = entry.step
        tests = [line for line in script_lines(step.script) if is_test_command(reader, step.workdir, line)]
        if not tests:
            continue
        if entry.kind == "release":
            if any((step.part.workflow, step.part.name, key) in listed for key in step.keys):
                continue
            line = next((line for line in tests if runs_go_test(line)), tests[0])
            reason = (f"it runs `{squash(line)}` over the tree's source in a release workflow: a release checks "
                      "an artifact it built, and a test of the source runs in a job ci-ok needs"
                      if runs_go_test(line) else
                      f"it runs `{squash(line)}` in a release workflow")
            found.append(Finding("release", step.part.workflow, step.line, step.name,
                                 f"{reason}, and {RELEASE_CHECKS} lists no such step with the artifact it checks"))
            continue
        spec = spec_report(entry)
        if spec is not None:
            found += spec_findings(entry, *spec, tree, go)
            continue
        lines = [line for line in tests if (step.workdir, squash(line)) not in required_lines]
        if not lines:
            continue
        if carries_tool_line(entry.top):
            missing = uncovered(step, reader, tree, go, bun, scripts)
            if not missing:
                continue
            more = f" and {len(missing) - 1} more" if len(missing) > 1 else ""
            found.append(Finding(entry.kind, step.part.workflow, step.line, step.name,
                                 f"its workflow carries the tool line, and it runs {missing[0]}{more}, which no "
                                 "required job runs in that mode"))
            continue
        for line in lines:
            where = ("only on schedule or workflow_dispatch" if entry.kind == "schedule"
                     else "in a workflow no merge waits for")
            found.append(Finding(entry.kind, step.part.workflow, step.line, step.name,
                                 f"it runs `{squash(line)}` {where}, and no required job runs that text there"))
    return found


# ------------------------------------------------------------------- rule 8: the release checks
@dataclass
class ReleaseCheck:
    workflow: str
    job: str
    step: str
    artifact: str
    line: int

    @property
    def subject(self) -> str:
        return f"{self.workflow} / {self.job} / {self.step}"


def release_checks() -> list[ReleaseCheck]:
    if not (ROOT / RELEASE_CHECKS).is_file():
        raise Unreadable(f"{RELEASE_CHECKS} is missing: it lists each release step that runs a test command, "
                         "with the artifact it checks")
    entries = load_yaml(RELEASE_CHECKS).get("checks")
    if not isinstance(entries, list):
        raise Unreadable(f"{RELEASE_CHECKS} has no `checks:` list")
    found = []
    for entry in entries:
        line = getattr(entry, "line", 0)
        if not isinstance(entry, dict):
            raise Unreadable(f"{RELEASE_CHECKS}:{line}: an entry is not a mapping")
        unknown = set(entry) - {"workflow", "job", "step", "artifact"}
        missing = [key for key in ("workflow", "job", "step", "artifact") if not str(entry.get(key) or "").strip()]
        if unknown or missing:
            raise Unreadable(f"{RELEASE_CHECKS}:{line}: an entry holds {', '.join(sorted(unknown)) or 'no other key'} "
                             f"and lacks {', '.join(missing) or 'nothing'}; each names workflow, job, step and artifact")
        found.append(ReleaseCheck(str(entry["workflow"]), str(entry["job"]), str(entry["step"]),
                                  str(entry["artifact"]), line))
    return found


ENV_REFERENCE = re.compile(r"\benv\.([A-Za-z_][A-Za-z0-9_]*)|\$\{?([A-Za-z_][A-Za-z0-9_]*)")


def release_findings(entries: list[ReleaseCheck]) -> list[Finding]:
    """Each entry of .github/release-checks.yaml that names no step of a release workflow, and
    each that names a step running `go test` whose environment holds no variable an earlier step
    of its own job built: written into $GITHUB_ENV, or named by that step's `with:` or run: (the
    image tag a build step pushes or loads, the file it writes). Such a test reads the tree's
    source, which a job ci-ok needs tests, and not the artifact the release publishes."""
    found = []
    for entry in entries:
        def finding(reason: str) -> None:
            found.append(Finding("release", RELEASE_CHECKS, entry.line, entry.subject, reason))

        if not RELEASE_WORKFLOW.match(entry.workflow):
            finding(f"it names {entry.workflow}, which is no release workflow ({WORKFLOWS}/release*.yaml)")
            continue
        if not (ROOT / entry.workflow).is_file():
            finding(f"it names {entry.workflow}, which is not in the repository")
            continue
        document = load_yaml(entry.workflow)
        job = (document.get("jobs") or {}).get(entry.job)
        if not isinstance(job, dict):
            finding(f"{entry.workflow} has no job {entry.job}")
            continue
        job_steps = job.get("steps") or []
        index = next((i for i, step in enumerate(job_steps) if entry.step in step_keys(step)), None)
        if index is None:
            finding(f"job {entry.job} of {entry.workflow} has no step whose name, id or uses is {entry.step}")
            continue
        script = str(job_steps[index].get("run") or "")
        if not any(runs_go_test(line) for line in script_lines(script)):
            continue
        environment = (set(document.get("env") or {}) | set(job.get("env") or {}) | set(job_steps[index].get("env") or {})
                       | inline_env(script)) - RUNNER_ENV
        built = set()
        for earlier in job_steps[:index]:
            run = str(earlier.get("run") or "")
            written = env_written(run)
            built |= {a or b for a, b in ENV_REFERENCE.findall(json.dumps(earlier.get("with") or {}) + "\n" + run)} | written
            environment |= written
        if not (environment & built) - RUNNER_ENV:
            finding("it runs go test, and its environment holds no variable an earlier step of its job built, so it "
                    f"tests the tree's source and not the artifact it names ({entry.artifact})")
    return found


# -------------------------------------------------------------------- rule 9: a tool's runs lines
# The keyword `in` after a string, and the text before the string that makes it the whole left
# operand of that `in`: the text's start, `(`, `[`, `{`, `,`, `;`, `:`, `?`, `&`, `|`, `^`, an `=`
# that is no `<=` or `>=`, `=>`, or one of the keywords return, yield, case, throw, else and do.
# Other prefixes remain findings: arithmetic and unary operators can make the string only part
# of the operand (`x + "typecheck" in y`, `!"typecheck" in y`, `typeof "typecheck" in y`).
TS_IN_AFTER = re.compile(r"\s*in(?![\w$])")
TS_OPERAND_BEFORE = re.compile(r"(?:\A|[(\[{,;:?&|^]|(?:(?<![<>])|(?<=<<)|(?<=>>))=|(?<==)>"
                               r"|(?<![\w$.])(?:return|yield|case|throw|else|do))\s*\Z")
# The text before a string that makes it the whole key of a computed member access, and the `]`
# after that key: the `[` follows a name, a property (`x.of`), a `)` or a `]`, each with any
# TypeScript non-null `!` after it on the same line (`scripts!`), or `?.`.
TS_MEMBER_BEFORE = re.compile(r"(?:(?P<property>(?<!\.)\.\s*)?(?<![\w$])(?P<name>[A-Za-z_$][\w$]*)|[)\]]|\?\.)"
                              r"(?:[ \t]*!)*\s*\[\s*\Z")
TS_KEY_END = re.compile(r"\s*\]")
# The keywords after which a `[` opens an array or a tuple type, not a member access, where no `.`
# before them makes them a property: `return ["typecheck"]`, `for (const lane of ["typecheck"])`.
TS_ARRAY_AFTER = frozenset({"as", "await", "case", "default", "delete", "do", "else", "extends", "in", "instanceof",
                            "keyof", "new", "of", "readonly", "return", "satisfies", "throw", "typeof", "void",
                            "yield"})


def reads_key(blank: str, start: int, end: int) -> bool:
    """Whether the string at blank[start:end] (comments stripped, strings blanked) reads a key and
    runs nothing: it is the whole left operand of `in` (`"typecheck" in scripts`), or the whole
    key of a computed member access (`scripts["typecheck"]`, `scripts?.["typecheck"]`,
    `scripts!["typecheck"]`, `x.of["typecheck"]`). A `[` after a keyword of TS_ARRAY_AFTER, or
    after any other text, opens an array (`["bun", "run", "typecheck"]`, `of ["typecheck"]`,
    `!["typecheck"]`, `...["typecheck"]`), and text that binds tighter than `in` makes the string
    a part of a longer operand (`x + "typecheck" in y`)."""
    if TS_IN_AFTER.match(blank, end):
        return TS_OPERAND_BEFORE.search(blank, 0, start) is not None
    if not TS_KEY_END.match(blank, end):
        return False
    before = TS_MEMBER_BEFORE.search(blank, 0, start)
    return before is not None and (before.group("property") is not None
                                   or before.group("name") not in TS_ARRAY_AFTER)


def runs_findings(reader: BunReader) -> list[Finding]:
    """Each tool a workflow step reaches through `bun run` whose source names, in a string, a
    script of its package.json that no `legion: runs - ` line of its first 15 lines names: what
    it runs is read through those lines alone. A string that reads a key (reads_key) names no
    script."""
    found = []
    for tool, cwd in sorted(reader.tools.items()):
        scripts = reader.scripts(cwd)
        named = {script for script, _, _ in runs_lines(tool)}
        text = strip_comments(read_text(tool))
        blank = blank_strings(text)
        for match in TS_STRING.finditer(text):
            value = match.group()[1:-1]
            if (value in scripts and value not in named and "${" not in value
                    and not reads_key(blank, match.start(), match.end())):
                found.append(Finding("runs", tool, text.count("\n", 0, match.start()) + 1, value,
                                     f"the tool names the package script {value} of {join(cwd, 'package.json')} in "
                                     "a string, and no `legion: runs - ` line of its first 15 lines names it"))
    return found


# ------------------------------------------------------------------ the list of unhomed tests
@dataclass(frozen=True)
class Unhomed:
    finding: str  # `<kind>: <path>: <subject>`, as a finding names itself less its line and reason
    row: str  # the row of devbox-tests-md or test-value-md that gives the test its home
    line: int


def finding_key(finding: Finding) -> str:
    return f"{finding.kind}: {finding.path}: {finding.subject}"


def unhomed() -> list[Unhomed]:
    """The entries of UNHOMED, each a finding of a test that the two lists
    (devbox-tests-md and test-value-md) give a home that the tree does not give it yet."""
    if not (ROOT / UNHOMED).is_file():
        return []
    document = load_yaml(UNHOMED)
    listed = document.get("unhomed")
    if not isinstance(listed, list):
        raise Unreadable(f"{UNHOMED} has no `unhomed:` list")
    # A `listed` finding is of an entry of this list, never of a test, so no entry names one.
    kinds = [kind for kind in KINDS if kind != "listed"]
    found, seen = [], set()
    for entry in listed:
        line = getattr(entry, "line", 0)
        if not isinstance(entry, dict) or set(entry) != {"finding", "row"}:
            raise Unreadable(f"{UNHOMED}:{line}: an entry is a mapping of `finding` and `row` alone")
        finding, row = str(entry["finding"]).strip(), str(entry["row"]).strip()
        kind = finding.split(": ", 1)[0]
        if kind not in kinds or finding.count(": ") < 2 or not row:
            raise Unreadable(f"{UNHOMED}:{line}: `{finding}` is no `<kind>: <path>: <subject>` of a kind "
                             f"this search finds ({', '.join(kinds)}), or its entry names no row")
        if finding in seen:
            raise Unreadable(f"{UNHOMED}:{line}: `{finding}` is listed twice")
        seen.add(finding)
        found.append(Unhomed(finding, row, line))
    return found


# --------------------------------------------------------------------------------------- main
KINDS = ("tag", "skip", "unrun", "variable", "script", "runs", "schedule", "outside", "release", "listed")


def main() -> int:
    files = tree_files()
    flows = workflows()
    rows = registry()
    entries = release_checks()
    tree = go_tree(files)
    go = go_runs(flows, tree)
    reader = BunReader(files)
    bun = [run for step in required_steps(flows) for run in reader.runs(step)]
    outside = outside_steps(files, flows)
    for entry in outside:
        reader.runs(entry.step)  # each tool a step no merge waits for reaches, for rule 9
    go_gates = GoGates(tree)
    go_gates.analyse()
    # The test files, and every other TypeScript file a required step's `bun test` runs by its
    # path (`bun test ./test/rig.ts`), which Bun runs as a test file whatever its name.
    ts_files = sorted(set(reader.tests) | {path for run in bun for path in run.files if TS_SOURCE.search(path)})
    gates = go_gates.gates + ts_gates(TsTree(files), ts_files)
    tags, skips = tag_findings(tree, go), skip_findings(tree, go)
    reported = {finding.path for finding in tags} | {(finding.path, finding.subject) for finding in skips}
    listed = {(entry.workflow, entry.job, entry.step) for entry in entries}
    findings = (tags + skips + unrun_findings(tree, go, reported) + bun_unrun_findings(reader, bun)
                + variable_findings(rows, gates, flows, tree, go, bun)
                + script_findings(files, flows, tree, go, reader, bun)
                + outside_findings(outside, flows, reader, tree, go, bun, listed)
                + release_findings(entries)
                + runs_findings(reader))
    unique = sorted(set(findings), key=lambda f: (KINDS.index(f.kind), f.path, f.line, f.subject, f.reason))
    # A finding the list of unhomed tests names passes; an entry that names no finding is one.
    entries_unhomed = unhomed()
    names = {entry.finding for entry in entries_unhomed}
    kept = [finding for finding in unique if finding_key(finding) not in names]
    found_keys = {finding_key(finding) for finding in unique}
    stale = [Finding("listed", UNHOMED, entry.line, entry.finding,
                     f"the list names it as a test with no home yet ({entry.row}), and the search no longer "
                     "finds it: a job ci-ok needs runs it now, or it is gone, so take it off the list")
             for entry in entries_unhomed if entry.finding not in found_keys]
    failing = kept + stale
    for finding in failing:
        print(finding)
    if failing:
        print(f"check-test-reach: {len(failing)} finding(s); each is a test, a tag, a variable, a script, a "
              "tool or a step that no job ci-ok needs reaches, or an entry of the list of unhomed tests "
              "that no longer names one, as this search's header says", file=sys.stderr)
        return 1
    print(f"check-test-reach: every test reaches a job ci-ok needs, but the {len(entries_unhomed)} the list of "
          f"unhomed tests names: {len(go)} go test command(s), {len(bun)} Bun or Playwright run(s), "
          f"{len(gates)} variable gate(s), {len(rows)} registry row(s), {len(entries)} release check(s)")
    return 0


try:
    sys.exit(main())
except (Unreadable, steps.Refused) as refusal:
    print(f"check-test-reach: cannot read an input: {refusal}", file=sys.stderr)
    sys.exit(2)
PY
