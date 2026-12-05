#!/usr/bin/env python3
# legion: tool - measures which go test steps run a test twice; a person runs it by hand at two commits
"""The test functions each `go test` step of ci.yaml's router runs, which two run and which none.

This is the tool check k1 of dispatch://INFRA-1408 asks for (its A1): it expands every `go test`
step of `.github/workflows/ci.yaml`, and of every workflow a job of it calls, whose working
directory is `packages/envoy`, `packages/envoy/infra` or `packages/daemon` into the test
functions the step really runs - through the step's own packages, `-tags`, `-race`, `-run` and
`-skip`, with `go test -list` - and prints two verdicts over them:

  * every (package, function) pair more than one step runs;
  * every pair some expanded step compiles and no expanded step runs: the package is in that
    step's resolved package list, so the step's test binary holds the function, and no step runs
    it. A `-skip` naming a test no other step's `-run` covers leaves exactly that behind, and
    nothing else here looks for it.

The second verdict is over the packages the expansion already touches, never over every test of
the three modules. A package no step lists at all is outside both verdicts: a tag-gated live
proof no job runs would read as unrun, which is true and tells a reader nothing. A test that is
unrun because its package is only ever listed under a `-run` that leaves it out is the ordinary
case this prints.

It exits 1 when either verdict holds a pair nothing accounts for, and 0 when every pair two
steps run is declared with the requirement that makes it run twice (EXCEPTIONS, in
go_test_step_exceptions.py beside it) and no pair is unrun. EXCEPTIONS covers the first verdict
alone: an entry is keyed on exactly the steps that run the pair, and its requirement answers what
makes it run twice, so neither field has an answer to give about a pair no step runs. An unrun
pair is a hole to close where it is - give
the function to some step's `-run`, or take its package off the step that only builds it - and
the tree held none of them when this verdict was written.

No CI job runs it, and none should. It compiles every test binary of all three modules, the
`-race` ones included. Measured in a Legion pod on a warm module and build cache, the daemon
module alone costs about six minutes of that: `go test -count=1 -list '.*' ./...` over
packages/daemon takes 135 s and prints 4,644 names, and the race listing over
`./internal/daemon/ ./internal/sessionproxy/ ./internal/launcher/` takes 234 s and prints 933.
Five whole runs in that pod took 648 s, 402 s, 387 s, 461 s and 430 s, and a cold cache costs
tens of minutes, for an answer a person needs twice per change (at the head and at the merge
base) rather than once per run. The checks it serves run by hand, before the merge.

Between those hand runs CI holds the plugin-pack part of the property itself. The plugin-pack
step's `-run` and the daemon-go race step's `-skip` are both built from one list,
PLUGIN_PACK_TESTS in ci_job_reads.py, and check-ci-filters.sh pins each step's whole script, so an
edit to either step's text is refused (a step whose script is not its pinned text fails, naming
the step and the first line that differs, and on that line each test its -run or -skip names and
the pin does not, or the other way round) and the two cannot come to name different tests.
ci_job_reads.py's hold_plugin_pack_tests() refuses, at import, a name in that list that the
package no longer declares and a test of agentmodels_omp_test.go the list does not name. And
go-test-step-expansion.test.sh runs the step reader this script reads a step with, with no `go`
command, over every `go test` step of the head this script picks, so a step it would refuse fails
the pull request that makes it unreadable rather than the next hand run. What CI does not see is
what this script decides: a (package, function) pair two steps of one run run without a declared
reason, and one some step compiles while no step runs it.

It starts no service and needs no Postgres, no NATS, no Docker and no Pulumi: it never runs a
test. `go test -list` builds the test binary and asks it for its names, and each `TestMain` of the
packages here returns before it starts its database, NATS server, container or Pulumi stack when
the run is a listing.

`-race` needs cgo, so run it with `CGO_ENABLED=1` and a C compiler on PATH; a race step otherwise
fails to build and this script stops on that step.

Run it at two commits and compare, which is what k1 asks for - the head in your workspace, the
merge base in a clone under a temporary directory:

    store="$(cd "$WORKSPACE/.jj" && realpath "$(cat repo)")/store"
    cd "$WORKSPACE"
    python3 .github/scripts/go-test-step-expansion.py > "$TMPDIR/head.txt"; echo "head: $?"
    git clone --no-local "$(cd "$store" && realpath "$(cat git_target)")" "$TMPDIR/base"
    git -C "$TMPDIR/base" checkout <merge base>
    cp .github/scripts/go-test-step-expansion.py .github/scripts/go_test_steps.py \
      .github/scripts/audited_scripts.py .github/scripts/go_test_step_exceptions.py \
      "$TMPDIR/base/.github/scripts/"
    (cd "$TMPDIR/base" && python3 .github/scripts/go-test-step-expansion.py) > "$TMPDIR/base.txt"
    echo "base: $?"
    grep '^PAIR' "$TMPDIR/head.txt" > "$TMPDIR/head.pairs"
    grep '^PAIR' "$TMPDIR/base.txt" > "$TMPDIR/base.pairs"
    diff "$TMPDIR/base.pairs" "$TMPDIR/head.pairs"   # empty: the change loses no test

It reads the repository root off its own path, so the copy under the temporary directory checks
itself and not the workspace it was copied from. It reads each step with `go_test_steps.py`, the
step reader the test-reach search reads its steps with too: the step's directory, its
comment-free lines, the `go test` commands of its script (`commands_of`) and, through
`audited_scripts.py`, which that module imports, which steps run an audited script and what they
then run; both files sit beside it. This script holds no reader of its own. It picks the steps of
its three modules, writes each matrix row's values into its step, answers the reader's questions
by running the step's own lines (`answer`), and lists what each command the reader gives it runs.
A merge base older than either file lacks that file, so the recipe copies both beside the tool:
the copy runs with the reader it was written against and this head's AUDITED_SCRIPTS, and checks
the base's scripts against their digests. It imports the declared exceptions from
`go_test_step_exceptions.py`, which the recipe copies too, for a merge base older than that
module: the `PAIR` lines the diff compares do not read them. Each job of ci.yaml holds its steps
in a `ci-job-<id>.yaml` of its own, so the set of documents it reads is ci.yaml and every workflow
a job of it calls, which it derives with go_test_steps' `called_workflows` (`documents()` below
says why it loads them itself).
Keep `GOMODCACHE` and `GOCACHE` the same for both runs: the second run then reuses the first
run's compile.

How a step is read, which is go_test_steps' reading of it:

  * the working directory is the step's own `working-directory`, else the job's, else the
    workflow's `defaults.run.working-directory`, else the repository root, as GitHub reads it and
    as check-ci-filters.sh reads it (`go_test_steps.step_workdir`, which that check's engine
    imports);
  * a `go vet`, `go build`, `go list` or `go install` line runs no test and is skipped, unless it
    chains a command that could start one (`go vet ./... && go test ./...`); a line that holds no
    `go` word and names no command a go test could start through (go_test_steps.NOT_PASSED_OVER:
    `timeout`, `env`, `bash`, `xargs`; a path to a program or a script) starts none, and is passed
    over; any other line the reader cannot read stops the run, since silently skipping a `go test`
    would hide both a duplicate and a function that step is the only one to compile;
  * a line a `\\` continues is read as one line with the next, as bash reads it;
  * a variable assigned from a `$(…)` call of `.github/scripts/go-tagged-tests.sh` or of a
    `go list … | grep …` lister, bare or in double quotes, is what that call prints: the call is
    run, in the step's own directory, and its output used, as a `-run "$pattern"` or as the
    command's packages; a step looping over packages (`for pkg in ./core ./seed ./gcp`) is one
    `go test` per package, each with its own call;
  * a `-skip '^(Name|Name|…)$'` names tests the step leaves out, which are subtracted from what
    the step runs and left in what it compiles, since the binary holds a skipped test and never
    runs it; every other `-skip` pattern is refused rather than read
    (go_test_steps.SKIP_ALTERNATION says why);
  * what a step compiles is a second `go test -list` over the same packages under the same build
    flags and the pattern `.*`, run where the step carries a `-run`, because `-list` answers the
    pattern it is given and a `-run` listing names only the functions the step runs. The second
    listing reuses the first's build, so it costs the test binaries' own run and no compile;
  * `go list … | grep -Ev '…' | xargs go test …` is run as written, in the step's own directory,
    and the packages it prints are the command's packages;
  * the words after a `-args` are the test binary's own, and name no package;
  * a gotestsum command beside a `go test` is the `go test` it wraps: the packages its
    `--packages` lists and the `go test` flags after its `--`. A step is picked only where its
    run: holds a `go test` or names an audited script, so one that runs gotestsum alone is not
    read;
  * a line that sets variables before its command (`NAME=value go test …`) or runs it under the
    wrapper go_test_steps.GO_WRAPPERS names (`go-test.sh --race-memory go test …`, the form every
    Go test step of ci.yaml's run writes) is the go command behind them, and so is what a step
    pipes into `xargs env NAME=value …`, since xargs runs a program and not a shell: none of them
    changes which test functions run, nor does an `-exec 'env GODEBUG=…'` among the go test flags,
    which hands a variable to the test binary alone. A value holding `$`, a wrapper that tuple does
    not name and an `env` that no xargs runs are refused rather than guessed at;
  * a line that queues its command with `harness-pool.sh start [--minutes <n>] <name>` (the form
    envoy-go-race-impossible's step writes) is the command it queues, and the pool's `wait`,
    with or without `exec`, is passed over, since it runs no test;
  * a step of a matrix job that writes `${{ matrix.<key> }}` in its run: is one step per row of
    the job's matrix, each with the row's value written in, since each row is a job of its own:
    a legs job's go test step (`go_legs.py … ${{ matrix.leg }} ${{ strategy.job-total }} |
    xargs go test …`) runs each leg's packages in that leg alone, and `${{ strategy.job-total }}`
    is the number of rows. A matrix of lists is read, and nothing else: an
    `include`, an `exclude` or a matrix an expression computes is refused, as is a key no row
    has;
  * a step whose run: is the path of a script AUDITED_SCRIPTS names
    (`packages/envoy/scripts/database-skips.sh` and `packages/envoy/scripts/backend-count.sh`), alone
    or followed by one of the argument lists
    its entry reads, is read as the `go test` command that entry gives for those arguments, in
    the module it names; a legs step whose run: is `set -o pipefail` and a lister piped to `xargs
    <that path> <an argument list its entry's xargs reads>`, run from that module (envoy-go's unit
    legs), is read as the lister piped to the go test that entry gives, the leg's packages
    appended. A step whose run: holds that script's file name anywhere else, or with
    arguments its entry does not list, is refused, since each entry reads its script only as
    called with what it lists; the test is on the run's raw text, so no quoting, substitution or
    comment hides the script from it. A
    name the shell builds at run time (from a variable, or quoted in pieces) is not in the text,
    and no reading of the text sees it; This script reads no shell script itself: what a script runs
    depends on its control flow, which a line-by-line reading cannot see (a `go test` under
    `if false`, a `cd` in a branch, a test run inside `$(…)`), so each entry is a person's reading
    of the script, pinned by the script's SHA-256. An edit to the script makes the entry stale,
    and this script refuses the step, naming the file, until someone reads the script again and
    updates the entry. An entry the test-reach search alone reads (audited_scripts.py's
    search_only: forced-order.sh and its test) names no script here, since its go test builds
    -tags odatrace against the hooked nats-server the script builds first, which this script's
    `go test -list` cannot compile. A step that runs any other script is read as before, from its
    own run: alone, so a `go test` inside that script is not seen: a step that runs a script from
    the repository root and holds no `go test` of its own is skipped, which is how envoy-go's
    "Count the store-form rows on each backend" (backend-count.sh) was read as running nothing
    until its entry in .github/scripts/audited_scripts.py, and its five tests' second run was in
    neither verdict;
  * a `Benchmark…` name a listing prints is left out of both verdicts: no step passes `-bench`,
    so `go test` builds those functions and runs none of them, and reading every one of them as
    compiled and unrun would say that over and over and name no hole anyone can close.

What it prints: the steps it expanded, the pairs more than one step runs, the pairs some step
compiles and no step runs, the declared exceptions it applied and the ones it did not need, and
every pair a step runs, one per line behind a `PAIR` marker for the diff above. Exit 0 when no
pair is run twice undeclared and none is unrun, 1 when one is, 2 when it cannot read a step or a
`go` command fails.
"""

