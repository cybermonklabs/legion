"""The engine of check-ci-filters.sh, whose header says what it proves and why. ci_job_reads.py,
beside it, is the data it reads: each ci.yaml gate's go commands and static reads, and the files
tests read outside their packages. ci_workflow_rules.py, also beside it, holds the rules that
read none of that - what no if: condition of ci.yaml may say, what every job's `if:` must say, what
the cache fill workflows must save for the entries ci.yaml restores, and that ci.yaml is the only
workflow of this repository running on a merge group - and ci_report_rule.py the rule that a job
running the results action runs go test only as a line of its list; main() runs them all.

check-ci-filters.sh runs it from the repository root with this directory on PYTHONPATH, through
`import ci_filter_coverage` rather than as a script, so ci_job_reads.py gets these very classes
through its `from ci_filter_coverage import ...`.

A step an exact entry pins (Exact) is refused, never read as reading everything, when it is not
what the entry pins (refuse_off_pin): its script or directory differs, named by the first line
that differs (pin_difference, name_list_difference) or by both directories, or something around
it (an env name outside ENV_ALLOWED, a shell, a container, an environment write that reaches it)
can change what it compiles or which tests it runs. The pin is also the table's word for which
tests the step runs, and reading everything says nothing where a filter selects every Go file
already. What surrounds a go command is read over the steps whose writes may reach it: a pinned
step the steps before it, a claimed simple command the steps up to and including its own
(job_up_to), and a script's go command every step of each job that may run the script
(around_job), since which step starts a script is nothing this check can prove.
check-ci-filters.sh's header says why, gives the remedies - the step's own script line, or
ENV_ALLOWED for a name with which go compiles the same files and runs the same tests - and gives
the recipe that runs it as CI does, GOROOT unset.
"""

from __future__ import annotations

import atexit
import bisect
import errno
import functools
import hashlib
import itertools
import json
import multiprocessing
import os
import posixpath
import re
import shutil
import secrets
import signal
import subprocess
import sys
import tempfile
import threading
import time
import traceback
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from pathlib import Path

import yaml
from audited_scripts import Unreadable, reading_of
from go_build_tags import constraint_names, decode_stream, go_files, go_skips_dir, is_tag, platforms
# The helpers that read a step's lines, its directory and the workflows a job calls, and the
# wrapper a Go test step runs its command under, are go_test_steps.py's: the step reader the
# test-reach search and go-test-step-expansion.py read a step with, so each has one definition.
from go_test_steps import (GO_WRAPPER_OPTIONS, GO_WRAPPERS, LOCAL_WORKFLOW, called_workflows, run_default, script_lines,
                           squash, step_workdir)
from workflow_paths import (MERGE_GROUP_CHECK_JOB_IF, MERGE_GROUP_CHECKS, REQUIRED_CHECKS, PathsFilter,
                            UniqueKeyLoader, events, glob_regex, merge_group_check_name, one_line, unread_filter_patterns)

WORKFLOW = ".github/workflows/ci.yaml"
# The workflow that fills, on a push to main, the Go cache families WORKFLOW's jobs restore.
CACHE_WORKFLOW = ".github/workflows/ci-caches.yaml"
# The fill workflows rule 11 (ci_workflow_rules.check_cache_round_trip) holds to WORKFLOW's
# restores: CACHE_WORKFLOW, one run at a time, and the changes job's two entries, one run per commit,
# so that no commit's entry waits for the Go fills or is lost to a newer push that replaced its run
# (.github/ci-notes/ci-caches.md#the-two-entries-the-changes-job-restores). Not every workflow that
# fills a cache on a push: docs-pages.yaml saves go-docs from the build job it shares with the docs
# job.
CACHE_WORKFLOWS = (CACHE_WORKFLOW, ".github/workflows/ci-caches-changes.yaml")
REPO = Path.cwd().resolve()
SHOWN = 20  # uncovered files printed per gate
# A Go test file, by name: what `go list` reports as a package's TestGoFiles or XTestGoFiles
# under the build it was asked about, and what a build constraint keeps out of that listing.
TEST_SUFFIX = "_test.go"


def escape_message(value: str) -> str:
    return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def escape_annotation_message(value: str) -> str:
    """Also escape legacy runner commands, which recognize ##[ anywhere in a line."""
    return escape_message(value).replace("##[", "%23%23%5B")


def escape_property(value: str) -> str:
    return escape_annotation_message(value).replace(":", "%3A").replace(",", "%2C")


@dataclass(frozen=True)
class Annotation:
    severity: str
    file: str | None
    message: str


def error(file: str | None, message: str) -> Annotation:
    return Annotation("error", file, message)


def warning(file: str | None, message: str) -> Annotation:
    return Annotation("warning", file, message)


class RepositoryInputError(Exception):
    """A repository file could not be read or parsed, with its path kept for the annotation."""

    def __init__(self, path: str, cause: Exception):
        super().__init__(str(cause))
        self.path = path
        self.cause = cause

    def annotation(self) -> Annotation:
        """The refusal this error is reported as, by this check and by the checks that borrow its
        readers: the file, and why it could not be read."""
        return error(self.path, f"cannot read repository input: {self.cause}")


def repository_path(path: Path) -> str:
    """The file property for a repository path, relative where that is possible."""
    try:
        return path.relative_to(REPO).as_posix()
    except ValueError:
        return str(path)


def warning_path(filename: str) -> str:
    """The annotation file property for a warning emitted while importing repository code."""
    path = Path(filename)
    return repository_path(path) if path.is_absolute() else filename


def read_repository_text(path: Path) -> str:
    """Read a repository file, retaining its path if the read or decoding fails."""
    try:
        return path.read_text()
    except Exception as exc:
        raise RepositoryInputError(repository_path(path), exc) from exc


def load_repository_yaml(path: Path):
    """Parse a repository YAML file, retaining its path if the parser refuses it. A mapping that
    holds one key twice is refused (UniqueKeyLoader), as js-yaml and GitHub's workflow parser
    refuse it, rather than read as its last copy."""
    try:
        return yaml.load(read_repository_text(path), Loader=UniqueKeyLoader)
    except RepositoryInputError:
        raise
    except yaml.YAMLError as exc:
        raise RepositoryInputError(repository_path(path), exc) from exc


def load_repository_yaml_text(path: str, text: str):
    """Parse YAML obtained from a repository file field, retaining that file's path. A repeated
    key is refused, as load_repository_yaml refuses it."""
    try:
        return yaml.load(text, Loader=UniqueKeyLoader)
    except yaml.YAMLError as exc:
        raise RepositoryInputError(path, exc) from exc




def annotation_line(annotation: Annotation) -> str:
    """The workflow command an annotation is written as, its file and message escaped."""
    location = f" file={escape_property(annotation.file)}" if annotation.file else ""
    return f"::{annotation.severity}{location}::{escape_annotation_message(annotation.message)}"


def print_annotation(annotation: Annotation) -> None:
    print(annotation_line(annotation))


def print_import_warning(caught) -> None:
    """Emit an import warning without letting its formatter print repository source text."""
    line = f"line {caught.lineno}: " if caught.lineno else ""
    print_annotation(warning(warning_path(caught.filename), f"{line}{caught.category.__name__}: {caught.message}"))


@dataclass(frozen=True)
class Read:
    """A file or glob a gate reads, and why; `but` names globs whose files it leaves out (a
    //ci:reads line's `!` globs, or `**/*_test.go` where the Go tests a job compiles are go list's
    to say)."""

    glob: str
    why: str
    but: tuple = ()


def read_files(read: Read, expander) -> set:
    """The files a Read reads: those its glob matches and none of its `but` globs does."""
    files = set(expander.expand(read.glob))
    for glob in read.but:
        files -= set(expander.expand(glob))
    return files


@dataclass(frozen=True)
class Run:
    """One go command. `mode` "test" runs the tests (closure with -test, testdata, and RULES
    applied to the files compiled in), "vet" compiles them (closure with -test, nothing runs),
    "build" compiles the packages only; `race` compiles them under -race (go list -race, with
    CGO_ENABLED=1). A gate's own runs are pinned to the text that starts them: `step`, a step of
    the gate's job whose run: holds `text`, or `source`, a file that holds it; or they are an
    Exact entry's, which pins the step's whole script instead."""

    workdir: str
    pkgs: tuple
    why: str
    tags: str = ""
    mode: str = "test"
    env: tuple = ()  # (("GOOS", "linux"), ...)
    overlay: tuple = ()  # ((replaced file, its replacement), ...), repository-relative
    step: str = ""
    source: str = ""
    text: str = ""
    race: bool = False


def run(workdir, pkgs, why, *, tags="", mode="test", env=None, overlay=None, step="", source="", text="", race=False):
    if mode not in ("test", "vet", "build"):
        raise ValueError(f"run mode {mode!r}")
    made = Run(workdir, tuple(pkgs), why, tags, mode, tuple(sorted((env or {}).items())),
               tuple(sorted((overlay or {}).items())), step, source, text, race)
    if EARLY is not None:
        EARLY.start(made)
    return made


@dataclass(frozen=True)
class Exact:
    """A run: step of the gate's job whose go commands are not in the simple form, pinned to its
    whole script (compared as text, after trailing whitespace, and never parsed) and to the
    directory it runs in. Its `runs`, unpinned, stand for what the script compiles: while the
    step holds exactly that script there, every go line of it is claimed and the runs' closures
    are what the job reads. Since the pin is also the table's word for which tests the step runs,
    a step whose script or directory differs is refused, naming the first line that differs or
    both directories, and so is one whose env, shell, container or job could move what it compiles
    or which tests it runs, naming what does (refuse_off_pin)."""

    step: str
    workdir: str
    script: str
    runs: tuple


def exact(step, workdir, script, runs):
    return Exact(step, workdir, script, tuple(runs))


@dataclass(frozen=True)
class Gate:
    """A dorny/paths-filter filter of the changes job and what the job (or, with `step`, the one
    step) it gates reads. `workflow` is the file that holds that job's steps: ci.yaml, or a
    workflow ci.yaml calls, since a job that calls a reusable workflow keeps its id, its
    `needs: changes` and the whole `if:` that tests the filter in ci.yaml and holds its steps in
    the called file, under the same id or, for a step's gate, in any job of that file the caller
    runs (gated_steps)."""

    filter: str
    job: str
    runs: tuple = ()
    reads: tuple = ()
    step: str = ""
    exact: tuple = ()
    workflow: str = WORKFLOW


def gate(filter, job, runs=(), reads=(), step="", exact=(), workflow=WORKFLOW):
    made = Gate(filter, job, tuple(runs), tuple(reads), step, tuple(exact), workflow)
    if EARLY is not None:
        skipped = []
        for r in gate_runs(made):
            if listing_skipped(made, r):
                skipped.append(r)
            else:
                EARLY.keep(r)
        for r in skipped:
            EARLY.withdraw(r)
    return made


def gate_runs(g: Gate) -> list:
    """Every go command of the gate: its pinned runs and its Exact entries' runs."""
    return list(g.runs) + [r for e in g.exact for r in e.runs]


@dataclass(frozen=True)
class TagRun:
    """A step of ci.yaml, or of a workflow it calls, that runs a package under a build tag and
    selects with `-run` only the
    tests the tag adds, paired with the job that runs that package's untagged tests: `filter`,
    `job` and `step` are the tag step's gate, job and step name, `workflow` the file that holds
    that job and that step, `untagged_filter` and
    `untagged_job` the other job's filter and name, and `why` names the step that runs the
    untagged tests - the judgement check_tag_runs cannot derive and this table records. `source`
    is the file of .github/ci-gates that binds the entry, which is the gate file of `filter`: the
    loader fills it in, refusing an entry of any other filter (ci_filter_sources.load_gate_files),
    and rule 15 annotates it."""

    filter: str
    job: str
    step: str
    untagged_filter: str
    untagged_job: str
    why: str
    workflow: str = WORKFLOW
    source: str = ""


# Every workflow step a why cites through at(), checked to exist so a renamed step fails here.
# Each entry is (the workflow file that holds the step, the job, the step). A why that cites a
# step is also the table's word that the step starts the Run's script, which rule 4 reads back.
CITED: list = []


def citation(workflow: str, job: str, step: str) -> str:
    """The text at() writes into a why for a step, and rule 4 looks for in a why again."""
    return f'{os.path.basename(workflow)} {job} "{step}"'


def cited_in(why: str, index: dict) -> set:
    """The steps a why cites, given `index` ({citation() text: the CITED entries that make it}):
    each entry whose text is in the why, unless that occurrence lies inside an occurrence of a
    longer text of the index, which is the one at() wrote there. So `ci.yaml app "Build"` is not
    read inside `long+ci.yaml app "Build"`: the longer citation was made by at() too, and only
    at() makes one. The workflows are files of one directory, so a basename names one file."""
    found = []
    for text in index:
        end = 0
        while (start := why.find(text, end)) != -1:
            end = start + len(text)
            found.append((start, end, text))
    kept = {text for start, end, text in found
            if not any(s <= start and end <= e and e - s > end - start for s, e, _ in found)}
    return set().union(*(index[text] for text in kept))


def at(job: str, step: str, workflow: str = WORKFLOW) -> str:
    """A citation of a step by its name, its `uses:` (without the @ref) or its whole run: text.
    `workflow` is the file that holds the job. It is ci.yaml, or a workflow ci.yaml calls: a job
    that calls a reusable workflow keeps its gate here and its steps there."""
    CITED.append((workflow, job, step))
    return citation(workflow, job, step)


# ---------------------------------------------------------------- the workflow documents
# LOCAL_WORKFLOW, go_test_steps.py's, is the prefix of a `uses:` that names a reusable workflow of
# this repository. A job of ci.yaml that carries one keeps its id, its `needs: changes` and its
# whole if: condition and holds its steps in the called file, which runs them inside the caller's
# own run. So the rules that read a job's steps, its go commands or its cache restores read a set
# of documents - ci.yaml and every file its jobs call - rather than ci.yaml alone, and each of them
# names the file it found a job in rather than the constant WORKFLOW.


def workflow_callers(document: dict) -> dict:
    """Every reusable workflow of this repository a job of `document` calls, as {its
    repository-relative path: every job that calls it, in the file's order}, the files in the
    order the jobs name them."""
    callers: dict = {}
    for job_id, job in (document.get("jobs") or {}).items():
        uses = str((job or {}).get("uses", ""))
        if uses.startswith(LOCAL_WORKFLOW):
            callers.setdefault(uses.removeprefix("./"), []).append(job_id)
    return callers


# The input a workflow several jobs of ci.yaml call reads to run, under each caller, the jobs of it
# for that caller and no other: ci-job-test.yaml holds `test` and `tooling-checks`, the two halves
# of what was one job, ci-job-envoy-e2e-local.yaml holds `envoy-e2e-local` for one caller and
# `envoy-refill-legs`, whose `if:` admits envoy-refill alone, for the other, and
# ci.yaml's job of each id passes its own id. A file that several jobs call and that holds no job
# named for any of them (dispatch-browser.yaml, which dispatch-browser, dispatch-browser-pr and
# dispatch-references call with a lane each) runs every job under every caller.
CALLER_INPUT = "job"


def caller_ifs(name: str) -> str:
    """The `if:` that runs a job of a file several ci.yaml jobs call under job `name` alone: the
    bare comparison of CALLER_INPUT with that id. No other form is read as admitting one caller,
    however GitHub would read it: a term beside the comparison, such as an `||`, could admit
    another."""
    return f"inputs.{CALLER_INPUT} == '{name}'"


def called_job_owners(callers: list, name: str, jobs: dict) -> list:
    """The ci.yaml jobs among `callers` that run job `name` of `jobs`, the jobs of the workflow they
    call. A file one job calls runs every job of it under that one. A file several call runs a job
    named for one of them under that one alone, since its `if:` admits only that caller's
    CALLER_INPUT (check_called_jobs holds both halves of that). Once the file holds a job named for
    any of its callers, so that each caller passes its own id, another job whose `if:` is one
    caller's caller_ifs runs under that caller alone too, as envoy-refill-legs runs under
    envoy-refill; any other job runs under every caller."""
    if len(callers) < 2:
        return list(callers)
    if name in callers:
        return [name]
    if any(caller in jobs for caller in callers):
        have_if = squash(str((jobs.get(name) or {}).get("if", "")))
        alone = [caller for caller in callers if have_if == caller_ifs(caller)]
        if alone:
            return alone
    return list(callers)


def check_called_jobs(documents: dict, problems: list[Annotation]) -> None:
    """A workflow several ci.yaml jobs call is read job by job: each job named for one of its
    callers, and each other job whose `if:` admits one of them alone, is read as that caller's
    alone (called_job_owners), so the rules that hold a job's go commands, its environment and its
    gated steps to its own gate hold it to that caller's. That reading is sound only while the job
    really runs under that caller alone. So, once the file holds a job named for any of its
    callers: each caller must have a job of the file that runs under it alone, one named for it or
    one whose `if:` admits it alone (envoy-refill's legs run under envoy-refill, which has no job
    named for it); a job named for a caller must carry exactly `inputs.job == '<its id>'`; and the
    caller must pass `job: <its own id>`. A job that ran under a second caller would run go commands
    and read files that caller's filter is never held to."""
    for path, callers in workflow_callers(documents[WORKFLOW]).items():
        if len(callers) < 2:
            continue
        called_jobs = (documents.get(path) or {}).get("jobs") or {}
        named = [name for name in callers if name in called_jobs]
        if not named:
            continue
        owners = {job: called_job_owners(callers, job, called_jobs) for job in called_jobs}
        for name in callers:
            want_if = caller_ifs(name)
            if name in called_jobs:
                have_if = squash(str((called_jobs[name] or {}).get("if", "")))
                if have_if != want_if:
                    problems.append(error(path, f"job {name} of {path}, which jobs {', '.join(callers)} of {WORKFLOW} all "
                                                f"call, carries `if: {have_if}`: give it `if: {want_if}`, so it runs under "
                                                f"job {name} alone, which is the one caller this check holds its steps to"))
            elif not any(owner == [name] for owner in owners.values()):
                problems.append(error(WORKFLOW, f"job {name} calls {path}, which holds jobs named for its other "
                                                f"callers ({', '.join(named)}) and no job that runs under {name} alone, so "
                                                f"no job of it runs under {name} that this check can hold to {name}'s gate; "
                                                f"give the file a job named {name} or one with `if: {want_if}`, or call "
                                                f"another file"))
                continue
            passed = str((((documents[WORKFLOW].get("jobs") or {}).get(name) or {}).get("with") or {}).get(CALLER_INPUT, ""))
            if passed != name:
                problems.append(error(WORKFLOW, f"job {name} calls {path}, which other jobs of this file call too, and "
                                                f"passes `{CALLER_INPUT}: {passed}`: pass `{CALLER_INPUT}: {name}`, so the "
                                                f"job of {path} named {name} is the one that runs under it"))


def workflow_documents(problems: list[Annotation]) -> dict:
    """ci.yaml and every workflow its jobs call, keyed by repository-relative path, ci.yaml
    first and the called ones in the order the jobs name them. A `uses:` naming a file this
    repository does not have is a problem of its own: the steps of that job are then nowhere,
    and every rule below would pass over them in silence."""
    documents = {WORKFLOW: load_repository_yaml(REPO / WORKFLOW) or {}}
    for path, job_id in called_workflows(documents[WORKFLOW]).items():
        if not (REPO / path).is_file():
            problems.append(error(WORKFLOW, f"job {job_id} calls {path}, which is not in the repository, "
                                            f"so the steps it runs are read by nothing here"))
            continue
        documents[path] = load_repository_yaml(REPO / path) or {}
    return documents


# ---------------------------------------------------------------- go list
GO_COMMAND = re.compile(r"\bgo\s+(?:-C\s+\S+\s+)?(?:test|vet|build|run|list|install|generate)\b")
FIELDS = ("Dir,ImportPath,ForTest,Standard,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,EmbedPatterns,"
          "TestEmbedPatterns,XTestEmbedPatterns,Error,Match")


@dataclass
class Session:
    """The go commands' environment and results. GOPROXY=off over an empty module cache: no
    download, no rewrite of a go.sum or go.work.sum, and the same answer on a warm machine as on a
    cold runner. A third-party package then fails to load, which loses nothing first-party
    (check-ci-filters.sh's header says why). The toolchain is the exception that cache cannot
    hold: `toolchain()` resolves it first, under the machine's own cache and proxy, with a `go env
    GOROOT` that writes nothing. GOGC=400: a listing's heap lives only as long as its command, and
    collecting it a quarter as often takes a sixth off the generation's processor time (48 to 40
    s on 4 processors) for a peak of about 230 MB in the largest listing, against 95."""

    problems: list[Annotation] = field(default_factory=list)
    cache: dict = field(default_factory=dict)
    toolchains: dict = field(default_factory=dict)
    tmp: str = ""
    # The future of the CompletedProcess of each run's listing start() began, by the key the cache
    # keeps the listing under, until listing() drops it once the answer is cached; the pool that
    # runs them, start_early()'s, None in every other session; and the lock that guards `early`
    # alone, which start() fills on the table's thread while listing() empties it on the walk's and
    # prefetch()'s threads.
    early: dict = field(default_factory=dict)
    kept: set = field(default_factory=set)
    pool: ThreadPoolExecutor | None = None
    lock: threading.Lock = field(default_factory=threading.Lock)
    early_ends: list = field(default_factory=list)

    def __post_init__(self):
        self.tmp = tempfile.mkdtemp(prefix="check-ci-filters-")
        atexit.register(shutil.rmtree, self.tmp, True)
        os.mkdir(f"{self.tmp}/modcache")

    def toolchain(self, workdir: str) -> str:
        """The go binary the module in `workdir` pins, resolved under the ambient environment.

        GOTOOLCHAIN=auto satisfies a `go` directive above the installed go by fetching that
        toolchain into GOMODCACHE, so the empty cache below would make every go command fetch it
        again and GOPROXY=off refuse: `toolchain not available`, and every closure unknown. CI
        never sees it, since setup-go installs the pinned version itself, but a developer's or an
        agent's machine on an older go does. So the toolchain is resolved once per module
        directory, with this machine's own GOMODCACHE and GOPROXY, and its own binary runs every
        go command below under GOTOOLCHAIN=local: the empty cache then holds modules alone, and a
        module pinning a toolchain this machine cannot resolve fails saying which go it wants
        rather than which download it could not make.
        """
        if workdir not in self.toolchains:
            root = subprocess.run(["go", "env", "GOROOT"], cwd=REPO / workdir,
                                  capture_output=True, text=True).stdout.strip()
            exe = Path(root) / "bin" / "go" if root else None
            self.toolchains[workdir] = str(exe) if exe and exe.is_file() else "go"
        return self.toolchains[workdir]

    def command(self, run_: Run, args: list) -> subprocess.CompletedProcess:
        """A go command of the run, run in this session's environment: what it printed and how it
        ended, which no problem reports yet (reported() does)."""
        env = dict(os.environ, GOPROXY="off", GOMODCACHE=f"{self.tmp}/modcache", GOFLAGS="",
                   GOWORK="", GOTOOLCHAIN="local", GOGC="400")
        env.update(dict(run_.env))
        if run_.race:
            env["CGO_ENABLED"] = "1"  # -race needs cgo
        return subprocess.run([self.toolchain(run_.workdir), *args], cwd=REPO / run_.workdir,
                              env=env, capture_output=True, text=True)

    def reported(self, run_: Run, args: list, result: subprocess.CompletedProcess) -> str:
        """The stdout of a go command of the run; its failure is a problem of this session."""
        if result.returncode != 0:
            self.problems.append(error(None, f"in {run_.workdir}, go {' '.join(args)} failed, so the closure of "
                                       f"{run_.why} is unknown: {' '.join(result.stderr.split())[:500]}"))
        return result.stdout

    def go(self, run_: Run, args: list) -> str:
        """The stdout of a go command of the run, run now; its failure is a problem of this session."""
        return self.reported(run_, args, self.command(run_, args))

    def overlay_args(self, run_: Run) -> list:
        """The -overlay flag of a run, its file named by what it replaces and written once, before
        any thread of a pool reads it: prefetch() writes every one before its pool starts, and
        start() builds its command's arguments, this flag among them, on the table's thread before
        it hands the command to its pool."""
        if not run_.overlay:
            return []
        name = hashlib.sha256(repr(run_.overlay).encode()).hexdigest()[:16]
        path = Path(self.tmp) / f"overlay-{name}.json"
        if not path.exists():
            path.write_text(json.dumps({"Replace": {str(REPO / a): str(REPO / b) for a, b in run_.overlay}}))
        return ["-overlay", str(path)]

    def listing_command(self, run_: Run) -> tuple:
        """(the cache key, the go list arguments) of the run's listing. `--` ends go's flags before
        the packages, so go reads a package that starts with `-` (a spec's selector can name one)
        as an import path, which it refuses, and never as a flag such as -toolexec, which names a
        program go runs."""
        args = ["list", "-e", f"-json={FIELDS}", "-deps"]
        if run_.mode in ("test", "vet"):
            args.append("-test")
        if run_.tags:
            args += ["-tags", run_.tags]
        if run_.race:
            args.append("-race")
        args += self.overlay_args(run_) + ["--", *run_.pkgs]
        return ("list", run_.workdir, run_.env, tuple(args)), args

    def listing(self, run_: Run) -> list:
        """`go list -deps` of the run, with -test for a run that compiles tests (test, vet). Kept
        by the command it runs, so Runs that differ only in a mode that asks the same listing (a
        test and a vet, a build and a run) share one. A listing start() began is taken from its
        future, and its failure becomes a problem of this session only now, when the walk asks it,
        as it would had the command run now; so the cache, like the problems, holds only what the
        walk asked."""
        key, args = self.listing_command(run_)
        if key not in self.cache:
            with self.lock:
                begun = self.early.get(key)
            result = begun.result() if begun is not None else self.command(run_, args)
            self.cache[key] = decode_stream(self.reported(run_, args, result))
            with self.lock:
                self.early.pop(key, None)
        return self.cache[key]

    def named(self, run_: Run) -> list:
        """The packages the run's command names, out of its listing: each entry go list matched to
        one of its patterns (Match), but the test variants -test adds of them (ForTest). These are
        the ones whose test files a test or vet compiles; a package reached only as a dependency
        matches no pattern. The same entries a `go list` without -deps prints, field for field,
        since every field read of them comes from the package's directory and build context."""
        return [pkg for pkg in self.listing(run_) if pkg.get("Match") and not pkg.get("ForTest")]

    def module_files(self, run_: Run) -> list:
        """go.work, go.work.sum and each bound module's go.mod and go.sum, or the one module's."""
        key = ("mod", run_.workdir, run_.env)
        if key not in self.cache:
            info = json.loads(self.go(run_, ["env", "-json", "GOWORK", "GOMOD"]) or "{}")
            reads = []
            gowork = info.get("GOWORK", "")
            if gowork and gowork != "off":
                why = f"the workspace of go commands in {run_.workdir} (go env GOWORK)"
                reads += [Read(rel(gowork), why), Read(rel(gowork + ".sum"), why)]
                work = json.loads(self.go(run_, ["work", "edit", "-json", gowork]) or "{}")
                for use in work.get("Use") or []:
                    moddir = (Path(gowork).parent / use["DiskPath"]).resolve()
                    reads += [Read(rel(str(moddir / name)), f"{why}, use {use['DiskPath']}") for name in ("go.mod", "go.sum")]
            elif info.get("GOMOD") and info["GOMOD"] != os.devnull:
                why = f"the module of go commands in {run_.workdir} (go env GOMOD)"
                reads += [Read(rel(info["GOMOD"]), why), Read(rel(str(Path(info["GOMOD"]).parent / "go.sum")), why)]
            self.cache[key] = [r for r in reads if r.glob]
        return self.cache[key]

    def start(self, run_: Run) -> None:
        """Begin the run's listing on the pool start_early() made, and return at once: run() calls
        it for each Run as the table declares it, so `go list` runs while the rest of the table
        loads rather than after it. Its arguments and its toolchain are resolved here, on the
        table's thread, so the pool's thread only runs the command: what it printed is decoded,
        and its failure reported, when the walk asks it (listing), since decoding on the pool's
        thread would hold the interpreter the table's load runs on. A listing already begun or
        answered is not begun again."""
        key, args = self.listing_command(run_)
        self.toolchain(run_.workdir)
        with self.lock:
            if key in self.cache or key in self.early:
                return
            self.early[key] = self.pool.submit(self._run_early, run_, args)

    def keep(self, run_: Run) -> None:
        """Mark the run's early listing as needed by an unskipped gate so a later skipped gate
        does not withdraw it."""
        key, _ = self.listing_command(run_)
        with self.lock:
            self.kept.add(key)

    def withdraw(self, run_: Run) -> bool:
        """Cancel a queued early listing of `run_` and drop it from `early`, unless an unskipped
        gate needs the same listing command; a future already running is left to finish."""
        key, _ = self.listing_command(run_)
        with self.lock:
            if key in self.kept:
                return False
            future = self.early.get(key)
            if future is None or not future.cancel():
                return False
            self.early.pop(key, None)
            return True

    def _run_early(self, run_: Run, args: list) -> subprocess.CompletedProcess:
        """Run an early listing's go command and record when it ended, so the step's phase log can
        show the window of the `go list -deps` commands begun while the table loaded."""
        result = self.command(run_, args)
        self.early_ends.append(time.monotonic())
        return result

    def prefetch(self, runs) -> int:
        """Run, at once, the go commands closure() asks of each of `runs` - its listings and its
        module files - so the walk that follows reads them from the cache. Each command is
        independent of the others and its answer is keyed by what it asks, so the cache holds
        what a run one after another would; the problems they raise are put in the order of
        their messages, which no scheduling moves. CI_FILTERS_JOBS bounds this pool, beside
        start_early()'s (default: the machine's processors, at most 8; 1 runs them one after
        another): a listing start() began is waited for here, not run again, but module_files()'s
        commands run beside the early listings still running, so up to twice that many go commands
        run at once. Returns the pool size."""
        jobs = go_jobs()
        tasks = []
        for r in dict.fromkeys(runs):
            tasks.append(lambda r=r: self.listing(r))
            tasks.append(lambda r=r: self.module_files(r))
        for r in dict.fromkeys(runs):
            self.toolchain(r.workdir)  # resolved once per directory, before any thread asks
            self.overlay_args(r)  # and each overlay written once, before any thread reads it
        before = len(self.problems)
        if jobs > 1:
            with ThreadPoolExecutor(max_workers=jobs) as pool:
                for future in [pool.submit(task) for task in tasks]:
                    future.result()
        else:
            for task in tasks:
                task()
        self.problems[before:] = sorted(dict.fromkeys(self.problems[before:]), key=lambda a: (str(a.file), a.message))
        return jobs


def go_jobs() -> int:
    """How many threads each of the two pools of go commands holds: start_early()'s, for the
    listings begun while the table loads, and prefetch()'s, for the walk's commands. It is
    CI_FILTERS_JOBS, by default the machine's processors, at most 8. prefetch()'s listings wait for
    those start_early()'s pool began, but its module_files() commands run beside the early listings
    still running, so up to twice that many go commands run at once until those end. A value of 1
    still runs every command one after another, and start_early() makes no pool then."""
    return int(os.environ.get("CI_FILTERS_JOBS") or min(8, os.cpu_count() or 1))


def background_priority() -> None:
    """Lower the calling thread's scheduling priority (nice 10), and so that of every command it
    starts, which inherits it. The threads that run commands while the table loads call it first
    (start_early's pool, ci_ts_listing.start's), so they take the processor time the table's load,
    one interpreter thread, leaves; .github/ci-notes/ci.md#the-changes-job-computes-its-filters-when-it-runs
    has the timings. PRIO_PROCESS takes a process id, which only Linux reads a thread's native id
    as: on macOS that id is a Mach thread's, so there, as on any system but Linux, it changes
    nothing, as it changes nothing where the system refuses."""
    if sys.platform.startswith("linux"):
        try:
            os.setpriority(os.PRIO_PROCESS, threading.get_native_id(), 10)
        except OSError:
            pass

# ---------------------------------------------------------------- phase timing
# The changes job's generate step prints one line per phase of its work, so a run's log shows
# where its 26-to-36 s go (dispatch://INFRA-5794, the architect's decision). PHASE_T0 is the start
# of the process that prints the lines, set by the driver (check-ci-filters.sh); each phase is
# recorded as (name, start, end) in time.monotonic() seconds, and phase_lines() renders them
# relative to PHASE_T0. It is instrumentation that adds no work the run waits on and leaves every
# output file unchanged.
PHASE_T0: float | None = None
PHASES: list = []
PHASES_LOCK = threading.Lock()


def record_phase(name: str, start: float, end: float) -> None:
    """Record a phase's wall-clock window for the step's log."""
    with PHASES_LOCK:
        PHASES.append((name, start, end))


def phase_lines() -> list:
    """Each recorded phase as a `ci-filters phase:` line, relative to PHASE_T0 and in start order;
    none until the driver sets PHASE_T0."""
    if PHASE_T0 is None:
        return []
    return [f"ci-filters phase: {name}: {end - start:.1f} s, from {start - PHASE_T0:.1f} s "
            f"to {end - PHASE_T0:.1f} s"
            for name, start, end in sorted(PHASES, key=lambda phase: phase[1])]


# The session whose pool begins each Run's `go list -deps` as run() declares it (start_early);
# None until check-ci-filters.sh arms it, so a module that only imports the table starts nothing.
EARLY: Session | None = None


def start_early() -> None:
    """Arm EARLY: check-ci-filters.sh calls it after this module's import and before the table's,
    in every mode, so each Run's `go list -deps` runs while the table loads; the other go commands
    run when the walk asks them. With CI_FILTERS_JOBS=1 nothing runs early, and every command runs
    when the walk asks it, one after another, as before."""
    global EARLY
    jobs = go_jobs()
    if jobs > 1 and EARLY is None:
        EARLY = Session(pool=ThreadPoolExecutor(max_workers=jobs, initializer=background_priority))


def early_progress() -> str | None:
    """How many listings start() began on EARLY and how many of them have finished, as one line
    of counts and no repository text, or None with EARLY not armed. check-ci-filters.sh asks it as
    the table's load ends, before the walk takes any of them, and prints it after the load's time."""
    if EARLY is None:
        return None
    with EARLY.lock:
        begun = list(EARLY.early.values())
    return (f"{len(begun)} go list -deps of the table's runs began while it loaded, "
            f"{sum(future.done() for future in begun)} of them done by then")


def stop_early() -> None:
    """Stop the pool start_early() made: the go commands no thread has taken yet are dropped, and
    one already running is waited for. check-ci-filters.sh calls it once, on every way out after
    start_early(), so a run that ends before the walk asked them (a table that failed to load among
    them) runs no more of them before it exits, and its second reading of the tree sees no command
    still writing."""
    if EARLY is not None:
        EARLY.pool.shutdown(wait=True, cancel_futures=True)


def rel(path: str) -> str | None:
    """A path as repository-relative text, or None outside the repository. The walk asks this of
    a few hundred package directories tens of thousands of times, so each answer is kept, keyed by
    the repository and, for a relative path, the directory it is read from: the tree does not
    change during a run (check-ci-filters.sh fails one that does)."""
    return resolved_rel(REPO, "" if os.path.isabs(path) else os.getcwd(), path)


@functools.lru_cache(maxsize=None)
def resolved_rel(repo: Path, cwd: str, path: str) -> str | None:
    real, root = os.path.realpath(os.path.join(cwd, path)), str(repo)
    if real == root:
        return "."
    return real[len(root) + 1:] if real.startswith(root + "/") else None


def embed_reads(dir_rel: str, patterns, why: str) -> list:
    """The files a package's //go:embed patterns read. A pattern without a wildcard reads the
    file it names, or the whole tree of the directory it names. A wildcard pattern - one holding
    `*`, `?`, `[` or `\\`, path.Match's metacharacters - reads what the go command embeds for it
    (cmd/go's resolveEmbed): each path it matches in the package's directory (embed_matches), a
    file alone and a directory as the files of its tree go:embed takes (embedded_tree). Read as
    `<dir>/*` it would count every file beside the embedded ones as read, the package's test files
    among them: a change to one of those alone would then select every job whose closure holds the
    package, and rule 17 could write no `!` pattern keeping a filter off it."""
    reads = []
    for pattern in patterns or []:
        everything = pattern.startswith("all:")
        pattern = pattern.removeprefix("all:")
        if any(c in pattern for c in "*?[\\"):
            for match in embed_matches(REPO / dir_rel, pattern):
                files = embedded_tree(match, everything) if match.is_dir() else [match]
                reads += [Read(f.relative_to(REPO).as_posix(), f"{why} (embed {pattern})") for f in files]
        elif (REPO / dir_rel / pattern).is_dir():
            reads.append(Read(f"{dir_rel}/{pattern}/**", f"{why} (embed {pattern})"))
        else:
            reads.append(Read(f"{dir_rel}/{pattern}", f"{why} (embed {pattern})"))
    return reads


def embed_matches(package: Path, pattern: str) -> list:
    """The paths a wildcard //go:embed pattern matches under a package's directory, as the go
    command finds them with filepath.Glob: one element of the pattern at a time, each matched
    against the sorted entries of every directory the elements before it matched - by path.Match
    (go_match_regex) where the element holds a metacharacter, and as that one name where it holds
    none. A `*` therefore never reaches into a subdirectory, where fnmatch's would. A pattern
    path.Match refuses matches nothing here; the go command refuses it too, so go list has already
    reported it and the check fails on that."""
    matched = [package]
    for element in pattern.split("/"):
        literal = not any(c in element for c in "*?[\\")
        regex = None if literal else go_match_regex(element)
        if not literal and regex is None:
            return []
        found = []
        for parent in matched:
            if not parent.is_dir():
                continue
            if literal:
                found += [parent / element] if os.path.lexists(parent / element) else []
            else:
                found += [parent / name for name in sorted(os.listdir(parent)) if regex.fullmatch(name)]
        matched = found
    return matched


def go_match_regex(element: str) -> re.Pattern | None:
    """One element of a //go:embed pattern as path.Match reads it, a regex over one name: `*` is
    any run of characters and `?` any one, `[...]` one character of the class and `[^...]` one
    outside it, each member a character or a `lo-hi` range (one whose ends are reversed holds
    nothing), and `\\` makes the character after it literal, in a class too. fnmatch reads these
    otherwise: its `*` crosses a `/`, `[!...]` is its negation and it has no escape. None for an
    element path.Match refuses."""
    out, index = "", 0
    while index < len(element):
        char, index = element[index], index + 1
        if char == "*":
            out += "[^/]*"
        elif char == "?":
            out += "[^/]"
        elif char == "\\":
            if index == len(element):
                return None
            out += re.escape(element[index])
            index += 1
        elif char == "[":
            negated = element.startswith("^", index)
            if negated:
                index += 1
            members, count = "", 0
            while not (element.startswith("]", index) and count):
                low, index = class_char(element, index)
                high = low
                if low is not None and element.startswith("-", index):
                    high, index = class_char(element, index + 1)
                if low is None or high is None:
                    return None
                if low <= high:
                    members += f"{re.escape(low)}-{re.escape(high)}"
                count += 1
            index += 1
            if members:
                out += f"[{'^' if negated else ''}{members}]"
            else:
                out += "[^/]" if negated else "(?!)"
        else:
            out += re.escape(char)
    return re.compile(out)


def class_char(element: str, index: int) -> tuple:
    """The character a member of a path.Match class starts with at index, a `\\` escaping it, and
    the index after it (path.Match's getEsc); None where path.Match refuses the class: a member
    that is a bare `-` or `]`, or a class the element ends inside."""
    if index >= len(element) or element[index] in "-]":
        return None, index
    if element[index] == "\\":
        index += 1
    if index + 1 >= len(element):
        return None, index
    return element[index], index + 1


# The names a module never carries, which go:embed passes over in a directory it walks whatever
# the pattern's prefix (cmd/go's isBadEmbedName).
VCS_DIRS = (".bzr", ".git", ".hg", ".svn")


def embedded_tree(top: Path, everything: bool) -> list:
    """The files go:embed takes from a directory a pattern matched: every regular file of its tree
    but, at every level below top, a name starting with `.` or `_` unless the pattern carries the
    `all:` prefix, a version-control directory, and a directory holding a go.mod, which is another
    module's. A symbolic link is no regular file, and the walk does not follow one. The go command
    also passes over a name module.CheckFilePath refuses, which this reads: that can only widen
    what a filter is held to, never narrow it."""
    def embeddable(name: str) -> bool:
        return name not in VCS_DIRS and (everything or not name.startswith((".", "_")))

    files = []
    for current, subdirs, names in os.walk(top):
        here = Path(current)
        subdirs[:] = sorted(s for s in subdirs if embeddable(s) and not os.path.exists(here / s / "go.mod"))
        files += [here / n for n in sorted(names)
                  if embeddable(n) and (here / n).is_file() and not (here / n).is_symlink()]
    return files


def test_build_files(listing: list) -> dict:
    """Per first-party package directory, the names of the files of its test build: what go list
    reports as TestGoFiles and XTestGoFiles, unioned over every entry naming that directory,
    since -test lists a package again as the variant its test binary compiles and as that
    binary's own main package. go list fills both fields from the directory scan whether or not
    the command asked for -test, so a build run's listing answers this too."""
    names: dict = defaultdict(set)
    for pkg in listing:
        d = rel(pkg["Dir"]) if pkg.get("Dir") else None
        if d is not None:
            names[d].update(pkg.get("TestGoFiles") or [], pkg.get("XTestGoFiles") or [])
    return names


def directory_reads(dir_rel: str, tests: set, why: str) -> list:
    """What a go command reads of a first-party package's directory: every file beside the
    source - the non-Go ones, which no other read names, included - minus the package's test
    files, which only a run that compiles them reads. It is `<dir>/*` while the package has
    none, and the names themselves once it has, since a glob cannot say "every file but these".

    The files left out are the test build's, which go list reports as TestGoFiles and
    XTestGoFiles, and every other `_test.go` file of the directory: one a build constraint keeps
    out of this listing is a test file of some other run's build - a `//go:build race` test of a
    package the race lane runs, a `natslive` one of the matrix - and go list reads its first
    lines here only to find that constraint. Counting it as a read of this run would say a job
    that compiles it nowhere must run on a change to it, which rule 17 could then not exclude:
    the 97 test files under a build constraint here would hold their unconstrained siblings in
    the gate filters that way, 4,566 generated patterns where the check today writes a few
    hundred, the number it prints on each run."""
    names, files = directory_entries(REPO / dir_rel)
    left_out = {name for name in names if name in tests or name.endswith(TEST_SUFFIX)}
    if not left_out:
        return [Read(f"{dir_rel}/*", why)]
    return [Read(f"{dir_rel}/{name}", why) for name in names if name not in left_out and name in files]


@functools.lru_cache(maxsize=None)
def directory_entries(directory: Path) -> tuple:
    """(the sorted names in a directory, those of them that are files), kept per directory: the
    walk reads one package directory once for each run that holds it, and the tree does not
    change during a run."""
    names = sorted(os.listdir(directory))
    return names, frozenset(name for name in names if (directory / name).is_file())


def pattern_dirs(run_: Run, tests: dict) -> list:
    """A `<root>/...` pattern reads every directory under root that holds .go files, to evaluate
    their build constraints, the packages it then excludes included; go_skips_dir says which are
    passed over. A directory's test files are left out here as they are everywhere outside a run
    that compiles them (closure below), and the run that does puts them back."""
    reads = []
    for pattern in run_.pkgs:
        if not pattern.endswith("..."):
            continue
        root = (REPO / run_.workdir / pattern.removesuffix("...").rstrip("/")).resolve()
        for d in go_directories(root):
            reads += directory_reads(d, tests[d], f"{run_.why} (the pattern {pattern} reads the directory's .go files)")
    return reads


@functools.lru_cache(maxsize=None)
def go_directories(root: Path) -> tuple:
    """The directories a `<root>/...` pattern reads, repository-relative: each under root that
    holds a .go file, but those go_skips_dir passes over. Kept per root, as directory_entries is."""
    found = []
    for current, subdirs, names in os.walk(root):
        here = Path(current)
        subdirs[:] = [s for s in subdirs if not go_skips_dir(here, s)]
        if any(n.endswith(".go") for n in names):
            found.append(rel(current))
    return tuple(found)



def closure(session: Session, rules: dict, run_: Run, seen: set) -> list:
    """Every Read the go command reads, with the closures of the go commands its tests start.

    A package's test files - what go list reports as TestGoFiles and XTestGoFiles, their
    TestEmbedPatterns and XTestEmbedPatterns, and, for a run that runs them, its testdata and
    the RULES rows keyed on them - are read by a run whose go list ran over that package itself
    in test or vet mode, which are the modes that compile them. A run that merely holds the
    package in its closure, as a dependency or as something it builds, reads the files of its
    non-test build instead: its GoFiles, its CgoFiles, its EmbedPatterns and whatever else sits
    beside them in the directory. So a change to a _test.go file selects the jobs that compile
    that file and no others."""
    if run_ in seen:
        return []
    seen.add(run_)
    reads = build_reads(session, rules, run_, seen)
    if run_.mode in ("test", "vet"):
        # The packages the command names, which are the ones whose test files it compiles: a
        # package reached only as a dependency is in the listing build_reads walks and not among
        # these.
        for pkg in session.named(run_):
            reads += tested_reads(session, rules, run_, pkg, seen)
    return reads


def build_reads(session: Session, rules: dict, run_: Run, seen: set) -> list:
    """The part of a run's closure every package it names shares: the module files, what a
    `<root>/...` pattern reads, the overlay's replacements, and for each first-party package of
    its `go list -deps` its directory's files but the test files, its embedded files and, for a
    run that runs tests, the RULES rows keyed on its non-test sources."""
    listed = session.listing(run_)
    tests = test_build_files(listed)
    reads = list(session.module_files(run_)) + pattern_dirs(run_, tests)
    reads += [Read(b, f"{run_.why} (the overlay's replacement for {a})") for a, b in run_.overlay]
    dirs = set()
    for pkg in listed:
        if pkg.get("Standard") or not pkg.get("Dir"):
            continue
        d = rel(pkg["Dir"])
        if d is None:
            continue  # the module cache: third-party code
        load_error = (pkg.get("Error") or {}).get("Err", "")
        if load_error and "build constraints exclude" not in load_error:
            session.problems.append(error(None, f"{d}: go list cannot load {pkg.get('ImportPath')} for {run_.why}, so "
                                              f"its imports are unknown: {' '.join(load_error.split())[:300]}"))
        if (REPO / d).is_dir() and d not in dirs:
            dirs.add(d)
            reads += directory_reads(d, tests[d], f"{run_.why} (go list -deps)")
        reads += embed_reads(d, pkg.get("EmbedPatterns"), run_.why)
        if run_.mode == "test" and not pkg.get("ForTest"):
            for name in (pkg.get("GoFiles") or []) + (pkg.get("CgoFiles") or []):
                reads += apply_rules(session, rules, f"{d}/{name}", seen)
    return reads


def tested_reads(session: Session, rules: dict, run_: Run, pkg: dict, seen: set) -> list:
    """The part of a test or vet run's closure one package it names (pkg, an entry of
    session.named) adds: its test files and their embedded files, and for a run that runs them
    its testdata and the RULES rows keyed on its test files - the //ci:reads, //ci:reads-set and
    //ci:builds lines of each, a //ci:builds line's own closure with it."""
    d = rel(pkg["Dir"]) if pkg.get("Dir") else None
    if d is None:
        return []
    test_files = (pkg.get("TestGoFiles") or []) + (pkg.get("XTestGoFiles") or [])
    reads = [Read(f"{d}/{name}", f"{run_.why} (tests)") for name in test_files]
    embeds = (pkg.get("TestEmbedPatterns") or []) + (pkg.get("XTestEmbedPatterns") or [])
    reads += embed_reads(d, embeds, f"{run_.why} (tests)")
    if run_.mode == "test":
        if (REPO / d / "testdata").is_dir():
            reads.append(Read(f"{d}/testdata/**", f"{run_.why} (the testdata of a package it tests)"))
        for name in test_files:
            reads += apply_rules(session, rules, f"{d}/{name}", seen)
    return reads


def apply_rules(session: Session, rules: dict, source: str, seen: set) -> list:
    reads = []
    for action in rules.get(source, ()):
        reads += closure(session, rules, action, seen) if isinstance(action, Run) else [action]
    return reads


# Paths opened solely to decide listing_skipped (go.work and go.mod files): subtracted from OPENED
# in engine_inputs() so skipping a redundant listing does not alter gen.yaml.inputs or make a
# go.mod/go.work edit trigger base-tree filter generation.
SKIP_OPENED: list = []
_SKIP_STATE: tuple | None = None


def _read_text_for_skip(path: Path) -> str | None:
    """Read a go.work or go.mod for listing_skipped without counting the open in engine_inputs()."""
    raw = str(path)
    SKIP_OPENED.append(raw)
    try:
        with open(raw, encoding="utf-8", errors="replace") as handle:
            return handle.read()
    except OSError:
        return None


def _tokenize_go_mod_line(line: str) -> list | None:
    """Tokenize one line of a go.work or go.mod file, stripping // comments and unquoting strings;
    returns None on a malformed string."""
    tokens: list = []
    i, n = 0, len(line)
    while i < n:
        c = line[i]
        if c in " \t\r\n":
            i += 1
        elif c == "/" and i + 1 < n and line[i + 1] == "/":
            break
        elif c in "()":
            tokens.append(c)
            i += 1
        elif c == '"':
            i += 1
            chars = []
            while i < n and line[i] != '"':
                if line[i] == "\\":
                    i += 1
                    if i >= n:
                        return None
                    esc = line[i]
                    if esc in ('"', "\\", "/"):
                        chars.append(esc)
                    elif esc == "n":
                        chars.append("\n")
                    elif esc == "t":
                        chars.append("\t")
                    elif esc == "r":
                        chars.append("\r")
                    else:
                        return None
                else:
                    chars.append(line[i])
                i += 1
            if i >= n:
                return None
            i += 1
            tokens.append("".join(chars))
        elif c == "`":
            end = line.find("`", i + 1)
            if end < 0:
                return None
            tokens.append(line[i + 1:end])
            i = end + 1
        else:
            start = i
            while i < n and line[i] not in " \t\r\n()" and not (line[i] == "/" and i + 1 < n and line[i + 1] == "/"):
                i += 1
            tokens.append(line[start:i])
    return tokens


def _parse_go_directives(text: str) -> tuple | None:
    """Parse `use` paths and local-path `replace` targets from a go.work or go.mod file.
    Returns (uses, local_replaces), or None if a directive cannot be parsed cleanly."""
    uses: list = []
    replaces: list = []
    block: str | None = None

    def handle(kind: str, rest: list) -> bool:
        if kind == "use":
            if len(rest) != 1:
                return False
            uses.append(rest[0])
            return True
        if kind == "replace":
            if "=>" not in rest:
                return False
            arrow = rest.index("=>")
            left, right = rest[:arrow], rest[arrow + 1:]
            if len(left) not in (1, 2) or len(right) not in (1, 2):
                return False
            if len(right) == 1:
                replaces.append(right[0])
            return True
        return True

    for line in text.splitlines():
        tokens = _tokenize_go_mod_line(line)
        if tokens is None:
            return None
        if not tokens:
            continue
        if block is None:
            if len(tokens) == 2 and tokens[1] == "(":
                block = tokens[0]
            elif len(tokens) >= 3 and tokens[1] == "(" and tokens[-1] == ")":
                if not handle(tokens[0], tokens[2:-1]):
                    return None
            elif "(" in tokens or ")" in tokens:
                return None
            else:
                if not handle(tokens[0], tokens[1:]):
                    return None
        else:
            if tokens == [")"]:
                block = None
            elif tokens[-1] == ")":
                if len(tokens) > 1 and not handle(block, tokens[:-1]):
                    return None
                block = None
            elif "(" in tokens or ")" in tokens:
                return None
            else:
                if not handle(block, tokens):
                    return None
    if block is not None:
        return None
    return uses, replaces


def _listing_scope(run_: Run) -> tuple | None:
    """(sorted repository-relative directories, go.work relative path or None) bounding every
    repository file `closure()` can yield for an eligible vet/build Run, or None if the Run is not
    eligible or its scope cannot be bounded inside REPO without running go."""
    if run_.mode not in ("vet", "build") or run_.overlay or not run_.pkgs:
        return None
    env_map = dict(run_.env)
    if env_map.get("GO111MODULE") == "off":
        return None
    for var in ("GOFLAGS", "GOMODCACHE", "GOROOT", "GOPATH", "GOENV"):
        if env_map.get(var):
            return None
    workdir_path = (REPO / run_.workdir).resolve()
    if rel(str(workdir_path)) is None or not workdir_path.is_dir():
        return None
    gowork_env = env_map.get("GOWORK", "")
    gowork: Path | None = None
    if gowork_env == "off":
        gowork = None
    elif gowork_env and gowork_env != "auto":
        if not os.path.isabs(gowork_env):
            return None
        candidate = Path(gowork_env).resolve()
        if rel(str(candidate)) is None or not candidate.is_file():
            return None
        gowork = candidate
    else:
        current = workdir_path
        while True:
            candidate = current / "go.work"
            if candidate.is_file():
                gowork = candidate
                break
            if current == REPO or current.parent == current:
                break
            current = current.parent
        if gowork is None:
            # Go walks past REPO up to the filesystem root; an external go.work would apply.
            ancestor = REPO.parent
            while True:
                if (ancestor / "go.work").is_file():
                    return None
                if ancestor.parent == ancestor:
                    break
                ancestor = ancestor.parent
    if gowork is not None:
        gowork_rel = rel(str(gowork))
        if gowork_rel is None:
            return None
        work_text = _read_text_for_skip(gowork)
        parsed = _parse_go_directives(work_text) if work_text is not None else None
        if parsed is None or not parsed[0]:
            return None
        uses, work_replaces = parsed
        main_modules = [(gowork.parent / u).resolve() for u in uses]
        extra_dirs = [(gowork.parent / t).resolve() for t in work_replaces]
        if (gowork.parent / "vendor").is_dir():
            extra_dirs.append((gowork.parent / "vendor").resolve())
    else:
        gowork_rel = None
        mod_dir: Path | None = None
        current = workdir_path
        while True:
            if (current / "go.mod").is_file():
                mod_dir = current
                break
            if current == REPO or current.parent == current:
                break
            current = current.parent
        if mod_dir is None:
            return None
        main_modules = [mod_dir]
        extra_dirs = []
    for mod_dir in main_modules:
        if rel(str(mod_dir)) is None or not (mod_dir / "go.mod").is_file():
            return None
        mod_text = _read_text_for_skip(mod_dir / "go.mod")
        parsed = _parse_go_directives(mod_text) if mod_text is not None else None
        if parsed is None:
            return None
        extra_dirs.extend((mod_dir / t).resolve() for t in parsed[1])
    dir_rels_set: set = set()
    for directory in main_modules + extra_dirs:
        d_rel = rel(str(directory))
        if d_rel is None or not directory.is_dir():
            return None
        dir_rels_set.add(d_rel)
    dir_rels = tuple(sorted(dir_rels_set))
    for pattern in run_.pkgs:
        if not (pattern in (".", "..") or pattern.startswith(("./", "../"))):
            return None
        if "..." in pattern:
            if pattern == "./...":
                base = "."
            elif pattern == "../...":
                base = ".."
            elif pattern.endswith("/...") and "..." not in pattern[:-4]:
                base = pattern[:-4]
            else:
                return None
        else:
            base = pattern
        target_rel = rel(str((workdir_path / base).resolve()))
        if target_rel is None or not any(under(target_rel, d) for d in dir_rels):
            return None
    return dir_rels, gowork_rel


def _skip_state(expander: Expander | None = None):
    """Lazily built repository file list, Expander and caches shared across listing_skipped calls
    (at table load and in the walk) and check(), keyed on REPO and TREE_FILES."""
    global _SKIP_STATE
    if TREE_FILES is not None:
        key = (REPO, "tree", id(TREE_FILES))
    elif expander is not None:
        key = (REPO, "expander", id(expander))
    else:
        key = None
    if key is not None and _SKIP_STATE is not None and _SKIP_STATE[0] == key:
        return _SKIP_STATE[1:]
    if TREE_FILES is not None:
        raw_tree = TREE_FILES
        files = sorted({f for f in raw_tree if f and (REPO / f).is_file()})
        exp = expander if expander is not None else Expander(files)
    elif expander is not None:
        raw_tree = expander.files
        files = expander.files
        exp = expander
    else:
        raw_tree = git_files()
        files = sorted({f for f in raw_tree if f and (REPO / f).is_file()})
        exp = Expander(files)
    state = (files, exp, raw_tree, {}, {}, {}, {}, {})
    if key is not None:
        _SKIP_STATE = (key, *state)
    return state


def listing_skipped(g: Gate, run_: Run, expander: Expander | None = None) -> bool:
    """Whether `go list -deps` of `run_` for gate `g` can be skipped because every repository file
    its closure could yield is already among `g.reads`. Only vet and build runs without an overlay
    are eligible; test runs apply RULES and testdata and are never skipped. Cached so gate(),
    gate_read_sets() and reads_inside_module() agree."""
    if run_.mode not in ("vet", "build") or run_.overlay:
        return False
    files, default_exp, raw_tree, scope_cache, superset_cache, symlink_cache, declared_cache, skip_cache = _skip_state(expander)
    exp = expander if expander is not None else default_exp
    decision_key = (g.reads, run_.workdir, run_.pkgs, run_.mode, run_.env, run_.overlay)
    cached = skip_cache.get(decision_key)
    if cached is not None:
        return cached
    scope_key = (run_.workdir, run_.pkgs, run_.mode, run_.env, run_.overlay)
    if scope_key not in scope_cache:
        scope_cache[scope_key] = _listing_scope(run_)
    scope = scope_cache[scope_key]
    if scope is None:
        skip_cache[decision_key] = False
        return False
    dir_rels, gowork_rel = scope
    if scope not in superset_cache:
        sup = {f for f in files if any(under(f, d) for d in dir_rels)}
        if gowork_rel is not None:
            if gowork_rel in exp.known:
                sup.add(gowork_rel)
            if f"{gowork_rel}.sum" in exp.known:
                sup.add(f"{gowork_rel}.sum")
        superset_cache[scope] = frozenset(sup)
    sup = superset_cache[scope]
    if g.reads not in declared_cache:
        declared_cache[g.reads] = frozenset().union(*(read_files(read, exp) for read in g.reads))
    if not sup <= declared_cache[g.reads]:
        skip_cache[decision_key] = False
        return False
    if scope not in symlink_cache:
        contained = True
        for f in sup:
            p = REPO / f
            if p.is_symlink():
                target = rel(str(p))
                if target is None or target not in sup:
                    contained = False
                    break
        if contained:
            for f in raw_tree:
                if f and f not in sup and any(under(f, d) for d in dir_rels):
                    p = REPO / f
                    if p.is_symlink():
                        target = rel(str(p))
                        if target is None or not any(under(target, d) for d in dir_rels):
                            contained = False
                            break
        symlink_cache[scope] = contained
    answer = symlink_cache[scope]
    skip_cache[decision_key] = answer
    return answer


GO_FILE_NAMES = ("go.mod", "go.sum", "go.work", "go.work.sum")


def own_workspace_modules(files: list) -> list:
    """Each module with a workspace of its own: a directory other than the root that holds both a
    go.mod and a go.work and lies under no other module's directory (packages/envoy/infra holds
    both but lies under packages/envoy, so it is none). go reads such a module only for a command
    run in its workspace, which its own go.work makes the one inside it, or in a workspace whose
    go.work uses it."""
    held = defaultdict(set)
    for f in files:
        if os.path.basename(f) in ("go.mod", "go.work"):
            held[os.path.dirname(f)].add(os.path.basename(f))
    modules = {d for d, names in held.items() if "go.mod" in names}
    return sorted(d for d, names in held.items()
                  if d and names == {"go.mod", "go.work"}
                  and not any(other == "" or d.startswith(other + "/") for other in modules - {d}))


def modules_left_out(files: list, own_modules: list, workdir: str, text: str) -> frozenset:
    """The modules of own_modules (own_workspace_modules: each module with a workspace of its own)
    that a go command this check does not reduce cannot read: each that is not `workdir`, the
    directory its Run declares, nor a directory above it, whose last path element (which its path
    holds too) `text` does not hold, and whose last path element no go.work outside it holds, so
    that no other workspace uses it. `text` is the command and all that can move it: its step's
    directory, the env and defaults around it, the steps up to it and its script, or a script's
    whole text and the steps of each job that may run it. A module named anywhere in it is kept, so
    a move into one by name widens what the command reads. A move that reaches one without its name
    (a glob such as `cd ../t*`, or a path the command builds as it runs) is the one move that reads
    files this check counts as unread: the exception trades that for not counting every go command
    of the repository as reading the module, which only its own Runs read."""
    here = clean_dir(os.path.normpath(workdir))
    works = [f for f in files if os.path.basename(f) == "go.work"]
    out = set()
    for module in own_modules:
        name = os.path.basename(module)
        if here == module or here.startswith(module + "/") or name in text:
            continue
        if any(name in read_repository_text(REPO / w) for w in works if not w.startswith(module + "/")):
            continue
        out.add(module)
    return frozenset(out)


def module_trees_and_go_files(files: list, left_out: frozenset) -> list:
    """What a claimed command this check does not reduce counts as reading: every file under the
    directory of every Go module (each directory holding a go.mod, nested ones included: testdata,
    embedded files and all), every .go file anywhere, and every go.mod, go.sum, go.work and
    go.work.sum, the root's included, less every file under each module of left_out, the modules
    with a workspace of their own that modules_left_out gives for the command. A cd, `go -C` or
    any other move of the command then widens what it reads, but for a move into a module of
    left_out that does not name it (modules_left_out)."""
    modules = {os.path.dirname(f) for f in files if os.path.basename(f) == "go.mod"}
    prefixes = tuple(module + "/" for module in left_out)

    def in_module(path: str) -> bool:
        parent = os.path.dirname(path)
        while parent not in modules:
            if not parent:
                return False
            parent = os.path.dirname(parent)
        return True

    return [f for f in files if not f.startswith(prefixes)
            and (f.endswith(".go") or os.path.basename(f) in GO_FILE_NAMES or in_module(f))]


# ---------------------------------------------------------------- files and filters
# The files git listed under the repository before the engine was imported (check-ci-filters.sh's
# first reading of the tree), or None where nothing read them first.
TREE_FILES: list | None = None


def repo_files() -> list:
    """Tracked files and untracked ones git does not ignore, so an uncommitted new file counts
    and a build output, which no diff ever carries, does not. They are the ones git listed before
    the engine was imported (TREE_FILES), where check-ci-filters.sh read them: go commands run while
    the table loads (start_early), and a file one of them wrote, which that run then fails for,
    would otherwise count among them. Where nothing read them first, git lists them now."""
    files = TREE_FILES if TREE_FILES is not None else git_files()
    return sorted({f for f in files if f and (REPO / f).is_file()})


def git_files() -> list:
    """The tracked files and the untracked ones git does not ignore, as `git ls-files` lists them
    now, split at each NUL it ends a name with, so an empty name is among them."""
    out = []
    for extra in ([], ["--others", "--exclude-standard"]):
        result = subprocess.run(["git", "ls-files", "-z", *extra], cwd=REPO, capture_output=True)
        if result.returncode != 0:
            raise RepositoryInputError(
                repository_path(REPO),
                RuntimeError(f"git ls-files failed in {REPO}: {os.fsdecode(result.stderr).strip()}"),
            )
        out += os.fsdecode(result.stdout).split("\0")
    return out



class Expander:
    """The files each glob of a filter or a declared read names. A glob's answer is kept: the
    repository's files do not change during a run, and the three rules that expand patterns -
    check_dead_patterns, the per-gate loop and check_dead_gate_patterns - ask for the same ones.
    An answer is shared with every caller, so none of them may change the list it is given."""

    def __init__(self, files: list):
        self.files = files
        self.known = set(files)
        self.by_parent = defaultdict(list)
        for f in files:
            self.by_parent[os.path.dirname(f)].append(f)
        # A glob's every match starts with its text before the first `*`, `?` or `[`, which
        # glob_regex reads as itself, and the files that start with it are one run of these.
        self.ordered = sorted(files)
        self.position = {f: i for i, f in enumerate(files)}
        self.expanded: dict = {}

    def expand(self, glob: str) -> list:
        found = self.expanded.get(glob)
        if found is None:
            found = self.expanded[glob] = self.sweep(glob)
        return found

    def sweep(self, glob: str) -> list:
        if glob.endswith("/*") and not any(c in glob[:-2] for c in "*?["):
            return list(self.by_parent.get(glob[:-2], []))
        if not any(c in glob for c in "*?["):
            return [glob] if glob in self.known else []
        regex, prefix = glob_regex(glob), re.split(r"[*?\[]", glob, maxsplit=1)[0]
        found = []
        for index in range(bisect.bisect_left(self.ordered, prefix), len(self.ordered)):
            f = self.ordered[index]
            if not f.startswith(prefix):
                break
            if regex.fullmatch(f):
                found.append(f)
        return sorted(found, key=self.position.__getitem__)


class Selection:
    """The files a filter selects, in the repository's own order, computed once per filter: rule
    15 (check_tag_runs), rule 9's second direction and rule 17 ask, through tag_step_files, for
    the same TAG_RUNS filters this check computes no read set for, and a sweep is a covers() call
    per file of the repository. An answer is shared with every caller, so none of them may change
    the list it is given."""

    def __init__(self, filters: dict, quantifiers: dict, files: list):
        self.filters, self.quantifiers, self.files = filters, quantifiers, files
        self.selected: dict = {}

    def of(self, name: str) -> list:
        found = self.selected.get(name)
        if found is None:
            matcher = PathsFilter(self.filters[name], self.quantifiers[name])
            found = self.selected[name] = [f for f in self.files if matcher.covers(f)]
        return found


def flatten(value) -> list:
    """A filter's patterns, an anchor's nested list flattened into it as dorny/paths-filter does."""
    if isinstance(value, str):
        return [value]
    if isinstance(value, list):
        return [p for item in value for p in flatten(item)]
    if isinstance(value, dict):  # the change-type form: {added|modified|...: pattern(s)}
        return [p for item in value.values() for p in flatten(item)]
    return []


# Where every filter of the changes job is. No file of the repository holds them: the changes job
# computes them when it runs (`check-ci-filters.sh generate`, through GENERATE_SCRIPT, which falls
# open to selecting every job when that fails) into the runner's temporary directory, and its one
# dorny/paths-filter step hands the action that path (rule 21 refuses any other input). This check
# computes the same filters in the same run of the engine and reads them from memory, so the file
# and every rule here are one computation. GENERATED_FILE is how this check's refusals name it.
GENERATED_INPUT = "${{ runner.temp }}/ci-filters.yaml"
GENERATED_FILE = "the generated filters (check-ci-filters.sh generate)"
GENERATE_SCRIPT = ".github/scripts/ci-filters-generate.sh"
GENERATE_RUN = f'{GENERATE_SCRIPT} "$RUNNER_TEMP/ci-filters.yaml"'
# The first line of a filters file GENERATE_SCRIPT wrote because the computation failed: every
# filter `'**'`, so every job runs. A reader of the file (check-ts-filters.sh,
# check-image-trigger-paths.sh) refuses one, since it holds nothing to check a filter against.
FAIL_OPEN_HEAD = "# FAIL-OPEN:"
# The file the generate mode writes beside its output: per Go package a test run of a gate tests,
# what the computation attributes to that package's tests (package_attribution), which
# .github/scripts/go-test-trace.sh's records are held to by this file's reads-check mode.
PACKAGES_SUFFIX = ".packages.json"


def filter_input_steps(job: dict) -> list:
    """The dorny/paths-filter steps of one job."""
    return [step for step in (job.get("steps") or [])
            if isinstance(step, dict) and str(step.get("uses", "")).startswith("dorny/paths-filter")]


def reads_generated_file(step: dict) -> bool:
    """Whether a paths-filter step hands the action exactly GENERATED_INPUT, as a plain scalar.
    dorny/paths-filter v4.0.3 takes its `filters` input as the path of a file when the text holds
    no newline and no colon, and as inline YAML otherwise (src/main.ts, isPathInput); the
    expression evaluates to a path with neither, so it is the one form admitted."""
    return (step.get("with") or {}).get("filters") == GENERATED_INPUT


def changes_quantifier(document: dict, problems: list[Annotation]) -> str:
    """The predicate-quantifier the changes job's paths-filter step reads the generated filters
    under. A step that does not hand the action the generated file is rule 21's refusal and is
    passed over here; two that read it under different quantifiers would make one filter mean two
    things, which is refused. "" when no step reads it under one quantifier this check models."""
    steps = filter_input_steps((document.get("jobs") or {}).get("changes") or {})
    if not steps:
        problems.append(error(WORKFLOW, "no changes job with a dorny/paths-filter step"))
        return ""
    declared = set()
    for step in steps:
        if not reads_generated_file(step):
            continue
        quantifier = str((step.get("with") or {}).get("predicate-quantifier", "some"))
        if quantifier not in PathsFilter.QUANTIFIERS:
            problems.append(error(WORKFLOW, f"the changes job's paths-filter step {step.get('id')} has "
                                             f"predicate-quantifier {quantifier}, which this check does not model"))
            continue
        declared.add(quantifier)
    if len(declared) != 1:
        if declared:
            problems.append(error(WORKFLOW, f"the changes job's paths-filter steps read {GENERATED_FILE} under "
                                            f"predicate-quantifier {' and '.join(sorted(declared))}, so one filter of "
                                            f"it means two things; give every such step the same quantifier"))
        return ""
    return declared.pop()


def check_filter_inputs(workflows: dict, problems: list[Annotation]) -> None:
    """Rule 21: every dorny/paths-filter step of every workflow of .github/workflows hands the
    action exactly GENERATED_INPUT, and the job that holds it writes that file first, in a step
    whose run: is exactly GENERATE_RUN. Every filter is computed into that file, so a filter
    written into a workflow's own text, or a file nothing wrote, would gate its job on patterns no
    rule here computed, and nothing would say so."""
    for path, document in workflows.items():
        jobs = document.get("jobs") if isinstance(document, dict) else None
        for job_id, job in (jobs if isinstance(jobs, dict) else {}).items():
            job = job if isinstance(job, dict) else {}
            steps = [s for s in job.get("steps") or [] if isinstance(s, dict)]
            for step in filter_input_steps(job):
                if not reads_generated_file(step):
                    problems.append(error(path, f"the paths-filter step {step_label(step)} of job {job_id} passes a "
                                                f"`filters` input that is not exactly {GENERATED_INPUT}; every filter is "
                                                f"computed into that file, so one declared anywhere else is computed by "
                                                f"no rule of this check and gates its job on whatever it says, unread"))
                    continue
                before = steps[:steps.index(step)]
                if not any(str(s.get("run", "")).strip() == GENERATE_RUN for s in before):
                    problems.append(error(path, f"the paths-filter step {step_label(step)} of job {job_id} reads "
                                                f"{GENERATED_INPUT}, and no step before it runs `{GENERATE_RUN}`, which "
                                                f"writes that file, so the step reads a file nothing wrote"))


# A `steps.<id>.outputs.<name>` of an output of the changes job: which step's verdict it hands on.
STEP_OUTPUT_REF = re.compile(r"steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)")
# The every-job term every output carries
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
# the changes job's scope step writes every_job, which is no filter's verdict and the one other
# step output an output may read. ci-router-outputs.test.sh runs that step and holds what it
# selects; this rule holds that the job has the step and that every output reads it.
SCOPE_STEP_ID = "scope"
SCOPE_OUTPUT = "every_job"
# How every output of the changes job but REF_OUTPUT opens; then `'true' ||` its own term, or
# filter_verdicts' `'{}' ||` the filter step's outputs as JSON.
EVERY_JOB_TERM = f"${{{{ steps.{SCOPE_STEP_ID}.outputs.{SCOPE_OUTPUT} && "
# The scope step's other output, two_builds_alone: true on a dispatch that names the two-build
# job's previous build (ci.yaml's two-builds-previous input), which runs that job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
# The two outputs that select the job and its Go step may read it, and only as their second term,
# right after the every-job term; ci-router-outputs.test.sh holds what such a dispatch selects.
TWO_BUILDS_OUTPUT = "two_builds_alone"
TWO_BUILDS_OUTPUTS = ("dispatch_two_builds", "dispatch_two_builds_go")
TWO_BUILDS_TERM = f"{EVERY_JOB_TERM}'true' || steps.{SCOPE_STEP_ID}.outputs.{TWO_BUILDS_OUTPUT} && 'true' || "


def handed_on(document: dict) -> set:
    """The filters an output of the changes job hands on: every `<name>` of a
    `steps.<a paths-filter step>.outputs.<name>` its outputs read."""
    job = (document.get("jobs") or {}).get("changes") or {}
    filter_steps = {str(s.get("id", "")) for s in filter_input_steps(job)}
    return {name for expression in (job.get("outputs") or {}).values()
            for step_id, name in STEP_OUTPUT_REF.findall(str(expression)) if step_id in filter_steps}


def check_output_steps(document: dict, filters: dict, problems: list[Annotation]) -> None:
    """Rule 19: every `steps.<id>.outputs.<name>` an output of the changes job hands on must name
    the job's dorny/paths-filter step and a filter of the generated file. Such an output is empty
    on every run otherwise, which reads as a filter that never matched. A reference to a
    paths-filter step that reads no generated file is passed over here, since rule 21 refuses that
    step. REF_OUTPUT is no filter's verdict: check_ci_ok holds it and the one step that writes it.
    Nor is the every-job term's SCOPE_STEP_ID.SCOPE_OUTPUT, which a step of the job must write,
    and which an output may read only beside a filter's verdict. The job must have that step, one
    of id SCOPE_STEP_ID that is no paths-filter step, and every output but REF_OUTPUT opens with
    EVERY_JOB_TERM: an output that does not, an older `github.event_name == 'workflow_dispatch' &&
    'true'` term among them, selects its job on every dispatch of a branch, or leaves it off
    main's, and a job without the step has no term to open its outputs with. Both are refused
    here; no other rule of this check sees them. The scope step's TWO_BUILDS_OUTPUT is no filter's
    verdict either: the outputs TWO_BUILDS_OUTPUTS may read it, as the term TWO_BUILDS_TERM opens
    them with, and any other read of it is refused, since it would select another job on a
    dispatch that runs the two-build job alone.

    LIST_OUTPUT reads `steps.filter.outputs.changes`, the action's own list of the filters that
    matched, which no filter names: it is held here to exactly LIST_OUTPUT_VALUE instead, since a
    list that is not `all` on a run whose filter step is skipped, or on one whose filters fell
    open, skips there every step it gates, and one that is `all` on every dispatch (#5309's
    `github.event_name == 'workflow_dispatch'` term) runs every step on a dispatch of a branch
    whose diff reaches few. The fall-open term reads the generate step's every_filter output, so
    the job must have that step: one of id GENERATE_STEP_ID that runs GENERATE_RUN.

    No filter may have a name the action writes another output under: `changes`, its list, and
    `<filter>_count` and `<filter>_files`, each other filter's count and (under list-files) files
    (src/main.ts, exportResults, at the pinned v4.0.3). The action would write two values under one
    name, and the output would hand on whichever it wrote last. GENERATE_SCRIPT's fallback file
    also leaves out `changes`, so a job gated on a filter of that name would be skipped there."""
    job = (document.get("jobs") or {}).get("changes") or {}
    steps = job.get("steps") or []
    ids = [str(s.get("id", "")) for s in steps if s.get("id")]
    filter_steps = {str(s.get("id", "")): s for s in filter_input_steps(job)}
    if job and (SCOPE_STEP_ID not in ids or SCOPE_STEP_ID in filter_steps):
        problems.append(error(WORKFLOW, f"the changes job has no step of id {SCOPE_STEP_ID} that writes "
                                        f"{SCOPE_OUTPUT}, the every-job term `{EVERY_JOB_TERM}` every output but "
                                        f"{REF_OUTPUT} opens with: without it a run that should select every job "
                                        f"selects no job by that term, and an output written instead with "
                                        f"`github.event_name == 'workflow_dispatch'` selects every job on every "
                                        f"dispatch of a branch, whatever its diff touches; give the job the step "
                                        f"\"Read whether this run selects every job\""))
    outputs = job.get("outputs") or {}
    for name in sorted(filters):
        if name == LIST_SOURCE:
            problems.append(error(GATES_DIR, f"a file of {GATES_DIR} declares a filter named {LIST_SOURCE}, and "
                                             f"dorny/paths-filter writes its list of the filters that matched "
                                             f"under that name only while no filter has it, so the changes job's "
                                             f"output {LIST_OUTPUT} would hand on that one filter's verdict, and the "
                                             f"fallback file of {GENERATE_SCRIPT} leaves the name out"))
        for other in sorted(filters):
            for suffix in ("_count", "_files"):
                if other != name and name == other + suffix:
                    problems.append(error(GATES_DIR, f"a file of {GATES_DIR} declares a filter named {name}, and "
                                                     f"dorny/paths-filter writes filter {other}'s {suffix[1:]} under "
                                                     f"that name too, so an output reading "
                                                     f"steps.filter.outputs.{name} hands on whichever it wrote last"))
    if LIST_OUTPUT in outputs:
        value = " ".join(str(outputs[LIST_OUTPUT]).split())
        if value != LIST_OUTPUT_VALUE:
            problems.append(error(WORKFLOW, f"the changes job's output {LIST_OUTPUT} is {value}, and it must be "
                                            f"exactly {LIST_OUTPUT_VALUE}: the paths filter's list of the filters "
                                            f"that matched, all on a run that selects every job, whose filter step "
                                            f"is skipped, and all on a run whose filters fell open, whose file holds "
                                            f"no filter a step reads out of the list, so that every step it gates "
                                            f"runs there, while a dispatch of a branch hands on its own list"))
        generate = [s for s in steps if str(s.get("id", "")) == GENERATE_STEP_ID]
        if len(generate) != 1 or str(generate[0].get("run", "")).strip() != GENERATE_RUN:
            problems.append(error(WORKFLOW, f"the changes job's output {LIST_OUTPUT} reads "
                                            f"steps.{GENERATE_STEP_ID}.outputs.{EVERY_FILTER_OUTPUT}, and the job has "
                                            f"no one step of id {GENERATE_STEP_ID} that runs `{GENERATE_RUN}`, which "
                                            f"writes it, so the list is not all on a run whose filters fell open"))
        # A step reads its filter out of the list as `contains(<list>, '"<name>"')`, which holds
        # only while JSON.stringify writes the name as it is and no other name is it in another
        # case: GitHub's `contains` ignores case, so `"App"` would run app's steps.
        for name in sorted(filters):
            if not re.fullmatch(r"[A-Za-z0-9_-]+", name):
                problems.append(error(GATES_DIR, f"a file of {GATES_DIR} declares a filter named {name!r}: a step "
                                                 f"reads its filter out of {LIST_OUTPUT} by its name in quotes, so a "
                                                 f"name is letters, digits, _ and - alone, which JSON writes as they are"))
        by_case = defaultdict(list)
        for name in filters:
            by_case[name.lower()].append(name)
        for names in by_case.values():
            if len(names) > 1:
                problems.append(error(GATES_DIR, f"the files of {GATES_DIR} declare filters {', '.join(sorted(names))}, "
                                                 f"one name in different cases: GitHub's contains() ignores case, so a "
                                                 f"step reading one of them out of {LIST_OUTPUT} runs when any matched"))
    for output, expression in outputs.items():
        if output == REF_OUTPUT:
            continue
        text = str(expression).strip()
        if not text.startswith(EVERY_JOB_TERM):
            problems.append(error(WORKFLOW, f"the changes job's output {output} does not open with the every-job "
                                            f"term `{EVERY_JOB_TERM}`, so a run that should select every job does not "
                                            f"select its job by that step, and a term of its own (an older "
                                            f"`github.event_name == 'workflow_dispatch' && 'true'`) selects it on "
                                            f"every dispatch of a branch whatever its diff touches; open it with "
                                            f"that term, as every other output does"))
        refs = STEP_OUTPUT_REF.findall(str(expression))
        # A filter step's outputs read whole (filter_verdicts' toJSON(steps.filter.outputs)) are its verdicts too.
        read_steps = re.findall(r"steps\.([A-Za-z0-9_-]+)\.outputs\b", str(expression))
        if ((SCOPE_STEP_ID, SCOPE_OUTPUT) in refs and SCOPE_STEP_ID not in filter_steps
                and not any(step_id in filter_steps for step_id in read_steps)):
            problems.append(error(WORKFLOW, f"the changes job's output {output} reads "
                                            f"steps.{SCOPE_STEP_ID}.outputs.{SCOPE_OUTPUT} and no filter's verdict, so "
                                            f"it is true only on a run that selects every job and false on every "
                                            f"pull request, merge group and dispatch of a branch; give it the "
                                            f"filter it stands for after the every-job term"))
        for step_id, name in refs:
            if output == LIST_OUTPUT and name == LIST_SOURCE and step_id in filter_steps:
                continue  # the action's list, held above
            if output == LIST_OUTPUT and step_id == GENERATE_STEP_ID and name == EVERY_FILTER_OUTPUT:
                continue  # the fall-open term, held above with the step that writes it
            if step_id not in ids:
                problems.append(error(WORKFLOW, f"the changes job's output {output} reads "
                                                f"steps.{step_id}.outputs.{name}, and the job has no step {step_id}, "
                                                f"so the output is empty on every run"))
            elif step_id == SCOPE_STEP_ID and name == SCOPE_OUTPUT and step_id not in filter_steps:
                continue
            elif step_id == SCOPE_STEP_ID and name == TWO_BUILDS_OUTPUT and step_id not in filter_steps:
                if output not in TWO_BUILDS_OUTPUTS or not " ".join(text.split()).startswith(TWO_BUILDS_TERM):
                    problems.append(error(WORKFLOW, f"the changes job's output {output} reads "
                                                    f"steps.{SCOPE_STEP_ID}.outputs.{TWO_BUILDS_OUTPUT}, which only "
                                                    f"{' and '.join(TWO_BUILDS_OUTPUTS)} may read, each opening with "
                                                    f"`{TWO_BUILDS_TERM}`: a dispatch that names the two-build job's "
                                                    f"previous build runs that job alone"))
            elif step_id not in filter_steps:
                problems.append(error(WORKFLOW, f"the changes job's output {output} reads "
                                                f"steps.{step_id}.outputs.{name}, and step {step_id} is no "
                                                f"dorny/paths-filter step of the job, so it writes no filter's verdict "
                                                f"and the output is empty on every run"))
            elif reads_generated_file(filter_steps[step_id]) and name not in filters:
                problems.append(error(WORKFLOW, f"the changes job's output {output} reads "
                                                f"steps.{step_id}.outputs.{name}, and {GENERATED_FILE} hold no filter "
                                                f"{name}, since no file of .github/ci-gates declares one, so the output "
                                                f"is empty on every run"))


GATE_REF = re.compile(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+)")
# A test that an output of the changes job is not 'true': the job or step runs where that filter
# did NOT select its own job, so the term holds it back beside another job and reads none of that
# filter's paths. ci.yaml's dispatch-references carries one for dispatch_browser, so the preview
# stays off a run whose full lane runs the same rows
# (.github/ci-notes/ci.md#the-reference-rows-preview-job). gated_filters leaves such a name out,
# and check_table refuses one that names no output of the changes job: needs.changes.outputs of a
# name the job does not write is empty on every run, so the term would always hold.
NOT_TRUE_REF = re.compile(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+)\s*!=\s*'(?i:true)'")

# The one output of the changes job that carries a list rather than one filter's verdict:
# dorny/paths-filter's own `changes` output, the JSON array of every filter that matched
# (`["app","app_step"]`, written by JSON.stringify), or `all` on a run that selects every job,
# whose filter step is skipped. A step reads it in one shape alone, the whole of its
# condition: `needs.changes.result != 'success' || <list> == 'all' || contains(<list>,
# '"<filter>"')`, with more `|| contains(<list>, '"<filter>"')` terms for a step that runs when any
# of several filters matched (the test job's fetch of the computed filters, for the two harnesses
# that read them). The quotes make the `contains` match one whole name of the array, never a name
# another name ends or begins with. It lets one `with:` line hand a called file every step gate of
# a job, where an output and a `with:` line per gate cost ci.yaml about 197 bytes each
# (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).
LIST_OUTPUT = "matched_filters"
# The step of the changes job that runs GENERATE_RUN, and the output it writes `true` to when it
# hands the paths filter a fallback file (every filter `'**'`, written by GENERATE_SCRIPT's
# every_filter on FAIL-OPEN and FORCED), which holds no filter a step reads out of the list.
GENERATE_STEP_ID = "generate"
EVERY_FILTER_OUTPUT = "every_filter"
# The list, opened with the every-job term as every other output is: a run that selects every job
# hands on `all`, as does a run whose filters fell open, while a dispatch of a branch hands on the
# list its filter step wrote over its diff with its merge base with main, as a merge group's does
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job).
LIST_OUTPUT_VALUE = (f"{EVERY_JOB_TERM}'all' || steps.{GENERATE_STEP_ID}.outputs.{EVERY_FILTER_OUTPUT} "
                     f"== 'true' && 'all' || steps.filter.outputs.changes }}}}")
# The name dorny/paths-filter writes its list under, which it writes only while no filter has it.
LIST_SOURCE = "changes"
# A condition that names the list at all, in any spelling (an input's `matched-filters`, an
# index, another case), before or after its caller's values are put in.
LIST_MENTION = re.compile(r"matched[_-]filters", re.I)
# Each filter a `contains` reads out of the list: the one pattern the shape below and
# gated_filters, which rules 2 and 3 and every other reader of a step's gate call, both read the
# filter's name with. Only the spaces and the spelling of `contains`, which GitHub reads in any
# case, are free.
LIST_GATE_TEXT = (rf"(?i:contains)\s*\(\s*needs\.changes\.outputs\.{LIST_OUTPUT}\s*,\s*"
                  r"'\"([A-Za-z0-9_-]+)\"'\s*\)")
LIST_GATE = re.compile(LIST_GATE_TEXT)
# The one shape, the whole condition, after its caller's values are put in: one `contains` or more,
# joined by `||`.
LIST_SHAPE = re.compile(
    rf"^\s*(?:\$\{{\{{)?\s*needs\.changes\.result\s*!=\s*'success'\s*\|\|\s*"
    rf"needs\.changes\.outputs\.{LIST_OUTPUT}\s*==\s*'all'\s*\|\|\s*"
    rf"{LIST_GATE_TEXT}(?:\s*\|\|\s*{LIST_GATE_TEXT})*\s*(?:\}}\}})?\s*$")


def gated_filters(condition: str) -> list:
    """The filters a condition, resolved to ci.yaml's expressions, gates on: each output of the
    changes job it tests, which carries the one filter of its name, and each filter a `contains`
    reads out of LIST_OUTPUT. LIST_OUTPUT itself is no filter, and is not one of them, nor is an
    output the condition tests only for not being 'true' (NOT_TRUE_REF). Rules 2 and 3 and the
    gate checks of check_table read a step's or a job's gate through this, so the two shapes a gate
    takes are read the same there. ci-ok's classes are not read through this: ci-ok-classes.jq
    counts an output tested for not being 'true' too, so a job whose if: carries such a test is in
    none of ci-ok's classes, ci-ok.sh fails its result, and check_ci_ok refuses it. A job
    CI_OK_EXEMPT names, as dispatch-references is, is outside that reading."""
    tested = NOT_TRUE_REF.sub("", condition)
    return [name for name in GATE_REF.findall(tested) if name != LIST_OUTPUT] + LIST_GATE.findall(condition)


def list_refusals(condition: str, path: str, job_id: str, step) -> list:
    """Rule 23, its first half: a condition, resolved to ci.yaml's expressions, that names
    LIST_OUTPUT is a step's, and the whole of it is LIST_SHAPE. Any other condition holding the
    list gates on what no rule here can read: `<list> != ''` is true on every run, a `!` before the
    `contains` or an `&& false` after it runs the step when its filter did not match or never, a
    `contains` without its quotes matches a name that holds the filter's, a condition without the
    `all` term is skipped on every run that selects every job, and one without the result term on
    every run whose changes failed. A job-level read is refused too: ci-ok reads a job as selected by
    the output that is 'true' when changes selects it, and the list is never 'true'."""
    if not LIST_MENTION.search(condition):
        return []
    where = where_if(job_id, step)
    if step is None:
        return [error(path, f"{where}'s if: reads needs.changes.outputs.{LIST_OUTPUT}, a list that gates steps: "
                            f"ci-ok reads a job as selected by the changes output that is 'true' when it "
                            f"selects the job, and the list is never 'true', so gate the job on an output of its own")]
    if LIST_SHAPE.match(condition):
        return []
    return [error(path, f"{where} reads needs.changes.outputs.{LIST_OUTPUT} outside its one shape, the whole "
                        f"condition needs.changes.result != 'success' || needs.changes.outputs.{LIST_OUTPUT} == "
                        f"'all' || contains(needs.changes.outputs.{LIST_OUTPUT}, '\"<filter>\"'), with more "
                        f"`|| contains(...)` terms or none, so neither which filter gates it nor that it runs "
                        f"exactly when that filter matched can be read")]


# Every `needs` and `inputs` a condition or a `with:` value names, in any case and in either
# GitHub spelling, `.name` or `['name']`: what spelling_refusals reads.
NEEDS_TERM = re.compile(r"(?<![A-Za-z0-9_.-])needs\s*(?:\.\s*([A-Za-z0-9_-]+)|\[\s*['\"]([^'\"]*)['\"]\s*\])?", re.I)
INPUTS_TERM = re.compile(r"(?<![A-Za-z0-9_.-])inputs\s*(\.\s*[A-Za-z0-9_-]+|\[)?", re.I)
# The spellings of the changes job this check reads: its result, an output by name, and the job
# whole (ci.yaml's ci-ok payload, `toJSON(needs.changes)`).
CHANGES_READ = re.compile(r"needs\.changes(?:\.result|\.outputs\.[A-Za-z0-9_-]+)?(?![A-Za-z0-9_.\[-])")


def spelling_refusals(text: str, path: str, where: str) -> list:
    """Rule 23, its second half: a condition, a `with:` value or any other `${{ }}` of a job names
    the changes job only as `needs.changes.result`, `needs.changes.outputs.<name>` or
    `needs.changes` whole, and an input only as `inputs.<name>`. GitHub reads
    `needs['changes'].outputs['x']`, `NEEDS.Changes`, `INPUTS.x` and `inputs['x']` as the same
    values, and `toJSON(inputs)` as every input at once, and no rule here reads any of them: a gate
    so spelt would be held to nothing, and a list read so spelt would escape the rest of rule 23."""
    refusals = []

    def spelt(term) -> str:
        # The term and the chain of indexes and properties after it, so the refusal quotes the
        # read as written (`needs.changes.outputs['x']`, not `needs.changes`).
        return term.group(0) + re.match(r"[^\s,)}|&!=]*", text[term.end():]).group(0)

    for term in NEEDS_TERM.finditer(text):
        job = (term.group(1) or term.group(2) or "").lower()
        if job != "changes":
            continue
        if not CHANGES_READ.match(text, term.start()):
            refusals.append(error(path, f"{where} names the changes job as {spelt(term)}: this check reads it spelt "
                                        f"needs.changes.result, needs.changes.outputs.<name> or needs.changes, so a "
                                        f"read spelt otherwise is held to nothing"))
    for term in INPUTS_TERM.finditer(text):
        # Exactly `inputs.<name>`: no space about the dot, which GitHub reads past and INPUT_REF,
        # the reference resolve_condition rewrites, does not.
        if not re.fullmatch(r"inputs\.[A-Za-z0-9_-]+", term.group(0)):
            refusals.append(error(path, f"{where} reads an input as {spelt(term)}: this check resolves an input "
                                        f"spelt inputs.<name> alone, so a read spelt otherwise is held to nothing"))
    return refusals


# A read of a value carrying more than one filter's verdict, once its caller's values are put
# in: the list of matched filters, the paths filter's verdict object (filter_verdicts), the
# changes job whole (ci.yaml's ci-ok payload, `toJSON(needs.changes)`, which holds both), every
# job's outputs at once (`toJSON(needs)`) and every job's outputs by the `*` filter
# (`join(needs.*.outputs.matched_filters, ',')`), which a job's result alone (`needs.*.result`)
# is not.
CARRIER = re.compile(
    rf"needs\.changes\.outputs\.(?:{LIST_OUTPUT}|filter_verdicts)(?![A-Za-z0-9_-])"
    r"|needs\.changes(?![A-Za-z0-9_.\[-])"
    r"|(?<![A-Za-z0-9_.-])needs(?![A-Za-z0-9_.\[-])"
    r"|(?<![A-Za-z0-9_.-])needs\s*\.\s*\*(?!\s*\.\s*result(?![A-Za-z0-9_-]))", re.I)
# The one test of the payload a condition may make: whether ci.yaml handed it on at all, which
# docs-site.yaml's and dispatch-browser.yaml's report steps ask, `inputs.ci-ok-changes != ''`.
PAYLOAD_PRESENCE = re.compile(r"(?i:tojson)\s*\(\s*needs\.changes\s*\)\s*(?:!=|==)\s*''")
# The one reader of the payload outside a condition: the ci-ok report action, which posts the
# verdict of a merge-group run from it (`with: changes:`).
CI_OK_REPORT_ACTION = "./.github/actions/ci-ok-report"
EXPRESSION = re.compile(r"\$\{\{(.*?)\}\}", re.S)


def carrier_condition_refusals(condition: str, path: str, job_id: str, step) -> list:
    """Rule 23, its third half, over conditions: a condition, resolved to ci.yaml's expressions,
    that reads a CARRIER other than the list (which list_refusals holds to its shape) reads only
    the payload, and only as PAYLOAD_PRESENCE. The payload and the verdict object name every
    filter on every run, so `contains(inputs.ci-ok-changes, 'apx')` gates a step on a filter no
    rule reads, and is true on every run besides."""
    if LIST_MENTION.search(condition) or not CARRIER.search(PAYLOAD_PRESENCE.sub("", condition)):
        return []
    return [error(path, f"{where_if(job_id, step)} reads the changes job's verdicts other than as the list of "
                        f"matched filters in its one shape: the ci-ok payload (toJSON(needs.changes)), "
                        f"filter_verdicts and toJSON(needs) name every filter on every run, so a condition reading "
                        f"them for a filter gates on one no rule reads; test the payload only as != ''")]


def texts(value, at: tuple = ()):
    """Every string in a workflow's value, with the keys that lead to it."""
    if isinstance(value, dict):
        for key, inner in value.items():
            yield from texts(inner, at + (str(key),))
    elif isinstance(value, list):
        for index, inner in enumerate(value):
            yield from texts(inner, at + (index,))
    elif isinstance(value, str):
        yield at, value


def carrier_text_refusals(documents: dict, units: list) -> list:
    """Rule 23, its third half, outside conditions: no `run:`, `env:`, `with:` or other text of a
    job of ci.yaml or of a workflow it calls reads a CARRIER, once its caller's `with:` values are
    put in for its inputs (in any case, as GitHub reads them), but in three places: ci.yaml's own
    `with:` to a workflow it calls, which hands the values on to the conditions read there; the
    ci-ok report action's `changes:`, which posts ci-ok's verdict from the payload; and ci.yaml's
    ci-ok job, which is that verdict. A script that reads the list or the payload can test it
    for any filter, so its work is gated on filters no rule reads (`case '${{
    inputs.matched-filters }}' in *apx*)`)."""
    ci_jobs = documents[WORKFLOW].get("jobs") or {}
    refusals, said = [], set()
    scanned = []  # (path, owner, the job's name or None for the file's own env/defaults, value)
    for owner, path, job_id, document, job in units:
        if path == WORKFLOW and job_id == VERDICT_JOB:
            continue
        body = {key: value for key, value in job.items() if key != "if" and not (path == WORKFLOW and key == "with")}
        scanned.append((path, owner, job_id, body))
        if path != WORKFLOW:
            scanned.append((path, owner, None, {key: document.get(key) for key in ("env", "defaults") if key in document}))
    for path, owner, job_id, body in scanned:
        passed = {str(key).lower(): str(value) for key, value in ((ci_jobs.get(owner) or {}).get("with") or {}).items()}

        def put_in(match):
            value = passed.get(match.group(1).lower())
            if value is None:
                return match.group(0)
            inner = EXPRESSION.fullmatch(value.strip())
            return f"({inner.group(1)})" if inner else value

        steps = body.get("steps") or []
        for at, text in texts(body):
            if at and at[-1] == "if":
                continue  # a condition: list_refusals and carrier_condition_refusals read it
            step = steps[at[1]] if len(at) > 2 and at[0] == "steps" and isinstance(at[1], int) else None
            where = (f"{where_if(job_id, step)}'s {'.'.join(str(k) for k in at[2:] if not isinstance(k, int))}"
                     if step is not None else
                     f"{f'job {job_id}' if job_id else 'the file'}'s {'.'.join(str(k) for k in at if not isinstance(k, int))}")
            for expression in EXPRESSION.findall(text):
                # Rule 23's second half over every scanned expression: a carrier read under a spelling
                # this check does not read (`inputs['x']`, `needs['changes']`) would escape the
                # carrier test below as it would escape a condition's.
                messages = [refusal.message for refusal in spelling_refusals(expression, path, where)]
                resolved = INPUT_REF.sub(put_in, expression) if path != WORKFLOW else expression
                exempt = (step is not None and at[2:] == ("with", "changes")
                          and str(step.get("uses", "")).split("@")[0] == CI_OK_REPORT_ACTION)
                if CARRIER.search(resolved) and not exempt:
                    messages.append(f"{where} reads ${{{{ {expression.strip()} }}}}, which carries every filter's "
                                    f"verdict: a script or value that reads the list of matched filters, "
                                    f"filter_verdicts or the ci-ok payload can test it for any filter, so its work is "
                                    f"gated on filters no rule reads; gate the step in its if: (rule 23's one shape) "
                                    f"instead")
                for message in messages:
                    if (path, message) not in said:
                        said.add((path, message))
                        refusals.append(error(path, message))
    return refusals


def step_label(step: dict) -> str:
    return str(step.get("name") or step.get("id") or step.get("uses") or str(step.get("run", "")).strip())


def conditions(job: dict) -> list:
    """A job's `if:` and each of its steps', as (the step, or None for the job's, the text)."""
    return [(None, str(job.get("if", "")))] + [(s, str((s or {}).get("if", ""))) for s in job.get("steps") or []]


def where_if(job_id: str, step) -> str:
    """Where such a condition is: the job, and the step too when the condition is a step's."""
    return f"job {job_id}" + (f' step "{step_label(step)}"' if step else "")


# A job or a step of a called workflow cannot test `needs.changes.outputs.<name>`: inside a
# reusable workflow the only context carrying a caller's value is `inputs`, so the gate is
# written `inputs.<name>` there and what it gates on is whatever the calling job passes for that
# input. The reference is resolved back to the caller's expression before GATE_REF reads it,
# which is what lets the rules below read a gate that lives in a called file exactly as they
# read one written out in ci.yaml: a step with `if: inputs.go_notices == 'true'` under a caller
# passing `go_notices: ${{ needs.changes.outputs.go_notices }}` is a gate on the filter
# go_notices.
INPUT_REF = re.compile(r"\binputs\.([A-Za-z0-9_-]+)")
# The `with:` values a condition may be resolved through, and the expression each stands for.
# An output of the changes job carries the one filter it names, but for LIST_OUTPUT, which
# carries every filter that matched and is read one filter at a time (gated_filters);
# `needs.changes.result` carries none, so `inputs.changes-result != 'success' || inputs.go_notices
# == 'true'` reads as exactly what the same test of `.github/workflows/ci.yaml#needs.changes.result`
# and `.github/workflows/ci.yaml#needs.changes.outputs.go_notices` would read as - one gate, on
# go_notices - and the test job's `inputs.changes-result != 'success' || inputs.matched-filters ==
# 'all' || contains(inputs.matched-filters, '"release_push_test"')` as one gate, on
# release_push_test. The third is ci.yaml's ci-ok payload, the whole changes job as JSON:
# docs-site.yaml's report step reads it (`if: always() && inputs.ci-ok-changes != ''`, which asks
# whether ci.yaml is the caller rather than what changed). It carries the list of matched filters
# and filter_verdicts, so it names every filter: carrier_condition_refusals holds a condition to
# reading it only as `!= ''`, and carrier_text_refusals holds every other reader to the ci-ok
# report action (rule 23).
WITH_CHANGES = re.compile(r"^\$\{\{\s*(needs\.changes\.outputs\.[A-Za-z0-9_-]+|needs\.changes\.result"
                          r"|toJSON\(needs\.changes\))\s*\}\}$")
# A value that names the changes job at all, in any shape: what the refusal below is about. One
# that does not cannot carry a filter, so the condition reading it gates on something other than
# the paths filter and this rule leaves it alone - `.github/workflows/dispatch-browser.yaml#lane`, which each of
# its three callers in ci.yaml passes as a literal and three of whose jobs run only when it reads
# `full`, chooses which projects the browser suite runs, never whether it runs; the
# `dispatch_browser`, `dispatch_browser_pr` and `dispatch_references` outputs decide that, on the
# caller jobs' own `if:`.
NAMES_CHANGES = re.compile(r"\bneeds\.changes\b")


def input_expressions(documents: dict, problems: list[Annotation]) -> dict:
    """Per workflow ci.yaml calls and per job of ci.yaml that calls it, {an input a condition of
    that workflow reads: the expression that calling job passes for it}, keyed (the workflow, the
    calling job): a file several jobs call (ci-job-test.yaml, dispatch-browser.yaml) is read under
    each caller's own `with:`. The resolution may never be guessed: an input a
    condition reads whose `with:` value names the changes job in any other shape - an output
    inside a larger expression, a value built from one - is refused here, naming the input, the
    calling job and both files, since reading such a condition would silently drop the filter
    gating that job or step, or invent one.

    A value that names the changes job nowhere carries no filter and is admitted, unresolved: the
    condition then gates on something the paths filters do not decide, which is no business of
    this rule. Where such a value stands in for a gate the table declares, the gate's own check
    says so - rule 2 refuses a gate whose step has no `if:` on its filter - so nothing is hidden
    by admitting it here.

    That boundary is the conditions', and no wider. A `with:` value no condition of the called
    file reads gates nothing, whatever it holds, and is none of this rule's business; nor is an
    input the caller passes no value for, which the called workflow's own default decides and
    the caller states no gate on (ci.yaml passes neither docs-site.yaml's upload-pages-artifact
    nor its save-cache, and a step's `if:` there reads both)."""
    expressions = {}
    for path, callers in workflow_callers(documents[WORKFLOW]).items():
        document = documents.get(path)
        if document is None:
            continue  # workflow_documents has already refused a `uses:` naming no file of the repository
        # Names lowered: GitHub reads an input name in any case, so `inputs.GATES` reads the input
        # a caller passes as `gates`, and is resolved here as that input.
        read = {name.lower() for job in (document.get("jobs") or {}).values()
                for _, condition in conditions(job or {}) for name in INPUT_REF.findall(condition)}
        for caller in callers:
            calling = (documents[WORKFLOW].get("jobs") or {}).get(caller) or {}
            # Keyed by the text of each name, since that is what a condition's `inputs.<name>` is:
            # a `with:` key YAML read as something else (a bare `on`, a bare `true`) is still a
            # name here rather than a lookup that raises.
            passed = {str(key).lower(): value for key, value in (calling.get("with") or {}).items()}
            resolved = {}
            for name in sorted(read & set(passed)):
                value = WITH_CHANGES.match(str(passed[name]))
                if value is None:
                    if NAMES_CHANGES.search(str(passed[name])):
                        problems.append(error(WORKFLOW, f"job {caller} passes {name}: {passed[name]} to {path}, "
                                                        f"whose condition reads inputs.{name}: such a condition is read "
                                                        f"through the caller's with:, so a value naming the changes job "
                                                        f"must be ${{{{ needs.changes.outputs.<filter> }}}} or "
                                                        f"${{{{ needs.changes.result }}}}, which this check can resolve"))
                    continue
                resolved[name] = value.group(1)
            expressions[(path, caller)] = resolved
    return expressions


def resolve_condition(condition: str, expressions: dict) -> str:
    """A condition as its caller's values make it: every `inputs.<name>` the caller passes a
    value for becomes the expression that value holds, its name read in any case as GitHub reads
    it, and every other reference stands. The reference is matched whole, so a name holding a `-`
    (changes-result) resolves, and a longer identifier that merely starts with an input's name
    (inputs.go_notices_extra beside an input go_notices) is left alone rather than rewritten."""
    return INPUT_REF.sub(lambda m: expressions.get(m.group(1).lower(), m.group(0)), condition)


def step_matches(step: dict, ref: str) -> bool:
    return ref in (step.get("name"), step.get("id"), str(step.get("uses", "")).split("@")[0],
                   str(step.get("run", "")).strip())


@functools.lru_cache(maxsize=None)
def composite_steps(folder: Path) -> tuple:
    """The steps of a composite action in a resolved directory, if present."""
    action = next((folder / name for name in ("action.yml", "action.yaml") if (folder / name).is_file()), None)
    if action is None:
        return ()
    runs = (load_repository_yaml(action) or {}).get("runs") or {}
    return tuple(runs.get("steps") or ()) if runs.get("using") == "composite" else ()


def step_texts(step: dict):
    """The texts rule 4 reads in a step: its run:, or its with: values and the run: of each step
    of each composite action of this repository that it uses, directly or through another such
    action. One walk per step keeps the set of action folders it has read, so each action is read
    once (a cycle ends there too) and the time is linear in the number of actions; a uses: path
    that resolves outside the repository is not followed, and no inner step's with: is read."""
    if "uses" in step and "run" not in step:
        yield from (str(value) for value in (step.get("with") or {}).values())
    seen = set()
    pending = [step]
    while pending:
        inner = pending.pop()
        if "run" in inner:
            yield str(inner["run"])
        elif (uses := str(inner.get("uses", ""))).startswith("./"):
            normal = os.path.normpath(REPO / uses)
            try:
                folder = Path(os.path.realpath(normal, strict=True))
            except OSError as exc:
                if exc.errno == errno.ELOOP:
                    raise RepositoryInputError(repository_path(Path(normal)), exc) from exc
                folder = Path(os.path.realpath(normal))
            if not folder.is_relative_to(REPO) or folder in seen:
                continue
            seen.add(folder)
            pending.extend(reversed(composite_steps(folder)))


SCRIPT_SEPARATORS = str.maketrans({char: " " for char in """'"=;&|()<>"""})


def names_script(word: str, script: str) -> bool:
    """Whether a word names a script: the shorter of the two is the end of the longer, whole or
    after a `/`. Plain string tests, so the time is linear in the word, whatever the text holds."""
    longer, shorter = (word, script) if len(word) >= len(script) else (script, word)
    start = len(longer) - len(shorter)
    return longer.endswith(shorter) and (start == 0 or longer[start - 1] == "/")


def scripts_named(text: str, scripts: set) -> set:
    """The declared scripts a text names, as rule 4 reads it: the text split into words at blanks,
    quotes, = and ;&|()<>, one leading ./ removed from each word, each word tested with
    names_script against each script."""
    words = (word.removeprefix("./") for word in text.translate(SCRIPT_SEPARATORS).split())
    return {script for word in words for script in scripts if names_script(word, script)}


def odd_character(text: str) -> str | None:
    """The first character of text outside printable ASCII, tabs and newlines, which Python and
    bash may split, strip or read differently (a \\r, a NBSP); None when it holds none."""
    return next((c for c in text if c not in "\t\n" and not " " <= c <= "~"), None)


def script_reason(text: str) -> str:
    """'' when a run: script holds only printable ASCII, tabs and newlines; else the first other
    character (odd_character)."""
    odd = odd_character(text)
    return f"its step's script holds the character U+{ord(odd):04X}" if odd else ""


# The anchored alternation of whole test names ci_job_reads.py writes into the -run or -skip of a
# pinned script, `-run '^(Name|Name)$'`, each name a Go identifier. Where those lists are all a
# step's line and its pin differ in, the refusal names the tests either side lacks rather than
# quoting the line, which can run past a thousand characters. A list holding any other pattern
# (`TestA.*`) is quoted like any other line,
# since which tests a pattern selects is go's to say, not a set difference of its text.
NAME_LIST = re.compile(r"(-run|-skip) '\^\(([A-Za-z_][A-Za-z0-9_]*(?:\|[A-Za-z_][A-Za-z0-9_]*)*)\)\$'")
# A run of what bash splits words at, which the "spaces or tabs alone" reading compares lines by:
# not Python's str.split(), which also splits at a no-break space bash reads as part of a word.
BASH_BLANKS = re.compile(r"[ \t]+")
# How much of a differing line a refusal quotes on each side of the difference.
DIFFERENCE_CONTEXT = 40


def excerpt(line: str, start: int, end: int) -> str:
    """line[start:end], the part of a line that differs, with DIFFERENCE_CONTEXT characters on each
    side and `...` where that cuts the line."""
    low, high = max(0, start - DIFFERENCE_CONTEXT), min(len(line), end + DIFFERENCE_CONTEXT)
    return f"{'...' if low else ''}{line[low:high]}{'...' if high < len(line) else ''}"


def quoted(line: str) -> str:
    """A line of a script as a refusal quotes it whole: in backticks, or `a blank line` for one
    that holds nothing but spaces and tabs, which backticks would show as nothing."""
    return f"`{line}`" if line.strip(" \t") else "a blank line"


def held_character(part: str) -> str:
    """What a refusal adds after quoting `part` of a step's line: the first character of it
    outside printable ASCII and tab (odd_character), or ''."""
    odd = odd_character(part)
    return f", and holds the character U+{ord(odd):04X} there" if odd else ""


def name_list_difference(line: str, pin: str) -> str:
    """What the anchored name lists (NAME_LIST) of a step's line do that its pin's do not, where
    those lists, the same flags in the same order, are all the two lines differ in: per list, each
    test a -run leaves out or names besides the pinned -run, each test a -skip no longer skips or
    skips besides the pinned -skip, or that a list names the pinned one's tests in another order or
    more than once. '' where anything else differs, and where the lists are the pin's but stand
    elsewhere in a line that reads the same without them."""
    lists, pins = NAME_LIST.findall(line), NAME_LIST.findall(pin)
    if (not lists or [flag for flag, _ in lists] != [flag for flag, _ in pins]
            or NAME_LIST.sub("", line) != NAME_LIST.sub("", pin)):
        return ""
    parts = []
    for (flag, got), (_, wanted) in zip(lists, pins):
        got_names, wanted_names = set(got.split("|")), set(wanted.split("|"))
        gone = ", ".join(sorted(wanted_names - got_names))
        extra = ", ".join(sorted(got_names - wanted_names))
        if gone:
            parts.append(f"its -run leaves out {gone}, which the pinned -run names" if flag == "-run"
                         else f"its -skip no longer skips {gone}, which the pinned -skip skips")
        if extra:
            parts.append(f"its -run names {extra}, which the pinned -run does not" if flag == "-run"
                         else f"its -skip also skips {extra}, which the pinned -skip does not")
        if got != wanted and not gone and not extra:
            parts.append(f"its {flag} names the pinned {flag}'s tests in another order or more than once")
    return "; ".join(parts)


def pin_difference(script: str, pinned: str) -> str:
    """'' when a step's run: script is the text its Exact entry pins, compared as the entry
    compares them (after trailing whitespace, nothing parsed). Else the first line that differs, by
    its number in the script, in one of seven forms:
      * `its line N, <the line>, is past the pinned text's last line`: the step's script goes on
        where the pin has ended;
      * `it ends before the pinned text's line N, <that line>`: the pin goes on where the script
        has ended;
      * `on its line N, <what its name lists do>` (name_list_difference), where all that differs
        on the line is its anchored -run or -skip lists of test names;
      * `its line N differs from the pinned text's in spaces or tabs alone`, quoting neither;
      * `its line N is a blank line where the pinned text's reads <its start>`, and
      * `its line N reads <its start> where the pinned text's line is a blank line`, a blank line
        being one of spaces and tabs alone, which backticks would show as nothing, and its start
        the line's first 2 * DIFFERENCE_CONTEXT characters;
      * else `its line N reads <part> where the pinned text's reads <part>`: both lines from the
        first character that differs to the last, DIFFERENCE_CONTEXT characters either side.
    The last two forms go on to name the first character of the step's part they quote outside
    printable ASCII and tab, when it holds one (held_character). A line quoted whole is quoted as
    quoted() quotes it."""
    have, want = script.rstrip().split("\n"), pinned.rstrip().split("\n")
    if have == want:
        return ""
    i = next((i for i, (a, b) in enumerate(zip(have, want)) if a != b), min(len(have), len(want)))
    if i == len(want):
        return f"its line {i + 1}, {quoted(have[i])}, is past the pinned text's last line"
    if i == len(have):
        return f"it ends before the pinned text's line {i + 1}, {quoted(want[i])}"
    line, pin = have[i], want[i]
    lists = name_list_difference(line, pin)
    if lists:
        return f"on its line {i + 1}, {lists}"
    if BASH_BLANKS.split(line.strip(" \t")) == BASH_BLANKS.split(pin.strip(" \t")):
        return f"its line {i + 1} differs from the pinned text's in spaces or tabs alone"
    if not line.strip(" \t"):
        return (f"its line {i + 1} is a blank line where the pinned text's reads "
                f"`{excerpt(pin, 0, DIFFERENCE_CONTEXT)}`")
    if not pin.strip(" \t"):
        return (f"its line {i + 1} reads `{excerpt(line, 0, DIFFERENCE_CONTEXT)}` where the pinned text's line "
                f"is a blank line" + held_character(line[:2 * DIFFERENCE_CONTEXT]))
    start = len(os.path.commonprefix([line, pin]))
    same_end = len(os.path.commonprefix([line[start:][::-1], pin[start:][::-1]]))
    return (f"its line {i + 1} reads `{excerpt(line, start, len(line) - same_end)}` where the pinned text's reads "
            f"`{excerpt(pin, start, len(pin) - same_end)}`" + held_character(line[start:len(line) - same_end]))


def go_lines(text: str) -> list:
    """The lines of a run: script that hold a go command, stripped, comments aside."""
    return [line for line in script_lines(text) if GO_COMMAND.search(line)]


def continued(lines: list, i: int) -> bool:
    return lines[i].rstrip().endswith("\\") or (i > 0 and lines[i - 1].rstrip().endswith("\\"))


# The forms of a go command this check reduces: a leading run of ENV_ALLOWED assignments, then
# `go test|vet|build` or `go -C <directory>` and one of those three, then relative package paths
# and only these flags. Any other claimed command counts as reading every Go file of the
# repository and every file under a Go module's directory.
NOT_SIMPLE = "$'\"`|&;()<>*?\\"
ASSIGNMENT = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)=(\S*)")
PACKAGE = re.compile(r"\.\.?(/[A-Za-z0-9_./-]*)?")
FLAG = re.compile(r"-v|-race|-count=[0-9]+|-timeout=[0-9]+[smh]|-buildvcs=false")
DURATION = re.compile(r"[0-9]+[smh]")
TAGS = re.compile(r"[A-Za-z0-9_,]+")
# A wrapper go_test_steps.GO_WRAPPERS names (.github/scripts/go-test.sh), written from the
# repository root or from a directory under it.
GO_TEST_WRAPPER = re.compile(r"(?:\.\./)*(?:" + "|".join(re.escape(wrapper) for wrapper in GO_WRAPPERS) + ")")


def reduce_line(line: str) -> tuple:
    """A go line in one of the forms this check reduces as (packages, tags, mode, whether it runs
    with -race, the directory its `go -C` names or "", ""), any other as (None, None, None, None,
    None, the first reason it is not one of them)."""
    unreduced = (None, None, None, None, None)
    special = next((c for c in line if c in NOT_SIMPLE), None)
    if special:
        return *unreduced, f"it has `{special}`"
    words = line.split()
    # A leading NAME=value run is dropped: an ENV_ALLOWED name cannot change what go compiles (the
    # list says why of each), so the command compiles what the bare line does and the closure is
    # the one go list gives under the Run's own env. Any other name - GOFLAGS, GOOS, GOARCH,
    # CGO_ENABLED - chooses the files go compiles, and refuses the line here exactly as it refuses
    # a step's env: in env_reason, naming the name rather than the whole assignment.
    while words and (assignment := ASSIGNMENT.fullmatch(words[0])):
        if assignment.group(1) not in ENV_ALLOWED:
            return *unreduced, f"it sets {assignment.group(1)}, which can change what go compiles"
        words = words[1:]
    # .github/scripts/go-test.sh, the wrapper every Go test step runs its go test command under,
    # takes the command as its own words after its one option (GO_WRAPPER_OPTIONS: --race-memory),
    # and runs it under gotestsum with the same packages and flags: it compiles what the bare
    # command compiles, so the wrapper is dropped as an ENV_ALLOWED assignment is. Its path is the
    # one file of that name, written relative to the step's directory.
    wrapped = bool(words) and GO_TEST_WRAPPER.fullmatch(words[0]) is not None
    if wrapped:
        words = words[1:]
        if words and words[0] in GO_WRAPPER_OPTIONS:
            words = words[1:]
    if not words or words[0] != "go":
        return *unreduced, f"it starts with `{words[0] if words else line}`, not go"
    # `go -C <directory>` is reduced where a `cd` is not because it names the directory outright,
    # on the line the check already reads: the caller joins it to the step's working directory and
    # holds the result to the Run's, so a command that moves to another module is refused rather
    # than read in the wrong one. Go takes -C only as the first flag, so only the first word here.
    chdir = ""
    if len(words) > 1 and words[1] == "-C":
        if len(words) < 3 or words[2].startswith("-"):
            return *unreduced, "`go -C` names no directory"
        chdir, words = words[2], ["go", *words[3:]]
    if len(words) < 2 or words[1] not in ("test", "vet", "build"):
        return *unreduced, f"`{' '.join(words[:2])}` is not go test, vet or build"
    if wrapped and words[1] != "test":
        return *unreduced, f"go-test.sh runs go test alone, not `go {words[1]}`"
    pkgs, tags, index = set(), None, 2
    while index < len(words):
        word, value = words[index], words[index + 1] if index + 1 < len(words) else ""
        if PACKAGE.fullmatch(word):
            pkgs.add(word)
        elif word == "-timeout" and DURATION.fullmatch(value):
            index += 1
        elif word == "-tags" or word.startswith("-tags="):
            given = value if word == "-tags" else word.removeprefix("-tags=")
            if tags is not None or not TAGS.fullmatch(given):
                return *unreduced, f"`-tags {given}` is not its one plain -tags"
            tags, index = given, index + (word == "-tags")
        elif not FLAG.fullmatch(word):
            return *unreduced, f"`{word}` is neither a relative package path nor a flag this check reduces"
        index += 1
    return pkgs, tag_set(tags or ""), words[1], "-race" in words, chdir, ""


# The only env: names a step, its job or the workflow may set while a go command of the step stays
# reduced, or a step an exact entry pins stays unrefused: names that cannot change what the command
# compiles or which tests it runs. Any other name falls to everything, or refuses the pinned step,
# among them every other GO* name and CGO_*, BASH_ENV and ENV (which bash sources before the
# script), HOME and XDG_CONFIG_HOME (go reads its env file, GOFLAGS among it, from
# $XDG_CONFIG_HOME/go/env or else $HOME/.config/go/env) and PATH (which chooses the go binary).
# Add a name here only when go compiles the same files with it set as without, and runs the same
# tests. GOFLAGS stays outside, and one value of it is taken by the same rule: GO_CPU_GOFLAGS
# below, whose comment says why and where.
#
# GOPROXY and GOCACHE are the two names go itself reads that are here. GOCACHE says where go
# keeps what it built (its line below says why that changes nothing go compiles). GOPROXY says
# where a module's bytes come from, never which version: the module files this check already
# reads decide that, and go.sum holds each module's hash whichever source serves it. The go
# commands that compute closures run with GOPROXY=off over an empty module cache (Session.go), so
# a workflow's value never reaches them either. CI_OK_EXEMPT is ci.yaml's one list of ci-ok's, the
# jobs outside its accounting, which this check alone reads (ci-ok reads every other job's class off
# its if:, ci-ok-classes.jq). LEGION_RUN_FUZZ_ITERS and
# LEGION_KEPT_PROPERTY_RUNS are the counts the pull-request lane reduces: each is read at run
# time by the test it governs, so go compiles the same files with them set as without.
ENV_ALLOWED = frozenset({
    "AIRLOCK_MODEL",
    "BROKER_TEST_DATABASE_URL", "CI_OK_EXEMPT",
    # The file of the filters this run's changes job computed, which the lint job hands
    # check-image-trigger-paths.sh and check-ts-filters.sh. around_job reads the env of every step
    # ci.yaml's job lint runs, its called file's job lint as much as the go-notices job beside it,
    # which runs go-release-notices.sh, so without this name here every go command of that script
    # would count as unreduced and go_notices would have to match every Go file of the repository
    # again. go reads it nowhere.
    "CI_FILTERS_FILE",
    # The env of the lint job's later steps: BASE, the commit the ShellCheck gate diffs the change
    # with, and IMAGE and CHECK, the ShellCheck image it runs and the loop each container runs; and
    # the quality report's GH_TOKEN, HEAD_SHA, CHECK_NAME, SUMMARY_FILE, DETAILS_URL and
    # EXTERNAL_ID, which .github/scripts/post-check-run.sh reads to post its check run. around_job
    # reads the env of every step ci.yaml's job lint runs, as for CI_FILTERS_FILE above, so without
    # these names every go command of go-release-notices.sh would count as unreduced, and
    # go_notices would match every Go file again. go reads none of them.
    "BASE", "CHECK", "CHECK_NAME", "DETAILS_URL", "EXTERNAL_ID", "GH_TOKEN", "HEAD_SHA", "IMAGE",
    "SUMMARY_FILE",
    "DATABASE_URL",
    "DISPATCH_E2E_FILE_STORE_BUCKET", "DISPATCH_E2E_FILE_STORE_ENDPOINT", "DISPATCH_FIRST_ROLLOUT_BUILD",
    "DISPATCH_PREVIOUS_BUILD", "DISPATCH_TEST_DATABASE_URL",
    # Read at run time by storetest's xid window rig (XidRequireGapsEnv): it turns a run that
    # cannot judge gaps from shape alone into a failure, and go compiles the same files and runs
    # the same tests with it set as without.
    "DISPATCH_XID_REQUIRE_GAP_JUDGMENT",
    "ENVOY_INFRA_DOCKER_PLUGIN", "ENVOY_SMOKE_HELD_PORT_IMAGE",
    "ENVOY_SMOKE_IMAGE", "FIRST_ROLLOUT_COMMIT",
    # Where go keeps what it compiled and the test results it caches, both found by a hash of
    # their inputs, so go compiles the same files and runs the same tests whatever directory it
    # names. envoy-go-build's darwin vet sets it in its step's env, so that vet's darwin objects
    # land in a directory of their own, which the go-envoy-darwin-vet cache family holds.
    "GOCACHE",
    "GOPROXY",
    # Read by .github/scripts/go-test.sh alone: whether a failed test runs once more. A rerun runs
    # the same compiled test binary again, so go compiles the same files with it set as without.
    # go reads it nowhere.
    "GO_TEST_RETRY",
    # The job's state, success, failure or cancelled, which the step "Wait for the script
    # harnesses and judge them" of envoy-go-checks and envoy-session-stall hands
    # .github/scripts/harness-pool.sh to choose --allow-none. go reads it nowhere.
    "JOB_STATUS",
    # The job's timeout-minutes, which .github/scripts/gh-read.sh's wait for a spent API budget
    # stays within. Every job whose steps call GitHub's API sets it in its own env, the jobs that
    # run go commands among them, and around_job reads a job's env. go reads it nowhere.
    "JOB_TIMEOUT_MINUTES",
    "LEGION_E2E", "LEGION_E2E_DISPATCH_STACK", "LEGION_E2E_ENVOY_STACK", "LEGION_E2E_PG_DSN",
    # Where a live test writes its evidence: the daemon's own log file, and the step-models
    # chain's directory. The chain writes its records, transcripts, captures and verdicts to that
    # directory. Each is read at run time by the test that writes it. So go compiles the same
    # files and runs the same tests with it set as without.
    "LEGION_E2E_DAEMON_LOG", "LEGION_E2E_STEP_MODELS_EVIDENCE",
    # packages/envoy-client/test/envoy-stack.ts and packages/pi-envoy/scripts/smoke-role-takeover.sh
    # read it at run time. When it is set, each starts natsd and the listener from that directory
    # instead of building the same packages the pinned build step builds. go reads it nowhere,
    # and that step uses it only to name its output directory.
    "LEGION_ENVOY_STACK_BIN",
    "LEGION_KEPT_PROPERTY_RUNS",
    "LEGION_RUN_FUZZ_ITERS", "LEGION_TEST_NATS_URL", "LEGION_TEST_PG_DSN",
    # The commit envoy-go-build's edited-migrations step compares a bypass run's tree with:
    # .github/scripts/edited-migrations-base.sh, which that step runs, reads it and hands the base
    # it picks to the command as an argument, and go reads it nowhere.
    "MIGRATION_BASE",
    "PREVIOUS_COMMIT",
    # postgres-roundtrips.sh selects measurements with these, not what go builds.
    "ROUND_TRIPS_EVERY",
    "ROUND_TRIPS_MODE",
    "TESTCONTAINERS_RYUK_DISABLED",
    # .github/scripts/check-private-names.sh's public-only switch. The private-names jobs of
    # ci-job-lint.yaml and docs-site.yaml set it, since a pull request's own workflow files run them
    # and they hold no secret, and this check reads every step of a called file beside the go
    # commands its other job runs. go reads it nowhere.
    "PRIVATE_NAME_PUBLIC_ONLY",
    # The workflow revision every step "Read the service's settings back" sets in its own env:,
    # which .github/scripts/postgres-service-settings.sh reads at run time to choose the settings
    # list it holds the job's Postgres service to (check-workflow-files.sh's rule 7 requires both).
    # Each job with a Postgres service runs go commands after that step, and around_job reads the
    # env of every step of the job. go reads neither name.
    "WORKFLOW_REPOSITORY", "WORKFLOW_SHA",
})

# The wrapper ci-job-envoy-go.yaml's jobs run each Go test binary through, which records the CPU
# each binary took (.github/ci-notes/ci.md#the-cpu-time-of-each-envoy-go-test-binary), and the
# one GOFLAGS value env_reason takes: `-exec` naming it. With -exec go compiles the same files,
# and the wrapper hands the test binary its arguments unchanged, so the same tests run - the rule
# ENV_ALLOWED's comment states - and .github/scripts/go-cpu.test.sh holds the wrapper to that. It
# is taken only as GOFLAGS' whole value, only in a workflow's or a job's env:, never a step's,
# and only for the steps of a ci.yaml job whose gate reads the wrapper (exec_wrapped_jobs), so a
# change to the wrapper selects the job it runs in. The grant is the job's, not the file's:
# ci.yaml holds the envoy-go job beside every other job, and a file two jobs call runs its steps
# for each of them, so in one file the value is taken for the steps of a job whose gate reads the
# wrapper and refused for the steps of any other job. Any other GOFLAGS value - another -exec,
# this one beside another entry, this one in a step's env: - is a name outside ENV_ALLOWED.
GO_CPU_WRAPPER = ".github/scripts/go-cpu-exec.py"
GO_CPU_GOFLAGS = "-exec=${{ github.workspace }}/" + GO_CPU_WRAPPER


def exec_wrapped_jobs(gates) -> set:
    """The ci.yaml jobs whose steps may run under a workflow or job env: that sets GOFLAGS to
    GO_CPU_GOFLAGS: each that some gate on it reads GO_CPU_WRAPPER through, a read whose glob
    matches the wrapper's path and none of whose `but` globs does."""
    return {g.job for g in gates for r in g.reads
            if glob_regex(r.glob).fullmatch(GO_CPU_WRAPPER)
            and not any(glob_regex(b).fullmatch(GO_CPU_WRAPPER) for b in r.but)}


def env_reason(document: dict, job: dict, steps: list, exec_wrapped: bool = False) -> str:
    """The first env: block of the workflow, the job or one of the steps that can change what a go
    command compiles (an expression, or a name outside ENV_ALLOWED), or ''. `exec_wrapped` says
    the steps are run by a ci.yaml job of exec_wrapped_jobs, so the workflow's and the job's env:
    may set GOFLAGS to GO_CPU_GOFLAGS; a caller that does not say refuses every GOFLAGS, as it is
    refused for the steps of any job whose gate does not read the wrapper."""
    blocks = [("the workflow's", document.get("env"), exec_wrapped), ("the job's", job.get("env"), exec_wrapped)]
    blocks += [(f'step "{step_label(s)}"\'s', s.get("env"), False) for s in steps]
    for where, env, takes_exec in blocks:
        if env is not None and not isinstance(env, dict):
            return f"{where} env is an expression"
        for name in env or {}:
            if name in ENV_ALLOWED or (takes_exec and name == "GOFLAGS" and env[name] == GO_CPU_GOFLAGS):
                continue
            return f"{where} env sets {name}"
    return ""


def shell_reason(document: dict, job: dict, steps: list) -> str:
    """What runs the job's run: scripts other than GitHub's default bash does, unseen in the
    script: a container: on the job, a defaults.run.shell of the workflow or the job, or a shell:
    of one of the steps; or ''."""
    if job.get("container") is not None:
        return "the job runs in a container:"
    for where, holder in (("the workflow's", document), ("the job's", job)):
        if run_default(holder, "shell") is not None:
            return f"{where} defaults.run.shell is `{run_default(holder, 'shell')}`"
    for step in steps:
        if step.get("shell") is not None:
            return f'step "{step_label(step)}" runs under shell: `{step["shell"]}`'
    return ""


# A run: step that changes every later step's environment, which a go command reads beyond its line.
ENV_WRITE = re.compile(r"\$\{?GITHUB_(?:ENV|PATH)\b|\bgo\s+env\s+-w\b")


def job_reason(job: dict) -> str:
    """The first step of the job whose run: writes $GITHUB_ENV or $GITHUB_PATH or runs `go env -w`,
    which reach every later go command of the job without showing on its line, or ''. Read line by
    line through script_lines, as a step's go commands are: a `#` line is not a command, so a step
    whose comment names $GITHUB_ENV to say it writes none writes none here either."""
    for step in job.get("steps") or []:
        for line in script_lines(str(step.get("run", ""))):
            written = ENV_WRITE.search(line)
            if written:
                return f'step "{step_label(step)}" runs `{written.group(0)}`, which every later step inherits'
    return ""


def job_up_to(job: dict, step: dict, including: bool = True) -> dict:
    """The job as `step` sees it: its steps before that one, and with `including` that one too. A
    step's write of $GITHUB_ENV or $GITHUB_PATH reaches only the steps after it, so a step later in
    the job moves nothing `step` runs: reading the whole job would refuse a pinned step, or widen a
    claimed command, for a write that comes after it. `step`'s own script is read with it where
    that script is no pin: its `go env -w` reaches its later go commands. A pinned step's own
    script is what its entry pins, so refuse_off_pin reads only the steps before it. The whole job
    where `step` is none of its steps."""
    steps = job.get("steps") or []
    at = next((i for i, s in enumerate(steps) if s is step), None)
    return job if at is None else {**job, "steps": steps[:at + 1] if including else steps[:at]}


def around_reason(document: dict, job: dict, steps: list, exec_wrapped: bool = False) -> str:
    """The first thing outside a go command's line that can change what it compiles: an env:,
    a step writing the job's environment, a shell or a container; or ''. `steps` are the steps
    that may start it, and `exec_wrapped` is env_reason's: true only for the steps of a ci.yaml job
    of exec_wrapped_jobs."""
    return env_reason(document, job, steps, exec_wrapped) or job_reason(job) or shell_reason(document, job, steps)


def clean_dir(path: str) -> str:
    return path.strip().removeprefix("./").rstrip("/") or "."


def tag_set(tags: str) -> frozenset:
    return frozenset(t for t in tags.split(",") if t)


# A ci.yaml job that calls a local reusable workflow gives it its steps: the go commands, the
# env: blocks, the shells and the directories that decide what the job compiles are in that file,
# not here. So a gate on such a job is read over the jobs of the file it calls, each under that
# file's own env: and defaults (a called workflow inherits neither from its caller).
def step_holders(documents: dict) -> list:
    """Where every ci.yaml job's steps are, as (the ci.yaml job a gate names, the workflow file
    holding the steps, the job holding them there, that file's document, that job): the job
    itself, and, when it calls a local workflow, each job of that workflow it runs
    (called_job_owners). The documents are workflow_documents' set, which holds each called file
    once however many jobs name it; a job of a file several jobs call is listed once per caller
    that runs it, since each caller's gate is held to it."""
    ci = documents[WORKFLOW]
    units = [(job_id, WORKFLOW, job_id, ci, job or {}) for job_id, job in (ci.get("jobs") or {}).items()]
    for path, callers in workflow_callers(ci).items():
        called = documents.get(path) or {}
        called_jobs = called.get("jobs") or {}
        units += [(owner, path, name, called, called_job or {})
                  for name, called_job in called_jobs.items()
                  for owner in called_job_owners(callers, name, called_jobs)]
    return units


def where_job(path: str, name: str, owner: str) -> str:
    """How an error names the job a step is in. A job of ci.yaml, and a job of a called file
    carrying its caller's own id (.github/workflows/ci-job-<id>.yaml, which holds that one job's
    steps), is named by that id alone: the two are one job to a reader, and the `::error file=`
    of every refusal here names the file either way. A called file that gives the job an id of
    its own (dispatch-browser.yaml's shard, alone, multiprocess and merge) is named with the
    ci.yaml job that calls it, which a reader would otherwise look for in ci.yaml."""
    return f"job {name}" if path == WORKFLOW or name == owner else f"job {name} of {path}, which job {owner} calls"


def owner_steps(units: list, owner: str) -> list:
    """Every step a ci.yaml job runs: its own, and those of the jobs of a workflow it calls."""
    return [s for own, _, _, _, job in units if own == owner for s in job.get("steps") or []]


def gated_steps(units: list, g: Gate) -> list:
    """(the job that holds it, the step) for each step named like a step gate's step in the gate's
    file, over every job of that file ci.yaml's job g.job runs: the job of that id, or another job
    of the file it calls (the go-notices job of ci-job-lint.yaml, beside its job lint). The gate
    holds when exactly one is found, whichever job holds it."""
    return [(name, s) for own, path, name, _, job in units if own == g.job and path == g.workflow
            for s in job.get("steps") or [] if step_matches(s, g.step)]


def held_in(found: list, g: Gate) -> str:
    """How a step gate's refusal names the jobs holding the steps gated_steps found, where one of
    them is not the job of the gate's own id; '' where none is, so the refusal reads as before."""
    jobs = list(dict.fromkeys(name for name, _ in found))
    if not set(jobs) - {g.job}:
        return ""
    names = f"job {jobs[0]}" if len(jobs) == 1 else f"jobs {', '.join(jobs[:-1])} and {jobs[-1]}"
    steps = "the one step of that name is" if len(found) == 1 else f"the {len(found)} steps of that name are"
    return f"; {steps} in {names} of {g.workflow}"


def around_job(units: list, owner: str, wrapped: set) -> str:
    """The first thing around a ci.yaml job that can change what a go command of a script it runs
    compiles, over every step of the job and of each job of a workflow it calls, each read under
    the env:, defaults and container of the file that holds it, whose workflow and job env: may set
    GOFLAGS to GO_CPU_GOFLAGS where `wrapped` (exec_wrapped_jobs) holds `owner`; or ''. Every
    step, since which one starts the script is nothing this check can prove: a step can start it
    through another script, from another directory or by a test it compiles, and a step that
    names its path may only chmod or lint it. So a write after the last step that shows a start
    still counts: the check errs wide, never narrow."""
    for own, _, _, holder, job in units:
        reason = around_reason(holder, job, job.get("steps") or [], own in wrapped) if own == owner else ""
        if reason:
            return reason
    return ""


def exact_entries(names) -> str:
    """How a refusal names the gates whose Exact entries pin one step."""
    names = sorted(set(names))
    return f"gate {names[0]}'s exact entry" if len(names) == 1 else f"the exact entries of gates {', '.join(names)}"


def refuse_off_pin(path: str, where: str, step: dict, holder: dict, job: dict, workdir: str, entries: list,
                   exec_wrapped: bool, problems: list[Annotation]) -> None:
    """Refuse a run: step its Exact entries pin (`entries`, each (the gate's filter, Exact)) where
    the step is not what they pin: a script or a directory other than an entry's, named by the
    first line that differs (pin_difference) or by both directories, and an env, shell, container
    or step of the job before this one (around_reason over job_up_to, `exec_wrapped` being
    env_reason's) that can change what its go commands compile or which tests they run. Its own
    script's writes are the pin's to hold.

    Refused rather than read as reading everything, which a step off its pin once counted as. The
    pin is also the table's word for which tests the step runs - ci_job_reads.py builds the
    text-check step's -run from TEXT_CHECK_TESTS, the names envoy-go's step of what the race build
    cannot run leaves out - and reading everything says nothing where the filter selects every Go
    file already, as the text_checks filter does: a guard test dropped from that -run ran in no job
    while this check passed, and so did one a `GOFLAGS: -skip=` in the step's env skipped. No pinned
    step runs under such an env, shell or container. Entries of two gates pinning one text make one
    refusal, and the gates' entries of one step one refusal of what surrounds it."""
    label = step_label(step)
    script = str(step["run"])
    pins = defaultdict(set)  # (the script an entry pins, as pin_difference compares it; its directory) -> gates
    for name, e in entries:
        pins[(e.script.rstrip(), clean_dir(e.workdir))].add(name)
    off_pin = False
    for (pinned_script, directory), names in pins.items():
        drift = [d for d in (pin_difference(script, pinned_script),
                             "" if workdir == directory else f"it runs in {workdir}, the entry's in {directory}") if d]
        if drift:
            off_pin = True
            pin = "pins" if len(names) == 1 else "pin"
            problems.append(error(path, f"{where} step \"{label}\" is off the script and directory "
                                        f"{exact_entries(names)} {pin} it to: {'; '.join(drift)}; make the step run "
                                        f"that text there again, or change {'the entry' if len(names) == 1 else 'the entries'}, "
                                        f"and any list of ci_job_reads.py its text is built from, with the step"))
    # A step already refused as off its pin is not refused again for a character its script holds.
    moved = (around_reason(holder, job_up_to(job, step, including=False), [step], exec_wrapped)
             or ("" if off_pin else script_reason(script)))
    if moved:
        problems.append(error(path, f"{where} step \"{label}\" is pinned whole by {exact_entries(n for n, _ in entries)}, "
                                    f"but {moved}, and that can change what its go commands compile, or which tests "
                                    f"they run, where no pin holds it; remove it, or put what it sets on the step's "
                                    f"own script, where the pin holds it, or, for a name with which go compiles the "
                                    f"same files and runs the same tests, add it to ENV_ALLOWED"))



# ---------------------------------------------------------------- the check
GATES_DIR = ".github/ci-gates"


def declared(g: Gate) -> str:
    """The file of .github/ci-gates that declares a gate, which every refusal about the gate
    names: the loader appends that file to the gate's reads last (ci_filter_sources.load_gate_files),
    after any read of the directory the gate declares itself."""
    return next((r.glob for r in reversed(g.reads) if r.glob.startswith(f"{GATES_DIR}/")
                 and r.glob.endswith(".py") and "*" not in r.glob), ".github/scripts/ci_job_reads.py")


def check_script_steps(data, units: list, caller_jobs: dict, inputs_of: dict,
                       excluded: dict, problems: list[Annotation]) -> None:
    """See the script half of rule 4 in check-ci-filters.sh's header.

    Read the caller's if:, the called job's if: and the step's if:. Resolve inputs through the
    caller's with:. A citation counts only when no other step of the job answers to it.
    """
    index = defaultdict(set)  # a citation() text -> the CITED entries that make it
    for entry in CITED:
        index[citation(*entry)].add(entry)
    scripts = set()
    cited = defaultdict(set)  # (script, filter, caller job) -> the citations for that script
    gate_jobs = {(g.filter, g.job) for g in data.GATES}
    for g in data.GATES:
        for r in gate_runs(g):
            if r.source:
                scripts.add(r.source)
                cited[(r.source, g.filter, g.job)] |= cited_in(r.why, index)
    for own, path, name_there, _, job in units:
        caller = caller_jobs.get(own) or {}
        passed = inputs_of.get((path, own), {})
        around = set(gated_filters(str(caller.get("if", ""))))
        if path != WORKFLOW:
            around |= set(gated_filters(resolve_condition(str(job.get("if", "")), passed)))
        steps = job.get("steps") or []
        for step in steps:
            own_if = set(gated_filters(resolve_condition(str(step.get("if", "")), passed)))
            gating = (around | own_if) - {REF_OUTPUT} - set(excluded)
            if not gating:
                continue
            named = {script for text in step_texts(step) for script in scripts_named(text, scripts)}
            if not named:
                continue
            where = f"{where_job(path, name_there, own)} step \"{step_label(step)}\""
            for script in sorted(named):
                for f in sorted(gating):
                    refs = {ref for p, j, ref in cited.get((script, f, own), ())
                            if (p, j) == (path, name_there) and step_matches(step, ref)}
                    if any(sum(1 for s in steps if step_matches(s, ref)) == 1 for ref in refs):
                        continue
                    if (f, own) not in gate_jobs:
                        reason = (f"a script a Run of {GATES_DIR} lists go commands of, and filter {f} gates "
                                  f"the step, but no gate of {GATES_DIR} covers it (a gate of {f} on job {own}), "
                                  f"so that filter is held to nothing the script compiles there; add a gate of "
                                  f"{f} on job {own} with a Run of the script whose why cites the step with at()")
                    elif refs:
                        reason = (f"and a Run of it in gate {f} on job {own} cites the step only as "
                                  f"\"{min(refs)}\", which more than one step of the job answers to, so it "
                                  f"declares none of them; cite each step by its own id: or run: text")
                    else:
                        reason = (f"a script a Run of {GATES_DIR} lists go commands of, but no Run of it in gate "
                                  f"{f} on job {own}, which gates this step, cites the step, so filter {f}, which "
                                  f"can skip the step, is held to nothing the script compiles there; add a Run of "
                                  f"the script to that gate whose why cites the step with at()")
                    problems.append(error(path, f"{where} runs {script}, {reason}"))


def check_table(documents: dict, data, files: set, problems: list[Annotation]) -> dict:
    """The table must say what ci.yaml says: every gate a filter the changes job hands on to a
    real job, every go command a job's run: steps start listed, every pin and citation still
    found. `documents` is
    ci.yaml and every workflow its jobs call (workflow_documents), since a gate's job may hold
    its steps in a called file: the caller job in ci.yaml keeps the id and the `if:`, so the
    filter test is read off ci.yaml, and the steps are read off that file, which step_holders
    pairs back with the ci.yaml job that runs them. Returns, per
    filter, each claimed command it does not reduce: (Run, the command as the job runs it, why)."""
    caller_jobs = documents[WORKFLOW].get("jobs") or {}
    gates = {g.filter: g for g in data.GATES}
    excluded = dict(data.EXCLUDED)
    outputs = handed_on(documents[WORKFLOW])
    # Every output the changes job writes, by name: what a needs.changes.outputs.<name> can read.
    changes_outputs = set(((caller_jobs.get("changes") or {}).get("outputs")) or {})
    for name in sorted(set(gates) & set(excluded)):
        problems.append(error(GATES_DIR, f"{name} is both a gate and EXCLUDED"))
    # What each called file's conditions gate on, which is the caller's to say: a condition of
    # ci.yaml names its filter outright, one of a called file names an input the caller passes
    # that filter's output in.
    inputs_of = input_expressions(documents, problems)
    # Rule 3 over every document of the set: a called file's job or step is gated through an
    # input of its own, resolved to the expression the caller that runs it passes, and the
    # refusal names the file the condition is in. REF_OUTPUT is no filter: the condition reading
    # it is check_ci_ok's. Rule 23 over the same conditions: one reading LIST_OUTPUT reads it in
    # its one shape, each refusal said once however many callers run the file.
    units = step_holders(documents)
    gated = defaultdict(set)  # (workflow, job) -> filters its job-level if: names
    refused = set()
    # Rule 28: what claims each gated job and step. A filter's read set is computed from the
    # gates that declare it, and each gate names one job (and, for a step's gate, one step), so a
    # job gated on a filter that only another job's gate declares runs on a filter computed from
    # that other job's reads: it passes every other rule while nothing holds its own reads, which
    # is what deleting one of two gate files that declare one filter leaves (tool-fallback.py and
    # tool-fallback-arm.py both declare tool_fallback). A gate of the filter names the job whether
    # it holds the job or one step of it, and a step is held to a gate of its filter on its own job,
    # not on itself: the steps that ready a gated step (a cache restore, a sysctl, a fetch) share
    # its gate and read nothing the gated step's gate does not declare.
    claimed_jobs = {(g.filter, g.job) for g in data.GATES}
    for own, path, job_id, _, job in units:
        for step, condition in conditions(job):
            resolved = resolve_condition(condition, inputs_of.get((path, own), {}))
            for refusal in (spelling_refusals(condition, path, where_if(job_id, step))
                            + list_refusals(resolved, path, job_id, step)
                            + carrier_condition_refusals(resolved, path, job_id, step)):
                if (path, refusal.message) not in refused:
                    refused.add((path, refusal.message))
                    problems.append(refusal)
            for name in gated_filters(resolved):
                if name == REF_OUTPUT:
                    continue
                if step is None:
                    gated[(path, job_id)].add(name)
                where = where_if(job_id, step)
                if name not in gates and name not in excluded and (path, where, name) not in refused:
                    refused.add((path, where, name))
                    problems.append(error(path, f"{where} is gated on filter {name}, which no file of "
                                                f"{GATES_DIR} declares as a gate or as EXCLUDED; add the gate "
                                                f"with its reads"))
                    continue
                if name not in gates or (path, where, name, "claim") in refused:
                    continue
                if step is None and path == WORKFLOW and (name, job_id) not in claimed_jobs:
                    refused.add((path, where, name, "claim"))
                    declaring = sorted({f"{g.job}" + (f' step "{g.step}"' if g.step else "")
                                        for g in data.GATES if g.filter == name})
                    problems.append(error(path, f"{where} is gated on filter {name}, but no file of {GATES_DIR} "
                                                f"declares a gate of {name} for job {job_id} (the gates of {name} "
                                                f"name {', '.join(declaring)}), so nothing holds what job {job_id} "
                                                f"reads; add its gate file with its reads"))
                elif step is not None and (name, own) not in claimed_jobs:
                    refused.add((path, where, name, "claim"))
                    problems.append(error(path, f"{where} is gated on filter {name}, but no file of {GATES_DIR} "
                                                f"declares a gate of {name} for job {own}'s steps in {path}, so "
                                                f"nothing holds what the step reads; add its gate file with its "
                                                f"reads"))
            # A not-true test gates on no filter, but the output it reads must be one the changes
            # job writes: needs.changes.outputs of any other name is empty on every run, so the test
            # always holds. LIST_OUTPUT and filter_verdicts are left to their own refusals (rule 23
            # and carrier_condition_refusals); what an output reads is rule 19's.
            for name in NOT_TRUE_REF.findall(resolved):
                where = where_if(job_id, step)
                if (name not in changes_outputs and name not in (LIST_OUTPUT, "filter_verdicts")
                        and (path, where, name) not in refused):
                    refused.add((path, where, name))
                    problems.append(error(path, f"{where} tests needs.changes.outputs.{name} for not being "
                                                f"'true', and the changes job has no output {name}, so "
                                                f"needs.changes.outputs.{name} is empty on every run and the "
                                                f"test always holds"))
    # Rule 23's spelling half over the values ci.yaml's jobs hand the workflows they call, which
    # are what a called file's conditions are resolved through.
    for job_id, job in caller_jobs.items():
        for name, value in ((job or {}).get("with") or {}).items():
            for refusal in spelling_refusals(str(value), WORKFLOW, f"job {job_id}'s with: {name}"):
                if (WORKFLOW, refusal.message) not in refused:
                    refused.add((WORKFLOW, refusal.message))
                    problems.append(refusal)
    # Rule 23's third half outside conditions: no script, value or input of a step reads the list,
    # the verdict object or the payload but in the places that hand them on or report from them.
    problems.extend(carrier_text_refusals(documents, units))
    # A step that reads its filter out of the list of matched filters has it handed on by that
    # list, which names every filter of the generated file that matched (rule 19 holds the output
    # to its one value): only a gate read as an output of its own needs that output.
    list_output = LIST_OUTPUT in (((caller_jobs.get("changes") or {}).get("outputs")) or {})
    for g in data.GATES:
        found = gated_steps(units, g) if g.step else []
        via_list = list_output and any(
            g.filter in LIST_GATE.findall(
                resolve_condition(str(s.get("if", "")), inputs_of.get((g.workflow, g.job), {})))
            for _, s in found)
        if g.filter not in outputs and not via_list:
            problems.append(error(WORKFLOW, f"{g.job} has no filter {g.filter} in the changes job: no output of it "
                                            f"hands on the paths-filter step's {g.filter}, so the job's if: reads an "
                                            f"empty output"))
        # The caller job is ci.yaml's, whichever file holds the steps: it keeps the job id and
        # the `if:` that tests the filter, so both are looked for there.
        if g.job not in caller_jobs:
            problems.append(error(declared(g), f"gate {g.filter} names job {g.job}, which {WORKFLOW} does not have"))
            continue
        steps_document = documents.get(g.workflow)
        if steps_document is None:
            problems.append(error(declared(g), f"gate {g.filter} holds job {g.job}'s steps in {g.workflow}, which "
                                               f"{WORKFLOW} neither is nor calls"))
            continue
        if g.step:
            if len(found) != 1 or g.filter not in gated_filters(
                    resolve_condition(str(found[0][1].get("if", "")), inputs_of.get((g.workflow, g.job), {}))):
                problems.append(error(g.workflow, f"gate {g.filter} names step \"{g.step}\" of {g.job}, but "
                                                  f"no single step of that name has an if: on "
                                                  f"needs.changes.outputs.{g.filter}, nor one reading "
                                                  f"{g.filter} out of needs.changes.outputs.{LIST_OUTPUT}"
                                                  f"{held_in(found, g)}"))
        elif (steps_document.get("jobs") or {}).get(g.job) is None:
            problems.append(error(declared(g), f"gate {g.filter} names job {g.job}, which {g.workflow} does not have"))
        elif g.filter not in gated[(WORKFLOW, g.job)]:
            problems.append(error(WORKFLOW, f"job {g.job}'s if: does not test needs.changes.outputs.{g.filter}"))
    for name, kept in excluded.items():
        if name not in outputs:
            problems.append(error(kept.source or GATES_DIR,
                                  f"EXCLUDED names filter {name}, which no output of the changes job hands on"))

    # Every go command line of a run: step must be claimed: by a pinned Run of a gate on that job,
    # or by an Exact entry pinning the step's whole script. A line claimed by a Run is reduced only
    # in its one simple form, the whole script of its step, under an env, job, shell and directory
    # that cannot move it; its packages, -tags, -race and mode must then be exactly the Run's. Any
    # other claimed command is unreduced and falls to everything a go command can read. A step an
    # Exact entry pins is refused instead when its script or directory is not the entry's, naming
    # the first line that differs or both directories, and when its env, shell, container or job
    # could move what it compiles, naming what does.
    # Each index is keyed by the ci.yaml job the gate names, which is the job that runs the
    # steps wherever they are: a job that calls a reusable workflow keeps its id, its
    # `needs: changes` and its whole if: condition and holds its steps in the called file,
    # whose own job ids are its to choose. The caller job has no run: step of its own, so the
    # two never answer for each other.
    skipped = {key for key, names in gated.items() if names and names <= set(excluded)}
    # A called file's jobs run inside the caller job's run and under its `if:`, so a caller whose
    # gate is EXCLUDED hands its skip to them: the loop below passes over a step of a called file
    # whose caller is skipped, and the go commands of those steps, read as that caller's, are the
    # other check's too, exactly as the caller's own would be. A job a caller with a gate of this
    # table also runs is read as that caller's alone (dispatch-browser.yaml's jobs, which
    # dispatch-references runs beside dispatch-browser and dispatch-browser-pr).
    claims = defaultdict(list)  # (the ci.yaml job, step label) -> pinned texts
    exacts = defaultdict(list)  # (the ci.yaml job, step label) -> (the gate's filter, Exact)
    owner = {}  # id(Run) -> the gate's filter
    # filter -> (Run, the command as the job runs it, why it is not reduced, the text of all that can
    # move it, which modules_left_out reads for a module it names)
    unreduced = defaultdict(list)
    # The ci.yaml jobs whose steps' workflow and job env: may set GOFLAGS to GO_CPU_GOFLAGS (its
    # comment says why).
    wrapped = exec_wrapped_jobs(data.GATES)
    for g in data.GATES:
        for r in g.runs:
            if not (r.step or r.source) or not r.text:
                problems.append(error(declared(g), f"gate {g.filter}'s run {r.workdir} {' '.join(r.pkgs)} is pinned "
                                                   f"to no step or source text"))
            if r.step:
                claims[(g.job, r.step)].append(r)
                owner[id(r)] = g.filter
        for e in g.exact:
            exacts[(g.job, e.step)].append((g.filter, e))
    for own, path, name_there, holder, job in units:
        if (path, name_there) in skipped or (WORKFLOW, own) in skipped:
            continue
        for step in job.get("steps") or []:
            if "run" not in step:
                continue
            script = str(step["run"])
            workdir = step_workdir(holder, job, step)
            entries = [fe for (j, ref), fes in exacts.items() if j == own and step_matches(step, ref) for fe in fes]
            if entries:
                refuse_off_pin(path, where_job(path, name_there, own), step, holder, job, workdir, entries,
                               own in wrapped, problems)
                continue  # every go line of the step is claimed by its Exact entries
            around = around_reason(holder, job_up_to(job, step), [step], own in wrapped) or script_reason(script)
            mine = [r for (j, ref), rs in claims.items() if j == own and step_matches(step, ref) for r in rs]
            for line in go_lines(script):
                where = f"{where_job(path, name_there, own)} step \"{step_label(step)}\" runs `{line}`"
                pinned = [r for r in mine if squash(r.text) in squash(line)]
                if not pinned:
                    problems.append(error(path, f"{where}, which no Run of a gate in {GATES_DIR} lists; add it "
                                                 f"to the job's gate so its closure is computed"))
                    continue
                reason = around or ("" if script_lines(script) == [line] else
                                    "it is not its step's whole run: script, comments and blank lines aside")
                named, tags, mode, race, chdir, reason = (reduce_line(line) if not reason else
                                                          (None, None, None, None, None, reason))
                # The directory the command itself runs in: the step's, moved by its `go -C`.
                here = clean_dir(os.path.normpath(os.path.join(workdir, chdir))) if chdir else workdir
                # What can move the command: the directory it runs in, the env and defaults of the
                # file, and the job up to and including its step (the job's env, defaults and
                # container, and each of those steps' script, env and directory).
                moves = repr((here, holder.get("env"), holder.get("defaults"), job_up_to(job, step)))
                for r in pinned:
                    if here != clean_dir(r.workdir):
                        unreduced[owner[id(r)]].append((r, where, reason or f"its step runs in {here}, the Run in {r.workdir}", moves))
                        continue
                    if reason:
                        unreduced[owner[id(r)]].append((r, where, reason, moves))
                        continue
                    parts = []
                    extra = sorted(named - set(r.pkgs))
                    missing = sorted(set(r.pkgs) - named)
                    if extra:
                        parts.append(f"it also names {' '.join(extra)}")
                    if missing:
                        parts.append(f"it no longer names {' '.join(missing)}")
                    if tags != tag_set(r.tags):
                        parts.append(f"it builds with -tags {','.join(sorted(tags)) or '(none)'}, the Run with "
                                     f"{','.join(sorted(tag_set(r.tags))) or '(none)'}")
                    if race != r.race:
                        parts.append("it runs with -race, the Run without" if race else "it runs without -race, the Run with it")
                    if mode != r.mode:
                        parts.append(f"its go command is a {mode} run, the Run a {r.mode} run")
                    if parts:
                        problems.append(error(path, f"{where}, which is not the Run's "
                                                    f"({' '.join(r.pkgs)}): {'; '.join(parts)}; make the Run of the gate in {GATES_DIR} "
                                                    f"name exactly the packages, tags, -race and mode the line does, so the closure "
                                                    f"the job's filter is computed from is the one it compiles"))
    for (job_id, ref), fes in exacts.items():
        steps = [s for s in owner_steps(units, job_id) if "run" in s and step_matches(s, ref)]
        if len(steps) != 1:
            for name, _ in fes:
                problems.append(error(GATES_DIR, f"gate {name}'s exact entry names step \"{ref}\" of job {job_id}, "
                                                 f"which is not one run: step of it; update or remove the entry"))
    for (job_id, ref), rs in claims.items():
        steps = [s for s in owner_steps(units, job_id) if step_matches(s, ref)]
        text = squash(" ".join(str(s.get("run", "")) for s in steps))
        for r in rs:
            if not steps or squash(r.text) not in text:
                problems.append(error(GATES_DIR, f"job {job_id} step \"{ref}\" no longer runs `{r.text}`; update or "
                                                 f"remove the Run"))
    check_script_steps(data, units, caller_jobs, inputs_of, excluded, problems)
    # A script's go command is held exact rather than reduced: the line holding the pinned text is
    # that text alone, uncontinued, and no env:, shell: or defaults.run.shell of the workflow, the
    # job or its steps, no container: and no environment write of the job can move it - over every
    # step of the job (around_job), since the check cannot prove which step starts the script. A
    # job that calls a workflow runs the script from that workflow's jobs, so each of them is read
    # the same way. Its variables are the Run author's.
    for g in data.GATES:
        for r in g.runs:
            if not r.source:
                continue
            if r.source not in files:
                problems.append(error(r.source, f"{r.source} no longer holds `{r.text}`, the go command "
                                                f"gate {g.filter} lists; update or remove the Run"))
                continue
            source_text = read_repository_text(REPO / r.source)
            if squash(r.text) not in squash(source_text):
                problems.append(error(r.source, f"{r.source} no longer holds `{r.text}`, the go command "
                                                f"gate {g.filter} lists; update or remove the Run"))
                continue
            lines = source_text.split("\n")
            held = [i for i, line in enumerate(lines) if r.text in line]
            reason = around_job(units, g.job, wrapped) or ("" if held else "its text spans lines")
            for i in held:
                line = lines[i].strip(" \t")
                if not reason and line != r.text:
                    reason = f"its line is `{line}`, not the text alone"
                elif not reason and continued(lines, i):
                    reason = "it is part of a backslash continuation"
            if reason:
                # What can move the command: the whole script, and each job that may run it with
                # the env and defaults of the file that holds it, read as around_job reads them.
                moves = source_text + "\n" + repr([(holder.get("env"), holder.get("defaults"), job)
                                                   for own, _, _, holder, job in units if own == g.job])
                unreduced[g.filter].append((r, f"{r.source}, which job {g.job} runs, runs `{r.text}`", reason, moves))
    # A citation names the workflow file that holds the step: ci.yaml, or a workflow one of its
    # jobs calls. The step must still be there, so a rename or a move fails here. The set already
    # holds every workflow ci.yaml calls, so only a citation naming another file is read here.
    cited_documents = dict(documents)
    for path, job_id, ref in CITED:
        if path not in cited_documents:
            cited_documents[path] = load_repository_yaml(REPO / path) or {} if (REPO / path).is_file() else None
        cited = cited_documents[path]
        if cited is None:
            problems.append(error(".github/scripts/ci_job_reads.py", f"a why cites step \"{ref}\" of job "
                                                                      f"{job_id} in {path}, which is not in the repository"))
            continue
        if not any(step_matches(s, ref) for s in ((cited.get("jobs") or {}).get(job_id) or {}).get("steps") or []):
            problems.append(error(".github/scripts/ci_job_reads.py", f"a why cites step \"{ref}\" of job "
                                                                      f"{job_id}, which {path} does not have"))
    return unreduced

# The lists of ci-ok's classes ci.yaml's env carried until each job's class was read off its own
# if: (ci-ok-classes.jq): a list of every job beside the jobs is the line two pull requests that
# each add a job both edit. A branch made before keeps its copy when it
# merges main, and a list nothing reads would stand beside the jobs unremarked.
OLD_CLASS_LISTS = ("CI_OK_SELECTED_BY", "CI_OK_PULL_REQUEST_ONLY", "CI_OK_ALWAYS_RUN")
# The program every reader of ci-ok's classes runs (ci_ok_classes.py), whose unclassified jobs this
# check refuses. Read from the tree checked, as every other input of the check is.
CLASSES_PROGRAM = ".github/scripts/ci-ok-classes.jq"
# The step every job but `changes` and the exempt ones ends with (.github/actions/ci-ok-report):
# it posts the failing ci-ok of a merge-group run its own job's result decides, so its inputs are
# fixed.
REPORT_ACTION = "./.github/actions/ci-ok-report"
REPORT_CHANGES = "${{ toJSON(needs.changes) }}"
REPORT_STATUS = "${{ job.status }}"
# A report step's `job:` that reads an input of its file rather than naming the caller outright,
# resolved through the calling job's `with:`.
CALLER_VALUE = re.compile(r"\$\{\{\s*inputs\.([A-Za-z0-9_-]+)\s*\}\}")
# The checks main's ruleset requires, each carried by the ci.yaml job of that name: a job's own
# check run is in its run's own check suite, where one POSTed with POST /repos/.../check-runs
# joins the Actions App's first suite at that commit. ci-ok is the verdict over every other job,
# pr-title runs check-pr-text.sh on a pull request and a merge group. No other job of ci.yaml may
# carry one of these names, since a job posts the check its display name gives and a skipped job
# posts a passing one.
#
# Each of the two carries the one `name:` DISPATCH_NAMES gives it, and no other. GitHub evaluates
# a job's name only when the job runs. ci-ok runs on every event, and is named `ci-ok` on every
# run but a dispatch of any ref other than exactly refs/heads/main. pr-title runs on every run but
# a draft's (PR_TITLE_IF), and its steps check nothing on a dispatch or a scheduled run, where it
# carries a name of its own. A draft's run skips it, leaves the name
# unevaluated, and its check run carries the expression's text, which is no pr-title either; a
# dispatch once did the same, and its check run was named by the expression's literal text
# (#5231's head 1bca361a). A dispatch of a branch tests the branch's own
# tree, not its merge with the base, and its check runs land on the branch's head, which is a
# pull request's head: under the plain name that commit carried a second ci-ok with another
# tree's verdict, and a skipped pr-title. Pull request #3513 at a368687e carried both on
# 2026-11-21 from workflow_dispatch run 44860519340, a ci-ok success beside its pull_request
# run's failure. GitHub's rollup of the pull request read no check run of the dispatched run,
# but a reader by name (the commit's check-runs list, or a record keeping the higher check run
# id per name) takes the dispatched run's.
#
# Whether a dispatch is of main is read by a shell test in the changes job (REF_STEP), not by an
# expression: GitHub's `==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false
# for the branches refs/heads/Main and refs/heads/MAIN, which git accepts. The step writes
# is_main=true only for exactly refs/heads/main, and the changes job hands it on as
# REF_OUTPUT; a dispatch whose changes job wrote nothing (it failed) is no dispatch of main
# either. pr-title needs no job, so it cannot read that output, and its name carries the event
# alone: on a dispatch of main too it is `pr-title (dispatch)`, which main's ruleset does not read;
# a scheduled run carries no pull request either, so it is `pr-title (schedule)`
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
# What keeps a skipped pr-title from posting a pass named pr-title is that its name is an
# expression at all.
#
# A MERGE_GROUP_CHECKS check (workflow_paths.py) is posted on a pull request's head by another
# workflow, so its ci.yaml job runs on a merge group's first attempt and on a scheduled run
# (MERGE_GROUP_CHECK_JOB_IF) and carries merge_group_check_name's expression, which is the check on
# that attempt alone: a scheduled run, which no merge group started, is `<check> (schedule)`, as
# pr-title's is, and every other run skips the job, evaluates no name, and posts the expression's
# text, never the check.
VERDICT_JOB = "ci-ok"
REF_OUTPUT = "ref_is_main"
REF_OUTPUT_VALUE = "${{ steps.ref.outputs.is_main }}"
REF_STEP_ID = "ref"
REF_STEP_NAME = "Read whether this run's ref is exactly refs/heads/main"
REF_STEP_RUN = ('if [ "$GITHUB_REF" = refs/heads/main ]; then echo is_main=true; else echo is_main=false; fi '
                '>> "$GITHUB_OUTPUT"')
DISPATCH_OFF_MAIN = f"github.event_name == 'workflow_dispatch' && needs.changes.outputs.{REF_OUTPUT} != 'true'"
DISPATCH_NAMES = {
    "ci-ok": f"${{{{ {DISPATCH_OFF_MAIN} && 'ci-ok (dispatch)' || 'ci-ok' }}}}",
    "pr-title": ("${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || "
                 "github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}"),
}
# pr-title's one `if:`: every event this file runs on, a draft's pull request apart, so its name is
# evaluated on a dispatch and a scheduled run too.
PR_TITLE_IF = "${{ !github.event.pull_request.draft }}"
# The verdict job's step that sets every other ci-ok on the head to its conclusion, and the one
# `if:` it carries: it runs after a failed verdict (always()), on no dispatch but one of exactly
# refs/heads/main, since every other ci-ok on such a head is a pull request's or the queue's, and
# not where the hold step runs (HOLD_TERM): a merge group's first attempt whose verdict failed,
# where every ci-ok posted on the head is failure already and the hold must be the job's last
# step (.github/scripts/ci-ok-hold.sh's header).
RECONCILE_STEP = "Set every other ci-ok on this head to this job's conclusion"
HOLD_TERM = "steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1'"
RECONCILE_IF = (f"${{{{ always() && (github.event_name != 'workflow_dispatch' || "
                f"needs.changes.outputs.{REF_OUTPUT} == 'true') && !({HOLD_TERM}) }}}}")


def dispatch_name(job_id: str) -> str:
    """The one `name:` a REQUIRED_CHECKS job carries (the comment above VERDICT_JOB says why). A
    run that skips the job evaluates no name, and its check run carries this expression's text."""
    return DISPATCH_NAMES[job_id]


def quoted_names(named: str) -> set:
    """The single-quoted strings of a `name:` that is an expression, which are the names it can
    evaluate to, and nothing for a plain name."""
    return set(re.findall(r"'([^']*)'", named)) if "${{" in named else set()


# ci.yaml's env entry naming the jobs outside ci-ok's accounting: the job that exists to stop a
# doomed merge-group run, which runs only on merge_group, holds `actions: write`, runs no
# dependency code, reports no result to ci-ok and is no job a verdict waits for, VERDICT_JOB,
# which reports no verdict to itself and judges the jobs its needs: names, and every other
# REQUIRED_CHECKS job (pr-title, and private-names), whose own check run is a required check of its
# own: the queue reads it rather than the verdict, so it carries no report step and the verdict
# waits for nothing of it.
EXEMPT_LIST = "CI_OK_EXEMPT"
# ENV_ALLOWED above reads the same key.


def check_ci_ok(documents: dict, problems: list[Annotation]) -> None:
    """ci-ok.sh fails a job its classes say `changes` selected unless the job succeeded, and
    ci-ok-report.sh reads every selected job's result for the verdict it posts. Both take the
    classes from ci-ok-classes.jq, which reads each job's class off its own if: and leaves
    unclassified a job CI_OK_EXEMPT does not name whose if: tests two outputs of changes, or one
    for not 'true', since ci-ok.sh judges a job by one output and fails a job in no class; this
    check refuses each such job, and works no class out again. The env binds no list of those
    classes (OLD_CLASS_LISTS).
    Every job but `changes` must end
    with the report step, or a merge-group run that job's failure decides posts no ci-ok until
    the verdict job has waited for every other job, and a job that calls
    a workflow must hand that workflow `ci-ok-changes` for its job's report step. Each
    REQUIRED_CHECKS name is a job of this file that carries the name dispatch_name gives it, or for
    a MERGE_GROUP_CHECKS name the one merge_group_check_name gives it, no
    other job carries it or a name expression that can evaluate to it, VERDICT_JOB's reconcile
    step (RECONCILE_STEP) carries RECONCILE_IF, and VERDICT_JOB must need every job of the file
    but itself and
    the exempt ones: a job outside its needs: ends after the verdict that says nothing about it.
    A job EXEMPT_LIST names is outside all of that: it is in no class, it needs no report step,
    and it must carry none, since ci-ok.sh fails a result for a job in no class.

    It judges ci.yaml's jobs alone, and no workflow ci.yaml calls: the classes are read off
    ci.yaml's jobs, and a job that gave its
    steps to a called file keeps its caller here, which is the job ci-ok's verdict needs and the
    one the report step of the called file names. What that called file owes is checked from here
    all the same, through the caller's `uses:`, read out of the document set main() loaded: the
    report step below."""
    # Imported here, not at the top: the harnesses that copy this module into a tree of their own
    # run no check of ci.yaml's verdict and copy no reader of its classes.
    import ci_ok_classes

    document = documents[WORKFLOW]
    jobs = document.get("jobs") or {}
    env = document.get("env") or {}
    for name in OLD_CLASS_LISTS:
        if name in env:
            problems.append(error(WORKFLOW, f"the env binds {name}, a list of ci-ok's classes, which ci-ok reads off "
                                            f"each job's if: ({CLASSES_PROGRAM}): delete it; .github/scripts/ci-router-carry "
                                            f"takes it out of a branch made before"))
    try:
        exempt = json.loads(str(env.get(EXEMPT_LIST, "[]")) or "[]")
    except json.JSONDecodeError as json_error:
        problems.append(error(WORKFLOW, f"the env's {EXEMPT_LIST} is not JSON: {json_error}"))
        return
    if not (isinstance(exempt, list) and all(isinstance(j, str) for j in exempt)):
        problems.append(error(WORKFLOW, f"the env's {EXEMPT_LIST} is not a JSON array of job names"))
        return
    for job_id in sorted(set(exempt) - set(jobs)):
        problems.append(error(WORKFLOW, f"{EXEMPT_LIST} names {job_id}, which is no job of this file; "
                                        f"drop it, or name the job it was meant for"))
    try:
        read = ci_ok_classes.classes(document, REPO / CLASSES_PROGRAM)
    except ci_ok_classes.Unreadable as refusal:
        problems.append(error(CLASSES_PROGRAM, f"ci-ok-classes.jq cannot read ci.yaml's jobs, so no reader of ci-ok's "
                                               f"classes can: {one_line(str(refusal))}"))
        return
    for job_id, outputs in sorted((read.get("unclassified") or {}).items()):
        if len(outputs) > 1:
            problems.append(error(WORKFLOW, f"job {job_id}'s if: tests {len(outputs)} outputs of changes "
                                            f"({', '.join(outputs)}), so ci-ok cannot say which one selects it and ci-ok.sh "
                                            f"fails its result; gate it on one"))
        else:
            problems.append(error(WORKFLOW, f"job {job_id}'s if: tests output {', '.join(outputs)} of changes for not "
                                            f"'true', which skips the job on a run that output selects, so ci-ok cannot "
                                            f"judge it by a class and ci-ok.sh fails its result; gate it on an output "
                                            f"tested for 'true', or name it in {EXEMPT_LIST}"))
    for job_id, job in jobs.items():
        named = str((job or {}).get("name", job_id))
        if job_id in REQUIRED_CHECKS:
            merge_group = job_id in MERGE_GROUP_CHECKS
            want_name = merge_group_check_name(job_id) if merge_group else dispatch_name(job_id)
            if named != want_name:
                carried = f"carries `name: {named}`" if "name" in (job or {}) else "carries no `name:`"
                kind = " that another workflow posts on a pull request's head" if merge_group else ""
                others = (f"every other run that runs the job reports {job_id}" if job_id == VERDICT_JOB else
                          f"a pull request's and a merge group's run report {job_id}, and a dispatch of main "
                          f"and a scheduled run, which carry no pull request's text to check, report "
                          f"{job_id} (dispatch) and {job_id} (schedule)")
                why = (f"it reports {job_id} on a merge group's first attempt alone, a scheduled run, which no "
                       f"merge group started, reports {job_id} (schedule), and every run that skips it posts the "
                       f"expression's text, never a passing {job_id}" if merge_group else
                       f"a workflow_dispatch run of any ref but exactly refs/heads/main, which tests that ref's tree "
                       f"rather than a merge with the base, reports under a name of its own and never sits beside "
                       f"the pull request's {job_id} on the branch's head, while {others}")
                problems.append(error(WORKFLOW, f"job {job_id} {carried}, and {job_id} is a check main's "
                                                f"ruleset requires{kind}: give it `name: {want_name}`, so that {why}"))
            continue
        if named in REQUIRED_CHECKS:
            problems.append(error(WORKFLOW, f"job {job_id} is named {named}, a check main's ruleset "
                                            f"requires, and is not the {named} job: a job posts its own check, and a skipped one "
                                            f"posts a pass, so the job of that name is the only one that may carry it"))
            continue
        for check in sorted(quoted_names(named) & set(REQUIRED_CHECKS)):
            problems.append(error(WORKFLOW, f"job {job_id} carries `name: {named}`, which evaluates to {check} on "
                                            f"some run, a check main's ruleset requires, and is not the {check} job: a "
                                            f"job posts its own check, and a skipped one posts a pass, so the job of "
                                            f"that name is the only one that may carry it"))
    verdict_steps = (jobs.get(VERDICT_JOB) or {}).get("steps") or []
    for step in verdict_steps:
        if isinstance(step, dict) and step.get("name") == RECONCILE_STEP and str(step.get("if", "")) != RECONCILE_IF:
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB}'s step \"{RECONCILE_STEP}\" carries `if: "
                                            f"{squash(str(step.get('if', '')))}`: give it `if: {RECONCILE_IF}`, so that "
                                            f"it runs after a failed verdict, on no workflow_dispatch run but one of "
                                            f"exactly refs/heads/main, since any other dispatch's verdict is no pull "
                                            f"request's and must set none of a pull request's ci-ok check runs, and not "
                                            f"after the hold step, which must end the job"))
    # The output the name and the reconcile step read, and the one step that writes it.
    changes = jobs.get("changes") or {}
    have_output = (changes.get("outputs") or {}).get(REF_OUTPUT)
    why_shell = ("the shell's `=` is case-sensitive, where an expression's `==` and `!=` ignore case and read "
                 "refs/heads/Main as main")
    if str(have_output) != REF_OUTPUT_VALUE:
        carried = f"has no output {REF_OUTPUT}" if have_output is None else \
            f"carries `{REF_OUTPUT}: {squash(str(have_output))}`"
        problems.append(error(WORKFLOW, f"the changes job {carried}: give it `{REF_OUTPUT}: {REF_OUTPUT_VALUE}`, the "
                                        f"output job {VERDICT_JOB}'s name and its step \"{RECONCILE_STEP}\" read to tell "
                                        f"a dispatch of exactly refs/heads/main from one of any other ref"))
    ref_steps = [s for s in changes.get("steps") or [] if isinstance(s, dict) and s.get("id") == REF_STEP_ID]
    exact = (len(ref_steps) == 1 and ref_steps[0].get("name") == REF_STEP_NAME and "if" not in ref_steps[0]
             and str(ref_steps[0].get("run", "")).strip() == REF_STEP_RUN)
    if not exact:
        problems.append(error(WORKFLOW, f"the changes job holds {len(ref_steps)} step(s) with id {REF_STEP_ID}, and "
                                        f"must hold exactly one, named \"{REF_STEP_NAME}\", with no `if:` and `run: "
                                        f"{REF_STEP_RUN}`: it is what writes {REF_OUTPUT}, and {why_shell}"))
    for check in REQUIRED_CHECKS:
        if check in MERGE_GROUP_CHECKS and check not in jobs:
            problems.append(error(WORKFLOW, f"this file has no {check} job, a check main's ruleset requires "
                                            f"that another workflow posts on a pull request's head: its own check run "
                                            f"is that check on a merge group, and the queue cannot merge a group nothing "
                                            f"reports it on"))
        elif check != VERDICT_JOB and check not in jobs:
            problems.append(error(WORKFLOW, f"this file has no {check} job, a check main's ruleset "
                                            f"requires: its own check run is that check on a pull request and on a merge group, "
                                            f"and the queue cannot merge a group nothing reports it on"))
    title = jobs.get("pr-title")
    if isinstance(title, dict) and str(title.get("if", "")) != PR_TITLE_IF:
        problems.append(error(WORKFLOW, f"job pr-title carries `if: {squash(str(title.get('if', '')))}`: give it "
                                        f"`if: {PR_TITLE_IF}`, so that it runs on a dispatch too and its check run is "
                                        f"named pr-title (dispatch), not the name expression's literal text, which "
                                        f"GitHub writes for a job it skips"))
    for check in MERGE_GROUP_CHECKS:
        merge_job = jobs.get(check)
        if isinstance(merge_job, dict) and str(merge_job.get("if", "")).strip() != MERGE_GROUP_CHECK_JOB_IF:
            problems.append(error(WORKFLOW, f"job {check} carries `if: {squash(str(merge_job.get('if', '')))}`: "
                                            f"give it `if: {MERGE_GROUP_CHECK_JOB_IF}`, the conditions its name "
                                            f"holds, so it runs on a merge group's first attempt and on a scheduled "
                                            f"run, and nowhere else"))
    verdict = jobs.get(VERDICT_JOB)
    if verdict is None:
        problems.append(error(WORKFLOW, f"this file has no {VERDICT_JOB} job, the check main's ruleset "
                                        f"requires: it needs every other job, fails when ci-ok.sh's verdict over their results "
                                        f"is failure, and so carries that verdict in this run's own check suite, where a posted "
                                        f"check run joins the first suite at the commit"))
    else:
        needed = verdict.get("needs") or []
        needed = [needed] if isinstance(needed, str) else [str(job_id) for job_id in needed]
        want = set(jobs) - {VERDICT_JOB} - set(exempt)
        if VERDICT_JOB not in exempt:
            problems.append(error(WORKFLOW, f"{EXEMPT_LIST} does not name {VERDICT_JOB}, which reports no "
                                            f"verdict to itself: every other job ends with the report step and is judged through "
                                            f"this one's needs:, so add it there"))
        for job_id in sorted(want - set(needed)):
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB} does not need {job_id}, so it reaches the "
                                            f"verdict while that job is still running and says nothing about it; add {job_id} to "
                                            f"its needs:"))
        for job_id in sorted(set(needed) - want):
            why = (f"{EXEMPT_LIST} holds it outside ci-ok's accounting, and ci-ok.sh fails a result for a job "
                   f"in none of ci-ok's classes" if job_id in exempt else "it is no job of this file")
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB} needs {job_id}, but {why}; drop it from "
                                            f"its needs:"))
    for job_id, job in jobs.items():
        job = job or {}
        if job_id == "changes":
            continue
        if job_id in exempt:
            # An exempt job must report nothing: ci-ok.sh fails a result for a job in no class,
            # and the job is in none.
            if (str((job.get("with") or {}).get("ci-ok-changes", "")) != ""
                    or any((step or {}).get("uses") == REPORT_ACTION for step in job.get("steps") or [])):
                problems.append(error(WORKFLOW, f"job {job_id} is in {EXEMPT_LIST}, yet it reports to "
                                                f"ci-ok, which fails a result for a job in none of its classes; drop the "
                                                f"{REPORT_ACTION} step (and any `ci-ok-changes`), or drop {job_id} from "
                                                f"{EXEMPT_LIST}"))
            continue
        if "uses" in job:
            if str((job.get("with") or {}).get("ci-ok-changes", "")) != REPORT_CHANGES:
                problems.append(error(WORKFLOW, f"job {job_id} calls {job['uses']} without "
                                                f"`ci-ok-changes: {REPORT_CHANGES}`, so the called job cannot report to ci-ok"))
            # The called file is the set's: main() parsed every workflow ci.yaml calls, and a
            # `uses:` the set does not hold is either a workflow of another repository or a path
            # this repository has not got, which workflow_documents has already refused.
            path = str(job["uses"]).removeprefix("./")
            called = documents.get(path) or {}
            callers = workflow_callers(document).get(path, [job_id])
            # Only the jobs of that file this caller runs (called_job_owners): a file several
            # jobs call holds the jobs of each caller, each reporting under its own caller's id.
            every_job = called.get("jobs") or {}
            called_jobs = {name: j for name, j in every_job.items()
                           if job_id in called_job_owners(callers, name, every_job)}
            # The job that reports is the called workflow's job whose last step is the report:
            # always() first, so it runs after a failed step too, and ended only by the call's own
            # condition (docs-site.yaml's input, worker-image.yaml's event). Its `job:` is the
            # caller's id, written out or read from an input this caller passes it, which is how
            # dispatch-browser.yaml's merge job reports for whichever of its callers ran it.
            passed = job.get("with") or {}

            def reported_job(value: str) -> str:
                named = CALLER_VALUE.fullmatch(value.strip())
                return str(passed.get(named.group(1), "")) if named else value

            reports = [((j or {}).get("steps") or [])[-1] for j in called_jobs.values() if (j or {}).get("steps")]
            if not any(s.get("uses") == REPORT_ACTION and str(s.get("if", "")).startswith("always()")
                       and reported_job(str((s.get("with") or {}).get("job", ""))) == job_id
                       and str((s.get("with") or {}).get("changes", "")) == "${{ inputs.ci-ok-changes }}"
                       and str((s.get("with") or {}).get("job-status", "")) == REPORT_STATUS for s in reports):
                problems.append(error(WORKFLOW, f"{job['uses']}, which job {job_id} calls, has no job "
                                                f"whose last step is `uses: {REPORT_ACTION}` with an `if:` that starts with "
                                                f"`always()`, `job: {job_id}`, `changes: ${{{{ inputs.ci-ok-changes }}}}` and "
                                                f"`job-status: {REPORT_STATUS}`, so a merge-group run {job_id}'s own result "
                                                f"decides gets no failing ci-ok until the {VERDICT_JOB} job has waited for every "
                                                f"other job of the run"))
            continue
        steps = job.get("steps") or []
        last = steps[-1] if steps else {}
        given = last.get("with") or {}
        if (last.get("uses") != REPORT_ACTION or str(last.get("if", "")) != "always()"
                or str(given.get("changes", "")) != REPORT_CHANGES or str(given.get("job-status", "")) != REPORT_STATUS):
            problems.append(error(WORKFLOW, f"job {job_id}'s last step is not `uses: {REPORT_ACTION}` with "
                                            f"`if: always()`, `changes: {REPORT_CHANGES}` and `job-status: {REPORT_STATUS}`, so a "
                                            f"merge-group run {job_id}'s own result decides gets no failing ci-ok until the "
                                            f"{VERDICT_JOB} job has waited for every other job of the run"))


def check_push_workflows(data, filters: dict, mode: str, problems: list[Annotation]) -> list:
    """Rule 8: a PUSH_WORKFLOWS workflow does on a push to main what its filter's job does on a
    pull request and a merge group, so its on.push.paths must name exactly the generated filter's
    patterns: a pattern only the filter has lets a change pass the pull request's build and never
    reach main's, and one only the paths have runs main's for a change no pull request built. A
    push trigger is read by GitHub before any job runs, so it is the one copy of a filter the
    repository keeps; the write mode writes it rather than refusing it. Returns the report lines."""
    report = []
    for name, path in data.PUSH_WORKFLOWS.items():
        if name not in filters:
            problems.append(error(".github/scripts/ci_job_reads.py", f"PUSH_WORKFLOWS names filter {name}, which "
                                                                      f"no file of {GATES_DIR} declares"))
            continue
        if not (REPO / path).is_file():
            problems.append(error(".github/scripts/ci_job_reads.py", f"PUSH_WORKFLOWS names {path} for filter "
                                                                      f"{name}, which is not in the repository"))
            continue
        if mode == "write":
            rewrite_push_paths(path, name, filters[name], problems)
        push = events(load_repository_yaml(REPO / path) or {}).get("push")
        paths = push.get("paths") if isinstance(push, dict) else None
        if not (isinstance(paths, list) and paths and all(isinstance(p, str) for p in paths)):
            problems.append(error(path, f"{path} has no on.push.paths list, which must equal the generated filter "
                                        f"{name}"))
            continue
        missing = [p for p in dict.fromkeys(filters[name]) if p not in paths]
        extra = [p for p in dict.fromkeys(paths) if p not in filters[name]]
        for p in missing:
            problems.append(error(path, f"{path}'s on.push.paths lacks {p}, which the generated filter {name} has, "
                                        f"so a push to main that changes only a file it matches never runs {path}; "
                                        f"run `{WRITE}`"))
        for p in extra:
            problems.append(error(path, f"{path}'s on.push.paths has {p}, which the generated filter {name} lacks; "
                                        f"run `{WRITE}`"))
        verdict = "differs from" if missing or extra else "equals"
        report.append(f"{path}: on.push.paths {verdict} filter {name} ({len(set(paths))} patterns)")
    return report


PATHS_KEY = re.compile(r"^(\s*)paths:\s*$")


def rewrite_push_paths(path: str, name: str, patterns: list, problems: list[Annotation]) -> None:
    """`path` written again with its one `paths:` list replaced by `patterns`, at the indentation
    of its items, and left alone when that changes nothing."""
    lines = read_repository_text(REPO / path).splitlines()
    keys = [i for i, line in enumerate(lines) if PATHS_KEY.match(line)]
    if len(keys) != 1:
        problems.append(error(path, f"{len(keys)} `paths:` lists, where this check writes filter {name} into the "
                                    f"one on.push.paths"))
        return
    outer = indent_of(lines[keys[0]])
    body = range(keys[0] + 1, len(lines))
    stop = next((i for i in body if lines[i].strip() and indent_of(lines[i]) <= outer), len(lines))
    item = next((FILTER_ITEM.match(lines[i]).group(1) for i in range(keys[0] + 1, stop) if FILTER_ITEM.match(lines[i])),
                " " * (outer + 2))
    lines[keys[0] + 1:stop] = [f"{item}- {quote(p)}" for p in patterns]
    text = "".join(line + "\n" for line in lines)
    if text != read_repository_text(REPO / path):
        (REPO / path).write_text(text)


# A line of a run: script that runs `go test` passing both -tags and -run: it runs only the tests
# its tag adds to the package, so another job must run that package's untagged tests. A `go vet`
# or `go build` line is no such step, and `-runtime` or `-tagsomething` is not the flag.
TAG_RUN_TEST = re.compile(r"\bgo\s+(?:-C\s+\S+\s+)?test\b")
TAG_RUN_FLAGS = (re.compile(r"(?<![\w-])-tags\b"), re.compile(r"(?<![\w-])-run\b"))


def step_go_lines(document: dict, job: dict, step: dict) -> list:
    """The `go test` lines a step runs, as this rule reads them: the comment-free lines of its
    run: that start a `go test`, or, for a run: that is an AUDITED_SCRIPTS script, those lines of
    audited_scripts.reading_of's reading of it. reading_of is the one function that says whether a run:
    is such a script and what it runs, and go_test_steps.py's audited_step, which
    go-test-step-expansion.py reads a step through, calls it for the same step, so the two read
    it alike (go-test-step-expansion.test.sh holds them to that over
    every step of this head). So a step that hands its go tests to a script (envoy-infra-go's
    natslive step runs packages/envoy/infra/scripts/natslive.sh) is read as the commands a person
    read out of it, whose SHA-256 the expansion harness checks. No script is read here: what a
    script runs depends on its control flow, which a line-by-line reading cannot see. Raises
    audited_scripts.Unreadable for a run: that names such a script in a form no entry reads."""
    run = str(step.get("run", ""))
    reading = reading_of(step_workdir(document, job, step), run)
    return [line for line in script_lines(run if reading is None else reading.script) if TAG_RUN_TEST.search(line)]


def tag_run_steps(documents: dict) -> tuple[list, list]:
    """Every run: step of ci.yaml and the workflows it calls that runs `go test` with both -tags
    and -run, as (the workflow file, the job, the step); and every run: step whose go test lines
    cannot be read, because it names an audited script in a form no entry reads, as (the file, the
    job, the step, why). Read with step_go_lines, so a comment is no trigger, both flags must be on
    the go test line itself, as every such step of ci.yaml writes them, and a step that is an
    audited script is read through that script's entry."""
    found, unreadable = [], []
    for path, document in documents.items():
        for name, job in (document.get("jobs") or {}).items():
            for step in (job or {}).get("steps") or []:
                try:
                    lines = step_go_lines(document, job or {}, step)
                except Unreadable as why:
                    unreadable.append((path, name, step, str(why)))
                    continue
                if any(all(flag.search(line) for flag in TAG_RUN_FLAGS) for line in lines):
                    found.append((path, name, step))
    return found, unreadable


def check_tag_runs(documents: dict, data, filters: dict, quantifiers: dict, gate_files: dict,
                   selection: Selection, listed: dict, problems: list[Annotation]) -> list:
    """A step that runs a package under a build tag and passes `-run` runs only the tests the tag
    adds, so the package's untagged tests must run elsewhere in every run that step runs. The job
    that runs them is declared (TAG_RUNS), and its filter must cover every file the tag step reads
    (tag_step_files) and every file of the tag step's filter's listed block (`listed`); the
    generation puts them in that filter (tag_held_files), so this holds the generation to it. The
    table is no entry's to opt into: a `go test`
    step of ci.yaml or of a workflow it calls passing both -tags and -run that no entry names is
    a failure of its own, and
    so is a stale entry - one naming a filter the changes job does not have, a job its own
    workflow does
    not have, a step that job does not have, or a step that runs no `go test` with a -run on it.
    What a step runs is its go test lines (step_go_lines): its run:'s own, or, for a run: that is
    an AUDITED_SCRIPTS script, those of the entry's reading, which audited_scripts.reading_of gives,
    the function go-test-step-expansion.py reads the same step through. Both sides of the rule read
    a step that way and look for the -run on a `go test` line, never elsewhere in the text. A step
    whose run: holds an audited script's file name in a form no entry reads is a failure by name on
    either side, since the rule cannot tell what it runs, rather than read as running no script; a
    run: that spells the name some other way, quotes inside it or the path in a variable, holds no
    file name (audited_scripts.names_audited) and is read from its own text. The tagged job and its
    step are looked for in the file the entry's `workflow` names; the job that runs the untagged
    tests is looked for in every document of the set, since it may hold its steps in a called file
    of its own. Returns the report lines."""
    report = []
    # Every job id the set holds, in any of its documents: what the untagged job is held to.
    every_job = {job_id for document in documents.values() for job_id in (document.get("jobs") or {})}
    for entry in data.TAG_RUNS:
        where = f'{entry.job} step "{entry.step}"'
        gone_filters = [name for name in (entry.filter, entry.untagged_filter) if name not in filters]
        for name in gone_filters:
            problems.append(error(entry.source, f"TAG_RUNS names filter {name} for {where}, "
                                                f"which the changes job does not have"))
        tagged_jobs = (documents.get(entry.workflow) or {}).get("jobs") or {}
        # The entry's own job is held to the file the entry names, which is where its step is;
        # the untagged job only has to be a job of the set, since a job that gave its steps to a
        # called file keeps its caller in ci.yaml, and one the set does not hold at all is no
        # job of ci.yaml either, which is the file that refusal names.
        gone_jobs = [(entry.job, entry.workflow)] if entry.job not in tagged_jobs else []
        if entry.untagged_job not in every_job:
            gone_jobs.append((entry.untagged_job, WORKFLOW))
        for name, found_in in gone_jobs:
            problems.append(error(entry.source, f"TAG_RUNS names job {name}, which "
                                                f"{found_in} does not have"))
        if gone_filters or gone_jobs:
            continue
        job = tagged_jobs[entry.job] or {}
        steps = [s for s in job.get("steps") or [] if "run" in s and step_matches(s, entry.step)]
        if len(steps) != 1:
            problems.append(error(entry.source, f"TAG_RUNS names step \"{entry.step}\" of "
                                                f"job {entry.job}, which is not one run: step of it; update or remove the entry"))
            continue
        # The go test lines the step runs, read as tag_run_steps reads them: the -run must be on a
        # go test line, so a --dry-run in a script's own echo, or a -run in its header, is none.
        try:
            ran = step_go_lines(documents.get(entry.workflow) or {}, job, steps[0])
        except Unreadable as why:
            problems.append(error(entry.source, f"TAG_RUNS names {where}, whose run: {why}; this rule "
                                                f"reads what a step runs only in those forms, so it cannot tell "
                                                f"whether that step passes -run: run the script as its entry reads "
                                                f"it, or read the new form into .github/scripts/audited_scripts.py"))
            continue
        if not any(TAG_RUN_FLAGS[1].search(line) for line in ran):
            problems.append(error(entry.source, f"TAG_RUNS names {where}, which passes no "
                                                f"-run, so it runs the package's untagged tests itself; drop the entry"))
            continue
        untagged = PathsFilter(filters[entry.untagged_filter], quantifiers[entry.untagged_filter])
        held, counted, named = tag_step_files(entry, gate_files, selection)
        read = set(held)
        block = [f for f in listed.get(entry.filter, ()) if f not in read]
        # Per way a refusal names a file: the files the tag step reads, then the ones only its
        # filter's listed block holds.
        uncovered = {named: [f for f in held if not untagged.covers(f)],
                     f"filter {entry.filter}'s listed block holds": [f for f in block if not untagged.covers(f)]}
        of_block = f" and {len(block)} of its listed block" if block else ""
        report.append(f"{where}: {len(held)} files {counted}{of_block}, "
                      f"{sum(len(files) for files in uncovered.values())} uncovered by {entry.untagged_job} "
                      f"(filter {entry.untagged_filter})")
        for which, files in uncovered.items():
            if not files:
                continue
            more = f", and {len(files) - SHOWN} more" if len(files) > SHOWN else ""
            problems.append(error(entry.workflow, f"{where} runs only what its tag adds (-run), so {entry.untagged_job} "
                                                  f"must run that package's untagged tests in every run it runs ({entry.why}), "
                                                  f"but filter {entry.untagged_filter} does not match "
                                                  f"{' '.join(files[:SHOWN])}{more}, which {which}: a change to one of "
                                                  f"them runs the tagged tests alone and the untagged ones nowhere"))
    # The other side of the rule: an entry holds the step it names, and this holds every step no
    # entry names - a step added without one, or an entry deleted while its step stayed. A step
    # whose entry is itself stale is named all the same, so it keeps the refusal above rather
    # than drawing a second, confusing one; so does a step the rule cannot read.
    found, unreadable = tag_run_steps(documents)

    def named_by_entry(path: str, name: str, step: dict) -> bool:
        """Whether a TAG_RUNS entry names this step: by its file, its job and the step itself, as
        an entry is matched above; the one test both loops below make."""
        return any((entry.workflow, entry.job) == (path, name) and step_matches(step, entry.step) for entry in data.TAG_RUNS)

    # Where the entry of a step no entry names is to be bound: the gate file of the step's filter,
    # the one its own if: gates on, else the one the if: of its ci.yaml job does, each read as
    # check_table reads it. Of two gate files of one filter, the first by name, as ci-router-carry
    # writes an entry into.
    ci_jobs = documents[WORKFLOW].get("jobs") or {}
    inputs_of = input_expressions(documents, [])
    files_of: dict = {}
    for g in sorted(data.GATES, key=declared):
        files_of.setdefault(g.filter, declared(g))
    for name, kept in data.EXCLUDED.items():
        files_of.setdefault(name, kept.source)
    units = step_holders(documents)

    def gate_files_of(path: str, name: str, step: dict) -> list:
        found_files = set()
        for owner, unit_path, unit_name, _, _ in units:
            if (unit_path, unit_name) != (path, name):
                continue
            gated = (gated_filters(resolve_condition(str(step.get("if", "")), inputs_of.get((path, owner), {})))
                     or gated_filters(str((ci_jobs.get(owner) or {}).get("if", ""))))
            found_files.update(files_of[f] for f in gated if f in files_of)
        return sorted(found_files)

    for path, name, step, why in unreadable:
        if named_by_entry(path, name, step):
            continue
        problems.append(error(path, f"{name} step \"{step_label(step)}\" {why}; TAG_RUNS reads what a step runs only in "
                                    f"those forms, so it cannot tell whether this step runs only what its tag adds: run the "
                                    f"script as its entry reads it, or read the new form into .github/scripts/audited_scripts.py"))
    for path, name, step in found:
        if named_by_entry(path, name, step):
            continue
        files = gate_files_of(path, name, step)
        where = (f"{' or '.join(files)}, the gate file of the step's filter" if files
                 else f"the gate file of the step's filter (a file of {GATES_DIR})")
        problems.append(error(files[0] if len(files) == 1 else path,
                              f"{name} step \"{step_label(step)}\" of {path} runs only what its tag adds (-run), but "
                              f"no TAG_RUNS entry names it: bind a TagRun for it in the TAG_RUNS of {where}, so that "
                              f"the check holds the job that runs that package's untagged tests to running in every "
                              f"run this step runs"))
    return report


# ---------------------------------------------------------------- the references lane's spec files
# The `references` lane of dispatch-browser.yaml runs the spec files that one shell variable of the
# script its shard job's browser step runs lists, and the dispatch_references filter, an EXCLUDED
# one whose patterns its file of .github/ci-gates keeps by hand, is what starts the job calling
# that lane. The arm is read from that script with comments and blank lines aside (script_lines),
# so a comment that spells an assignment is no entry.
BROWSER_WORKFLOW = ".github/workflows/dispatch-browser.yaml"
LANE_SCRIPT = ".github/scripts/dispatch-browser-shard-suite.sh"
REFERENCES_FILTER = "dispatch_references"
REFERENCES_ARM = re.compile(r"^references\)$(.*?)^;;$", re.M | re.S)
LANE_FILES = re.compile(r'^lane_files="([^"]*)"', re.M)


# Where a run: step's text may start the lane script's path: the start of a line or a word, a
# quote, an `=`, a `(` or a backtick, each also before `./`, and a variable's or an expression's
# end before a `/` (`"$GITHUB_WORKSPACE/<script>"`, `${{ github.workspace }}/<script>`,
# `$(git rev-parse --show-toplevel)/<script>`).
LANE_SCRIPT_START = r"(?:^|[\s'\"=(`]|(?:^|[\s'\"=(`])\./|(?:\$[A-Za-z_][A-Za-z0-9_]*|[})])/)"


def runs_lane_script(holder: dict, job: dict, step: dict) -> bool:
    """Whether a run: step names LANE_SCRIPT as a whole word of its run: text after one of
    LANE_SCRIPT_START's starts, by its path from the repository root or from the directory the
    step runs in; nothing that goes on the path after it (`.old`, a longer name) counts. This
    reads only where the references lane's spec files are read from: which step starts a script
    is not proven by its text (around_job), so a lane started some other way is read as run from
    no step, and rule 24 fails rather than holding the filter to nothing."""
    run = str(step.get("run", ""))
    workdir = step_workdir(holder, job, step)
    paths = {LANE_SCRIPT, os.path.relpath(LANE_SCRIPT, workdir)} if workdir != "." else {LANE_SCRIPT}
    return any(re.search(rf"{LANE_SCRIPT_START}{re.escape(path)}(?![\w.-])", run) for path in paths)


def check_references_lane(data, quantifier: str, problems: list[Annotation]) -> list:
    """Rule 24: every spec file the references lane runs is one the dispatch_references filter
    matches. That filter names less than its job reads on purpose (EXCLUDED holds it to no gate's
    reads), but the lane's own spec files are the least it must name: a spec file it misses is a
    change to the lane's own rows that starts no run of the lane, and nothing fails. The entries
    are the lane_files LANE_SCRIPT sets in its `references)` arm. Each is a path from the directory
    of the step of BROWSER_WORKFLOW that runs that script, which is where Playwright reads it, and
    is held to the filter as the repository path it names there, under the changes job's
    quantifier. A tree without that workflow holds no such lane; one whose script is absent, sets
    lane_files in no `references)` arm, in more than one, or in an arm that lists no file, or whose
    workflow runs the script from no step or from steps of two directories, or where no file of
    .github/ci-gates declares the filter as EXCLUDED, fails, rather than holding the filter to
    nothing. Returns the report lines."""
    if not (REPO / BROWSER_WORKFLOW).is_file():
        return []
    kept = data.EXCLUDED.get(REFERENCES_FILTER)
    source = kept.source if kept is not None else GATES_DIR
    held = f"so the filter {REFERENCES_FILTER} cannot be held to the spec files the references lane runs"
    if not (REPO / LANE_SCRIPT).is_file():
        problems.append(error(BROWSER_WORKFLOW, f"{LANE_SCRIPT}, the script whose `references)` arm lists the spec "
                                                f"files {BROWSER_WORKFLOW}'s references lane runs, is absent, {held}"))
        return []
    arms = REFERENCES_ARM.findall("\n".join(script_lines(read_repository_text(REPO / LANE_SCRIPT))))
    lists = [listed.group(1).split() for listed in (LANE_FILES.search(arm) for arm in arms) if listed]
    if not lists:
        problems.append(error(LANE_SCRIPT, f"{LANE_SCRIPT} sets lane_files=\"...\" in no `references)` arm of its "
                                           f"script, {held}"))
        return []
    if len(lists) > 1:
        problems.append(error(LANE_SCRIPT, f"{LANE_SCRIPT} sets lane_files in {len(lists)} `references)` arms, "
                                           f"where this check reads one, {held}"))
        return []
    entries = lists[0]
    if not entries:
        problems.append(error(LANE_SCRIPT, f"{LANE_SCRIPT} sets lane_files to no spec file in its `references)` "
                                           f"arm, {held}"))
        return []
    browser = load_repository_yaml(REPO / BROWSER_WORKFLOW) or {}
    runs = [(f'job {job_id} step "{step_label(step or {})}"', step_workdir(browser, job or {}, step or {}))
            for job_id, job in (browser.get("jobs") or {}).items()
            for step in (job or {}).get("steps") or []
            if runs_lane_script(browser, job or {}, step or {})]
    if not runs:
        problems.append(error(BROWSER_WORKFLOW, f"no step of {BROWSER_WORKFLOW} runs {LANE_SCRIPT}, so the "
                                                f"directory its references lane's spec files are read from is "
                                                f"unknown, {held}"))
        return []
    if len({workdir for _, workdir in runs}) > 1:
        problems.append(error(BROWSER_WORKFLOW, f"{len(runs)} steps of {BROWSER_WORKFLOW} run {LANE_SCRIPT} from "
                                                f"more than one directory "
                                                f"({'; '.join(f'{where} from {workdir}' for where, workdir in runs)}), "
                                                f"where this check reads one, {held}"))
        return []
    where, workdir = runs[0]
    if kept is None:
        problems.append(error(GATES_DIR, f"no file of {GATES_DIR} declares the filter {REFERENCES_FILTER} "
                                         f"(`EXCLUDED = excluded({REFERENCES_FILTER!r}, ...)`), which must match "
                                         f"every spec file the references lane of {LANE_SCRIPT} runs ({where} "
                                         f"of {BROWSER_WORKFLOW} runs it)"))
        return []
    matcher = PathsFilter(list(kept.patterns), quantifier or "some-with-excludes")
    unmatched = 0
    for entry in entries:
        path = os.path.normpath(os.path.join(workdir, entry))
        if matcher.covers(path):
            continue
        unmatched += 1
        problems.append(error(LANE_SCRIPT, f"{LANE_SCRIPT} runs {entry} in the references lane (lane_files, run "
                                           f"from {workdir} by {where} of {BROWSER_WORKFLOW}), which the filter "
                                           f"{REFERENCES_FILTER} ({source}) does not match as {path}, so a change "
                                           f"to that spec file starts no run of the lane that runs it; add '{path}' "
                                           f"to the patterns of {source}, or take the entry out of lane_files"))
    return [f"{LANE_SCRIPT} references lane: {len(entries)} spec files, {unmatched} unmatched by filter "
            f"{REFERENCES_FILTER}"]


def declared_reads(data) -> list:
    """Every pattern written by hand, each with the file it is in and how a refusal names it: a
    gate's reads, a //ci: line's glob, and an EXCLUDED filter's patterns but its `!` ones."""
    found = [(r.glob, declared(g), f"gate {g.filter} reads") for g in data.GATES for r in g.reads]
    found += [(d.globs[0], d.path, f"the //ci:{d.kind} line at {d.path}:{d.line} reads")
              for d in getattr(data, "DIRECTIVES", ()) if d.globs]
    found += [(p, kept.source or GATES_DIR, f"filter {name} has")
              for name, kept in data.EXCLUDED.items() for p in kept.patterns if not p.startswith("!")]
    return found


# What a harness under .github/scripts reaches of the scripts beside it, read from its text and
# from the text of every shell script it reaches in turn: a `$<folder>/<name>` (linked into a
# fixture, sourced or run), where <folder> is `script_dir` or any variable assigned from `dirname`
# or BASH_SOURCE, or `$(dirname ...)/<name>`; a `$<folder>/$<var>` whose var any `for <var> in`
# loop of the script takes from names or from an array of names; a library it sources (`source` or
# `.`); and a Python module beside it - every name of an `import a, b`, a `from <module> import`,
# a `python3 -m <module>` and an `importlib.import_module("<module>")`, at the start of a line of a
# heredoc or right after a quote or a `;`. A path a script only names in a string (an expected
# message, a line it parses) is no reach. A module reaches each module its top-level code imports
# (an import inside a function runs only when that function does), and one whose top-level code
# calls load_gate_files (ci_job_reads.py) reaches every gate file.
FOLDER_VARIABLE = re.compile(r"^\s*(?:local\s+|readonly\s+|declare\s+\S*\s*)?(\w+)=.*\b(?:dirname|BASH_SOURCE)\b", re.M)
FOLDER_SUBSHELL = re.compile(r"(?:\$\((?:cd\s+)?\"?\$\(dirname[^)]*\)\"?(?:\s*&&\s*pwd)?\)|\$\(dirname[^)]*\))/([\w.-]+)")
# A variable that names the repository's root (`repo_root`, `REPO_ROOT`, `repo`), and
# `<var>/.github/scripts/<name>` below it. A fixture's own root (`$root/.github/scripts/...`) is
# the fixture's copy, no reach.
REPOSITORY_SCRIPT = re.compile(r"\$\{?(?:repo_root|REPO_ROOT|repo)\}?\"?/\.github/scripts/([\w.-]+)")
HARNESS_FOR = re.compile(r"\bfor\s+(\w+)\s+in\s+([^;\n]*?)\s*;\s*do\b", re.S)
HARNESS_ARRAY = re.compile(r"^\s*(?:local\s+|declare\s+-a\s+)?(\w+)=\(([^)]*)\)", re.M)
IMPORT_ITEM = r"[\w.]+(?:\s+as\s+\w+)?"
IMPORT_NAMES = re.compile(rf"(?:^\s*|[\"';]\s*)import\s+({IMPORT_ITEM}(?:\s*,\s*{IMPORT_ITEM})*)", re.M)
FROM_IMPORT = re.compile(r"(?:^\s*|[\"';]\s*)from\s+([A-Za-z_]\w*)[\w.]*\s+import\b", re.M)
MODULE_RUN = re.compile(r"(?:-m\s+|import_module\(\s*[\"'])([A-Za-z_]\w*)")
TOP_LEVEL_IMPORT_NAMES = re.compile(rf"^import\s+({IMPORT_ITEM}(?:\s*,\s*{IMPORT_ITEM})*)", re.M)
TOP_LEVEL_FROM = re.compile(r"^from\s+([A-Za-z_]\w*)[\w.]*\s+import\b", re.M)
SOURCED = re.compile(r"^\s*(?:source|\.)\s+.*/([\w.-]+\.sh)\"?\s*$", re.M)
LOADS_GATE_FILES = re.compile(r"^\S.*\bload_gate_files\(", re.M)
HEREDOC = re.compile(r"<<(-?)\s*(['\"]?)(\w+)\2")


def names_of(lists) -> list:
    """The first component of each name of each `import a, b.c as n` list."""
    return [name.split()[0].split(".")[0] for names in lists for name in names.split(",") if name.strip()]


def shell_unquoted(text: str) -> str:
    """`text` with the contents of each shell single-quoted string blanked: text a fixture writes
    (`printf '... "$(dirname "$0")/x.sh"'`) is no reach. Read as bash reads quotes: a `'` inside a
    double-quoted string is a literal character, a single-quoted string may span lines, and a
    heredoc's body is kept whole, since a quote there is the heredoc's own text."""
    out, i, n = [], 0, len(text)
    # A stack of quoting contexts, one per `$(` open: [state, open parentheses]. A `$(` inside a
    # double-quoted string starts a fresh context, where quotes pair anew, as bash reads them.
    stack = [[None, 0]]
    pending = []  # the heredoc words to close, in order
    while i < n:
        c = text[i]
        top = stack[-1]
        state = top[0]
        if len(stack) == 1 and state is None and pending and (i == 0 or text[i - 1] == "\n"):
            # Inside a heredoc body: copy lines until the closing word.
            word, strip = pending[0]
            end = text.find("\n", i)
            line = text[i:] if end < 0 else text[i:end]
            out.append(line + ("" if end < 0 else "\n"))
            i = n if end < 0 else end + 1
            if (line.lstrip("\t") if strip else line) == word:
                pending.pop(0)
            continue
        if state == "'":
            if c == "'":
                top[0] = None
                out.append(c)
            elif c == "\n":
                out.append(c)
            i += 1
            continue
        if c == "\\" and i + 1 < n:
            out.append(text[i:i + 2])
            i += 2
            continue
        if text.startswith("$(", i):
            stack.append([None, 0])
            out.append("$(")
            i += 2
            continue
        if state == '"':
            if c == '"':
                top[0] = None
            out.append(c)
            i += 1
            continue
        if c == "#" and (i == 0 or text[i - 1] in " \t\n;&|("):
            # A comment runs to the end of its line, and a quote inside it is text: dropped, so an
            # apostrophe there (`f() { # the filter's verdicts`) opens no string.
            end = text.find("\n", i)
            i = n if end < 0 else end
            continue
        if c == "(":
            top[1] += 1
        elif c == ")":
            if top[1]:
                top[1] -= 1
            elif len(stack) > 1:
                stack.pop()
        elif c in "'\"":
            top[0] = c
        elif c == "<" and text.startswith("<<", i) and not text.startswith("<<<", i):
            match = HEREDOC.match(text, i)
            if match:
                pending.append((match.group(3), bool(match.group(1))))
                out.append(match.group(0))
                i = match.end()
                continue
        out.append(c)
        i += 1
    return "".join(out)


def harness_reaches(harness: str) -> dict:
    """{a file of the repository: how the harness reaches it} for a harness script under
    .github/scripts, read as the patterns above say. Comment lines are no reach. Every shell script
    reached is read as the harness is, so a library a script under test sources is reached too."""
    scripts = Path(harness).parent.as_posix()
    found: dict = {}

    def code(path: str) -> str:
        text = read_repository_text(REPO / path).replace("\\\n", " ")
        return "\n".join(line for line in text.split("\n") if not line.lstrip().startswith("#"))

    def reach(path: str, how: str) -> None:
        if path in found or not (REPO / path).is_file():
            return
        found[path] = how
        if path.endswith(".py"):
            text = code(path)
            for module in names_of(TOP_LEVEL_IMPORT_NAMES.findall(text)) + TOP_LEVEL_FROM.findall(text):
                reach(f"{scripts}/{module}.py", f"{path} imports it")
            if LOADS_GATE_FILES.search(text):
                for gate_file in sorted((REPO / GATES_DIR).glob("*.py")):
                    reach(gate_file.relative_to(REPO).as_posix(), f"{path} loads every gate file")
        elif path.endswith(".sh") or "." not in Path(path).name:
            scan(path)

    def scan(path: str) -> None:
        """A shell script: what it links, runs, sources and imports. A path inside a shell
        single-quoted string is text a fixture writes (`printf '... source "$(dirname "$0")/x.sh"'`),
        no reach (shell_unquoted); a Python module named inside one is the code of a
        `python3 -c '...'`, which runs."""
        text = code(path)
        unquoted = shell_unquoted(text)
        arrays: dict = {}
        for var, words in HARNESS_ARRAY.findall(unquoted):
            arrays.setdefault(var, []).extend(w.strip("\"'") for w in words.split())
        loops: dict = {}
        for var, words in HARNESS_FOR.findall(unquoted):
            for word in words.split():
                array = re.fullmatch(r"\"?\$\{(\w+)\[@\]\}\"?", word)
                loops.setdefault(var, []).extend(arrays.get(array.group(1), []) if array else [word.strip("\"'")])
        for name in SOURCED.findall(unquoted):
            reach(f"{scripts}/{name}", f"{path} sources it")
        # A folder variable is `script_dir`, one assigned from dirname or BASH_SOURCE, or one
        # assigned from another folder variable (`dir=$script_dir`).
        folders = {"script_dir"} | set(FOLDER_VARIABLE.findall(unquoted))
        while True:
            copies = {var for var, source in re.findall(r"^\s*(?:local\s+)?(\w+)=\"?\$\{?(\w+)\}?\"?\s*(?:;|$)",
                                                        unquoted, re.M) if source in folders}
            if copies <= folders:
                break
            folders |= copies
        for folder in sorted(folders):
            for name in re.findall(rf"\$\{{?{folder}\}}?\"?/(\$\{{?\w+\}}?|[\w.-]+)", unquoted):
                var = name.strip("${}")
                for each in loops.get(var, []) if name.startswith("$") else [name]:
                    reach(f"{scripts}/{each}", f"{path} reaches it as ${folder}/{each}")
        for name in FOLDER_SUBSHELL.findall(unquoted):
            reach(f"{scripts}/{name}", f"{path} reaches it beside itself")
        for name in REPOSITORY_SCRIPT.findall(unquoted):
            reach(f"{scripts}/{name}", f"{path} reaches it under the repository's root")
        for module in names_of(IMPORT_NAMES.findall(text)) + FROM_IMPORT.findall(text) + MODULE_RUN.findall(text):
            reach(f"{scripts}/{module}.py", f"{path} imports it")

    found[harness] = "the harness"
    scan(harness)
    found.pop(harness, None)
    return found


def check_harness_reads(data, gate_files: dict, problems: list[Annotation]) -> list:
    """Rule 22: a gate that reads a harness script (`*.test.sh` under .github/scripts) reads every
    file that harness reaches (harness_reaches): a harness that links a script into its fixtures, or
    imports a module, tests it, so a change to it alone must start the harness's step. Each file the
    gate's read set lacks is refused by name. Returns the report lines."""
    report = []
    for g in data.GATES:
        harnesses = [r.glob for r in g.reads
                     if r.glob.endswith(".test.sh") and r.glob.startswith(".github/scripts/") and "*" not in r.glob]
        reads = gate_files[g.filter].reads if g.filter in gate_files else set()
        for harness in harnesses:
            if not (REPO / harness).is_file():
                continue
            reached = harness_reaches(harness)
            missing = sorted(path for path in reached if path not in reads)
            report.append(f"{harness}: reaches {len(reached)} files, {len(missing)} unread by gate {g.filter}")
            for path in missing:
                problems.append(error(declared(g), f"gate {g.filter} runs {harness}, which reaches {path} "
                                                   f"({reached[path]}), and the gate does not read it, so a "
                                                   f"change to that file alone starts no run of the harness; "
                                                   f"add it to the gate's reads"))
    return report


def check_dead_patterns(data, expander: Expander, problems: list[Annotation]) -> None:
    """Rule 9: a pattern written by hand that matches no file of the repository names nothing: a
    gate's read or a //ci: line's glob then holds its filter to nothing, and a change to the files
    it means starts no job, on the pull request and again on main. So is a //ci:reads line whose
    `!` globs leave none of its glob's files. Judged over repo_files() with the Expander the rest
    of the check uses. A `!` pattern of an EXCLUDED filter is exempt: it names what to leave out,
    and leaving nothing out is no fault. The filters the changes job reads are computed from the
    files the repository holds, so no generated pattern can match none, which is why the rule's
    other halves - a filter pattern of a hand copy that matched nothing, or nothing its job
    reads - have no subject left."""
    for pattern, path, where in dict.fromkeys(declared_reads(data)):
        if expander.expand(pattern):
            continue
        problems.append(error(path, f"{where} {pattern}, which matches no file in the repository, so it holds "
                                    f"its filter to nothing; correct the path or drop the read"))
    for d in getattr(data, "DIRECTIVES", ()):
        if d.kind == "reads" and len(d.globs) > 1 and expander.expand(d.globs[0]) \
                and not read_files(d.entries[0], expander):
            problems.append(error(d.path, f"the //ci:reads line at {d.path}:{d.line} reads {' '.join(d.globs)}, "
                                          f"whose `!` globs leave none of the files its glob matches, so it holds its "
                                          f"filter to nothing; correct the globs or drop the line"))


# Rule 29, what a Go test reads through `..`. A string of a Go file: a double-quoted literal with
# its escapes, or a raw one.
GO_STRING = r'"(?:[^"\\\n]|\\.)*"|`[^`]*`'
# A comment, a string or a rune of Go source, each taken whole: an unclosed string or rune ends at
# its line's end, an unclosed comment or raw string at the text's.
GO_TOKEN = re.compile(r"//[^\n]*|/\*.*?(?:\*/|\Z)|\"(?:[^\"\\\n]|\\.)*\"?|`[^`]*`?|'(?:[^'\\\n]|\\.)*'?", re.S)
# A top-level function as gofmt writes it, at the start of a line: the receiver of a method, the
# function's name, and the `(` its parameters open with.
GO_FUNC = re.compile(r"^func[ \t]*(\([^)\n]*\)[ \t]*)?(\w+)[ \t]*(?:\[[^\]\n]*\][ \t]*)?(\()", re.M)
# A function literal, and the `(` its parameters open with, where neither a name nor a `.` comes
# right before its `func` (go_literals), which a lookbehind would make a slow search.
GO_FUNC_LITERAL = re.compile(r"func[ \t]*(\()")
# A package-level const or var of one name, alone or as a line of a group: its name; the match
# ends where its value begins.
GO_PACKAGE_VALUE = re.compile(r"^(?:(?:const|var)[ \t]+|\t)(\w+)(?:[ \t]+[^=\n]*?)?[ \t]*=(?!=)[ \t]*", re.M)
# An assignment inside a function, `a := e`, `a, b = e` or `var a [T] = e`: the name a var
# declares, or the names it assigns; the match ends where its value begins.
GO_ASSIGN = re.compile(r"(?<![\w.)\]])(?:var[ \t]+(\w+)(?:[ \t]+[^=\n;]*?)?|((?:\w+[ \t]*,[ \t]*)*\w+))"
                       r"[ \t]*(?::=|=(?!=))[ \t]*")
GO_RETURN = re.compile(r"(?<![\w.])return\b")
# A call by a name, or by a package's name and one of its names: the name, and the `(` the call's
# arguments open with.
GO_CALL = re.compile(r"([A-Za-z_]\w*(?:\.[A-Za-z_]\w*)?)[ \t]*(\()")
# A filepath.Join or path.Join, and the `(` its arguments open with.
GO_JOIN_CALL = re.compile(r"(?<![\w.])(?:filepath|path)\.Join[ \t]*(\()")
# A `+` before a string, found in the masked code, which blanks the string's contents, so built()
# reads in the code whether the string opens with `/`; and the name or the call whose arguments
# hold no bracket that ends the text of its line before it: `root + "/a"`, `repoRoot(t) + "/a"`.
GO_PLUS_STRING = re.compile(r"\+[ \t]*[\"`]")
GO_OPERAND = re.compile(r"(?<![\w.])[A-Za-z_]\w*(?:\.\w+)*(?:[ \t]*\([^()\n]*\))?[ \t]*$")
# A string that reads as a path below a directory: no space, no `..` or `/` to open it.
GO_RELATIVE = re.compile(r"(?!\.\.?/|/)[\w.@+-]+(?:/[\w.@*+-]+)*/?")
# The functions a path goes through unchanged, for this reading.
GO_PATH_KEPT = {"filepath.Clean", "filepath.FromSlash", "filepath.ToSlash", "path.Clean"}
# How many paths one expression can be, and how many steps deep this reading follows one.
GO_PATH_VALUES, GO_PATH_DEPTH = 64, 12
# What a path out of a package's directory is built from: a string that opens with `..` (GO_UP),
# or one of GO_UP_CALLS - the path of the file itself (runtime.Caller(0)) or the package's
# directory a climb starts from (os.Getwd, filepath.Abs(".")). go_up_at finds each, faster than
# one pattern that alternates them. In a function of another package, a `..` counts only as a
# whole element (`".."`, `"../a"`, GO_ROOTED), not as the opening of `"..."`.
GO_UP = re.compile(r"[\"`]\.\.")
GO_UP_CALLS = ("runtime.Caller(0)", "os.Getwd(", 'filepath.Abs(".")')
GO_ROOTED = re.compile(r"[\"`]\.\.[\"`/]")
# The value of a call of runtime.Caller(0): the path of the file that makes it.
GO_CALLER = re.compile(r"runtime\.Caller\(0\)")
# A name, or a package's name and one of its names.
GO_WORD = re.compile(r"(?<![\w.])([A-Za-z_]\w*)(?:\.([A-Za-z_]\w*))?")
# A stat of a filepath.Join: the `(` the Join's arguments open with. A climb tests with one
# whether a directory holds a marker, or with a stat of a name (GO_STAT_NAME), the `(` its argument
# opens with and the name, that it binds to such a Join first.
GO_STAT_JOIN = re.compile(r"(?<![\w.])os\.L?[Ss]tat[ \t]*\([ \t]*filepath\.Join[ \t]*(\()")
GO_STAT_NAME = re.compile(r"(?<![\w.])os\.L?[Ss]tat[ \t]*(\()[ \t]*([A-Za-z_]\w*)[ \t]*\)")
# The markers of a checkout's root, which no listing of its files names.
GO_CHECKOUT_MARKERS = {".git", ".jj"}
# An import of a Go file: one `import [name] "path"`, or a group, each of whose lines
# GO_IMPORT_SPEC reads; and a go.mod's module path.
GO_IMPORT = re.compile(r"^import[ \t]*(?:\((.*?)^\)|((?:[\w.]+[ \t]+)?\"[^\"\n]+\"))", re.M | re.S)
GO_IMPORT_SPEC = re.compile(r"^[ \t]*(?:([\w.]+)[ \t]+)?\"([^\"\n]+)\"", re.M)
GO_MODULE = re.compile(r"^module[ \t]+\"?([^\s\"]+)", re.M)
# A name a Go file declares at its top level, as gofmt writes it at the start of a line after the
# first: a function, a const or a var, and a group of consts or vars, each line of whose text
# after a newline GO_GROUPED reads. Each opens with its newline, which the search finds fast.
GO_DECLARED = re.compile(r"\n(?:func[ \t]+(\w+)|(?:const|var)[ \t]+(\w+)|(?:const|var)[ \t]*\((.*?)\n\))", re.S)
GO_GROUPED = re.compile(r"\n\t(\w+)")
# A package clause.
GO_PACKAGE = re.compile(r"^package[ \t]+(\w+)", re.M)


def go_source(text: str) -> tuple:
    """(the code, the masked code, its strings as (offset, value)) of a Go file. The code is the
    text with every comment blanked to spaces and its strings, runes and newlines kept, so a path a
    comment mentions is no read and a `//` inside a string is no comment; the masked code blanks
    each string's and rune's contents too, so a bracket, a `+` or a `=` inside one is no code.
    Both keep every offset of the text."""
    code, masked, strings, last = [], [], [], 0
    for match in GO_TOKEN.finditer(text):
        token, between = match.group(0), text[last:match.start()]
        blank = re.sub(r"[^\n]", " ", token) if "\n" in token else " " * len(token)
        closed = len(token) > 1 and token[-1] == token[0]
        if token[0] == "/":
            code += [between, blank]
            masked += [between, blank]
        else:
            code += [between, token]
            masked += [between, f"{token[0]}{blank[1:-1]}{token[-1]}" if closed else token[0] + blank[1:]]
            if closed and token[0] != "'":
                strings.append((match.start(), token[1:-1]))
        last = match.end()
    code.append(text[last:])
    masked.append(text[last:])
    return "".join(code), "".join(masked), strings


def go_pairs(masked: str) -> dict:
    """{the offset of an opening bracket of masked Go code: the offset of the one that closes it}."""
    pairs, stack = {}, []
    for match in re.finditer(r"[(\[{}\])]", masked):
        if match.group(0) in "([{":
            stack.append(match.start())
        elif stack:
            pairs[stack.pop()] = match.start()
    return pairs


def go_clean(text: str) -> str:
    """filepath.Clean of a path, the empty one left empty. A path from the repository's root (`/`)
    keeps each `..` that climbs past that root (`/../a`): it names no path of the repository."""
    if not text.startswith("/"):
        return os.path.normpath(text) if text else text
    parts = []
    for part in text.split("/"):
        if part == ".." and parts and parts[-1] != "..":
            parts.pop()
        elif part not in ("", "."):
            parts.append(part)
    return "/" + "/".join(parts)


def go_join(left: str, right: str) -> str:
    """Two elements of a filepath.Join, before it cleans them: an empty one adds nothing."""
    return right if not left else left if not right else f"{left}/{right}"


def go_dir(text: str) -> str:
    """filepath.Dir of a path: all but its last element, `.` for one element, `/` for one at the
    root, and one more `..` for the root or a path that climbs past it."""
    text = go_clean(text)
    if text == "/" or text.startswith("/") and text.endswith("/.."):
        return text.rstrip("/") + "/.."
    return (text[:text.rfind("/")] or "/") if "/" in text else "."


def go_absolute(here: str, text: str, more: bool) -> tuple:
    """filepath.Abs of a path a test in `here` builds: `/` and the path from the repository's root,
    or the path as it is where it leaves the repository."""
    inside = os.path.normpath(os.path.join(here, text))
    if text.startswith("/") or inside == ".." or inside.startswith("../"):
        return text, more
    return f"/{inside}", more


def go_resolved(here: str, text: str) -> str:
    """The repository-relative path a path a test in `here` builds names, which opens with `..`
    where it leaves the repository."""
    if text.startswith("/"):
        return go_clean(text)[1:] or "."
    return os.path.normpath(os.path.join(here, text))


def go_holds_up(text: str) -> bool:
    """Whether a Go text holds what a path out of its package is built from (GO_UP, GO_UP_CALLS),
    by a faster search."""
    return '"..' in text or "`.." in text or any(call in text for call in GO_UP_CALLS)


def go_up_at(code: str, start: int = 0, end: int | None = None, pattern=GO_UP) -> list:
    """The offset of each thing in [start, end) of Go code that a path out of its package is built
    from: what `pattern` finds (GO_UP, or GO_ROOTED), and each of GO_UP_CALLS."""
    end = len(code) if end is None else end
    return [m.start() for m in pattern.finditer(code, start, end)] + \
        [at for call in GO_UP_CALLS for at in go_finds(code, call, start, end - len(call))]


def go_up_in(code: str, start: int, end: int, pattern=GO_UP) -> bool:
    """Whether [start, end) of Go code holds what a path out of its package is built from (go_up_at)."""
    return bool(pattern.search(code, start, end)) or any(0 <= code.find(call, start, end) for call in GO_UP_CALLS)


def go_literals(masked: str, start: int = 0, end: int | None = None):
    """Each function literal in [start, end) of masked Go code (GO_FUNC_LITERAL): a `func` that
    neither a name nor a `.` comes right before."""
    for match in GO_FUNC_LITERAL.finditer(masked, start, len(masked) if end is None else end):
        if not match.start() or not (masked[match.start() - 1].isalnum() or masked[match.start() - 1] in "_."):
            yield match


def go_rooted(text: str) -> bool:
    """Whether a path reaches out of the directory it is built in: it opens with `..` or `/`."""
    text = go_clean(text)
    return text.startswith("/") or text == ".." or text.startswith("../")


def go_key(given):
    """A key of the values a call gives its parameters, or None for none."""
    return tuple(sorted(given.items())) if given else None


def go_naming(names: set):
    """A pattern that finds a use of one of `names`, or None for no names."""
    return re.compile(rf"(?<![\w.])(?:{'|'.join(map(re.escape, sorted(names)))})\b") if names else None


def go_finds(text: str, part: str, start: int = 0, end: int | None = None) -> list:
    """The offset of each place `part` is in `text`, from `start` and up to `end`."""
    end = len(text) if end is None else end
    found, at = [], text.find(part, start)
    while 0 <= at <= end:
        found.append(at)
        at = text.find(part, at + 1)
    return found


def go_capped(paths) -> tuple:
    """The paths, each once, or none where they are more than GO_PATH_VALUES."""
    paths = tuple(dict.fromkeys(paths))
    return paths if len(paths) <= GO_PATH_VALUES else ()


def go_extended(paths: tuple, values: tuple, combine) -> tuple:
    """Each of `paths` combined with each of `values`, where it does not already go on with a value
    this reading cannot name; one combined with no value goes on with one."""
    out = []
    for text, more in paths:
        if more or not values:
            out.append((text, True))
        else:
            out += [(combine(text, value), goes_on) for value, goes_on in values]
    return go_capped(out)


@dataclass
class GoFile:
    """A Go file as rule 29 reads it: its code, masked code and strings (go_source), where each of
    its brackets closes, and each top-level function as (its name, "" for a method or a function
    literal outside them; its parameters' names, in order; the span of its body). The scope of a
    function (scope) and the file's consts and vars (declared) are read when a name asks for them."""

    path: str
    here: str
    code: str
    masked: str
    strings: list
    pairs: dict
    functions: list = field(default_factory=list)
    starts: list = field(default_factory=list)
    scopes: dict = field(default_factory=dict)
    values: dict | None = None

    def body(self, opened: int):
        """The span of the body of the function whose parameters open at `opened`: the block whose
        `{`, after a space as gofmt writes it, is on the line its parameters close on, after only
        its results; None where the line holds none, as for a function type."""
        close = self.pairs.get(opened)
        if close is None:
            return None
        line_end = self.masked.find("\n", close)
        start = self.masked.find(" {", close, len(self.masked) if line_end < 0 else line_end) + 1
        results = self.masked[close + 1:start]
        if not start or results.count("(") != results.count(")") or start not in self.pairs:
            return None
        return start, self.pairs[start]

    def value_end(self, start: int, stops: str) -> int:
        """Where a value that begins at `start` ends: at one of `stops`, a newline or a block's `{`
        outside its brackets, or at a bracket that closes one it is inside. A `{` right after a word
        or a bracket opens a composite literal (`[]string{...}`), part of the value; gofmt writes
        a block's after a space (`range x {`)."""
        i, n = start, len(self.masked)
        while i < n:
            c = self.masked[i]
            if c in "([" or (c == "{" and self.masked[i - 1] not in " \t\n"):
                if i not in self.pairs:
                    return n
                i = self.pairs[i] + 1
            elif c in stops or c in "\n{)]}":
                return i
            else:
                i += 1
        return n

    def split(self, start: int, end: int, separator: str) -> list:
        """The spans of [start, end) between each `separator` outside its brackets."""
        parts, i, begun = [], start, start
        while i < end:
            c = self.masked[i]
            if c in "([{" and i in self.pairs:
                i = self.pairs[i] + 1
                continue
            if c == separator:
                parts.append((begun, i))
                begun = i + 1
            i += 1
        return parts + [(begun, end)]

    def trimmed(self, start: int, end: int) -> tuple:
        """[start, end) without the spaces around it or the brackets around the whole of it."""
        while True:
            while start < end and self.masked[start].isspace():
                start += 1
            while end > start and self.masked[end - 1].isspace():
                end -= 1
            if start < end and self.masked[start] == "(" and self.pairs.get(start) == end - 1:
                start, end = start + 1, end - 1
            else:
                return start, end

    def text(self, start: int, end: int) -> str:
        """The code of [start, end) on one line, as a refusal names its source."""
        return re.sub(r",? \)", ")", re.sub(r"\( ", "(", re.sub(r"\s+", " ", self.code[start:end].strip())))

    def compared(self, offset: int, value: str) -> bool:
        """Whether the string `value` at `offset` is one the code compares a value with, a name it
        matches rather than a path it builds: after or before an `==` or a `!=`, or on a `case`."""
        line_start = self.masked.rfind("\n", 0, offset) + 1
        line_end = self.masked.find("\n", offset)
        before = self.masked[line_start:offset]
        after = self.masked[offset + len(value) + 2:len(self.masked) if line_end < 0 else line_end]
        return (before.rstrip().endswith(("==", "!=")) or after.lstrip().startswith(("==", "!="))
                or before.lstrip().startswith("case "))

    def function_at(self, at: int) -> int:
        """The place among the file's functions of the one whose body holds offset `at`, or -1."""
        place = bisect.bisect_right(self.starts, at) - 1
        return place if place >= 0 and at < self.functions[place][2][1] else -1

    def scope(self, place: int) -> tuple:
        """(its function literals, its assignments) of the body of the file's function at `place`:
        each literal as (its parameters' names; the span of its body), and each assignment by each
        name it binds, as (its offset, the names it binds, the name's place among them, the span of
        its value, whether it ranges over that value)."""
        if place not in self.scopes:
            start, end = self.functions[place][2]
            literals, assignments = [], defaultdict(list)
            for match in go_literals(self.masked, start, end):
                body = self.body(match.start(1))
                if body:
                    literals.append((go_names(self.masked[match.start(1) + 1:self.pairs[match.start(1)]]), body))
            for match in GO_ASSIGN.finditer(self.masked, start + 1, end):
                names = [match.group(1)] if match.group(1) else [n.strip() for n in match.group(2).split(",")]
                begins = match.end()
                ranged = re.match(r"range\b[ \t]*", self.masked[begins:begins + 16])
                begins += ranged.end() if ranged else 0
                value_end = self.value_end(begins, ";")
                for name_place, name in enumerate(names):
                    assignments[name].append((match.start(), names, name_place, begins, value_end, bool(ranged)))
            self.scopes[place] = literals, assignments
        return self.scopes[place]

    def declared(self) -> dict:
        """{each const or var the file declares at its top level: the span of its value}."""
        if self.values is None:
            self.values = {}
            for match in GO_PACKAGE_VALUE.finditer(self.masked):
                if self.function_at(match.start()) < 0:
                    self.values.setdefault(match.group(1), (match.end(), self.value_end(match.end(), ";")))
        return self.values


def go_file(path: str, text: str) -> GoFile:
    """A Go file read for rule 29 (GoFile): its top-level functions, and each function literal
    outside them (`var read = sync.OnceValues(func() ...)`) as a function of no name, in order."""
    code, masked, strings = go_source(text)
    f = GoFile(path, os.path.dirname(path), code, masked, strings, go_pairs(masked))
    for match in GO_FUNC.finditer(masked):
        body = f.body(match.start(3))
        if body:
            params = masked[match.start(3) + 1:f.pairs[match.start(3)]]
            f.functions.append(("" if match.group(1) else match.group(2), go_names(params), body))
    tops, place, covered = [body for _, _, body in f.functions], 0, -1
    for match in go_literals(masked):
        at = match.start()
        while place < len(tops) and tops[place][1] <= at:
            place += 1
        if at < covered or at == 0 or masked[at - 1] == "\n" or place < len(tops) and tops[place][0] <= at:
            continue
        body = f.body(match.start(1))
        if body:
            f.functions.append(("", go_names(masked[match.start(1) + 1:f.pairs[match.start(1)]]), body))
            covered = body[1]
    f.functions.sort(key=lambda function: function[2][0])
    f.starts = [body[0] for _, _, body in f.functions]
    return f


def go_names(params: str) -> tuple:
    """The names a parameter list declares, in order: the first word of each of its items, so
    `a, b string` declares a and b."""
    return tuple(item.split()[0] for item in params.split(",") if item.split())


class GoRepository:
    """The Go source of the repository as rule 29 reads it across its packages: the Go files of
    each directory, each read and parsed (go_file) once; the directory of each module by its path
    (its go.mod's module line); the directory of the package of the repository a file imports by
    each name; and each such package as a test that calls it reads it (package)."""

    def __init__(self, files: list, present: set):
        self.present = present
        self.texts: dict = {}
        self.parsed: dict = {}
        self.imports: dict = {}
        self.directories: dict = {}
        self.libraries: dict = {}
        self.holding: dict = {}
        self.calling: dict = {}
        self.packages: dict = {}
        self.roots = go_module_roots(files)
        self.by_directory = defaultdict(list)
        for path in files:
            if path.endswith(".go"):
                self.by_directory[os.path.dirname(path)].append(path)
        self.modules: dict = {}
        for root in reversed(self.roots):
            declared = GO_MODULE.search(self.text(os.path.join(root, "go.mod")) or "")
            if declared:
                self.modules.setdefault(declared.group(1), root)

    def text(self, path: str):
        """The text of a file of the repository, or None where it cannot be read."""
        if path not in self.texts:
            try:
                self.texts[path] = (REPO / path).read_text(encoding="utf-8")
            except (OSError, UnicodeError):
                self.texts[path] = None
        return self.texts[path]

    def file(self, path: str) -> GoFile:
        if path not in self.parsed:
            self.parsed[path] = go_file(path, self.text(path))
        return self.parsed[path]

    def directory(self, imported: str):
        """The directory of the package of the repository an import path names, under the module
        whose path is the longest that opens it, or None."""
        if imported not in self.directories:
            module = max((m for m in self.modules if imported == m or imported.startswith(m + "/")), key=len,
                         default=None)
            found = None if module is None else \
                os.path.normpath(os.path.join(self.modules[module], imported[len(module):].lstrip("/")))
            found = "" if found == "." else found
            self.directories[imported] = found if found in self.by_directory else None
        return self.directories[imported]

    def library(self, directory: str) -> tuple:
        """(the package clause, {each Go file: its text}) of the files of a directory that are no
        test files, under the clause most of them share, or (None, {})."""
        if directory not in self.libraries:
            grouped = defaultdict(dict)
            for path in self.by_directory.get(directory, ()):
                text = None if path.endswith("_test.go") else self.text(path)
                clause = GO_PACKAGE.search(text) if text else None
                if clause:
                    grouped[clause.group(1)][path] = text
            self.libraries[directory] = max(grouped.items(), key=lambda item: len(item[1])) if grouped else (None, {})
        return self.libraries[directory]

    def imported(self, path: str) -> dict:
        """{each name a Go file imports a package of the repository by: the package's directory},
        read from the imports before its first declaration."""
        if path not in self.imports:
            text = self.text(path) or ""
            first = min([at for keyword in ("\nfunc ", "\ntype ", "\nvar ", "\nconst ")
                         if (at := text.find(keyword)) >= 0], default=len(text))
            names = {}
            for group, one in GO_IMPORT.findall(text[:first]):
                for alias, imported in GO_IMPORT_SPEC.findall(group or one):
                    directory = self.directory(imported)
                    name = alias or (self.library(directory)[0] if directory else None)
                    if directory and name not in ("_", "."):
                        names[name] = directory
            self.imports[path] = names
        return self.imports[path]

    def rooted(self, directory: str) -> set:
        """The functions of a package whose own body holds what a path out of a directory is built
        from - one of GO_UP_CALLS, or a `..` path string (`".."`, `"../a"`) the code does not compare
        a value with (GoFile.compared), rather than any string that opens with `..` -, and each
        whose body names one of them, through any number of such names: an exported function that
        calls an unexported one that climbs from os.Getwd. A test that calls one reads through it."""
        if directory not in self.holding:
            library = self.library(directory)[1]
            rooted = {
                name for path, text in library.items() if go_up_in(text, 0, len(text), GO_ROOTED)
                for f in [self.file(path)] for name, _, (start, end) in f.functions
                if name and (any(0 <= f.code.find(call, start, end) for call in GO_UP_CALLS) or
                             any(start <= offset < end and (value == ".." or value.startswith("../")) and
                                 not f.compared(offset, value) for offset, value in f.strings))}
            naming = go_naming(rooted)
            while naming:
                grown = {name for path, text in library.items() if naming.search(text)
                         for f in [self.file(path)] for name, _, (start, end) in f.functions
                         if name and name not in rooted and naming.search(f.masked, start, end)}
                rooted |= grown
                naming = go_naming(rooted) if grown else None
            self.holding[directory] = rooted
        return self.holding[directory]

    def rooted_calls(self, path: str) -> list:
        """Each call, as gofmt writes it (`name.Function(`), of a function that a package of the
        repository a Go file imports roots (rooted)."""
        if path not in self.calling:
            self.calling[path] = [f"{name}.{function}(" for name, directory in self.imported(path).items()
                                  for function in sorted(self.rooted(directory))]
        return self.calling[path]

    def reaches(self, path: str) -> bool:
        """Whether a Go file calls a function a package of the repository it imports roots (rooted)."""
        text = self.text(path) or ""
        return any(call in text for call in self.rooted_calls(path))

    def package(self, directory: str, here: str):
        """The package of the repository in a directory, as a test in `here` that calls a function
        of it reads it: a relative path it builds names one under `here`, and the functions it roots
        (rooted) stand for paths out of it. None for no package."""
        if (directory, here) not in self.packages:
            texts = self.library(directory)[1]
            self.packages[directory, here] = GoPackage(texts, module_of(directory, self.roots), here, self,
                                                       self.rooted(directory)) if texts else None
        return self.packages[directory, here]


class GoPackage:
    """The Go files of one package, by path, as rule 29 reads the paths they build from the
    directory `here`, where a relative path names one: the package's own, or that of the test that
    calls a function of it. A path out of that directory is built from what GO_UP finds, so only
    the files that reach it are read (reaching), and a file is parsed (go_file) when it is one of
    those or declares a name one of them names; each expression is read once for each set of
    values its function's parameters are given."""

    def __init__(self, texts: dict, module: str, here: str, repository: GoRepository, rooted: set | None = None):
        self.module = module
        self.texts = texts
        self.here = here
        self.repository = repository
        self.present = repository.present
        self.declarers: dict | None = None
        self.located: dict = {}
        self.returned: dict = {}
        self.spans: dict = {}
        self.evaluated: dict = {}
        self.inner: dict = {}
        self.climbs: dict = {}
        self.rootings: dict = {}
        self.opened: dict = {}
        self.naming = None
        # A package another one calls is read for that call alone: no file of it is read whole. A
        # call of a function it roots from another of its functions is followed (calls) as that
        # package's call of one is.
        self.up, self.up_names = self.reaching() if rooted is None else (set(), rooted)
        self.rooted = set() if rooted is None else rooted
        self.helpers: dict | None = None

    def declaring(self, name: str) -> list:
        """The files of the package that declare a name at their top level (GO_DECLARED)."""
        if self.declarers is None:
            self.declarers = defaultdict(list)
            for path, text in self.texts.items():
                for function, single, group in GO_DECLARED.findall(text):
                    for declared in [function, single] + (GO_GROUPED.findall(group) if group else []):
                        if declared and path not in self.declarers[declared][-1:]:
                            self.declarers[declared].append(path)
        return self.declarers.get(name, [])

    def file(self, path: str) -> GoFile:
        return self.repository.file(path)

    def reaching(self) -> tuple:
        """(the files, the names of declarations) that reach what a path out of the directory is
        built from (GO_UP): each file that holds it (go_holds_up) or calls a function a package of
        the repository it imports roots (GoRepository.reaches), each top-level function, const or
        var of those files whose own text holds it, and each file that names one of those."""
        held = {path for path, text in self.texts.items() if go_holds_up(text) or self.repository.reaches(path)}
        names = {name for f in map(self.file, sorted(held))
                 for name, (start, end) in [(n, body) for n, _, body in f.functions if n] + list(f.declared().items())
                 if go_up_in(f.code, start, end)}
        naming = go_naming(names)
        return held | {path for path, text in self.texts.items() if path not in held and naming and
                       any(name in text for name in names) and naming.search(text)}, names

    def function(self, name: str):
        """(the file, the place among its functions) of the package's top-level function of that
        name, or None."""
        if name not in self.located:
            self.located[name] = next(((f, place) for f in map(self.file, self.declaring(name))
                                       for place, (declared, _, _) in enumerate(f.functions) if declared == name), None)
        return self.located[name]

    def value(self, name: str):
        """("value", the file, the span of its value, None) of the package's const or var of that
        name, or None."""
        for f in map(self.file, self.declaring(name)):
            if name in f.declared():
                return ("value", f, *f.declared()[name], None)
        return None

    def callee(self, f: GoFile, name: str):
        """(the package, the file, the place among its functions, the name) of the function a call
        by `name` in f calls: one of this package, or one a package of the repository that f
        imports exports. None for any other."""
        if "." not in name:
            located = self.function(name)
            return (self, *located, name) if located else None
        alias, function = name.split(".", 1)
        directory = self.repository.imported(f.path).get(alias) if function[:1].isupper() else None
        package = self.repository.package(directory, self.here) if directory else None
        located = package.function(function) if package else None
        return (package, *located, function) if located else None

    def followed(self, f: GoFile, package, g: GoFile) -> bool:
        """Whether a call in f of a function of g gives that function's parameters its arguments:
        g is f, a file of the package that is no test file, or a file of another package. A
        function of another test file of the package is read with its parameters naming none, as
        it is where it builds the path: a path built there is that file's read."""
        return package is not self or g.path == f.path or not g.path.endswith("_test.go")

    def arguments(self, f: GoFile, args: list, params: tuple, depth: int, given):
        """{each parameter of a function called with the arguments at the spans `args` of f: the
        paths its argument can be}, for each argument this reading names, or None for none. Where
        there are not as many arguments as parameters, none."""
        if len(args) != len(params):
            return None
        values = {}
        for param, arg in zip(params, args):
            paths = self.evaluate(f, *arg, depth + 1, given)
            if paths:
                values[param] = paths
        return values or None

    def evaluate(self, f: GoFile, start: int, end: int, depth: int = 0, given=None) -> tuple:
        """The paths the expression at [start, end) of f can be, each as (its text, whether it goes
        on with a value this reading cannot name), the parameters of its function standing for
        `given`: a string; a name (bound); a filepath.Join or path.Join of them, taken as far as
        this reading names its arguments, its arguments the elements of `[]string{...}` where it
        spreads `append([]string{...}, more...)...`; filepath.Abs, filepath.Dir, filepath.Clean,
        filepath.FromSlash, filepath.ToSlash or path.Clean of one; os.Getwd(), which is `here`; a
        `+` of them; or a call of a function of the package, or of a package of the repository f
        imports, which is what it returns, its parameters standing for its arguments (followed). A
        path from the repository's root opens with `/`. Anything else - a parameter no call gives,
        a call of another package, a method - names none."""
        start, end = f.trimmed(start, end)
        if start >= end or depth > GO_PATH_DEPTH:
            return ()
        terms = f.split(start, end, "+")
        if len(terms) > 1:
            paths = self.evaluate(f, *terms[0], depth + 1, given)
            for term in terms[1:]:
                paths = go_extended(paths, self.evaluate(f, *term, depth + 1, given), str.__add__) if paths else ()
            return paths
        if re.fullmatch(GO_STRING, f.code[start:end]):
            return ((f.code[start + 1:end - 1], False),)
        call = GO_CALL.match(f.masked, start, end)
        if call and f.pairs.get(call.start(2)) == end - 1:
            name, args = call.group(1), f.split(call.end(2), end - 1, ",")
            if name in ("filepath.Join", "path.Join"):
                args = self.spread(f, *args[0]) if len(args) == 1 else args
                paths = self.evaluate(f, *args[0], depth + 1, given)
                for arg in args[1:]:
                    paths = go_extended(paths, self.evaluate(f, *arg, depth + 1, given), go_join) if paths else ()
                return tuple((go_clean(text), more) for text, more in paths)
            if name in GO_PATH_KEPT:
                return self.evaluate(f, *args[0], depth + 1, given)
            if name == "filepath.Abs":
                return tuple(go_absolute(self.here, *path) for path in self.evaluate(f, *args[0], depth + 1, given))
            if name in ("filepath.Dir", "path.Dir"):
                return go_capped((go_dir(text), False) for text, more in self.evaluate(f, *args[0], depth + 1, given)
                                 if not more)
            if name == "os.Getwd":
                return ((go_clean(f"/{self.here}"), False),)
            called = self.callee(f, name)
            if called is None:
                return ()
            package, g, place, function = called
            values = self.arguments(f, args, g.functions[place][1], depth, given) \
                if self.followed(f, package, g) else None
            return package.returns(function, depth + 1, values)
        if re.fullmatch(r"[A-Za-z_]\w*", f.masked[start:end]):
            bound = self.bound(f, f.masked[start:end], start, given)
            return () if bound is None else self.stands(bound, depth + 1)
        return ()

    def stands(self, bound: tuple, depth: int) -> tuple:
        """The paths what a name stands for (bound) can be."""
        kind = bound[0]
        if kind == "given":
            return bound[1]
        if kind == "caller":
            return ((f"/{bound[1].path}", False),)
        _, g, start, end, given = bound[:5]
        if kind == "list":
            return self.elements(g, start, end, depth, given)
        paths = self.evaluate(g, start, end, depth, given)
        return self.climbed(paths, g, bound[5], depth, given) if kind == "climb" else paths

    def spread(self, f: GoFile, start: int, end: int) -> list:
        """The arguments a Join's one argument at [start, end) of f stands for: the elements of the
        list of `append([]string{...}, more...)...`, and an empty one for what it appends, or the
        argument itself."""
        start, end = f.trimmed(start, end)
        call = GO_CALL.match(f.masked, start, end - 3) if f.masked.endswith("...", start, end) else None
        if not call or call.group(1) != "append" or f.pairs.get(call.start(2)) != end - 4:
            return [(start, end)]
        appended = f.split(call.end(2), end - 4, ",")
        listed, listed_end = f.trimmed(*appended[0])
        head = re.match(r"\[\]string\{", f.masked[listed:listed_end])
        if not head or f.pairs.get(listed + head.end() - 1) != listed_end - 1:
            return [(start, end)]
        return f.split(listed + head.end(), listed_end - 1, ",") + [(end, end)] * (len(appended) > 1)

    def bound(self, f: GoFile, name: str, at: int, given=None):
        """What a name used at offset `at` of f stands for, as (its kind, the file, the span of its
        value, the values its function's parameters are given): its last assignment before `at`
        in the innermost function around `at` that assigns it or declares it a parameter, or else
        the package's const or var of that name, a "value". A parameter of the function stands for
        what its call gives it, ("given", the paths), or for none. Of an assignment of several
        names, the value at the name's place, where there are as many values; an assignment of one
        call's values binds the first to the call, and the second of runtime.Caller(0)'s to the
        path of the file that makes it, ("caller", the file). A name a range binds the second of
        stands for each value of the list it ranges over, a "list". Inside a test of whether a
        directory a loop climbs holds a marker (climb), the name stands for the directory the climb
        finds from its value before the climb's steps, a "climb" with the marker's arguments last,
        or the given paths the climb finds. None where it names nothing."""
        place = f.function_at(at)
        if place >= 0:
            literals, assignments = f.scope(place)
            scopes = sorted([(start, params) for params, (start, end) in literals if start < at < end],
                            key=lambda scope: -scope[0]) + [(f.functions[place][2][0], f.functions[place][1])]
            for index, (scope_start, params) in enumerate(scopes):
                assigned = [a for a in assignments.get(name, ()) if scope_start < a[0] and a[4] <= at]
                if not assigned and name not in params:
                    continue
                climb = self.climb(f, place, name, at)
                if climb:  # the climb starts from the value before its steps
                    assigned = [a for a in assigned if a[0] not in climb[1]]
                if assigned:
                    _, names, name_place, start, end, ranged = assigned[-1]
                    values = f.split(start, end, ",")
                    if ranged:
                        return ("list", f, start, end, given) if len(names) == 2 and name_place == 1 else None
                    if len(values) == len(names):
                        start, end = values[name_place]
                    elif len(values) == 1 and name_place == 1 and GO_CALLER.fullmatch(f.masked, *f.trimmed(start, end)):
                        return "caller", f
                    elif len(values) != 1 or name_place != 0:
                        return None
                    return ("climb", f, start, end, given, climb[0]) if climb else ("value", f, start, end, given)
                if name in params:
                    values = given.get(name) if given and index == len(scopes) - 1 else None
                    if not values:
                        return None
                    return "given", self.climbed(values, f, climb[0], 0, given) if climb else values
        return self.value(name)

    def climb(self, f: GoFile, place: int, name: str, at: int):
        """(the spans of the markers a climb tests at offset `at`, the offsets of its steps), where
        the function at `place` of f climbs `name` - its steps assign it filepath.Dir of itself,
        directly or through another name - and `at` is in the block a stat of filepath.Join(name,
        marker...) opens on its line: `if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil
        { return dir }`. Where the stat is of a name the function binds to that Join last before
        it, and the block keeps that name or `name` - returns it, or assigns it to another -, `at`
        is in the block or in that Join, whose value is then the marker's path at the directory the
        climb finds: `candidate := filepath.Join(dir, ".github", "ci-tools.yaml")`, then `if _, err
        := os.Stat(candidate); err == nil { path = candidate; break }`. None otherwise."""
        if (f.path, place, name) not in self.climbs:
            start, end = f.functions[place][2]
            assignments = f.scope(place)[1]

            def value_of(assignment):
                return f.masked[slice(*f.trimmed(assignment[3], assignment[4]))]

            def block_after(closed: int):
                """The span of the block that opens on the line of the stat's `)` at `closed`, or None."""
                line_end = f.masked.find("\n", closed)
                block = f.masked.find(" {", closed, len(f.masked) if line_end < 0 else line_end) + 1
                return (block, f.pairs[block]) if block and block in f.pairs else None

            def keeps(block: tuple, kept: set) -> bool:
                """Whether the block returns one of `kept` as its first value, or assigns one."""
                return any(block[0] < a[0] < block[1] and value_of(a) in kept
                           for entries in assignments.values() for a in entries) or \
                    any(f.masked[slice(*f.trimmed(*f.split(r.end(), f.value_end(r.end(), ";"), ",")[0]))] in kept
                        for r in GO_RETURN.finditer(f.masked, *block))

            parent = (f"filepath.Dir({name})", f"path.Dir({name})")
            steps = {a[0] for a in assignments.get(name, ()) if value_of(a) in parent or
                     any(value_of(b) in parent for b in assignments.get(value_of(a), ()))}
            tests = []
            for match in GO_STAT_JOIN.finditer(f.masked, start, end) if steps else ():
                opened = match.start(1)
                args = f.split(opened + 1, f.pairs[opened], ",") if opened in f.pairs else []
                if len(args) < 2 or f.masked[slice(*f.trimmed(*args[0]))] != name:
                    continue
                block = block_after(f.pairs[opened])
                if block:
                    tests.append((*block, args[1:]))
            for match in GO_STAT_NAME.finditer(f.masked, start, end) if steps else ():
                joined = match.group(2)
                before = [a for a in assignments.get(joined, ()) if a[4] <= match.start()]
                value = f.trimmed(before[-1][3], before[-1][4]) if before and len(before[-1][1]) == 1 else None
                join = GO_JOIN_CALL.match(f.masked, *value) if value else None
                if not join or f.pairs.get(join.start(1)) != value[1] - 1 or match.start(1) not in f.pairs:
                    continue
                args = f.split(join.start(1) + 1, value[1] - 1, ",")
                if len(args) < 2 or f.masked[slice(*f.trimmed(*args[0]))] != name:
                    continue
                block = block_after(f.pairs[match.start(1)])
                if block and keeps(block, {name, joined}):
                    tests += [(*block, args[1:]), (*value, args[1:])]
            self.climbs[f.path, place, name] = tests, steps
        tests, steps = self.climbs[f.path, place, name]
        return next(((markers, steps) for start, end, markers in tests if start < at < end), None)

    def climbed(self, starts: tuple, f: GoFile, markers: list, depth: int, given) -> tuple:
        """The directory a climb from each of `starts` finds: the first of it and the directories
        above it, up to the repository's root, that holds one of the markers the arguments
        `markers` of f join to - a file or a directory of the repository, or its root for `.git`
        and `.jj`, which no listing names -, or none where none does."""
        names = self.evaluate(f, *markers[0], depth + 1, given)
        for arg in markers[1:]:
            names = go_extended(names, self.evaluate(f, *arg, depth + 1, given), go_join) if names else ()
        names = [go_clean(text) for text, more in names if not more]
        found = []
        for text, more in starts:
            directory = go_clean(text if text.startswith("/") else go_absolute(self.here, text, more)[0])
            while not more and directory.startswith("/") and directory != "/.." and not directory.startswith("/../"):
                inside = directory[1:] or "."
                if any(inside == "." if marker in GO_CHECKOUT_MARKERS else
                       os.path.normpath(os.path.join(inside, marker)) in self.present for marker in names):
                    found.append((directory, False))
                    break
                directory = go_dir(directory)
        return go_capped(found)

    def elements(self, f: GoFile, start: int, end: int, depth: int, given=None) -> tuple:
        """The paths a value of the list at [start, end) of f can be: each element of a `[]T{...}`,
        or of the list a name stands for."""
        start, end = f.trimmed(start, end)
        head = re.match(r"\[\][\w.*]*\{", f.masked[start:end])
        if head and f.pairs.get(start + head.end() - 1) == end - 1:
            return go_capped(path for element in f.split(start + head.end(), end - 1, ",")
                             for path in self.evaluate(f, *element, depth + 1, given))
        if re.fullmatch(r"[A-Za-z_]\w*", f.masked[start:end]) and depth <= GO_PATH_DEPTH:
            bound = self.bound(f, f.masked[start:end], start, given)
            return self.elements(*bound[1:4], depth + 1, bound[4]) if bound and bound[0] == "value" else ()
        return ()

    def returns(self, name: str, depth: int, given=None) -> tuple:
        """What a function of the package returns, its parameters standing for `given`: the paths
        the first value of each return of its body can be, but a return of a function literal
        inside it."""
        if (name, go_key(given)) not in self.returned:
            self.returned[name, go_key(given)] = ()  # a function that returns a call of itself returns nothing more
            f, place = self.function(name)
            start, end = f.functions[place][2]
            inner = [body for _, body in f.scope(place)[0]]
            paths = []
            for match in GO_RETURN.finditer(f.masked, start, end):
                if not any(s < match.start() < e for s, e in inner):
                    first = f.split(match.end(), f.value_end(match.end(), ";"), ",")[0]
                    paths += self.evaluate(f, *first, depth, given)
            self.returned[name, go_key(given)] = go_capped(paths)
        return self.returned[name, go_key(given)]

    def built(self, f: GoFile, start: int = 0, end: int | None = None, given=None, depth: int = 0) -> list:
        """The paths f builds in [start, end), its function's parameters standing for `given`, as
        (a path it can be, whether that goes on with a value this reading cannot name, the span of
        its source): each filepath.Join and path.Join, each `+` of a name or a call and a string
        that opens with `/` (GO_PLUS_STRING), each `+` of a string that opens with `../` and more,
        and each string that opens with `../`."""
        if f.path not in self.spans:
            spans = [(m.start(), f.pairs[m.start(1)] + 1) for m in GO_JOIN_CALL.finditer(f.masked)
                     if m.start(1) in f.pairs]
            for plus in GO_PLUS_STRING.finditer(f.masked):
                if not f.code.startswith("/", plus.end()):
                    continue
                operand = GO_OPERAND.search(f.masked, f.masked.rfind("\n", 0, plus.start()) + 1, plus.start())
                if operand:
                    spans.append((operand.start(), f.value_end(operand.start(), ";,")))
            ups = [(offset, value) for offset, value in f.strings if value.startswith("../")]
            spans += [(offset, f.value_end(offset, ";,")) for offset, value in ups
                      if re.match(r"[ \t]*\+(?![+=])", f.masked[offset + len(value) + 2:offset + len(value) + 8])]
            spans = sorted(set(spans))
            self.spans[f.path] = spans, [span[0] for span in spans], ups
        spans, starts, ups = self.spans[f.path]
        end = len(f.masked) if end is None else end
        found = []
        for span in spans[bisect.bisect_left(starts, start):bisect.bisect_left(starts, end)]:
            if given is not None:
                found += [(text, more, span) for text, more in self.evaluate(f, *span, depth, given)]
                continue
            if (f.path, span) not in self.evaluated:
                self.evaluated[f.path, span] = self.evaluate(f, *span)
            found += [(text, more, span) for text, more in self.evaluated[f.path, span]]
        return found + [(value, False, (offset, offset + len(value) + 2)) for offset, value in ups
                        if start <= offset < end]

    def calls(self, f: GoFile, start: int, end: int, given, depth: int) -> list:
        """The calls in [start, end) of f whose function this reading reads with its arguments
        (followed), the parameters of f's function standing for `given`: a call of a function that
        a package of the repository f imports roots (GoRepository.rooted), or, in a package another
        one calls, of one of its own it roots (rooted), or one an argument of which is a path out of
        the directory (go_rooted). Only a function that may build such a path is searched
        (open_to), and an argument is read only where its text may stand for one (reaches_out).
        Each as (the match, the package, the file, the place, the function's name, what its
        parameters stand for)."""
        regions, last = [], start
        for place, (_, _, (begins, ends)) in enumerate(f.functions):
            if begins < end and ends > start:
                regions += [(last, begins, -1)] * (last < begins) + [(max(begins, start), min(ends, end), place)]
                last = max(last, min(ends, end))
        regions += [(last, end, -1)] * (last < end)
        found = []
        imported = self.repository.imported(f.path)
        declarations = {m.start(2) for m in GO_FUNC.finditer(f.masked, start, end)}
        for begins, ends, at in regions:
            if not self.open_to(f, at, given):
                continue
            for call in GO_CALL.finditer(f.masked, begins, ends):
                name, opened = call.group(1), call.start(2)
                alias, _, function = name.rpartition(".")
                if alias and alias not in imported or not alias and not self.declaring(name) or \
                        opened not in f.pairs or call.start() in declarations:
                    continue
                rooting = function in (self.repository.rooted(imported[alias]) if alias else self.rooted)
                args = f.split(call.end(2), f.pairs[opened], ",")
                if not rooting and not any(self.reaches_out(f, *arg, self.rooting(f, at, given)) for arg in args):
                    continue
                called = self.callee(f, name)
                if called is None or not self.followed(f, called[0], called[1]):
                    continue
                package, g, place, function = called
                values = self.arguments(f, args, g.functions[place][1], depth, given)
                if rooting or any(go_rooted(text) for paths in (values or {}).values() for text, _ in paths):
                    found.append((call, package, g, place, function, values))
        return found

    def open_to(self, f: GoFile, place: int, given) -> bool:
        """Whether the function at `place` of f (-1 for the file outside its functions) may build a
        path out of the directory, as a faster search than rooting tells: a parameter is given one,
        or its text holds what one is built from (GO_UP), a name of up_names, or a call of a function
        that a package of the repository f imports roots; outside the functions, the file's whole
        text does."""
        if any(go_rooted(text) for paths in (given or {}).values() for text, _ in paths):
            return True
        if f.path not in self.opened:
            naming = go_naming({name for name in self.up_names if name in f.masked})
            found = go_up_at(f.code) + \
                ([m.start() for m in naming.finditer(f.masked)] if naming else []) + \
                [at for call in self.repository.rooted_calls(f.path) for at in go_finds(f.masked, call)]
            self.opened[f.path] = {f.function_at(at) for at in found} | ({-1} if found else set())
        return place in self.opened[f.path]

    def reaches_out(self, f: GoFile, start: int, end: int, names: set) -> bool:
        """Whether the expression at [start, end) of f may stand for a path out of its directory:
        it holds what one is built from (GO_UP), a name of `names`, or a call of a function that a
        package of the repository f imports roots."""
        if go_up_in(f.code, start, end):
            return True
        imported = self.repository.imported(f.path)
        for word in GO_WORD.finditer(f.masked, start, end):
            alias, function = word.groups()
            if function is None and alias in names or \
                    function and alias in imported and function in self.repository.rooted(imported[alias]):
                return True
        return False

    def rooting(self, f: GoFile, place: int, given) -> set:
        """The names that may stand for a path out of the directory in the function at `place` of f
        (-1 for none), its parameters standing for `given`: the package's functions, consts and
        vars whose own text holds what one is built from (up_names), each parameter given one, and
        each name the function assigns an expression that may stand for one (reaches_out), through
        any number of assignments."""
        if (f.path, place, go_key(given)) not in self.rootings:
            names = set(self.up_names) | {param for param, paths in (given or {}).items()
                                          if any(go_rooted(text) for text, _ in paths)}
            assignments = f.scope(place)[1] if place >= 0 else {}
            grown = True
            while grown:
                grown = False
                for name, entries in assignments.items():
                    if name not in names and any(self.reaches_out(f, a[3], a[4], names) for a in entries):
                        names.add(name)
                        grown = True
            self.rootings[f.path, place, go_key(given)] = names
        return self.rootings[f.path, place, go_key(given)]

    def inside(self, g: GoFile, place: int, given, depth: int, label: str) -> list:
        """The paths the function at `place` of g builds (built) and those of each call in its body
        that this reading follows (calls), what each returns and what it builds, its parameters
        standing for `given`, as (a path it can be, whether it goes on, its source: `label`'s and
        the text of the function it was read from)."""
        if (g.path, place, go_key(given)) not in self.inner:
            self.inner[g.path, place, go_key(given)] = []  # a function that calls itself builds nothing more
            start, end = g.functions[place][2]
            found = {}
            if depth <= GO_PATH_DEPTH:
                for text, more, span in self.built(g, start, end, given, depth):
                    found.setdefault((text, more), f"{label}'s {g.text(*span)}")
                for call, package, h, at, function, values in self.calls(g, start, end, given, depth):
                    source = f"{label}'s {g.text(call.start(), g.pairs[call.start(2)] + 1)}"
                    for text, more in package.returns(function, depth + 1, values):
                        found.setdefault((text, more), source)
                    for text, more, inner in package.inside(h, at, values, depth + 1, call.group(1)):
                        found.setdefault((text, more), f"{label}'s {inner}")
            self.inner[g.path, place, go_key(given)] = [(text, more, source) for (text, more), source in found.items()]
        return self.inner[g.path, place, go_key(given)]

    def called(self, f: GoFile) -> list:
        """The paths f reads through the calls it makes that this reading follows (calls), as (a
        path it can be, whether it goes on, the source text, the span of the call): what each
        function returns, and what it builds (inside), its parameters standing for the call's
        arguments."""
        found = []
        for call, package, g, place, function, given in self.calls(f, 0, len(f.masked), None, 0):
            span = (call.start(), f.pairs[call.start(2)] + 1)
            found += [(text, more, f.text(*span), span) for text, more in package.returns(function, 1, given)]
            found += [(text, more, source, span)
                      for text, more, source in package.inside(g, place, given, 1, call.group(1))]
        return found

    def helper_roots(self) -> dict:
        """{each function of the package that reaches a `..`: the directories its body builds a path
        in with a value this reading cannot name, each with its source}, for the functions that
        build one."""
        if self.helpers is None:
            self.helpers = {}
            for name in sorted(self.up_names):
                located = self.function(name)
                if located:
                    g, place = located
                    roots = [(go_resolved(g.here, text), f"{name}'s {g.text(*span)}")
                             for text, more, span in self.built(g, *g.functions[place][2]) if more]
                    if roots:
                        self.helpers[name] = roots
        return self.helpers

    def reads(self, path: str) -> list:
        """The paths a Go file of the package reads, as (the repository-relative path, the source
        text it was read from): each path it builds (built), each path it reads through a function
        it calls with its arguments (called), and each string of the file that reads as a path
        below a directory (GO_RELATIVE, no `.` or `..` among its elements) under each directory
        outside its own that it, or a function it calls, builds a path in with a value this reading
        cannot name - a name from a list, a parameter -, the string being the value the source
        names, where the path names a file or a directory of the repository, or is a glob. A string
        of the path the directory comes from is part of that path, not one built under it. Under
        the package's module's directory or one around it, one name alone names a tree as often as
        a file the test reads (`envoy` under packages/), so there a string of two elements or more
        counts. A file that reaches no `..` reads none."""
        if path not in self.up:
            return []
        f = self.file(path)
        own = [(text, more, f.text(*span), span) for text, more, span in self.built(f)] + self.called(f)
        found = [(go_resolved(f.here, text), source) for text, _, source, _ in own]
        roots: dict = {}
        for text, more, source, span in own:
            if more:
                roots.setdefault(go_resolved(f.here, text), (source, span))
        for name, held in self.helper_roots().items():
            if self.function(name)[0] is not f and re.search(rf"(?<![\w.]){name}[ \t]*\(", f.masked):
                for root, source in held:
                    roots.setdefault(root, (source, (0, 0)))
        names = [(offset, value) for offset, value in f.strings if GO_RELATIVE.fullmatch(value)
                 and not {".", ".."} & set(value.split("/")) and not f.compared(offset, value)]
        for root, (source, (start, end)) in roots.items():
            if under(root, f.here) or root == ".." or root.startswith("../"):
                continue
            around = under(self.module, root)
            for offset, value in names:
                if start <= offset < end or (around and "/" not in value.strip("/")):
                    continue
                read = os.path.normpath(os.path.join(root, value))
                if read in self.present or any(c in read for c in "*?["):
                    found.append((read, f'"{value}" under {source}'))
        return found


# The go_test_reads parse of the Go test files is pure Python and takes no go command and no
# filter, only the files and their text. The generation starts it (start_parse) before any
# go-command thread runs, and it begins at once, on the files it can know before the table loads,
# so it runs beside the table's load and the go commands rather than after them; main() hands it
# the files the read check scans once the table has loaded, the read check joins it
# (go_test_reads) where it needs the reads, and the fast path, which leaves the check to the
# ci-filters job, drains or ends it. It runs in a process forked from a thread-free parent
# (BackgroundParse), which builds the GoRepository and reads the directories one per task across a
# pool of parse_jobs() workers it forks, itself thread-free, or, with CI_FILTERS_JOBS=1 or one
# directory, one after another; the order they finish in is no part of the answer, which the read
# check reads by path. The go.mod the parse opens are opened in that process, not the parent, so
# the parent's inputs (engine_inputs) are the same whether the generation uses the parse or not;
# the parse records them and the read check adds them to the parent's list only where it uses the
# reads (BackgroundParse.result).
_PARSE_REPOSITORY = None  # the repository the forked workers read, set before they fork
_PARSE_SCANNED: set | None = None  # the files the forked workers return the reads of, set before they fork


def go_dir_reads(repository, directory: str, scanned: set) -> dict:
    """{each Go file of `scanned` in `directory` under a package clause: the paths it reads
    (GoPackage.reads)}, read with the other Go files of the directory under the same clause, test
    files or not. The directory holds no read, and this returns nothing, where none of its Go files
    holds what a path out of it is built from (GO_UP) or calls a function a package of the
    repository roots."""
    module = module_of(directory, repository.roots)
    if module is None:
        return {}
    packages = defaultdict(dict)
    for path in repository.by_directory[directory]:
        text = repository.text(path)
        clause = GO_PACKAGE.search(text) if text is not None else None
        if clause:
            packages[clause.group(1)][path] = text
    if not any(go_holds_up(text) or repository.reaches(path) for texts in packages.values()
               for path, text in texts.items()):
        return {}
    found = {}
    for texts in packages.values():
        package = GoPackage(texts, module, directory, repository)
        for path in texts:
            if path in scanned:
                found[path] = package.reads(path)
    return found


def _parse_directory(directory: str) -> dict:
    """go_dir_reads in a forked worker, over the repository and files the fork gave it."""
    return go_dir_reads(_PARSE_REPOSITORY, directory, _PARSE_SCANNED)


def parse_directories(files: list, scanned: set) -> list:
    """The directories of the scanned Go files, in the order they first appear, one task of the
    parse each."""
    return list(dict.fromkeys(os.path.dirname(path) for path in files if path in scanned))


def build_repository(files: list) -> GoRepository:
    """The GoRepository of the files, built in whatever process runs the parse, which reads every
    go.mod; the workers it forks inherit it and read none."""
    present = set(files)  # the files and the directories of the repository
    for path in files:
        directory = os.path.dirname(path)
        while directory and directory not in present:
            present.add(directory)
            directory = os.path.dirname(directory)
    return GoRepository(files, present)


def parse_jobs() -> int:
    """How many workers the Go test parse forks: CI_FILTERS_JOBS, as go_jobs() reads it, or one
    fewer than the machine's processors, at least one, so a core is left to the go commands. The go
    commands' own two thread pools keep go_jobs() threads each, which this does not touch: on a
    4-core runner each go pool holds 4 threads and the parse forks 3 workers."""
    override = os.environ.get("CI_FILTERS_JOBS")
    return int(override) if override else max(1, (os.cpu_count() or 1) - 1)


def _parse_reads(files: list, scanned: set) -> dict:
    """The reads of the scanned Go files, built in this process: the GoRepository, then the
    directories read one per task across a pool of parse_jobs() workers that share the repository
    through the fork, or, with CI_FILTERS_JOBS=1 or one directory, one after another here."""
    global _PARSE_REPOSITORY, _PARSE_SCANNED
    repository = build_repository(files)
    directories = parse_directories(files, scanned)
    workers = min(parse_jobs(), len(directories))
    if workers <= 1:
        found = {}
        for directory in directories:
            found.update(go_dir_reads(repository, directory, scanned))
        return found
    _PARSE_REPOSITORY, _PARSE_SCANNED = repository, scanned
    try:
        with multiprocessing.get_context("fork").Pool(processes=workers) as pool:
            parts = pool.map(_parse_directory, directories, chunksize=1)
    finally:
        _PARSE_REPOSITORY = _PARSE_SCANNED = None
    found = {}
    for part in parts:
        found.update(part)
    return found


def scanned_go_files(data, files: list) -> set:
    """The Go files the read check parses: every _test.go, and every Go file that holds a //ci:
    line (one the table read into a directive)."""
    directive = {d.path for d in getattr(data, "DIRECTIVES", ())}
    return {path for path in files if path.endswith(".go")
            and (path.endswith("_test.go") or path in directive)}


def go_test_reads(files: list, scanned: set) -> dict:
    """{each Go file of `scanned` in a Go module: the paths it reads (GoPackage.reads)}, each read
    with the other Go files of its directory under the same package clause, test files or not,
    whose consts, vars and functions it may build a path from, and the packages of the repository
    they import (GoRepository). A directory none of whose Go files holds what a path out of it is
    built from (GO_UP), or calls a function a package of the repository roots, holds no read. Where
    the generation started the parse (start_parse), this joins it and takes its reads, adding the
    go.mod it opened to this run's inputs; otherwise it runs the parse in this process."""
    if _PARSE is not None:
        return _PARSE.result()
    return _parse_reads(files, scanned)


class ParseError(Exception):
    """The background Go test parse did not finish or raised in its process; the message names the
    worker, so the step fails by name rather than hanging for it."""


# The bound on the background parse: it takes a few seconds, so a worker still unfinished after
# this is one that never ends, and the read check fails the step naming it rather than waiting on.
PARSE_TIMEOUT = 300


def scanned_before_table(files: list) -> set:
    """The Go files scanned_go_files names, found without the table: every _test.go, and every
    other Go file that holds a //ci: line, read as load_directives reads one (ci_filter_sources'
    directive_files and DIRECTIVE), so the files the table's Directives are of whenever the table
    loads. The background parse begins on these before the table has loaded."""
    from ci_filter_sources import DIRECTIVE, directive_files
    others = [path for path in files if path.endswith(".go") and not path.endswith("_test.go")]
    held = {path for path, text in directive_files(others) if any(map(DIRECTIVE.match, text.split("\n")))}
    return {path for path in files if path.endswith("_test.go")} | held


def parse_digest(files: list, scanned) -> str:
    """The files and the scanned ones the parse is asked about, as one short text: main() hands the
    parse this in place of the lists, which a pipe takes at once while the parse runs and does not
    read it, where the lists would fill the pipe and hold main() until the parse read them."""
    digest = hashlib.sha256()
    for part in (files, sorted(scanned)):
        digest.update("\0".join(part).encode("utf-8", "surrogateescape") + b"\1")
    return digest.hexdigest()


class BackgroundParse:
    """The Go test parse, run in a process the generation forks before any go-command thread
    starts (start_parse), so its own pool forks a thread-free parent. It begins at once, beside the
    table's load and the go commands, on the files it can know before the table loads
    (repo_files and scanned_before_table), at nice 10 (background_priority) as the go commands
    begun beside the load are, so the load, one interpreter thread, keeps its processor. main()
    hands it the digest of the files the read check scans once the table has loaded (submit): the
    answer it began is kept when they are the files it began on, and otherwise it asks for them and
    parses again, so the reads are always those of the files the read check scans. The read check
    joins it (result) where it uses the reads, the fast path decided at the end drains it (drain),
    and one decided before the walk ends it (stop_parse). The parse records the files it opens and
    hands them back, and result adds them to this run's inputs (OPENED), so the go.mod only the
    parse reads land in the inputs exactly where the generation uses the parse."""

    def __init__(self) -> None:
        ctx = multiprocessing.get_context("fork")
        # A pipe, not a queue: no background feeder thread and no semaphore, so the fork stays
        # thread-free and interpreter exit leaves no resource for its tracker to warn about.
        self._parent, self._child = ctx.Pipe()
        # Not a daemon: a daemonic process may fork no pool of its own. stop_parse ends it on every
        # way out, so none is left for interpreter exit to join.
        self._process = ctx.Process(target=self._worker, args=(self._child, self._parent),
                                    name="ci-filters-parse", daemon=False)
        self._process.start()
        # The parse leads a process group of its own, which its pool's workers join, so ending the
        # group ends them too (_end): a pool worker the parse leaves behind would hold this run's
        # output open. Both sides set it, so it holds whichever runs first.
        try:
            os.setpgid(self._process.pid, self._process.pid)
        except OSError:
            pass
        self._child.close()  # the parent writes and reads its own end only
        self._done = False
        self._reads: dict = {}
        self._submitted_at = None
        self._asked = None

    @staticmethod
    def _worker(conn, parent_end) -> None:
        # The parent's end, which the fork copied: closed here, so a parent that ends without
        # submitting leaves this end at its end of file, and the parse exits instead of waiting.
        parent_end.close()
        try:
            os.setpgid(0, 0)
        except OSError:
            pass
        background_priority()
        opened: list = []
        sys.addaudithook(lambda event, args: opened.append(args[0])
                         if event == "open" and isinstance(args[0], str) else None)
        began = time.monotonic()
        files = repo_files()
        scanned = scanned_before_table(files)
        answer, ended = BackgroundParse._answer(files, scanned), time.monotonic()
        try:
            if conn.recv() != parse_digest(files, scanned):
                conn.send(("again",))
                files, scanned = conn.recv()
                answer, ended = BackgroundParse._answer(files, set(scanned)), time.monotonic()
        except EOFError:  # the generation ended without asking for the reads
            return
        conn.send((*answer, opened, began, ended))
        conn.close()

    @staticmethod
    def _answer(files: list, scanned: set) -> tuple:
        try:
            return ("reads", _parse_reads(files, scanned))
        except BaseException as exc:  # reported to the parent, which fails the step by name
            return ("error", f"{type(exc).__name__}: {exc}")

    def submit(self, files: list, scanned: set) -> None:
        """Hand the parse the digest of the files the read check scans (parse_digest); main() calls
        it once the table has loaded. The lists themselves cross only where the parse began on
        other files and asks for them, which _collect answers."""
        self._submitted_at = time.monotonic()
        self._asked = (list(files), list(scanned))
        self._parent.send(parse_digest(files, scanned))

    def _end(self) -> None:
        """End the parse and the pool it forked, its process group (__init__)."""
        try:
            os.killpg(self._process.pid, signal.SIGTERM)
        except OSError:
            self._process.terminate()

    def _receive(self):
        if not self._parent.poll(PARSE_TIMEOUT):
            self._end()
            raise ParseError(f"the Go test parse worker (pid {self._process.pid}) did not "
                             f"finish within {PARSE_TIMEOUT} s and was ended")
        return self._parent.recv()

    def _collect(self, take_opens: bool) -> dict:
        if not self._done:
            wait_start = time.monotonic()
            message = self._receive()
            if message == ("again",):
                self._parent.send(self._asked)
                message = self._receive()
            self._done = True
            if message[0] == "error":
                self._reap()
                raise ParseError(f"the Go test parse failed in its worker: {message[1]}")
            self._reads, opened, began, ended = message[1:]
            if take_opens:
                OPENED.extend(opened)
            self._reap()
            if self._submitted_at is not None:
                end = time.monotonic()
                # The parse's own window, from its process's start to its answer, which can come
                # well before the read check joins it.
                record_phase("the Go test parse", began, ended)
                record_phase("the wait for the Go test parse", wait_start, end)
        return self._reads

    def result(self) -> dict:
        """Join the parse and take its reads, adding the files it opened to this run's inputs; the
        read check calls it where the generation uses the parse (the slow path, and the check
        mode)."""
        return self._collect(take_opens=True)

    def drain(self) -> None:
        """Read the parse's result and discard it, so its pool ends and nothing is left for
        interpreter exit; the fast path calls it, where the generation leaves the check to the
        ci-filters job and adds none of the parse's opens to its inputs."""
        self._collect(take_opens=False)

    def _reap(self) -> None:
        self._process.join(PARSE_TIMEOUT)
        if self._process.is_alive():
            self._end()
            self._process.join(PARSE_TIMEOUT)

    def close(self) -> None:
        """End the parse on every way out (stop_parse): a run that never joined it (a fault before
        the read check, or a fast path decided before the walk) ends its process and its pool here,
        so no pool is left for interpreter exit."""
        if self._process is None:
            return
        if not self._done:
            self._end()
        self._reap()
        self._parent.close()
        self._process = None


# The background parse of the generation, armed by start_parse before any go-command thread runs;
# None where nothing armed it, so go_test_reads runs the parse in this process instead.
_PARSE: "BackgroundParse | None" = None


def start_parse() -> None:
    """Arm the background Go test parse: check-ci-filters.sh calls it after this module's import
    and before the go-command threads start (ci_ts_listing.start, start_early), in every mode, so
    the parse's process forks from a thread-free parent and begins at once, beside the table's load
    and the go commands. main() hands it the files once the table has loaded; the read check joins
    it, or the fast path drains or ends it. stop_parse ends it on every way out. A generation whose
    change creates no file arms none: it leaves the read check to the ci-filters job before the
    walk (generate_early_fast_path) and never uses the parse."""
    global _PARSE
    if _PARSE is None and not (os.environ.get("CI_FILTERS_MODE", "check") == "generate"
                               and generate_created_files() == []):
        _PARSE = BackgroundParse()


def stop_parse() -> None:
    """End the background parse the way stop_early ends the go pool: on every way out after
    start_parse, so a run that ended before the read check joined the parse leaves no pool for
    interpreter exit."""
    if _PARSE is not None:
        _PARSE.close()


def go_module_roots(files: list) -> list:
    """The directory of every go.mod of the repository, the deepest first and a go.mod at the root
    last, so a nested module (packages/envoy/infra) is found before the one around it."""
    return sorted({os.path.dirname(f) or "." for f in files if os.path.basename(f) == "go.mod"},
                  key=lambda d: (-(d.count("/") + (d != ".")), d))


def under(path: str, directory: str) -> bool:
    return directory == "." or path == directory or path.startswith(directory + "/")


def module_of(path: str, roots: list):
    """The Go module a path is in: the first of go_module_roots' roots it is under, which is the
    deepest, or None."""
    return next((root for root in roots if under(path, root)), None)


def directive_covers(d, path: str, expander: Expander) -> bool:
    """Whether one //ci: line of a file declares a read of `path`, a file or a directory: a reads
    or reads-set line whose files include it or one under it, or a builds line whose go build
    runs in it, builds a package at or above it, or builds a package under it (a directory the
    source finishes with the name of the command it builds)."""
    for entry in d.entries:
        if isinstance(entry, Run):
            for package in entry.pkgs:
                built = os.path.normpath(os.path.join(entry.workdir, package.removesuffix("/...")))
                if under(path, built) or under(built, path) or path == entry.workdir:
                    return True
        else:
            declared = read_files(entry, expander)
            if any(c in path for c in "*?["):
                if declared & set(expander.expand(path)):
                    return True
            elif any(under(f, path) for f in declared):
                return True
    return False


def directive_leaves_out(d, path: str, expander: Expander) -> bool:
    """Whether a //ci:reads line of a file says the test does not read `path`, a file or a
    directory: whether the files it names are all among those one `!` glob of the line leaves out
    of its glob, as `//ci:reads ** !docs/plans/**` says of docs/plans."""
    named = set(expander.expand(path if path in expander.known or any(c in path for c in "*?[") else f"{path}/**"))
    return bool(named) and any(isinstance(entry, Read) and any(named <= set(expander.expand(glob)) for glob in entry.but)
                               for entry in d.entries)


def check_declared_reads(data, session: Session, expander: Expander, files: list, unreduced: dict,
                         problems: list[Annotation]) -> None:
    """Rule 29: a test that reads a file outside its package names it in a //ci: line of its own
    file, when go list sees no such read, since the filters are computed from those lines: a line
    taken out leaves the read in no filter, and a change to that file then starts no job that runs
    the test (packages/daemon/internal/prompts/roles_test.go's three lines are the case this rule
    was written for, and packages/envoy/internal/dispatch/api/delivery_test.go's read of the
    delivery package's testdata the case of a read inside the test's module). It reads each Go test
    file, and each Go file that holds a //ci: line, for the paths go_test_reads finds in its source
    with the other Go files of its package - a filepath.Join, a path.Join, a `+` of a path and a
    `/...` string and a `"../..."` string, through the names, the functions of its package, the
    path functions, runtime.Caller(0) and the climbs GoPackage.evaluate follows, what a function of
    its package or of another package of the repository builds for the arguments the test passes
    it (GoPackage.called), and the strings of the file under a directory it builds a path in with a
    value the source does not name (GoPackage.reads) - and keeps those that name a file or a
    directory of the repository (a path the test makes up names none). A path a `!` glob of one of
    the file's //ci:reads lines leaves out is one that line says the test does not read
    (directive_leaves_out). A path is in the deepest module whose directory holds it, so a read
    into a module nested in the file's (packages/envoy/infra in packages/envoy) is outside the
    file's module. Outside the file's module, the module's own root and a directory around it are
    passed over (a path the source finishes with a value it computes cannot be named from the
    source), and a path none of the file's //ci: lines covers fails. Inside it, a path in the
    file's own package directory, that directory and one around it are passed over, and so is one
    every gate whose test runs compile the file holds through go list alone (reads_inside_module):
    only one that some such gate's go commands do not reach, and none of the file's //ci: lines
    covers, fails. Each names the file, the path and the source text it came from."""
    roots = go_module_roots(files)
    known = expander.known
    lines = defaultdict(list)
    for d in getattr(data, "DIRECTIVES", ()):
        lines[d.path].append(d)
    inside: dict = {}  # a file -> its reads inside its module and outside its package no line of it names
    scanned = scanned_go_files(data, files)
    try:
        reads = go_test_reads(files, scanned)
    except ParseError as exc:
        problems.append(error(None, str(exc)))
        return
    for path in files:
        module = module_of(path, roots) if path in reads else None
        if module is None:
            continue
        here, seen = os.path.dirname(path), set()
        for read, source in reads[path]:
            if read in seen or read.startswith(".."):
                continue
            own = module_of(read, roots) == module
            if (under(read, here) or under(here, read)) if own else under(module, read):
                continue
            seen.add(read)
            if not (read in known or expander.expand(f"{read}/**") or
                    (any(c in read for c in "*?[") and expander.expand(read))):
                continue  # a path the test makes up (an escape it refuses, a fixture it writes)
            if any(directive_covers(d, read, expander) or directive_leaves_out(d, read, expander) for d in lines[path]):
                continue
            if own:
                inside.setdefault(path, []).append((read, source))
                continue
            problems.append(error(path, f"{path} reads {read} through {source}, outside its module {module}, and no "
                                        f"//ci:reads, //ci:reads-set or //ci:builds line of the file names it, so a "
                                        f"change to it starts no job that runs this test; add `//ci:reads "
                                        f"{suggested_read(read, known)} <the test that reads it>` to the file's //ci: "
                                        f"block"))
    for (path, read, source), wheres in reads_inside_module(data, session, expander, files, unreduced, inside):
        problems.append(error(path, f"{path} reads {read} through {source}, outside its package "
                                    f"{os.path.dirname(path)}, which no package that "
                                    f"{' or '.join(f'job {w}' for w in wheres)} builds holds, and no //ci:reads, "
                                    f"//ci:reads-set or //ci:builds line of the file names it, so a change to it "
                                    f"does not start the job that runs this test; add `//ci:reads "
                                    f"{suggested_read(read, known)} <the test that reads it>` to the file's //ci: "
                                    f"block"))


def suggested_read(read: str, known: set) -> str:
    """The glob a //ci:reads line that declares `read` names: the path of a file or a glob as it
    is, and a directory's whole tree."""
    return read if read in known or any(c in read for c in "*?[") else f"{read}/**"


def reads_inside_module(data, session: Session, expander: Expander, files: list, unreduced: dict,
                        inside: dict) -> list:
    """Rule 29's reads inside a test's module, ((the file, the path, the source text), the gates
    that miss it), in the order of `files` and of the reads: a read some gate misses, of the gates
    whose test runs compile the file. A test run compiles a file its listing names as a test file
    of a package it tests, or as a source of a package of its closure, which are the files whose
    //ci: lines closure applies. A gate holds a read when it reads every file of held_files(read)
    through go list alone: closure without the RULES of any file, so the package directories of
    each `go list -deps`, the files they embed and the testdata of each package a test run tests,
    with, for each go command of the gate that this check does not reduce, every Go file and every
    file under a Go module's directory less the modules that command leaves out (modules_left_out),
    as gate_read_sets counts it. A line of another test's file is no answer for this one: taking it
    out would leave this read in no filter. Only a gate that compiles such a file walks its closure
    again, taking unskipped runs first and walking runs that listing_skipped skipped only if an
    asked read is not yet covered, so its answer holds only to what go list yields and never to
    declared reads; the problems that walk raises were reported when gate_read_sets walked it first."""
    if not inside:
        return []
    needed = {(path, read, source): held_files(read, expander)
              for path in files for read, source in inside.get(path, ())}
    missed: dict = {key: [] for key in needed}
    walked: dict = {}  # a Run -> the files its closure reads through go list alone
    fallback: dict = {}  # the modules left out -> what a command that leaves them out counts as reading
    own_modules = own_workspace_modules(files)
    before = len(session.problems)
    for g in data.GATES:
        compiled = set()
        for r in gate_runs(g):
            if r.mode != "test":
                continue
            for pkg in session.listing(r):
                d = rel(pkg["Dir"]) if pkg.get("Dir") and not pkg.get("Standard") else None
                if d is not None and not pkg.get("ForTest"):
                    compiled.update(f"{d}/{name}" for name in (pkg.get("GoFiles") or []) + (pkg.get("CgoFiles") or []))
            for pkg in session.named(r):
                d = rel(pkg["Dir"]) if pkg.get("Dir") else None
                if d is not None:
                    compiled.update(f"{d}/{name}" for name in (pkg.get("TestGoFiles") or []) + (pkg.get("XTestGoFiles") or []))
        asked = [key for key in needed if key[0] in compiled]
        if not asked:
            continue
        held = set()
        skipped_runs = []
        for r in gate_runs(g):
            if listing_skipped(g, r, expander):
                skipped_runs.append(r)
                continue
            if r not in walked:
                walked[r] = set().union(*(read_files(read, expander) for read in closure(session, {}, r, set())))
            held |= walked[r]
        for r, command, _, moves in unreduced.get(g.filter, []):
            left_out = modules_left_out(files, own_modules, r.workdir, f"{command}\n{moves}")
            if left_out not in fallback:
                fallback[left_out] = set(module_trees_and_go_files(files, left_out))
            held |= fallback[left_out]
        if skipped_runs and any(not needed[key] <= held for key in asked):
            for r in skipped_runs:
                if r not in walked:
                    walked[r] = set().union(*(read_files(read, expander) for read in closure(session, {}, r, set())))
                held |= walked[r]
        for key in asked:
            if not needed[key] <= held:
                missed[key].append(g.job + (f' step "{g.step}"' if g.step else ""))
    del session.problems[before:]
    return [(key, list(dict.fromkeys(wheres))) for key, wheres in missed.items() if wheres]


def held_files(read: str, expander: Expander) -> set:
    """The files a gate's go commands must read for rule 29 to count a read inside a test's module
    as one go list sees: the file a path names; the files a glob matches, its Go test files aside;
    and the files directly in a directory, its Go test files aside, which are what go list reads
    of the directory of a package a gate builds. Only where that leaves none - a glob of Go test
    files alone, a directory holding nothing but directories - is it every file the path names."""
    if read in expander.known:
        return {read}
    glob = any(c in read for c in "*?[")
    named = expander.expand(read if glob else f"{read}/**")
    sources = {f for f in named if not f.endswith(TEST_SUFFIX) and (glob or os.path.dirname(f) == read)}
    return sources or set(named)


def tag_step_files(entry, gate_files: dict, selection: Selection) -> tuple:
    """What the tag step of a TAG_RUNS entry reads, which rule 15 holds the filter of the job that
    runs the package's untagged tests to, as (the files, sorted; how the report counts them; how a
    refusal names them). A change that starts the tagged run and that the tag step reads must
    start the untagged one with it: the tag's own test files, the package's untagged ones the
    tagged build compiles too, and what the tag step's gate declares besides - the
    go-tagged-tests.sh a soak takes its -run from, and the gate's own workflow files. They are
    the read set the generation computes for the gates on the entry's filter (gate_files); the
    entry names that filter as the tag step's gate. Only a tag step's filter this check computes
    no read set for (an EXCLUDED one) is stood for by what it selects, since that is all the
    check knows of what its step reads."""
    if entry.filter in gate_files:
        files = gate_files[entry.filter]
        whose = " and ".join(files.wheres)
        return (sorted(files.reads), f"read by {whose} (filter {entry.filter})",
                f"{whose} {'read' if len(files.wheres) > 1 else 'reads'}")
    return (selection.of(entry.filter), f"selected by filter {entry.filter}", f"filter {entry.filter} matches")


def tag_held_files(data, gate_files: dict, selection: Selection, listed: dict) -> dict:
    """Per filter, the files rule 15 holds it to: every file a TAG_RUNS step reads
    (tag_step_files) and every file of its filter's listed block, held on the filter of the job
    that runs that package's untagged tests, so a change that starts the tagged run starts the
    untagged one with it. The generation puts them in that filter as it puts its own job's reads
    (compute_filters): listener-server-change's soak reads cmd/listener's tagged test and
    .github/scripts/go-tagged-tests.sh, which envoy-go-race does not, and envoy-go-race's filter
    selects them. An entry pairing a filter with itself adds nothing here, since what its tag step
    reads is already what that filter's gate reads, and its listed block is its own."""
    held: dict = defaultdict(set)
    for entry in data.TAG_RUNS:
        if entry.untagged_filter in gate_files and (entry.filter in gate_files or entry.filter in data.EXCLUDED):
            held[entry.untagged_filter].update(tag_step_files(entry, gate_files, selection)[0])
            held[entry.untagged_filter].update(listed.get(entry.filter, ()))
    return held


@dataclass
class GateFiles:
    """Per filter, the union of the files the gates on it read, the globs those gates declare
    that its filter carries as written (verbatim_globs), and how the check names each gate."""

    reads: set = field(default_factory=set)
    globs: set = field(default_factory=set)
    wheres: list = field(default_factory=list)


def verbatim_globs(g: Gate, own_modules=()) -> set:
    """The globs a gate declares that its filter carries as written, beside the files they match
    now: each wildcard read the gate itself declares whose `but` leaves out Go test files, a module
    with a workspace of its own (`<module>/**`, one of own_modules), or both. Such a glob also
    selects a file a change deletes or adds under it, which the files of the tree the changes job
    computes on cannot name; the Go test files it matches that the job does not compile are kept
    out by the filter's computed `!` patterns, as `but` says, and so is each file of such a module
    it matches that no read of the filter names, by a `!` pattern of that file's path
    (compute_filters)."""
    allowed = {f"**/*{TEST_SUFFIX}"} | {f"{m}/**" for m in own_modules}
    return {r.glob for r in g.reads
            if any(c in r.glob for c in "*?[") and set(r.but) <= allowed}


# ---------------------------------------- the filters, computed from what each job reads
SCRIPT = ".github/scripts/check-ci-filters.sh"
WRITE = f"{SCRIPT} write"
GENERATE = f"{SCRIPT} generate"
# Every file Python opened in this run, which check-ci-filters.sh's audit hook records.
OPENED: list = []


def engine_inputs() -> list:
    """The files of the repository the filters are computed with rather than from: the two scripts
    that run the computation and every file this run's Python opened, the engine's own modules
    among them, but the Go files (whose //ci: lines and imports a filter of the jobs that compile
    them selects) and the files of .github/ci-gates (each selected by the filter it declares).
    Opens made solely by listing_skipped to read go.work and go.mod (SKIP_OPENED) are excluded:
    skipping a listing whose superset is already declared moves no filter.
    A change to one of these can change what many filters select without any of them selecting
    it, which the changes job holds against the filters of the base tree (ci-filters-generate.sh)."""
    found = {SCRIPT, GENERATE_SCRIPT}
    skip_counts = Counter(SKIP_OPENED)
    for opened in OPENED:
        if skip_counts.get(opened):
            skip_counts[opened] -= 1
            continue
        path = rel(opened)
        if path and not path.endswith(".go") and not path.startswith(".github/ci-gates/") \
                and (REPO / path).is_file():
            found.add(path)
    # What the compiler (ci_ts_listing.COMPILER) and bun resolved the listed blocks with: the
    # tsconfig chains, the package.json files, the lockfile (ci_ts_listing.RESOLVED), which no
    # Python open sees.
    listing = sys.modules.get("ci_ts_listing")
    if listing is not None:
        found |= set(listing.RESOLVED)
    return sorted(found)


@dataclass(frozen=True)
class Marks:
    """One kind of block a generated filter holds: its first and last line's prefixes and the
    command that writes it, which a refusal names."""

    begin: str
    end: str
    write: str


# The block of a filter that holds one pattern per file of a tree that the tsc programs paired
# with some filters compile or the bundles paired with them load (.github/scripts/ci_ts_programs.py,
# LISTED), listed with Bun (ci_ts_listing.py) when the changes job computes its filters. Its two
# lines mark it so .github/scripts/check-ts-filters.sh, which holds every filter to its programs,
# can tell those patterns from the rest of the filter: a pattern outside the block that matches a
# file of the tree defeats the narrowing the block is for.
TS_LISTED = Marks("# BEGIN listed", "# END listed", GENERATE)
KINDS = (TS_LISTED,)


def selected(patterns: list, expander: Expander) -> set:
    """The files a `some-with-excludes` filter selects: a pattern without `!` matches it and no
    `!` pattern does. Expanded through the Expander, whose answers every other rule here shares,
    rather than a covers() call per file of the repository per filter."""
    yes, no = set(), set()
    for pattern in patterns:
        (no if pattern.startswith("!") else yes).update(expander.expand(pattern.removeprefix("!")))
    return yes - no


def negation_patterns(excluded: set, read: set, tests: list) -> list:
    """The `!` patterns that keep a filter off every file of `excluded` while excluding none of
    `read`, in the two forms a reader can check by eye: `!<dir>/**/*_test.go`, where no file
    `read` is anywhere under <dir>, and `!<path>`, where one is. The choice is the fewest of
    those two forms the sets allow, and the same text on every run over one tree: the walk takes
    the highest directory whose whole tree may go, names one by one the excluded files of a
    directory that holds a read file too, and reads directories and files in sorted order.

    `excluded` is the Go test files the filter's other patterns select and the gates on it do not
    read: a file the filter does not select needs no pattern to keep it unselected. A tree pattern
    excludes the files under it that are in neither set too, which is why a directory may take
    one only when nothing `read` is under it."""
    if not excluded:
        return []
    kids: dict = defaultdict(set)  # directory -> the directories directly under it
    here: dict = defaultdict(list)  # directory -> the test files directly in it
    read_dirs, excluded_dirs = set(), set()  # the directories holding one, at any depth
    for path in tests:
        node = os.path.dirname(path)
        here[node].append(path)
        marks = [s for s, members in ((read_dirs, read), (excluded_dirs, excluded)) if path in members]
        while True:
            for mark in marks:
                mark.add(node)
            if not node:
                break
            parent = os.path.dirname(node)
            kids[parent].add(node)
            node = parent
    out: list = []

    def emit(node: str) -> None:
        if node not in excluded_dirs:
            return
        if node not in read_dirs:
            out.append(f"!{node}/**/*{TEST_SUFFIX}" if node else f"!**/*{TEST_SUFFIX}")
            return
        out.extend(f"!{path}" for path in sorted(here[node]) if path in excluded)
        for kid in sorted(kids[node]):
            emit(kid)

    emit("")
    return out


# The characters a picomatch glob reads as more than themselves, which a path the generation
# writes as itself may not hold: dorny/paths-filter would read such a pattern as a wider one.
GLOB_SPECIAL = re.compile(r"[*?\[\]{}()!'\\\x00-\x1f]|^\s|\s$")


class Tree:
    """The repository's files by directory, built once and read by every filter's compression."""

    def __init__(self, files: list):
        self.direct: dict = defaultdict(list)  # directory -> its files
        self.kids: dict = defaultdict(set)  # directory -> the directories directly under it
        for f in files:
            node = os.path.dirname(f)
            self.direct[node].append(f)
            while node:
                parent = os.path.dirname(node)
                if node in self.kids[parent]:
                    break
                self.kids[parent].add(node)
                node = parent


def compressed(read: set, tree: Tree) -> list:
    """Patterns that select every file of `read` and, among the repository's files, no other but a
    Go test file, in three forms: `<dir>/**` for a directory whose tree holds a file of `read` and
    every file of it that is not a Go test file is in `read`, `<dir>/*` for such a directory's own
    files, and the path itself otherwise. The directory forms also select a file a change deletes
    there, which a filter must: the change that deletes a source of a package a job compiles
    starts that job. A Go test file the patterns select and `read` lacks is negation_patterns'
    to leave out. Sorted by the walk, a directory's own files before the directories under it,
    so two runs over one tree write one text. A path holding a character a glob reads (GLOB_SPECIAL)
    is a ValueError: no pattern of these forms says it alone."""
    full: dict = {}  # directory -> whether every file of its tree but the Go test files is read
    touched: dict = {}  # directory -> whether its tree holds a file of `read`

    def walk(node: str) -> None:
        own = tree.direct.get(node, [])
        is_full = all(f in read for f in own if not f.endswith(TEST_SUFFIX))
        is_touched = any(f in read for f in own)
        for kid in tree.kids.get(node, ()):
            walk(kid)
            is_full = is_full and full[kid]
            is_touched = is_touched or touched[kid]
        full[node], touched[node] = is_full, is_touched

    walk("")
    out: list = []

    def emit(node: str) -> None:
        if node and full[node]:
            out.append(f"{node}/**")
            return
        own = tree.direct.get(node, [])
        mine = sorted(f for f in own if f in read)
        if mine:
            if node and all(f in read for f in own if not f.endswith(TEST_SUFFIX)):
                out.append(f"{node}/*")
            else:
                out.extend(mine)
        for kid in sorted(tree.kids.get(node, ())):
            if touched[kid]:
                emit(kid)

    emit("")
    for pattern in out:
        if GLOB_SPECIAL.search(pattern.removesuffix("/**").removesuffix("/*")):
            raise ValueError(f"{pattern} holds a character a glob reads as more than itself, so no generated "
                             f"pattern names it alone")
    return out


@dataclass(frozen=True)
class Computed:
    """One generated filter: the patterns of what its jobs read, its listed block, and the `!`
    patterns that keep it off the Go test files the others select and its jobs do not read. An
    EXCLUDED filter's patterns are its file's, as written."""

    positives: tuple = ()
    listed: tuple = ()
    negations: tuple = ()

    @property
    def patterns(self) -> list:
        return [*self.positives, *self.listed, *self.negations]


def gate_read_sets(session: Session, data, files: list, expander: Expander, unreduced: dict) -> tuple:
    """(per filter, the GateFiles of the gates on it; the report lines). A gate reads the
    closure of each go command it runs, the RULES of the files those compile, and its declared
    reads; a vet or build run whose sound file superset is already among the gate's declared reads
    (listing_skipped) is skipped without running go list and reported. A go command this check does
    not reduce counts as reading every Go file of the repository and every file under a Go module's
    directory, but for a module with a workspace of its own that it neither runs in nor names
    (module_trees_and_go_files), which the report names. A gate on a job's own `if:` reads what
    each gate on one of that job's steps reads too: a step runs only in a run its job's filter
    selected, so a change only the step reads must start the job, which is why the test job's
    filter holds every harness its steps test."""
    gate_files: dict = defaultdict(GateFiles)
    own: dict = defaultdict(set)  # id of a gate -> the files it reads
    report = []
    # The go commands the walk below asks, run at once first: each gate's own and each one a
    # //ci:builds line starts, most of them begun already as the table declared their runs
    # (start_early). A command only a listing below reveals runs when the walk asks it.
    runs = [r for g in data.GATES for r in gate_runs(g) if not listing_skipped(g, r, expander)]
    runs += [action for actions in data.RULES.values() for action in actions if isinstance(action, Run)]
    jobs = session.prefetch(runs)
    report.append(f"go commands: {len(session.cache)} answers prefetched for {len(set(runs))} commands, "
                  f"{jobs} at a time")
    fallback: dict = {}  # the modules left out -> what a command that leaves them out counts as reading
    own_modules = own_workspace_modules(files)
    for g in data.GATES:
        found: dict = {}  # (glob, but) -> one Read of it; whys are kept on the Reads themselves
        seen: set = set()
        where = g.job + (f' step "{g.step}"' if g.step else "")
        for r in gate_runs(g):
            if listing_skipped(g, r, expander):
                report.append(f"{where}: skipped go list -deps for {r.why}: every file its listing can yield is "
                              f"among the gate's declared reads")
                continue
            for read in closure(session, data.RULES, r, seen):
                found.setdefault((read.glob, read.but), read)
        for read in g.reads:
            found.setdefault((read.glob, read.but), read)
        reads = set().union(*(read_files(read, expander) for read in found.values()))
        widened = []
        for r, command, why_not, moves in unreduced.get(g.filter, []):
            text = f"{command}\n{moves}"
            left_out = modules_left_out(files, own_modules, r.workdir, text)
            if left_out not in fallback:
                fallback[left_out] = module_trees_and_go_files(files, left_out)
            reads.update(fallback[left_out])
            less = ""
            if left_out:
                kind = "a module with its own go.work" if len(left_out) == 1 else "modules with their own go.work"
                less = f", reading nothing under {' and '.join(sorted(left_out))} ({kind} that the command neither runs in nor names)"
            widened.append(f"{command}, which this check does not reduce ({why_not}){less}")
        own[id(g)] = reads
        gate_files[g.filter].reads.update(reads)
        gate_files[g.filter].globs.update(verbatim_globs(g, own_modules))
        gate_files[g.filter].wheres.append(where)
        note = (f"; every Go file and every file under a Go module's directory, since {'; '.join(widened)}"
                if widened else "")
        report.append(f"{where}: {len(reads)} files (filter {g.filter}){note}")
    jobs = {(g.workflow, g.job): g.filter for g in data.GATES if not g.step}
    for g in data.GATES:
        name = jobs.get((g.workflow, g.job))
        if g.step and name and name != g.filter:
            gate_files[name].reads.update(own[id(g)])
            gate_files[name].globs.update(verbatim_globs(g, own_modules))
    return gate_files, report


def compute_filters(data, gate_files: dict, listed: dict, files: list, expander: Expander,
                    selection: Selection) -> dict:
    """Every filter of the changes job, by name: a gate filter from the files its gates read
    (gate_files), the files rule 15 holds it to (tag_held_files), the PUSH_WORKFLOWS workflow rule
    8 pairs it with (a workflow that does not name itself never runs on a change to itself), and
    its listed block (`listed`); an EXCLUDED filter as its file writes it. `selection` gives the
    files an EXCLUDED filter selects, which a TAG_RUNS entry on one stands for. Each gate filter is
    checked against its own read set before it is returned: what its patterns select among the
    repository's files must be exactly those files, or this raises naming the first difference."""
    tree = Tree(files)
    tests = [f for f in files if f.endswith(TEST_SUFFIX)]
    known = set(files)
    own_modules = own_workspace_modules(files)
    held = tag_held_files(data, gate_files, selection, listed)
    computed = {}
    for name in sorted(gate_files):
        read = (gate_files[name].reads | held.get(name, set())) & known
        if name in data.PUSH_WORKFLOWS and data.PUSH_WORKFLOWS[name] in known:
            read.add(data.PUSH_WORKFLOWS[name])
        block = tuple(sorted(set(listed.get(name, ())) - read))
        # The gates' own globs as written, then the files no such glob selects, compressed.
        globs = sorted(gate_files[name].globs)
        covered = set().union(*(expander.expand(g) for g in globs))
        positives = globs + [p for p in compressed(read, tree) if not set(expander.expand(p)) <= covered]
        picked = selected([*positives, *block], expander)
        read_tests = {f for f in read if f.endswith(TEST_SUFFIX)}
        negations = negation_patterns({f for f in picked if f.endswith(TEST_SUFFIX)} - read_tests, read_tests, tests)
        # A glob as written whose `but` leaves out a module with a workspace of its own selects that
        # module's files too: each one no read names is kept out by its own path (verbatim_globs).
        negations += [f"!{f}" for f in sorted(picked - read - set(block))
                      if not f.endswith(TEST_SUFFIX) and any(f.startswith(m + "/") for m in own_modules)]
        result = Computed(tuple(positives), block, tuple(negations))
        got = selected(result.patterns, expander)
        if got != read | set(block):
            stray = sorted(got - read - set(block))[:3]
            lost = sorted(read | set(block) - got)[:3]
            raise ValueError(f"the generated filter {name} selects {stray or 'nothing more'} beyond what its jobs "
                             f"read and misses {lost or 'nothing'} of it")
        computed[name] = result
    for name, kept in data.EXCLUDED.items():
        computed[name] = Computed(tuple(kept.patterns))
    return computed


def read_patterns(read: set, tree: Tree, expander: Expander, tests: list) -> list:
    """A filter's patterns for exactly the files of `read`, written as compute_filters writes a
    gate filter's: compressed(), then negation_patterns() for the Go test files those select and
    `read` lacks, checked against `read` before it is returned."""
    positives = compressed(read, tree)
    picked = selected(positives, expander)
    read_tests = {f for f in read if f.endswith(TEST_SUFFIX)}
    patterns = positives + negation_patterns({f for f in picked if f.endswith(TEST_SUFFIX)} - read_tests,
                                              read_tests, tests)
    got = selected(patterns, expander)
    if got != read:
        raise ValueError(f"the patterns of a package map's shared read set select {sorted(got - read)[:3] or 'nothing more'} "
                         f"beyond it and miss {sorted(read - got)[:3] or 'nothing'} of it")
    return patterns


def package_attribution(session: Session, data, files: list, expander: Expander, listed: dict) -> dict:
    """Per Go package a test run of a gate tests, what the filter computation attributes to that
    package's tests: the closure() of each such run, read in its two parts. A run's build_reads,
    which every package it names shares - its module files, the directories and embedded files of
    its `go list -deps -test`, what a `<root>/...` pattern of it reads, and the //ci: lines of the
    non-test sources it compiles, as rule 29 counts a run's closure - is written once per
    distinct read set, as read_patterns writes it, under `filters`. A package's tested_reads -
    its test files, their embedded files, its testdata and the //ci:reads, //ci:reads-set and
    //ci:builds lines of its test files, a //ci:builds line's closure with it - is written under
    the package as each Read's glob and its `!` globs, as the line wrote them. It is also held the
    listed block of each filter a gate that tests it is on (`listed`): the files that gate's tsc
    programs and bundles compile and load, which a test of the package that runs bun reads and no
    //ci:reads line declares (`packages/envoy/cmd/dispatch/twobuild_cli_test.go`). A gate's own
    reads (its file of .github/ci-gates) are in neither: a gate file that declares a path does not
    stand in for the test file's own line, and neither does another package's test file. A package
    several runs test (another tag, -race, another job) is attributed what any of them attributes.
    This file's reads-check mode reads the map from the run's ci-filters artifact."""
    before = len(session.problems)
    tree, known = Tree(files), set(files)
    tests = [f for f in files if f.endswith(TEST_SUFFIX)]
    shared: dict = {}  # Run -> the id of its build_reads' filter
    ids: dict = {}  # frozenset of files -> the id of its filter
    filters: dict = {}
    packages: dict = defaultdict(lambda: ({}, {}))  # directory -> (filter ids, own (glob, but) entries)
    for g in data.GATES:
        for r in gate_runs(g):
            if r.mode != "test":
                continue
            if r not in shared:
                read: set = set()
                for each in build_reads(session, data.RULES, r, {r}):
                    read.update(read_files(each, expander))
                key = frozenset(read & known)
                if key not in ids:
                    ids[key] = f"f{len(ids)}"
                    filters[ids[key]] = read_patterns(set(key), tree, expander, tests)
                shared[r] = ids[key]
            for pkg in session.named(r):
                d = rel(pkg["Dir"]) if pkg.get("Dir") else None
                if d is None:
                    continue
                used, own = packages[d]
                used[shared[r]] = True
                for each in tested_reads(session, data.RULES, r, pkg, {r}):
                    own[(each.glob, each.but)] = True
                for pattern in listed.get(g.filter, ()):
                    own[(pattern, ())] = True
    # Every problem a walk here meets, gate_read_sets met first and reported.
    del session.problems[before:]
    return {"filters": filters,
            "packages": {d: {"filters": sorted(used), "own": [[glob, list(but)] for glob, but in sorted(own)]}
                         for d, (used, own) in sorted(packages.items())}}


# ---------------------------------------------------------------- traced reads
# What each Go test binary of a CI job read of the repository, seen by the bpftrace that
# .github/scripts/go-test-trace.sh keys on the binary's own cgroup, and the check that holds each
# such read to package_attribution's map (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary).
# Two modes of this file run them, apart from check-ci-filters.sh's: `reads-parse`, which reads one
# binary's slice of the tracer's event stream and prints the run's record, and `reads-check`, the
# step of .github/actions/go-test-events-upload that reads a job's records.
#
# THE EVENT STREAM. go-test-trace.bt prints one line per event the kernel's hooks see for a
# process of the binary's cgroup, tab-separated, each line a kind letter and its fields.
# go-test-trace.sh hands this reader its binary's slice, the lines of its own cgroup between the
# canary mark and the end mark, with the cgroup field stripped. A read event carries comm, the
# process's program name when it made the read, which names the read whatever order the events of
# different CPUs reached the stream in (a child's read can arrive before its own exec event); comm
# is cut to 15 bytes, so a read whose comm is a prefix of a program a process execed (an X line) is
# named by that full program. The open, stat, truncate and exec hooks bear a struct path, so the
# kernel resolves it and the line holds the absolute path:
#   O <pid> <comm> <w> <path>  an open; w is 1 where its flags write (O_WRONLY, O_RDWR, O_CREAT,
#                        O_TRUNC).
#   S <pid> <comm> <path>  a stat (security_inode_getattr, which every stat flavour reaches).
#   T <pid> <path>       a truncate: a write of the path.
#   X <pid> <path>       an exec: the program a process runs, whose base name spells the full name
#                        of a comm cut to 15 bytes.
#   F <ppid> <cpid>      a fork: the process tree (kept for the stream's shape; comm names reads).
# access, readlink, unlink, rename, link and symlink reach hooks that bear a dentry but no struct
# path the kernel's path() allowlist covers, so the tracer walks the dentry's d_parent chain toward
# the checkout root, breaking at the root, so its components are the names below the root (leaf
# first), keyed by the thread id, then a terminator line. This reader groups a thread's components,
# reverses them and joins them onto the checkout root into the absolute path for a walk that met the
# root:
#   C <tid> <name>       one path component, from the leaf up; a thread's run of them ends at a
#                        terminator below, which names the call that walked the chain.
#   A <tid> <pid> <comm> <s>  access: a read of the walked path. s is 1 where the walk met the
#                        checkout root, 2 where it met the filesystem root first (a path outside the
#                        checkout), 0 where it passed the depth bound; 2 and 0 emit nothing, counted.
#   L <tid> <pid> <comm> <s>  readlink: a read of the symbolic link.
#   U <tid> <pid> <comm> <s>  unlink: a write of the path removed.
#   R <tid> <pid> <comm> <s>  rename: a write of the path; the two sides are two R terminators.
#   H <tid> <pid> <comm> <s>  link or symlink: a write of the new path.
# A line of any other shape is counted and kept (up to TRACE_SAMPLES of them), never dropped.
TRACE_EVENT = re.compile(r"^([A-Z])\t(.*)$", re.S)
# How many unresolved lines a record names, and how many misses per package the check names.
TRACE_SAMPLES = 20
# The kinds of read a trace sees that are not the test's, which a record leaves out and counts by
# kind (trace_left_out says which a read is, and why each is not the test's).
TRACE_LEFT_OUT = ("git", "go_build_files", "exec_programs")
# The dentry walk's depth bound (go-test-trace.bt's DEPTH) and the margin kept below it. The walk
# counts the names of a path below the checkout root and emits nothing past the bound, so a tracked
# file that deep would go unrecorded. check_trace_depth fails the filters' generation closed if the
# deepest tracked file ever comes within TRACE_DEPTH_MARGIN of the bound; the bound sits that margin
# above the measured depth today, which .github/ci-notes/ci.md states beside it.
TRACE_DEPTH_BOUND = 40
TRACE_DEPTH_MARGIN = 11


def trace_left_out(package: str, path: str, program: str, through: frozenset) -> str | None:
    """The kind of TRACE_LEFT_OUT a read of the repository file `path` by `program`, in the trace
    of the test binary of `package` (its directory), is; or None for a read the record keeps:
      git            a read by git. git reads its index and objects, and stats or hashes each
                     work-tree file to compare it with the index: what the test uses is git's
                     output, and the test's own reads of the files git names count as any read.
      go_build_files a `_test.go` file, or a `go.mod` of a module that is not the package's own,
                     read by the go command: go/build opens every .go file of each directory it
                     loads, for its build constraints and imports, and reads the go.mod of each
                     nested module it walks past, to skip it. A build compiles none of the test
                     files a tag leaves out, and reads no file of another module. The go command's
                     other reads count: non-test .go files, the package's own module files,
                     embedded files. A file the go command and the compiler (compile) or the test
                     binary both read is kept by the other read, so a .go file the run's compile
                     holds counts.
      exec_programs  a read of the file of an -exec program the wrapper starts the binary through
                     (`through`, from Trace.result: a tracked file that a word of the wrapper's
                     command before the binary names and a process of the trace executed), such as
                     GOFLAGS' go-cpu-exec.py, which its execve reads, and then its interpreter
                     (python3, which its `#!` line has env run). It is the program's own file
                     whoever reads it; every other read of the program's process counts, the files
                     it is handed among them."""
    if program == "git":
        return "git"
    if program == "go":
        if path.endswith(TEST_SUFFIX):
            return "go_build_files"
        if posixpath.basename(path) == "go.mod":
            module = posixpath.dirname(path)
            if not (module == "" or package == module or package.startswith(module + "/")):
                return "go_build_files"
    if path in through:
        return "exec_programs"
    return None


class Trace:
    """What one binary's slice of go-test-trace.sh's event stream says, read a line at a time
    (feed) in the order the kernel's hooks saw it: every read of a tracked file and the program
    that made it, the paths written, and the lines no event could be read from.

    A read is a path inside `root` that `tracked` holds (git ls-files), outside `.git/`, that a
    process of the binary's cgroup opened, stat-ed, checked with access or read the link of or
    executed, and that no process of the cgroup wrote: an open whose flags write, a truncate,
    truncate and exec lines carry the absolute path the kernel resolved; access, readlink, unlink,
    rename, link and symlink carry no struct path, so the tracer walks the dentry's d_parent chain
    toward the checkout root, breaking at it, and prints the names below the root (C lines) which
    this reader reverses and joins onto the root into the absolute path for a walk that met the
    root; a walk that met the filesystem root
    first (a path outside the checkout) or passed the depth bound emits nothing and is counted
    (walk_outside, walk_deep). No name is read against a working directory. A read event carries
    comm, the program a process ran when it made the read, which names it; comm is cut to 15 bytes,
    so a read whose comm is a prefix of a program the process execed (an X line) is named by that
    full program, else by comm, else by `program`. A line that names no path this reads is counted
    and kept (up to TRACE_SAMPLES of them), never dropped.

    Every process's read of a path is kept until the end, each by the program it ran then, so a
    path is the test's where any of its reads is (trace_left_out): one git stat-ed before the
    binary opened it is the binary's. `package` is the binary's directory, relative to `root`, and
    `command` the wrapper's command, whose -exec programs are the files Trace.named names that a
    process of the trace executed."""

    def __init__(self, root: str, tracked: set, program: str, package: str, command: list):
        self.roots = tuple(dict.fromkeys((root.rstrip("/"), os.path.realpath(root))))
        self.tracked = tracked
        self.program = program
        self.package = package
        self.lines = self.resolved = self.unresolved = 0
        self.samples: list = []
        self.execs = defaultdict(list)  # pid -> [the base name of each program it execed]
        # repository path -> {(pid, comm): the line of its first read by that program}, one entry
        # for each program that read the path
        self.reads: dict = {}
        self.written: set = set()
        self.executed: set = set()  # the tracked files a process of the trace executed
        self.walks: dict = {}  # tid -> [the d_parent-chain components, leaf first] of its open walk
        self.walk_outside = self.walk_deep = 0  # walks that emitted nothing, by why
        self.candidates = self.named(command)

    def relative(self, path: str) -> str | None:
        """An absolute path as relative to the repository's root, or None outside it."""
        for root in self.roots:
            if path.startswith(root + "/"):
                return path[len(root) + 1:]
        return None

    def tracked_at(self, name: str) -> str | None:
        """The tracked file an absolute path names, read as it stands or with its links resolved,
        or None."""
        for path in (posixpath.normpath(name), os.path.realpath(name)):
            relative = self.relative(path)
            if relative in self.tracked:
                return relative
        return None

    def named(self, command: list) -> frozenset:
        """The tracked files the words of the wrapper's command before the test binary name: the
        -exec programs the wrapper starts the binary through, and their arguments. go runs
        `<wrapper> <-exec's other words> <test binary> <flags>`, and names a test binary for its
        package with `.test` at its end, so the binary is the first word whose base name ends so;
        a command with none has no program before it. A word is read against this process's
        directory, the binary's, and one with no `/` through PATH as well, as exec reads it."""
        end = next((i for i, word in enumerate(command) if posixpath.basename(word).endswith(".test")), 0)
        here, found = os.getcwd(), set()
        for word in command[:end]:
            names = [os.path.join(here, word)] + ([shutil.which(word) or ""] if "/" not in word else [])
            found.update(filter(None, (self.tracked_at(name) for name in names if name)))
        return frozenset(found)

    def feed(self, raw: str) -> None:
        self.lines += 1
        line = raw.rstrip("\n")
        if not line.strip():
            return
        try:
            known = self.record(line)
        except (ValueError, IndexError, KeyError, RecursionError):
            known = False
        if known:
            self.resolved += 1
        else:
            self.miss(line)

    def miss(self, line: str) -> None:
        self.unresolved += 1
        if len(self.samples) < TRACE_SAMPLES:
            self.samples.append(line if len(line) <= 400 else line[:400] + "...")

    def record(self, line: str) -> bool:
        """True for an event read whole, False for a line no path or process could be read from."""
        match = TRACE_EVENT.match(line)
        if not match:
            return False
        kind, parts = match.group(1), match.group(2).split("\t")
        if kind == "F":
            return len(parts) == 2 and parts[0].isdigit() and parts[1].isdigit()
        if kind == "C":
            if len(parts) != 2 or not parts[0].isdigit() or not parts[1]:
                return False
            self.walks.setdefault(int(parts[0]), []).append(parts[1])
            return True
        if kind in ("A", "L", "U", "R", "H"):
            if len(parts) != 4 or not (parts[0].isdigit() and parts[1].isdigit()) or parts[3] not in ("0", "1", "2"):
                return False
            self.walked(int(parts[0]), int(parts[1]), parts[2], int(parts[3]), kind in ("U", "R", "H"))
            return True
        if not parts[0].isdigit():
            return False
        pid = int(parts[0])
        if kind == "O":
            if len(parts) != 4 or parts[2] not in ("0", "1") or not parts[3].startswith("/"):
                return False
            self.note(pid, parts[1], parts[3], parts[2] == "1")
            return True
        if kind == "S":
            if len(parts) != 3 or not parts[2].startswith("/"):
                return False
            self.note(pid, parts[1], parts[2], False)
            return True
        if len(parts) != 2 or not parts[1].startswith("/"):
            return False
        path = parts[1]
        if kind == "X":
            self.execs[pid].append(posixpath.basename(path))
            executed = self.tracked_at(path)
            if executed is not None:
                self.executed.add(executed)
            self.note(pid, posixpath.basename(path), path, False)
            return True
        if kind == "T":
            self.note(pid, "", path, True)
            return True
        return False

    def walked(self, tid: int, pid: int, comm: str, outcome: int, write: bool) -> None:
        """A dentry walk's terminator: for a walk that met the checkout root (outcome 1), its C
        lines are the path's names below the checkout root (the tracer breaks at the root and prints
        only what is under it), so this joins them onto the root into the absolute path, noted as a
        read or a write of `pid` by `comm`. A walk that met the filesystem root first (outcome 2, a
        path outside the checkout) or passed the depth bound (outcome 0) emits nothing and is
        counted."""
        names = self.walks.pop(tid, [])
        if outcome == 1:
            if names:
                self.note(pid, comm, self.roots[0] + "/" + "/".join(reversed(names)), write)
        elif outcome == 2:
            self.walk_outside += 1
        else:
            self.walk_deep += 1

    def note(self, pid: int, comm: str, path: str, write: bool) -> None:
        path = posixpath.normpath(path)
        relative = self.relative(path)
        if relative is None or relative == ".git" or relative.startswith(".git/"):
            return
        if write:
            self.written.add(relative)
        elif relative in self.tracked:
            readers = self.reads.get(relative)
            if readers is None:
                readers = self.reads[relative] = {}
            readers.setdefault((pid, comm), self.lines)

    def full_name(self, pid: int, comm: str) -> str:
        """The program that read a file, named by comm: the full base name of a program the process
        execed where comm is its 15-byte cut (TASK_COMM_LEN), else comm, else the fallback
        `program` for an empty comm."""
        if not comm:
            return self.program
        if len(comm) >= 15:
            for name in self.execs.get(pid, ()):
                if len(name) > len(comm) and name.startswith(comm):
                    return name
        return comm

    def result(self) -> dict:
        """The record: the counts of lines, the unresolved ones (a line no path could be read
        from), each path a read of the test's read, with the program of the first such read
        (trace_left_out says which reads are not the test's), the count of the other paths read, by
        the kind of their first read (left_out), the -exec programs' files (through: those
        Trace.named names that a process executed), the tracked paths written, and the counts of
        dentry walks that emitted nothing because the path was outside the checkout (walk_outside)
        or deeper than the bound (walk_deep)."""
        through = self.candidates & self.executed
        reads: dict = {}
        left_out = dict.fromkeys(TRACE_LEFT_OUT, 0)
        for path, readers in sorted(self.reads.items()):
            if path in self.written:
                continue
            kinds = []
            for (pid, comm), line in sorted(readers.items(), key=lambda reader: reader[1]):
                program = self.full_name(pid, comm)
                kind = trace_left_out(self.package, path, program, through)
                if kind is None:
                    reads[path] = program
                    break
                kinds.append(kind)
            else:
                left_out[kinds[0]] += 1
        return {"lines": self.lines, "resolved": self.resolved, "unresolved": self.unresolved,
                "unresolved_lines": self.samples, "reads": reads, "left_out": left_out,
                "through": sorted(through), "written": sorted(p for p in self.written if p in self.tracked),
                "walk_outside": self.walk_outside, "walk_deep": self.walk_deep}


def trace_tracked(root: str) -> set:
    """The paths `git ls-files` lists in the checkout at `root`, under an environment that names
    no other repository (no GIT_* variable a step or a test set)."""
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    listed = subprocess.run(["git", "-C", root, "ls-files", "-z"], capture_output=True, env=env)
    if listed.returncode != 0:
        raise RuntimeError(f"git ls-files failed in {root}: {os.fsdecode(listed.stderr).strip()}")
    return {name for name in listed.stdout.decode("utf-8", "surrogateescape").split("\0") if name}


def reads_parse(argv: list) -> int:
    """`reads-parse --root ROOT --package DIR --attempt N --program NAME --end STRING -- COMMAND...`:
    reads one binary's slice of go-test-trace.sh's event stream on standard input and prints the
    run's record as JSON: the package, the attempt, the command (its first word's base name and the
    rest), whether the record is complete, the binary's end as the wrapper read it (STRING, `exited
    N` or `killed SIGNAME`, else empty for none), the counts of lines, the unresolved lines, each
    read of the test's with the program that made it, the reads left out as no test's counted by
    kind (trace_left_out), the tracked paths written, and the counts of dentry walks that emitted
    nothing. COMMAND is the wrapper's own, run from the
    package's directory, as this reader is: Trace.named reads the -exec programs in it."""
    options: dict = {}
    rest = list(argv)
    while rest and rest[0] != "--":
        if len(rest) < 2 or not rest[0].startswith("--"):
            break
        options[rest[0][2:]] = rest[1]
        rest = rest[2:]
    wanted = {"root", "package", "attempt", "program", "end"}
    if set(options) != wanted or not rest or rest[0] != "--":
        print("ci_filter_coverage.py: usage: reads-parse --root ROOT --package DIR --attempt N --program NAME "
              "--end STRING -- COMMAND...", file=sys.stderr)
        return 2
    command = rest[1:]
    trace = Trace(options["root"], trace_tracked(options["root"]), options["program"], options["package"], command)
    for raw in sys.stdin.buffer:
        trace.feed(raw.decode("utf-8", "surrogateescape"))
    end = options["end"] or None
    shown = [posixpath.basename(command[0]), *command[1:]] if command else []
    result = trace.result()
    print(json.dumps({"package": options["package"], "attempt": int(options["attempt"]), "command": shown,
                      "complete": True, "end": end, **result}, indent=1, sort_keys=True))
    return 0


def go_module_of(directory: Path, root: Path) -> tuple | None:
    """(the module's directory, its path) for the nearest go.mod at or above `directory` inside
    `root`, or None."""
    current = directory
    while True:
        gomod = current / "go.mod"
        if gomod.is_file():
            for line in gomod.read_text(errors="replace").splitlines():
                match = re.match(r'^\s*module\s+"?([^"\s]+)"?', line)
                if match:
                    return current, match.group(1)
            return None
        if current == root or current.parent == current:
            return None
        current = current.parent


def go_import_path(package: str, root: Path) -> str | None:
    """The import path of a package directory a record names, relative to `root`, or None."""
    if package.startswith("/"):
        return None
    directory = (root / package).resolve()
    found = go_module_of(directory, root.resolve())
    if found is None:
        return None
    module_dir, module = found
    inner = directory.relative_to(module_dir).as_posix()
    return module if inner == "." else f"{module}/{inner}"


def tests_run(events: Path) -> dict:
    """{import path: its top-level tests} of each package whose test binary ran a test, by the go
    test events of the job's jsonfiles: the *.jsonl at the top level of `events`, where go-test.sh
    and the scripts that name its jsonfile write each go test run of the job. A jsonfile under a
    subdirectory is no run of the job's: database-skips.test.sh copies there the jsonfiles of its
    control runs, each made under a RUNNER_TEMP of its own, so their trace records are not the
    job's and a package such a copy names is no package of the job that ran untraced."""
    found: dict = defaultdict(set)
    for jsonfile in sorted(events.glob("*.jsonl")):
        with open(jsonfile, errors="replace") as lines:
            for line in lines:
                try:
                    event = json.loads(line)
                except ValueError:
                    continue
                if isinstance(event, dict) and event.get("Action") == "run" and event.get("Test") and event.get("Package"):
                    found[event["Package"]].add(event["Test"].split("/", 1)[0])
    return found


class Attribution:
    """The package map of the run's ci-filters artifact (package_attribution), each path held to it
    as dorny/paths-filter holds a path to a filter (PathsFilter under some-with-excludes): a read
    of a package's tests is attributed to them where a shared filter of a run that tests the
    package selects the path, or one of its own reads does."""

    def __init__(self, content: dict):
        self.filters = {name: PathsFilter(list(patterns), "some-with-excludes")
                        for name, patterns in (content.get("filters") or {}).items()}
        self.packages = content.get("packages") or {}
        self.own = {package: [PathsFilter([glob, *(f"!{b}" for b in but)], "some-with-excludes")
                              for glob, but in entry.get("own") or []]
                    for package, entry in self.packages.items()}

    def covers(self, package: str, path: str) -> bool:
        return (any(f.covers(path) for f in self.own[package])
                or any(self.filters[name].covers(path) for name in self.packages[package].get("filters") or []))


def load_attribution(filters: Path, errors: list):
    """The package map of the ci-filters artifact downloaded to `filters`, or None with the reason
    it cannot be read in `errors`: no artifact, filters that fell open, no map."""
    computed = filters / "ci-filters.computed.yaml"
    mapped = filters / f"ci-filters.computed.yaml{PACKAGES_SUFFIX}"
    if not computed.is_file():
        errors.append(f"no ci-filters.computed.yaml is under {filters}: the run's ci-filters artifact was not "
                      f"fetched, so no package's reads can be held to the filters")
        return None
    first = computed.read_text(errors="replace").split("\n", 1)[0]
    if first.startswith(FAIL_OPEN_HEAD):
        errors.append(f"the changes job's filters fell open ({first[2:].strip()}): no filter was computed, so what "
                      f"each package's tests may read is unknown and no read of this job can be checked")
        return None
    if not mapped.is_file():
        errors.append(f"the run's ci-filters artifact holds no {mapped.name}: the changes job wrote no package map "
                      f"(ci_filter_coverage.package_attribution), so no package's reads can be held to the filters")
        return None
    try:
        return Attribution(json.loads(mapped.read_text()))
    except (ValueError, TypeError, AttributeError) as exc:
        errors.append(f"{mapped.name} is no package map this check can read: {exc}")
        return None


def reads_check(argv: list) -> int:
    """`reads-check EVENTS FILTERS`: holds each record go-test-trace.sh wrote under EVENTS (a
    `reads` directory beside each jsonfile) to the package map of the ci-filters artifact at
    FILTERS. It fails naming, for each read the map does not attribute to the package whose test
    binary made it, the package, the path, the program that read it and the //ci:reads line to add;
    and fails by name where the map cannot be read, a record is unfinished or unreadable, a
    package ran tests (by the jsonfiles at the top level of EVENTS, tests_run) with no record, or
    no test run of the table tests a traced package. It prints how many packages, reads and lines
    it read, resolved and not, and how many reads the records left out as no test's
    (trace_left_out), by kind."""
    if len(argv) != 2:
        print("ci_filter_coverage.py: usage: reads-check EVENTS FILTERS", file=sys.stderr)
        return 2
    events, filters = Path(argv[0]), Path(argv[1])
    root = Path(__file__).resolve().parent.parent.parent
    errors: list = []
    attribution = load_attribution(filters, errors)
    records: dict = defaultdict(list)
    for path in sorted(events.glob("**/reads/**/*.json")):
        try:
            content = json.loads(path.read_text())
        except ValueError:
            content = {}
        if not isinstance(content, dict) or not content.get("complete"):
            errors.append(f"{path.relative_to(events)}: the trace of that run never ended: its wrapper or its "
                          f"reader was stopped before the record was written, so that run's reads are unknown")
            continue
        records[content.get("package") or str(path.parent)].append(content)
    ran = tests_run(events)
    traced = {go_import_path(package, root) for package in records}
    for name in sorted(set(ran) - traced):
        errors.append(f"{name} ran tests in this job and no record of its test binary's trace is under {events}: "
                      f"go-test.sh traces every go test on a runner, so this one ran untraced or lost its record")
    lines = resolved = unresolved = reads = misses = walk_outside = walk_deep = 0
    left_out = dict.fromkeys(TRACE_LEFT_OUT, 0)
    for content in (r for attempts in records.values() for r in attempts):
        for kind, count in (content.get("left_out") or {}).items():
            left_out[kind] = left_out.get(kind, 0) + count
        walk_outside += content.get("walk_outside", 0)
        walk_deep += content.get("walk_deep", 0)
    for package in sorted(records):
        attempts = records[package]
        lines += sum(r.get("lines", 0) for r in attempts)
        resolved += sum(r.get("resolved", 0) for r in attempts)
        count = sum(r.get("unresolved", 0) for r in attempts)
        unresolved += count
        if count:
            named = [line for r in attempts for line in r.get("unresolved_lines") or []][:5]
            print(annotation_line(warning(None, f"{package}: {count} line(s) of its trace named no path this check "
                                                f"could read, so a read there is unchecked: " + " | ".join(named))))
        union: dict = {}
        for r in attempts:
            for path, program in (r.get("reads") or {}).items():
                union.setdefault(path, program)
        reads += len(union)
        if attribution is None:
            continue
        if package not in attribution.packages:
            errors.append(f"{package}: its test binary ran in this job, and no test run of a gate in {GATES_DIR} "
                          f"tests it, so the filters attribute nothing to its tests; add its go command to the "
                          f"job's gate")
            continue
        missed = [(path, program) for path, program in sorted(union.items()) if not attribution.covers(package, path)]
        misses += len(missed)
        names = ran.get(go_import_path(package, root) or "", set())
        test = next(iter(names)) if len(names) == 1 else "<the test that reads it>"
        for path, program in missed[:TRACE_SAMPLES]:
            errors.append(f"{package}: its tests read {path} (through {program}), which the filters attribute to no "
                          f"test of the package, so a change to it starts no job that runs them; add `//ci:reads "
                          f"{path} {test}` to the //ci: block of the test file whose test reads it")
        if len(missed) > TRACE_SAMPLES:
            errors.append(f"{package}: and {len(missed) - TRACE_SAMPLES} more read(s) the filters attribute to no "
                          f"test of the package, {missed[TRACE_SAMPLES][0]} the first of them")
    print(f"reads-check: {sum(len(r) for r in records.values())} trace(s) of {len(records)} package(s), {reads} "
          f"read(s) of tracked files, {misses} attributed to no test of the package that made it; {lines} line(s), "
          f"{resolved} resolved and {unresolved} unresolved; {len(ran)} package(s) ran tests by the jsonfiles; "
          f"left out of the records as no test's: {left_out['git']} path(s) read by git alone, "
          f"{left_out['go_build_files']} _test.go file(s) and other modules' go.mod read by the go "
          f"command alone and {left_out['exec_programs']} -exec program file(s) read by that program alone; "
          f"{walk_outside} dentry walk(s) ended outside the checkout and {walk_deep} passed the depth bound, "
          f"each emitting nothing")
    for message in errors:
        print(annotation_line(error(None, message)))
    if errors:
        print(f"reads-check: {len(errors)} problem(s)")
        return 1
    return 0


def check_trace_depth(files: list, problems: list) -> None:
    """A tracked file whose path has as many names below the checkout root as comes within
    TRACE_DEPTH_MARGIN of the trace's depth bound (go-test-trace.bt's DEPTH, TRACE_DEPTH_BOUND): the
    tracer's dentry walk counts the names below the root and emits nothing past the bound, so a file
    that deep would have its access, readlink, rename, link, symlink or unlink go unrecorded. This
    fails the filters' generation closed before any file reaches the bound, naming the deepest, so
    the margin stated in .github/ci-notes/ci.md is kept. The bound sits a wide margin above the
    deepest tracked file today."""
    limit = TRACE_DEPTH_BOUND - TRACE_DEPTH_MARGIN
    deep = sorted((path for path in files if path.count("/") + 1 >= limit),
                  key=lambda path: path.count("/"), reverse=True)
    for path in deep[:TRACE_SAMPLES]:
        depth = path.count("/") + 1
        problems.append(error(path, f"{path} is {depth} names below the checkout root, within {TRACE_DEPTH_MARGIN} of "
                                    f"the trace's depth bound {TRACE_DEPTH_BOUND}: the tracer's dentry walk "
                                    f"(.github/scripts/go-test-trace.bt) emits nothing past the bound, so this file's "
                                    f"reads through access, readlink, rename, link, symlink or unlink would go "
                                    f"unrecorded. Raise DEPTH in go-test-trace.bt, TRACE_DEPTH_BOUND here, and the "
                                    f"measured depth and margin in .github/ci-notes/ci.md#the-trace-of-each-go-test-binary"))


def quote(pattern: str) -> str:
    """A pattern as a single-quoted YAML scalar."""
    return "'" + pattern.replace("'", "''") + "'"


GENERATED_HEAD = (
    f"# Every filter of .github/workflows/ci.yaml's changes job, computed by `{GENERATE}` from",
    "# what each job reads: the files of .github/ci-gates, the //ci: lines of the Go tests and go list.",
    "# The changes job writes this when it runs, and its paths-filter step reads it. No file of the",
    "# repository holds it, and no hand edits it: change what a job is declared to read instead.",
)


def render_filters(computed: dict) -> str:
    """The text of the generated filters file: each filter a key of its own, sorted, its patterns
    single-quoted, its listed block between the two lines check-ts-filters.sh finds it by."""
    lines = list(GENERATED_HEAD)
    for name in sorted(computed):
        c = computed[name]
        lines.append(f"{name}:")
        lines += [f"  - {quote(p)}" for p in c.positives]
        if c.listed:
            lines.append(f"  {TS_LISTED.begin} by `{TS_LISTED.write}`: the files of its tree the tsc programs and the "
                         f"bundles paired with it compile and load")
            lines += [f"  - {quote(p)}" for p in c.listed]
            lines.append(f"  {TS_LISTED.end}")
        lines += [f"  - {quote(p)}" for p in c.negations]
    return "".join(line + "\n" for line in lines)


@dataclass
class Block:
    """One pattern list in the generated file's text: where its listed block is and what it holds."""

    indent: str = ""  # the indentation of the list's items
    after: int = -1  # the list's last item line outside a block
    begin: int = -1
    end: int = -1
    patterns: list = field(default_factory=list)


# A filter of the generated file: a key at the top level of it, its value the list below it.
FILTER_KEY = re.compile(r"^([A-Za-z0-9_]+):\s*(?:&\S+\s*)?$")
FILTER_ITEM = re.compile(r"^(\s*)-\s+(.*?)\s*$")


def indent_of(line: str) -> int:
    return len(line) - len(line.lstrip())


def list_block(lines: list, body: range, block: Block, path: str, marks: Marks = TS_LISTED) -> Block:
    """`block` filled in from the lines of one pattern list of `path`'s text: its items'
    indentation, its last item outside a block of `marks`' kind, and that block's own two lines and
    patterns."""
    for i in body:
        line, text = lines[i], lines[i].strip()
        if not text:
            continue
        inside = block.begin >= 0 and block.end < 0
        item = FILTER_ITEM.match(line)
        if item:
            block.indent = item.group(1)
            if inside:
                block.patterns.append(load_repository_yaml_text(path, item.group(2)))
            else:
                block.after = i
        elif text.startswith(marks.begin):
            block.begin, block.indent = i, line[: indent_of(line)]
        elif text.startswith(marks.end):
            block.end = i
    return block


def filter_blocks(lines: list, problems: list[Annotation], marks: Marks = TS_LISTED,
                  path: str = GENERATED_FILE) -> dict:
    """Per filter of a generated filters file's `lines`, where its list ends and which of its
    lines are a block of `marks`' kind. A filter's name is a key at the top level of the file, so
    each such key opens a list and the next one closes it. A block whose BEGIN line has no END line
    after it is refused and read as no block."""
    starts = [i for i, line in enumerate(lines) if FILTER_KEY.match(line)]
    if not starts:
        problems.append(error(path, "no filter at the top level of this file, where the changes job's paths-filter "
                                    "step reads the lists it selects its jobs by"))
        return {}
    blocks = {FILTER_KEY.match(lines[start]).group(1): list_block(lines, range(start + 1, end), Block(), path, marks)
              for start, end in zip(starts, starts[1:] + [len(lines)])}
    for name, block in blocks.items():
        if block.begin >= 0 and block.end < block.begin:
            problems.append(error(path, f"{name} opens a block and never closes it with a `{marks.end}` line"))
            block.begin = -1
    return blocks


# Rule 20 searches every choice of a file's own tags for one go builds it under; a file naming
# more tags than this is refused by name rather than searched.
MAX_TRIAL_TAGS = 6


def check_vet_tags(session: Session, data, problems: list) -> list:
    """Rule 20: the vets for another platform of one step - the Runs of mode vet whose env sets
    GOOS, one per tag set the step loops over - compile between them every file of their
    packages that go builds for that platform under some choice of tags. Such a step is its
    module's one compile for that platform, and a file outside every set it vets under is a file
    it never reads while it still passes: the miss a hand-kept tag list makes the day a tag
    lands, and the one a single set makes beside a file under a negated tag.

    The files are those on disk under the Runs' patterns (go_build_tags.go_files, the directories
    `./...` walks), never go list's own package list, which leaves out a package whose every file
    a missing tag excludes. go list then says, under each Run's platform and tags, which of them
    it compiles. For each file none compiles that names a tag (go_build_tags.is_tag: no platform
    or architecture feature name, none of its NOT_TAGS, which the toolchain or only a patched
    build sets), every choice of its own tags is tried, and go list says again whether the file
    is compiled under it: one that is, is a miss, named with the tags that build it. go decides
    each answer; this rule's own reading of a constraint only chooses which tags to try, and it
    reads a name in any script Go accepts."""
    groups: dict = defaultdict(list)
    for g in data.GATES:
        for r, step in [(r, r.step) for r in g.runs] + [(r, e.step) for e in g.exact for r in e.runs]:
            env = dict(r.env)
            if r.mode == "vet" and env.get("GOOS"):
                groups[(g.job, step, r.workdir, env["GOOS"], env.get("GOARCH", ""), r.pkgs)].append(r)
    report = []
    for (job, step, workdir, goos, goarch, pkgs), runs in groups.items():
        where = f'job {job} step "{step}"' if step else f"job {job}"
        target = f"{goos}/{goarch}" if goarch else goos
        try:
            known = platforms(REPO / workdir)
        except (OSError, subprocess.CalledProcessError) as failure:
            problems.append(error(None, f"{where}: go tool dist list failed in {workdir}, so which names of a "
                                        f"build constraint are platforms is unknown: {failure}"))
            continue
        disk = set()
        for pattern in pkgs:
            base = REPO / workdir / pattern.removesuffix("...").rstrip("/")
            found = go_files(base) if pattern.endswith("...") else (
                p for p in sorted(base.glob("*.go")) if not p.name.startswith(("_", ".")))
            disk |= {rel(str(path)) for path in found}
        if not disk:
            problems.append(error(None, f"{where}: no .go file is on disk under {' '.join(pkgs)} in {workdir}, "
                                        f"so rule 20 checked nothing there"))
            continue
        dirs = sorted({path.rsplit("/", 1)[0] for path in disk})
        sets = [r.tags for r in runs]
        compiled = set().union(*(compiled_files(session, r, r.tags, dirs) for r in runs))
        tagged = misses = 0
        trials: dict = {}
        for path in sorted(disk - compiled):
            names = sorted(n for n in constraint_names(REPO / path) if is_tag(n, known))
            if not names:
                continue
            tagged += 1
            if len(names) > MAX_TRIAL_TAGS:
                problems.append(error(path, f"{where}: {path} names {len(names)} tags, more than the "
                                            f"{MAX_TRIAL_TAGS} rule 20 tries, so whether a vet of {target} "
                                            f"misses it is unknown"))
                continue
            directory = path.rsplit("/", 1)[0]
            for bits in itertools.product((True, False), repeat=len(names)):
                tags = ",".join(n for n, on in zip(names, bits) if on)
                if (directory, tags) not in trials:
                    trials[directory, tags] = compiled_files(session, runs[0], tags, [directory])
                if path in trials[directory, tags]:
                    misses += 1
                    problems.append(error(path, f"{where} vets {workdir} for {target} under -tags "
                                                f"{' and '.join(s or '(none)' for s in sets)}, and none of them "
                                                f"compiles {path}, which go builds for {target} with -tags "
                                                f"{tags or '(none)'}: the vet passes without reading the file. The "
                                                f"vet steps take their tag sets from .github/scripts/"
                                                f"go_build_tags.py, which must print a set that builds every such "
                                                f"file"))
                    break
        report.append(f"{where}: vets {workdir} for {target} under -tags "
                      f"{' and '.join(s or '(none)' for s in sets)}; go list compiles {len(compiled & disk)} of "
                      f"the {len(disk)} .go files on disk there, {tagged} of the rest name a tag, and "
                      f"{misses} of those build for {target} under tags no set holds")
    return report


def compiled_files(session: Session, r: Run, tags: str, dirs: list) -> set:
    """The files go list compiles in `dirs`, each named as a directory and not as a pattern, under
    the Run's platform and `tags`, as repository paths: GoFiles, CgoFiles and the test files,
    which a vet reads too. A directory whose every file is excluded is still listed, with an
    error -e keeps. `-find`, as go_build_tags.compiled runs it too, keeps go list from loading the
    packages the listed ones import (Imports, Deps and DepsErrors stay empty), though in module
    mode go still resolves each import: the file lists are the same, and the rule reads nothing
    else."""
    args = ["list", "-e", "-find", "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles"]
    if tags:
        args += ["-tags", tags]
    patterns = [f"./{Path(d).relative_to(r.workdir).as_posix()}" if d != r.workdir else "." for d in dirs]
    out = set()
    # `--` ends go's flags, as listing passes it, so a pattern is never read as a flag.
    for pkg in decode_stream(session.go(r, args + ["--", *patterns])):
        d = rel(pkg["Dir"]) if pkg.get("Dir") else None
        if d is not None:
            for field in ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles"):
                out |= {f"{d}/{name}" for name in pkg.get(field) or []}
    return out


def generate_created_files() -> list | None:
    """The files the change creates, as ci-filters-generate.sh handed them over: CI_FILTERS_CREATED
    names a file holding one created path per line (added, renamed or copied, since the generation
    diffs its base with `--no-renames --diff-filter=A`). None where it handed none over - no base, a
    base it could not read, or a diff that failed - which the generate mode falls open on."""
    path = os.environ.get("CI_FILTERS_CREATED", "")
    if not path:
        return None
    try:
        text = Path(path).read_text()
    except OSError:
        return None
    return [line for line in text.splitlines() if line]


# The filter of the ci-filters job, which runs check_declared_reads in the check mode: its own
# filter selects every Go file, so that job runs the read check on every change that can fail it.
CI_FILTERS_FILTER = "ci_filters"


def generate_runs_read_check(filters: dict, quantifier: str) -> bool:
    """Whether the generate mode runs check_declared_reads (rules 28 and 29) itself. The ci-filters
    job runs it in the check mode and its filter (CI_FILTERS_FILTER) selects every Go file, so the
    generate mode may leave it to that job - unless the change creates a file that filter does not
    match, which no run the pull request starts of the ci-filters job would judge, until a later
    pull request starts that job and fails on it. Then the generate mode runs the check itself and
    falls open on its problem, as it did before this mode skipped it, and prints which path made it
    run; otherwise it prints that it left the check to the ci-filters job. With the created files
    unknown (generate_created_files is None: no base, an unreadable base, or a failed diff) or no
    such filter computed, it falls open and runs the check."""
    created = generate_created_files()
    if created is None:
        print("the read check of rules 28 and 29 ran: the files the change creates could not be "
              "determined (no base, an unreadable base, or a diff that failed)")
        return True
    patterns = filters.get(CI_FILTERS_FILTER)
    if patterns is None:
        print(f"the read check of rules 28 and 29 ran: no {CI_FILTERS_FILTER} filter was computed")
        return True
    matcher = PathsFilter(patterns, quantifier or "some-with-excludes")
    outside = next((p for p in created if not matcher.covers(p)), None)
    if outside is not None:
        print(f"the read check of rules 28 and 29 ran: {outside} is created outside the "
              f"{CI_FILTERS_FILTER} filter")
        return True
    print(f"the read check of rules 28 and 29 was left to the ci-filters job: the {len(created)} "
          f"created file(s) are all under its filter")
    return False


def ci_filters_certain_globs(data, files: list) -> list:
    """The globs the ci-filters gate declares that the computed ci_filters filter is certain to
    hold as written, on any tree: the wildcard reads of that gate (verbatim_globs), which
    compute_filters puts first among the filter's positives exactly as the gate declares them
    (its `globs`), so go list and the //ci: lines move nothing about them. A plain-path read is not
    one of these: it reaches the filter compressed from the files it names (compute_filters'
    `compressed`), so a file added or removed beside it could change the pattern. The Read is kept,
    for its `but`."""
    gate = next((g for g in data.GATES if g.filter == CI_FILTERS_FILTER and not g.step), None)
    if gate is None:
        return []
    verbatim = verbatim_globs(gate, own_workspace_modules(files))
    return [r for r in gate.reads if r.glob in verbatim]


def generate_early_fast_path(data, files: list) -> bool:
    """Whether the generate mode can leave the read check to the ci-filters job before the parse
    is handed any file (the fast path, decided before the go commands). True when the change
    creates no file, or every created file matches a glob the ci_filters filter is certain to hold
    (ci_filters_certain_globs) that no `!` pattern of that filter can cut into: the file is not a
    Go test file - the only glob-form `!` pattern a computed filter can hold is the test-file
    exclusion negation_patterns writes (`!<dir>/**/*_test.go` and `!**/*_test.go`), and its other
    `!` patterns, negation_patterns' per-path ones and compute_filters' own-workspace-module ones,
    each name one file the filter's reads leave out, while a created file a certain glob matches is
    read as the files already under it are; no EXCLUDED filter's `!` patterns are this filter's -
    and the glob's own `but` does not leave the file out. Created files unknown (None) is no early
    decision: the slow path falls open on it as now (generate_runs_read_check). Prints the
    fast-path line, saying it was decided before the go commands, and returns True, or returns
    False and prints nothing."""
    created = generate_created_files()
    if created is None:
        return False
    certain = ci_filters_certain_globs(data, files)
    for path in created:
        if path.endswith(TEST_SUFFIX) or not any(
                glob_regex(r.glob).fullmatch(path)
                and not any(glob_regex(b).fullmatch(path) for b in r.but) for r in certain):
            return False
    if created:
        print(f"the read check of rules 28 and 29 was left to the ci-filters job: the {len(created)} "
              f"created file(s) all match a pattern the {CI_FILTERS_FILTER} filter is certain to "
              f"hold, decided before the go commands")
    else:
        print(f"the read check of rules 28 and 29 was left to the ci-filters job: the change creates "
              f"no file, decided before the go commands")
    return True


def check() -> int:
    # The mode check-ci-filters.sh was called in: `check`, every refusal; `write`, the same run with
    # rule 8's refusal replaced by its remedy, writing each PUSH_WORKFLOWS workflow's on.push.paths;
    # or `generate`, which computes the filters and writes them to CI_FILTERS_OUT, the changes job's
    # step: it runs only what the filters are computed from, and fails, writing nothing, on any
    # problem of that work, since the filters would then be unknown.
    mode = os.environ.get("CI_FILTERS_MODE", "check")
    problems: list[Annotation] = []
    # ci.yaml and every workflow its jobs call: a job that calls one keeps its gate, its id and
    # its if: here and holds its steps there, so the rules that read steps read the set.
    documents = workflow_documents(problems)
    document = documents[WORKFLOW]
    import ci_job_reads as data  # imported here so its at() citations land in this module's CITED
    # The rules of ci.yaml that read no filter and no go command's closure, in a module of their
    # own. It is imported here, not at the top, because it imports this module's constants and
    # helpers: by the time main() runs, this module is loaded whole.
    import ci_workflow_rules as rules
    import ci_report_rule

    quantifier = changes_quantifier(document, problems)
    if TREE_FILES is not None:
        files, expander = _skip_state()[:2]
    else:
        files = repo_files()
        expander = Expander(files)
    # Every rule that decides what a filter is computed from runs in each mode: a go command no
    # Run claims, or a pin its step no longer holds, leaves what its job reads unknown.
    unreduced = check_table(documents, data, set(files), problems)
    # In the generate mode, decide the fast path before the walk wherever a sound early decision
    # exists (generate_early_fast_path): the change creates no file, or every created file matches
    # a pattern the ci_filters filter is certain to hold. Then the parse is never submitted: a
    # change that creates no file armed none (start_parse), and one begun on other created files is
    # ended at once (stop_parse), so it takes no more CPU, and the read check is left to the
    # ci-filters job below. Every other case hands the parse, begun at the engine's start, the
    # files the read check scans now the table has loaded (it parses again only if they are not
    # the ones it began on), and decides at the end (generate_runs_read_check); the read check
    # joins the parse where it uses the reads (go_test_reads).
    early_fast = mode == "generate" and generate_early_fast_path(data, files)
    if early_fast:
        stop_parse()
    elif _PARSE is not None:
        _PARSE.submit(files, scanned_go_files(data, files))
    session = EARLY or Session()
    # The listed blocks need the workspace's node_modules and Bun, which the changes job installs
    # and the ci-filters job does not: only the generation lists them. No rule of the check reads
    # them, and rule 8's docs filter holds none. Which blocks it lists depends on no read the walk
    # below finds, only on which filters a gate is on, so the compiler (ci_ts_listing.COMPILER) and
    # Bun list them while the walk's go commands run, rather than after them.
    listed, listed_problems = {}, []
    with ThreadPoolExecutor(max_workers=1) as beside:
        if mode == "generate":
            import ci_ts_listing
            listing = beside.submit(ci_ts_listing.listed_files, {g.filter for g in data.GATES}, listed_problems)
        walk_start = time.monotonic()
        gate_files, report = gate_read_sets(session, data, files, expander, unreduced)
        record_phase("the walk's go commands (gate_read_sets)", walk_start, time.monotonic())
        problems += session.problems
        session.problems = []
        # A branch made before the filters were computed keeps the committed filters file when it
        # merges main; nothing reads it, so what the branch added there selects nothing.
        if (REPO / ".github/ci-filters.yaml").exists():
            problems.append(error(".github/ci-filters.yaml", "no job reads this file any more: the changes job "
                                                             "computes the filters. Run .github/scripts/ci-reads-convert, "
                                                             "which moves what a branch added here into its gates and "
                                                             "deletes it"))
        if mode == "generate":
            ts_wait = time.monotonic()
            listed = listing.result()
            ts_end = time.monotonic()
            # The listing's own window: from start() to the end of its last listing (ENDS), which
            # can come well before the walk ends and the wait above returns.
            record_phase("the TypeScript listing", ci_ts_listing.STARTED_AT, max(ci_ts_listing.ENDS, default=ts_end))
            record_phase("the wait for the TypeScript listing", ts_wait, ts_end)
            problems += listed_problems
    excluded = {name: list(kept.patterns) for name, kept in data.EXCLUDED.items()}
    selection = Selection(excluded, {name: quantifier or "some-with-excludes" for name in excluded}, files)
    cf_start = time.monotonic()
    try:
        computed = compute_filters(data, gate_files, listed, files, expander, selection)
    except ValueError as exc:
        problems.append(error(None, f"cannot compute the filters: {exc}"))
        computed = {}
    record_phase("the computation of the filters", cf_start, time.monotonic())
    filters = {name: c.patterns for name, c in computed.items()}
    quantifiers = {name: quantifier for name in filters}
    # Rule 6: the generated filters exclude with `!`, which only `some-with-excludes` reads as an
    # exclusion, and a brace in a pattern written by hand is one picomatch expands and this check
    # does not read.
    for name in sorted(filters):
        negated = [p for p in filters[name] if p.startswith("!")]
        if negated and quantifier == "some":
            problems.append(error(WORKFLOW, f"filter {name} has {negated[0]}, a `!` pattern under "
                                            f"predicate-quantifier some, where it matches every file outside it"))
        if unread_filter_patterns(filters[name]):
            problems.append(error(GATES_DIR, f"filter {name} has {unread_filter_patterns(filters[name])[0]}, "
                                             f"a brace picomatch expands and this check does not read"))
    check_dead_patterns(data, expander, problems)
    # check_declared_reads (rules 28 and 29) judges only the //ci: lines of the Go tests, and the
    # Go files they read, and changes no filter. The ci-filters job runs it in the check mode, its
    # filter selecting every Go file, so the generate mode may leave it to that job - but a created
    # file outside that filter is one no run the pull request starts of the ci-filters job sees, so
    # the generate mode runs the check itself when the change creates such a file, and falls open on
    # its problem as it did before this mode skipped it (generate_runs_read_check). check_dead_patterns
    # (rule 9) stays here always, since a file a //ci:reads line or a gate read names may be deleted
    # outside that filter, where only the generate mode's own run sees the pattern go dead.
    if early_fast:
        # The fast path was decided before the walk (generate_early_fast_path): the read check is
        # left to the ci-filters job and the parse was never submitted but ended, so none of the
        # parse's reads reach the inputs and there is nothing to drain.
        pass
    elif mode != "generate" or generate_runs_read_check(filters, quantifier):
        rc_start = time.monotonic()
        check_declared_reads(data, session, expander, files, unreduced, problems)
        record_phase("the read check of rules 28 and 29", rc_start, time.monotonic())
    elif _PARSE is not None:
        # The generate mode leaves the read check to the ci-filters job (the fast path): it uses
        # none of the parse's reads, so it drains it, adding none of its opens to the inputs.
        try:
            _PARSE.drain()
        except ParseError as exc:
            problems.append(error(None, str(exc)))
    # The trace's depth bound holds at the filters' generation: the tracer's dentry walk emits
    # nothing past it, so a tracked file within the margin of the bound would go unrecorded. It
    # runs in the generate mode too, since a file added anywhere in the tree can pass the bound,
    # and no filter selects every added file.
    check_trace_depth(files, problems)
    if mode == "generate":
        out = os.environ.get("CI_FILTERS_OUT", "")
        started = time.monotonic()
        try:
            packages = package_attribution(session, data, files, expander, listed)
        except ValueError as exc:
            problems.append(error(None, f"cannot compute the package map: {exc}"))
            packages = {}
        problems = list(dict.fromkeys(problems))
        for problem in problems:
            print_annotation(problem)
        if problems or not out:
            print_annotation(error(None, f"{len(problems)} problem(s): no filters written"
                                         if problems else "generate takes the path to write the filters to"))
            return 1
        Path(out).write_text(render_filters(computed))
        Path(out + ".inputs").write_text("".join(f"{path}\n" for path in engine_inputs()))
        Path(out + PACKAGES_SUFFIX).write_text(json.dumps(packages, sort_keys=True) + "\n")
        record_phase("the package map and the write of the outputs", started, time.monotonic())
        print(f"wrote {len(computed)} filters to {out}: {sum(len(c.positives) for c in computed.values())} "
              f"patterns, {sum(len(c.listed) for c in computed.values())} listed files and "
              f"{sum(len(c.negations) for c in computed.values())} `!` patterns; and the map of "
              f"{len(packages['packages'])} tested packages to {out + PACKAGES_SUFFIX}, "
              f"{len(packages['filters'])} shared read sets, in {time.monotonic() - started:.1f} s")
        return 0

    check_ci_ok(documents, problems)
    # Rule 22: a harness's gate reads every script the harness links, sources or imports.
    report += check_harness_reads(data, gate_files, problems)
    check_called_jobs(documents, problems)
    check_output_steps(document, filters, problems)
    check_filter_inputs(rules.directory_workflows(), problems)
    rules.check_push_conditions(documents, problems)
    rules.check_rerun_guard(document, problems)
    rules.check_cache_round_trip(documents, problems)
    rules.check_race_fill_packages(data.RACE_FILLS, problems)
    rules.check_race_fill_scripts(data.RACE_FILL_SCRIPTS, problems)
    rules.check_binaries_fill(data.BINARIES_FILLS, problems)
    rules.check_workspace_table(data.WORKSPACES, problems)
    rules.check_one_merge_group_workflow(problems)
    # Rule 27: what ci-results.yaml and ci-results-push.yaml, the workflow that calls it, hold, and
    # that each program check of .dispatch/spec names a job of ci-results.yaml that reports.
    rules.check_ci_results_workflow(problems)
    # Rule 30: a step of a legs job runs its test in one leg, and needs no path another leg fills.
    report += rules.check_leg_steps(problems)
    # Rule 26: a job that runs the results action runs go test only as a line of its list. Its
    # line says what it read of the jobs that run the action, zero included.
    report += ci_report_rule.check_report_steps(rules.directory_workflows(), problems)
    # Rule 20: a vet for another platform passes over no file a build tag would compile.
    report += check_vet_tags(session, data, problems)
    problems += session.problems
    report += check_push_workflows(data, filters, mode, problems)
    report += check_tag_runs(documents, data, filters, quantifiers, gate_files, Selection(filters, quantifiers, files),
                             listed, problems)
    # Rule 24: the references lane's spec files are ones its EXCLUDED filter matches.
    report += check_references_lane(data, quantifier, problems)
    report.append(f"{GENERATED_FILE}: {len(computed)} filters, {sum(len(c.positives) for c in computed.values())} "
                  f"patterns and {sum(len(c.negations) for c in computed.values())} `!` patterns")
    if report:
        report_token = secrets.token_hex(16)
        print(f"::stop-commands::{report_token}")
        for line in report:
            print("report: " + escape_message(line))
        print(f"::{report_token}::")
    problems = list(dict.fromkeys(problems))
    for problem in problems:
        print_annotation(problem)
    if problems:
        print_annotation(error(None, f"{len(problems)} CI filter problem(s)"))
        return 1
    print(f"every ci.yaml filter is computed from what its job reads ({len(data.GATES)} gates), and every "
          f"PUSH_WORKFLOWS workflow's on.push.paths equals its filter ({len(data.PUSH_WORKFLOWS)})")
    return 0


def main() -> int:
    """Run the checker without allowing repository text into an unprotected workflow log."""
    try:
        return check()
    except RepositoryInputError as exc:
        print_annotation(exc.annotation())
        return 1
    except BaseException:
        token = secrets.token_hex(16)
        print(f"::stop-commands::{token}", flush=True)
        traceback.print_exc(file=sys.stdout)
        print(f"::{token}::", flush=True)
        return 1


# check-ci-filters.sh imports this file and calls main(). Run as a program, it takes one of the
# two modes of the traced reads, which need neither the table nor a go command.
if __name__ == "__main__":
    MODES = {"reads-parse": reads_parse, "reads-check": reads_check}
    if len(sys.argv) < 2 or sys.argv[1] not in MODES:
        print(f"ci_filter_coverage.py: run as a program it takes one of {', '.join(MODES)}; check-ci-filters.sh "
              f"runs every other mode", file=sys.stderr)
        sys.exit(2)
    sys.exit(MODES[sys.argv[1]](sys.argv[2:]))