from __future__ import annotations

import itertools
import re
import shlex
import subprocess
import sys
from pathlib import Path

import yaml
from audited_scripts import names_audited
from go_test_steps import (NAME, WORKFLOW, GoTest, Refused, Step, audited_step, called_workflows, commands_of,
                           script_lines, skip_names, step_workdir)
from go_test_step_exceptions import EXCEPTIONS, Exception_

# The repository this script reads: the one that holds it. go_test_steps.py, beside it, reads an
# audited script's digest under its own ROOT, which is this directory.
ROOT = Path(__file__).resolve().parents[2]
# The three Go modules this check covers. packages/daemon joined them with the first pair of
# steps in this repository that share a package through a `-run` and a `-skip` naming the same
# three tests (ci-job-plugin-pack.yaml and ci-job-daemon-go.yaml's race step): the pairing is
# what makes each of the three run exactly once, and a check that cannot see both steps cannot
# see it.
MODULE_DIRS = ("packages/envoy", "packages/envoy/infra", "packages/daemon")


# `go test -list` prints one name per line (NAME), then a status line per package.
STATUS = re.compile(r"^(ok|FAIL|\?)\s+(\S+)")
# A matrix value as a run: writes it, which GitHub replaces before the shell reads the line.
MATRIX_VALUE = re.compile(r"\$\{\{\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}")
# How many jobs the matrix makes, as a run: writes it (a legs step hands it to go_legs.py).
JOB_TOTAL = re.compile(r"\$\{\{\s*strategy\.job-total\s*\}\}")


def shell(script: str, cwd: Path, what: str) -> str:
    """A line of a step's own script, run in the step's own directory."""
    done = subprocess.run(["bash", "-c", f"set -euo pipefail\n{script}"],
                          cwd=cwd, capture_output=True, text=True)
    if done.returncode != 0:
        raise Refused(f"{what} exited {done.returncode}\n"
                      f"    $ {script}\n{indent(done.stderr or done.stdout)}")
    return done.stdout


def go(args: list[str], cwd: Path, what: str) -> str:
    done = subprocess.run(args, cwd=cwd, capture_output=True, text=True)
    if done.returncode != 0:
        hint = ("\n    -race needs CGO_ENABLED=1 and a C compiler."
                if "-race" in args and "cgo" in (done.stderr or "") else "")
        raise Refused(f"{what} exited {done.returncode}\n"
                      f"    $ {shlex.join(args)} (in {cwd}){hint}\n{indent(done.stderr)}")
    return done.stdout


def indent(text: str) -> str:
    return "".join(f"    | {line}\n" for line in (text or "").strip().splitlines())


def documents() -> dict:
    """ci.yaml and every workflow a job of it calls, keyed by repository-relative path. A job of
    ci.yaml keeps its id, its `needs: changes` and its whole `if:` there and holds its steps in
    the `ci-job-<id>.yaml` its `uses:` names, so ci.yaml alone holds none of the `go test` steps
    below. The set is the one check-ci-filters.sh reads, derived with go_test_steps'
    `called_workflows`, which that check's engine imports; it is loaded here rather than
    through `ci_filter_coverage`'s `workflow_documents`, which roots itself at the current working
    directory and appends to the checker's problem list, because this script roots itself at its
    own path (the module header says why) and refuses instead."""
    found = {WORKFLOW: yaml.safe_load((ROOT / WORKFLOW).read_text()) or {}}
    for path, job_id in called_workflows(found[WORKFLOW]).items():
        if not (ROOT / path).is_file():
            raise Refused(f"job {job_id} of {WORKFLOW} calls {path}, which is not in the "
                          f"repository, so the steps it runs are read by nothing here")
        found[path] = yaml.safe_load((ROOT / path).read_text()) or {}
    return found


def steps_of(found: dict) -> list[Step]:
    """Every step of those documents whose run: holds a `go test`, or names an AUDITED_SCRIPTS
    script, and whose directory is one of the three modules. A step of a matrix job that writes a
    matrix value is one step per row, read with the row's values written in. The directory and the
    comment-free lines are read with go_test_steps' step_workdir and script_lines, which
    check-ci-filters.sh's engine (ci_filter_coverage.py) imports, so this tool and the gate agree
    on what a step runs and where."""
    steps = []
    for path, document in found.items():
        for job, body in (document.get("jobs") or {}).items():
            for index, step in enumerate((body or {}).get("steps", []) or []):
                script = step.get("run")
                if not script:
                    continue
                workdir = step_workdir(document, body, step)
                name = step.get("name") or f"step {index + 1}"
                # The one test of whether a run: names an audited script, which reading_of starts
                # from too, so a step that reaches it here is one that test names.
                audited = bool(names_audited(script))
                if not audited and (workdir not in MODULE_DIRS
                                    or not re.search(r"\bgo\s+test\b", "\n".join(script_lines(script)))):
                    continue
                for row, text in rows_of(path, job, name, body, script):
                    read = audited_step(path, job, name, workdir, text, row)
                    if read is not None:
                        steps.append(read)
                    elif workdir in MODULE_DIRS:
                        steps.append(Step(workflow=path, job=job, name=name, workdir=workdir, script=text, row=row))
    return steps


def rows_of(path: str, job: str, name: str, body: dict, script: str) -> list[tuple[str, str]]:
    """The step's run: text once, with no row (""), or, when the run: writes a matrix value, once
    per row of the job's matrix, with the row's label (`leg 2`) and its values written in, since
    each row is a job of its own: a legs job's step (`go_legs.py … ${{ matrix.leg }} ${{
    strategy.job-total }} | xargs …`) runs each leg's packages in that leg alone. The step keeps its
    own name in every row (Step.row holds the row), so an EXCEPTIONS entry declared on the step
    holds whichever leg its tests fall in."""
    if not MATRIX_VALUE.search(script):
        return [("", script)]
    rows = matrix_rows(f"{path}'s {job} / {name}", body)
    found = []
    for row in rows:
        def value(match: re.Match[str], row: dict = row) -> str:
            if match.group(1) not in row:
                raise Refused(f"{path}'s {job} / {name}: its run: writes matrix.{match.group(1)}, "
                              f"which no row of the job's matrix has")
            return str(row[match.group(1)])
        label = ", ".join(f"{key} {row[key]}" for key in row)
        found.append((label, JOB_TOTAL.sub(str(len(rows)), MATRIX_VALUE.sub(value, script))))
    return found


def matrix_rows(label: str, body: dict) -> list[dict]:
    """The rows of a job's matrix of lists, each the values one of its jobs gets, in GitHub's
    order. Any other shape is refused rather than guessed at: an `include` or `exclude` changes the
    rows in ways this reading does not follow, and a matrix an expression computes is known only
    when the run starts."""
    matrix = ((body or {}).get("strategy") or {}).get("matrix")
    if not isinstance(matrix, dict) or not matrix:
        raise Refused(f"{label}: its run: writes a matrix value, and the job has no matrix of lists to read it from")
    if "include" in matrix or "exclude" in matrix or not all(isinstance(v, list) and v for v in matrix.values()):
        raise Refused(f"{label}: its job's matrix is not a matrix of lists alone, which is the one shape read here")
    keys = list(matrix)
    return [dict(zip(keys, values)) for values in itertools.product(*(matrix[key] for key in keys))]


def directory(step: Step) -> Path:
    """The step's own directory, in the repository this script reads."""
    return ROOT / step.workdir


def answer(step: Step, text: str) -> str:
    """What a line of a step's script prints that go_test_steps' reader cannot read off the text
    (its Answer): a `$(…)` call's text or a lister's, run in the step's own directory."""
    return shell(text, directory(step), f"{step.label}: {text}")


def build_flags(command: GoTest) -> list[str]:
    flags = []
    if command.tags:
        flags += ["-tags", command.tags]
    if command.race:
        flags.append("-race")
    return flags


def resolve(command: GoTest) -> list[str]:
    """The import paths of a command's packages, as go list gives them under its build flags."""
    out = go(["go", "list", "-f", "{{.ImportPath}}", *build_flags(command), *command.packages],
             directory(command.step), f"{command.step.label}: go list of `{command.text}`")
    resolved = out.split()
    if not resolved:
        raise Refused(f"{command.step.label}: `{command.text}` lists no package")
    return resolved


def listing(command: GoTest, resolved: list[str], pattern: str) -> dict[str, list[str]]:
    out = go(["go", "test", "-count=1", "-list", pattern, *build_flags(command), *resolved],
             directory(command.step),
             f"{command.step.label}: go test -list {pattern} of `{command.text}`")
    names: dict[str, list[str]] = {}
    pending: list[str] = []
    for line in out.splitlines():
        line = line.strip()
        if NAME.match(line):
            pending.append(line)
            continue
        status = STATUS.match(line)
        if not status:
            continue  # a test binary's own output, which names no test
        kind, package = status.group(1), status.group(2)
        if kind == "FAIL":
            raise Refused(f"{command.step.label}: `go test -list` failed on {package}\n{indent(out)}")
        names[package] = pending
        pending = []
    missing = [p for p in resolved if p not in names]
    if missing:
        raise Refused(f"{command.step.label}: `go test -list` printed no result line for "
                      f"{', '.join(missing)}\n{indent(out)}")
    return names


def list_tests(command: GoTest, resolved: list[str]) -> tuple[dict[str, list[str]], dict[str, list[str]]]:
    """What each package of one command runs, and what it compiles, given the import paths its
    packages resolve to.

    `go test -list` answers the pattern it is given, so what the step runs is a listing under the
    step's own `-run` and what its test binary holds is a listing under `.*`: the same packages
    under the same build flags, and a second run of binaries the first listing already built. A
    command carrying no `-run` lists once, and both answers are that one listing.

    A `-skip` prints in either listing, since `-list` names the tests a `-skip` would keep from
    running, so it is subtracted from what the step runs and left in what it compiles - which is
    what a skipped test is: built into the binary and never run by it.
    """
    compiled = listing(command, resolved, ".*")
    skipped = set(skip_names(command.skip) or ())  # the parse refused every other shape
    run = compiled if not command.run else listing(command, resolved, command.run)
    return ({package: [name for name in names if name not in skipped]
             for package, names in run.items()}, compiled)


Expansion = tuple[list[Step], dict[tuple[str, str], list[Step]],
                  dict[tuple[str, str], list[Step]], list[str]]


def expansion() -> Expansion:
    """Every (package, function) pair, the steps that run it, the steps whose test binary holds
    it whether they run it or not, and a line per step. A step runs no function it does not
    compile, so the second map holds every key of the first and the pairs no step runs besides."""
    found = documents()
    steps = steps_of(found)
    if not steps:
        raise Refused(f"{WORKFLOW} and the {len(found) - 1} workflow(s) its jobs call have no "
                      f"`go test` step in {' or '.join(MODULE_DIRS)}")
    pairs: dict[tuple[str, str], list[Step]] = {}
    built: dict[tuple[str, str], list[Step]] = {}
    report = []
    for step in steps:
        commands = commands_of(step, answer)
        functions = 0
        compiled_count = 0
        packages: set[str] = set()
        resolved_counts = []  # how many import paths each command's packages resolve to, in order
        for command in commands:
            resolved = resolve(command)
            resolved_counts.append(len(resolved))
            run, compiled = list_tests(command, resolved)
            for package, names in compiled.items():
                packages.add(package)
                for name in names:
                    if name.startswith("Benchmark"):
                        continue  # no step passes -bench, so no step runs it
                    compiled_count += 1
                    holders = built.setdefault((package, name), [])
                    if step not in holders:
                        holders.append(step)
            for package, names in run.items():
                for name in names:
                    if name.startswith("Benchmark"):
                        continue
                    functions += 1
                    runners = pairs.setdefault((package, name), [])
                    if step not in runners:
                        runners.append(step)
        report.append(f"  {step.label}")
        report.append(f"      in {step.workdir}: {len(commands)} go test command(s), "
                      f"{len(packages)} package(s), {functions} function(s) run of "
                      f"{compiled_count} compiled")
        for command, resolved_count in zip(commands, resolved_counts):
            report.append(f"      -run {command.run or '(none)'}"
                          f"{' -skip ' + command.skip if command.skip else ''}"
                          f"{' -tags ' + command.tags if command.tags else ''}"
                          f"{' -race' if command.race else ''}"
                          f": {resolved_count} package(s)")
    return steps, pairs, built, report


def match_exception(package: str, name: str, runners: list[Step]) -> Exception_ | None:
    keys = frozenset(step.key for step in runners)
    for entry in EXCEPTIONS:
        if entry.steps != keys or entry.package != package:
            continue
        if entry.functions is None or name in entry.functions:
            return entry
    return None


def main() -> int:
    if len(sys.argv) > 1:
        print(f"usage: {Path(sys.argv[0]).name} (no arguments)", file=sys.stderr)
        return 2
    for entry in EXCEPTIONS:
        if not entry.requirement.strip():
            print(f"exception over {entry.package} names no requirement, so it is not one",
                  file=sys.stderr)
            return 2

    try:
        steps, pairs, built, report = expansion()
    except Refused as refusal:
        print(f"refused: {refusal}", file=sys.stderr)
        return 2

    print(f"# go test step expansion of {WORKFLOW} and the workflows its jobs call, under {ROOT}")
    print("# Every test function each go test step of packages/envoy, packages/envoy/infra and")
    print("# packages/daemon runs, through go test -list over the step's own packages, -tags,")
    print("# -race, -run and -skip, and every function such a step compiles and no step runs.")
    print("# Run it at two commits and compare the pair sets:")
    print("#   grep '^PAIR' head.txt > head.pairs; grep '^PAIR' base.txt > base.pairs")
    print("#   diff base.pairs head.pairs      (empty: the two commits run the same functions)")
    print("# Check k1 of dispatch://INFRA-1408. No CI job runs this script; the module header")
    print("# says why, and what it needs (CGO_ENABLED=1 for the -race steps, no service).")
    print()
    print(f"== steps expanded ({len(steps)}) ==")
    print("\n".join(report))
    print()

    duplicates = sorted((package, name, runners)
                        for (package, name), runners in pairs.items() if len(runners) > 1)
    numbered = {entry: number for number, entry in enumerate(EXCEPTIONS, start=1)}
    applied: dict[Exception_, list[str]] = {entry: [] for entry in EXCEPTIONS}
    undeclared = []
    print(f"== pairs more than one step runs ({len(duplicates)}) ==")
    if not duplicates:
        print("  none")
    for package, name, runners in duplicates:
        entry = match_exception(package, name, runners)
        print(f"  {package} {name}")
        for step in sorted(runners, key=lambda s: s.label):
            print(f"      {step.label}")
        if entry is None:
            undeclared.append((package, name))
            print("      undeclared: no exception covers this pair")
        else:
            applied[entry].append(f"{package} {name}")
            print(f"      declared by exception {numbered[entry]} below")
    print()

    unrun = sorted(pair for pair in built if pair not in pairs)
    print(f"== pairs some step compiles and no step runs ({len(unrun)}) ==")
    if not unrun:
        print("  none")
    for package, name in unrun:
        print(f"  {package} {name}")
        for step in sorted(built[(package, name)], key=lambda s: s.label):
            print(f"      compiled by {step.label}")
    print()

    print(f"== declared exceptions ({len(EXCEPTIONS)}) ==")
    for entry in EXCEPTIONS:
        names = ", ".join(entry.functions) if entry.functions else "every function both steps run"
        print(f"  exception {numbered[entry]}: {entry.package}: {names}")
        for job, step in sorted(entry.steps):
            print(f"      step: {job} / {step}")
        print(f"      requirement: {entry.requirement}")
        if applied[entry]:
            print(f"      applied to {len(applied[entry])} pair(s):")
            for pair in applied[entry]:
                print(f"        {pair}")
        else:
            print("      not needed: no pair of these steps matched it")
    print()

    print(f"== every pair a step runs ({len(pairs)}) ==")
    for package, name in sorted(pairs):
        print(f"PAIR\t{package}\t{name}")
    print()

    if undeclared or unrun:
        if undeclared:
            print(f"{len(undeclared)} pair(s) run by more than one step and declared by none; "
                  "each is a test two steps of one run run.", file=sys.stderr)
        if unrun:
            print(f"{len(unrun)} pair(s) some step compiles and no step runs; each is a test a "
                  "step of this run builds into its binary and no step of this run calls.",
                  file=sys.stderr)
        return 1
    print(f"No undeclared duplicate and no unrun pair: {len(pairs)} pair(s) run over "
          f"{len(steps)} step(s), {len(duplicates)} of them declared.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
