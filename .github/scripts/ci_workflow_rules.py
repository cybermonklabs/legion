"""The rules about ci.yaml and the workflows beside it that check-workflow-files.sh runs as its rules
12 to 20 (its header numbers and says each): what no condition in ci.yaml may say, what every
job's condition must say, what the cache fill workflows (CACHE_WORKFLOWS) must save for the entries ci.yaml
restores, that no other workflow of this repository runs on a merge group, the shape of ci.yaml's
jobs that ci-ok's accounting reads, with no `always()` in the job condition of a job that can carry
ci-ok, what ci-caches.yaml's browser-binaries fill must run, what a job that runs the results action
may run go test with, what
.github/workflows/ci-results.yaml, the workflow that reports CI results, with ci-results-push.yaml,
which calls it, and the program checks of .dispatch/spec must hold, and the one aggregate each
tested unit has. None of them reads which files a change touched.

check() runs them all over the tree at the working directory, the repository root: the rules that
hold the router (ROUTER_RULES) over ci.yaml and every workflow its jobs call, where ci.yaml holds
its `changes` job, and the others over the workflow directory, which directory_workflows reads
once for every rule that walks it. Each refusal is an Annotation naming the file it is about;
check-workflow-files.sh prints each as a workflow command of its own.

The readers below serve these rules: the loader that refuses a repeated key, the calls of a
workflow, a step's label and conditions, the lines of a run: script that hold a go command, the
directory a step runs in, what around a step can change what it compiles, and the first line a
step's script differs from a pinned text in.
"""

import json
import os
import re
import subprocess
from collections import defaultdict
from dataclasses import dataclass
from functools import cache
from itertools import product
from pathlib import Path

import yaml

from ci_router_outputs import (STRING, Evaluator, Refused, Unknown, Unresolved, embedded_expressions, input_enabled,
                               interpolate, resolved_matrix, runs, substitute_embedded, text_of, workflow_inputs)

from workflow_paths import (MERGE_GROUP_CHECK_JOB_IF, MERGE_GROUP_CHECKS, REQUIRED_CHECKS, UniqueKeyLoader, events,
                            merge_group_check_name, one_line)

WORKFLOW = ".github/workflows/ci.yaml"
# The workflow that fills, on a push to main, the Go and Bazel cache families WORKFLOW's jobs restore.
CACHE_WORKFLOW = ".github/workflows/ci-caches.yaml"
# The fill workflows rule 14 (check_cache_round_trip) holds to WORKFLOW's restores: CACHE_WORKFLOW,
# one run at a time, and the changes job's changes-git entry, one run per commit, so that no
# commit's entry waits for the Go fills or is lost to a newer push that replaced its run
# (.github/ci-notes/ci-caches.md#the-entry-the-changes-job-restores). Not every workflow that fills
# a cache on a push: docs-pages.yaml saves go-docs from the build job it shares with the docs job.
CACHE_WORKFLOWS = (CACHE_WORKFLOW, ".github/workflows/ci-caches-changes.yaml")
REPO = Path.cwd().resolve()
# The job of WORKFLOW that says which jobs a run selects, which every job but pr-title,
# private-names and cancel-started needs, and which makes it the router: a ci.yaml without it (a
# test's fixture of another rule) is held to none of ROUTER_RULES.
ROUTER_JOB = "changes"


@dataclass(frozen=True)
class Annotation:
    severity: str
    file: str | None
    message: str


def error(file: str | None, message: str) -> Annotation:
    return Annotation("error", file, message)


class RepositoryInputError(Exception):
    """A repository file could not be read or parsed, with its path kept for the annotation."""

    def __init__(self, path: str, cause: Exception):
        super().__init__(str(cause))
        self.path = path
        self.cause = cause

    def annotation(self) -> Annotation:
        return error(self.path, f"cannot read repository input: {self.cause}")


def repository_path(path: Path) -> str:
    """The file property for a repository path, relative where that is possible."""
    try:
        return path.relative_to(REPO).as_posix()
    except ValueError:
        return str(path)


def read_repository_text(path: Path) -> str:
    """Read a repository file, retaining its path if the read or decoding fails."""
    try:
        return path.read_text()
    except Exception as exc:
        raise RepositoryInputError(repository_path(path), exc) from exc


def load_repository_yaml(path: Path):
    """Parse repository YAML with UniqueKeyLoader, retaining its path if the loader refuses it."""
    try:
        return yaml.load(read_repository_text(path), Loader=UniqueKeyLoader)
    except RepositoryInputError:
        raise
    except yaml.YAMLError as exc:
        raise RepositoryInputError(repository_path(path), exc) from exc


def normalize_workflow(document) -> dict:
    """Normalize a parsed YAML workflow document to a mapping whose `jobs` is a mapping of mappings.
    A file of comments alone, a list, a `jobs:` that is a list or a string, and a job that is no
    mapping read as nothing: GitHub refuses such a file, check-workflow-files.sh's own rules read
    it as declaring nothing, and no rule here has a job in it to hold."""
    if not isinstance(document, dict):
        return {}
    jobs = document.get("jobs")
    if jobs is not None and not (isinstance(jobs, dict) and all(isinstance(j, dict) or j is None for j in jobs.values())):
        kept = {job_id: job for job_id, job in jobs.items() if isinstance(job, dict)} if isinstance(jobs, dict) else {}
        document = {**document, "jobs": kept}
    return document


def load_workflow(path: Path) -> dict:
    """A workflow file as the rules read it: parsed and normalized."""
    return normalize_workflow(load_repository_yaml(path))

# ---------------------------------------------------------------- the workflow documents
# The prefix of a `uses:` that names a reusable workflow of this repository. A job of ci.yaml
# that carries one keeps its id, its `needs: changes` and its whole if: condition and holds its
# steps in the called file, which runs them inside the caller's own run. So the rules that read a
# job's steps or its cache restores read a set of documents - ci.yaml and every file its jobs call -
# rather than ci.yaml alone, and each names the file it found a job in.
LOCAL_WORKFLOW = "./.github/workflows/"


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


def called_workflows(document: dict) -> dict:
    """Every reusable workflow of this repository a job of `document` calls, as {its
    repository-relative path: the first job that calls it}, in the order the jobs name them."""
    return {path: jobs[0] for path, jobs in workflow_callers(document).items()}


def called_job_owners(callers: list, name: str) -> list:
    """The ci.yaml jobs among `callers` that run job `name` of the workflow they call. A file one
    job calls runs every job of it under that one. A file several call (ci-job-test.yaml, which
    `test` and `tooling-checks` call with their own ids as `job:`) runs a job named for one of
    them under that one alone, and any other job under every caller."""
    return [name] if len(callers) > 1 and name in callers else list(callers)


def workflow_documents(problems: list) -> dict:
    """ci.yaml and every workflow its jobs call, keyed by repository-relative path, ci.yaml
    first and the called ones in the order the jobs name them. A `uses:` naming a file this
    repository does not have is a problem of its own: the steps of that job are then nowhere,
    and every rule below would pass over them in silence. Reuses already-parsed entries from
    directory_workflows() instead of re-reading them from disk."""
    cached = directory_workflows()
    documents = {WORKFLOW: cached[WORKFLOW]}
    for path, job_id in called_workflows(documents[WORKFLOW]).items():
        if path in cached:
            documents[path] = cached[path]
            continue
        if not (REPO / path).is_file():
            problems.append(error(WORKFLOW, f"job {job_id} calls {path}, which is not in the repository, "
                                            f"so the steps it runs are read by nothing here"))
            continue
        documents[path] = load_workflow(REPO / path)
    return documents

# ---------------------------------------------------------------- what a step says and runs
def step_label(step: dict) -> str:
    return str(step.get("name") or step.get("id") or step.get("uses") or str(step.get("run", "")).strip())


def conditions(job: dict) -> list:
    """A job's `if:` and each of its steps', as (the step, or None for the job's, the text)."""
    return [(None, str(job.get("if", "")))] + [(s, str((s or {}).get("if", ""))) for s in job.get("steps") or []]


def where_if(job_id: str, step) -> str:
    """Where such a condition is: the job, and the step too when the condition is a step's."""
    return f"job {job_id}" + (f' step "{step_label(step)}"' if step else "")


def squash(text: str) -> str:
    return " ".join(text.split())


def script_lines(text: str) -> list:
    """The lines of a run: script as bash splits them (at \\n alone), stripped of spaces and tabs,
    comments and blank lines aside."""
    stripped = (line.strip(" \t") for line in text.split("\n"))
    return [line for line in stripped if line and not line.startswith("#")]


GO_COMMAND = re.compile(r"\bgo\s+(?:-C\s+\S+\s+)?(?:test|vet|build|run|list|install|generate)\b")


def go_lines(text: str) -> list:
    """The lines of a run: script that hold a go command, stripped, comments aside."""
    return [line for line in script_lines(text) if GO_COMMAND.search(line)]


def run_default(holder: dict, key: str):
    """The workflow's or a job's defaults.run.<key>, or None."""
    return ((holder.get("defaults") or {}).get("run") or {}).get(key)


def clean_dir(path: str) -> str:
    return path.strip().removeprefix("./").rstrip("/") or "."


def step_workdir(document: dict, job: dict, step: dict) -> str:
    """The directory a run: step runs in: its own working-directory, else the job's or the
    workflow's defaults.run.working-directory, else the repository root."""
    given = step.get("working-directory") or run_default(job, "working-directory") or run_default(document, "working-directory") or "."
    return clean_dir(str(given))


def job_up_to(job: dict, step: dict, including: bool = True) -> dict:
    """The job as `step` sees it: its steps before that one, and with `including` that one too. A
    step's write of $GITHUB_ENV or $GITHUB_PATH reaches only the steps after it, so a step later in
    the job moves nothing `step` runs. The whole job where `step` is none of its steps."""
    steps = job.get("steps") or []
    at = next((i for i, s in enumerate(steps) if s is step), None)
    return job if at is None else {**job, "steps": steps[:at + 1] if including else steps[:at]}


# The env names a step of a rule 17 pair may run under, each one go compiles the same objects
# with. GOPROXY says where a module's bytes come from, never which version, and enters no key;
# both files set it in their workflow env. JOB_TIMEOUT_MINUTES is the job's timeout-minutes, which
# .github/scripts/gh-read.sh's wait stays within, and go reads it nowhere. Any other name - GOFLAGS,
# GOOS, GOARCH, CGO_ENABLED, or one this list has not weighed - is refused.
GO_ENV_ALLOWED = frozenset({"GOPROXY", "JOB_TIMEOUT_MINUTES"})
# A run: step that changes every later step's environment, which a go command reads beyond its line.
ENV_WRITE = re.compile(r"\$\{?GITHUB_(?:ENV|PATH)\b|\bgo\s+env\s+-w\b")


def env_reason(document: dict, job: dict, steps: list) -> str:
    """The first env: block of the workflow, the job or one of the steps that can change what a go
    command compiles (an expression, or a name outside GO_ENV_ALLOWED), or ''."""
    blocks = [("the workflow's", document.get("env")), ("the job's", job.get("env"))]
    blocks += [(f'step "{step_label(s)}"\'s', s.get("env")) for s in steps]
    for where, env in blocks:
        if env is not None and not isinstance(env, dict):
            return f"{where} env is an expression"
        for name in env or {}:
            if name not in GO_ENV_ALLOWED:
                return f"{where} env sets {name}"
    return ""


def job_reason(job: dict) -> str:
    """The first step of the job whose run: writes $GITHUB_ENV or $GITHUB_PATH or runs `go env -w`,
    which reach every later go command of the job without showing on its line, or ''. Read line by
    line through script_lines, so a comment that names $GITHUB_ENV writes nothing."""
    for step in job.get("steps") or []:
        for line in script_lines(str(step.get("run", ""))):
            written = ENV_WRITE.search(line)
            if written:
                return f'step "{step_label(step)}" runs `{written.group(0)}`, which every later step inherits'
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


def around_reason(document: dict, job: dict, steps: list) -> str:
    """The first thing outside a go command's line that can change what it compiles: an env:,
    a step writing the job's environment, a shell or a container; or ''. `steps` are the steps
    that may start it."""
    return env_reason(document, job, steps) or job_reason(job) or shell_reason(document, job, steps)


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
    outside printable ASCII and tab, which Python and bash may split, strip or read differently
    (a \\r, a NBSP), or ''."""
    odd = next((c for c in part if c not in "\t\n" and not " " <= c <= "~"), None)
    return f", and holds the character U+{ord(odd):04X} there" if odd else ""


def pin_difference(script: str, pinned: str) -> str:
    """'' when a step's run: script is the pinned text, compared after trailing whitespace,
    nothing parsed. Else the first line that differs, by its number in the script, in one of six
    forms:
      * `its line N, <the line>, is past the pinned text's last line`: the step's script goes on
        where the pin has ended;
      * `it ends before the pinned text's line N, <that line>`: the pin goes on where the script
        has ended;
      * `its line N differs from the pinned text's in spaces or tabs alone`, quoting neither;
      * `its line N is a blank line where the pinned text's reads <its start>`, and
      * `its line N reads <its start> where the pinned text's line is a blank line`, a blank line
        being one of spaces and tabs alone, which backticks would show as nothing, and its start
        the line's first 2 * DIFFERENCE_CONTEXT characters;
      * else `its line N reads <part> where the pinned text's reads <part>`: both lines from the
        first character that differs to the last, DIFFERENCE_CONTEXT characters either side.
    The last two forms go on to name the first character of the step's part they quote outside
    printable ASCII and tab, when it holds one (held_character)."""
    have, want = script.rstrip().split("\n"), pinned.rstrip().split("\n")
    if have == want:
        return ""
    i = next((i for i, (a, b) in enumerate(zip(have, want)) if a != b), min(len(have), len(want)))
    if i == len(want):
        return f"its line {i + 1}, {quoted(have[i])}, is past the pinned text's last line"
    if i == len(have):
        return f"it ends before the pinned text's line {i + 1}, {quoted(want[i])}"
    line, pin = have[i], want[i]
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


# ---------------------------------------------------------------- the conditions ci.yaml cannot hold
# ci.yaml runs on no push, so an if: testing for a push event decides nothing (`== 'push'` never
# holds and `!= 'push'` always does). One comparing github.ref with a branch ref decides nothing on
# a pull request or in a merge group, whose github.ref is a merge ref or the queue's branch and
# never the ref the comparison names; on a dispatch, of a branch or a tag, and on a scheduled run,
# the changes job's ref step, whose shell test does not ignore case as `==` does, is what an if:
# reads to tell whether the run is of main
# (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own). Either
# comparison is read either way round, as a GitHub expression may be written; its strings are
# single-quoted, a double-quoted one being no expression at all. github.ref_name, and github.ref
# in anything but such a comparison - startsWith against refs/heads/gh-readonly-queue/, the branch
# a merge_group run does carry, among them - are left alone.
def comparison(left: str, right: str) -> str:
    return rf"{left}\s*[=!]=\s*{right}|{right}\s*[=!]=\s*{left}"


PUSH_EVENT = re.compile(comparison(r"github\.event_name", "'push'"))
PUSH_CONDITION = re.compile("|".join((PUSH_EVENT.pattern, comparison(r"github\.ref", r"'refs/heads/[^']*'"))))
# Where the work such a condition would gate belongs.
PUSH_INSTEAD = (f"a cache that must be filled on a push to main belongs in {CACHE_WORKFLOW}, and ci-caches-changes.yaml "
                f"holds only the changes job's changes-git entry, which must land once per commit; a job that must "
                f"run at main's tip runs in the workflow_dispatch .github/workflows/main-bypass-check.yaml sends "
                f"and in the daily scheduled run, which both select every job")
# The one `on:` a workflow this rule reads beyond ci.yaml may declare, and the directory and the
# two suffixes GitHub reads it in, which this rule and the merge-group rule at the foot of this
# module both walk.
WORKFLOW_CALL = "workflow_call"
WORKFLOW_DIR = ".github/workflows"
WORKFLOW_SUFFIXES = (".yaml", ".yml")


_PRELOADED_WORKFLOWS: dict | None = None


@cache
def _read_directory_workflows() -> dict:
    try:
        paths = sorted(p for p in (REPO / WORKFLOW_DIR).iterdir() if p.suffix in WORKFLOW_SUFFIXES)
    except Exception as exc:
        raise RepositoryInputError(WORKFLOW_DIR, exc) from exc
    return {f"{WORKFLOW_DIR}/{path.name}": load_workflow(path) for path in paths}


def directory_workflows() -> dict:
    """Every workflow of this repository, as {its repository-relative path: the parsed document},
    in path order. The five rules that walk the directory - the push-condition rule (through
    ci_only_documents), the cache rule, the merge-group rule, the report rule
    (check_report_steps) and the results-workflow rule (check_ci_results_workflow) - read this
    one answer: parsing each file for each of them is a second read of every workflow in the
    repository. When check() is given pre-parsed documents from check-workflow-files.sh, those are
    reused directly without re-parsing from disk."""
    if _PRELOADED_WORKFLOWS is not None:
        return _PRELOADED_WORKFLOWS
    return _read_directory_workflows()

def ci_only_documents(documents: dict) -> dict:
    """Of the document set, the files whose every run is a run of ci.yaml: ci.yaml itself, and
    each workflow it calls that no other workflow of this repository calls and whose `on:`
    declares workflow_call and nothing else.

    The rule below is about conditions that decide nothing because the workflow they are in has no
    push trigger, and that reason carries to a called file only when ci.yaml is the only way
    into it. A reusable workflow runs inside its caller's run and under its caller's event, so a
    file two workflows call is live under each caller's events, and a file with a trigger of its
    own has runs no caller starts at all. Both cases are in this repository today:
    .github/workflows/docs-site.yaml is called by docs-pages.yaml as well, which runs on a push
    to main, and docs-site.yaml's cache save step carries `github.event_name == 'push'` for that
    caller; .github/workflows/worker-image.yaml is called by release.yaml twice. The
    .github/workflows/ci-job-*.yaml files, which hold the steps of one ci.yaml job each, are the
    other case: nothing else calls them and they run on workflow_call alone, so a push condition
    in one of them decides nothing, as in ci.yaml."""
    called_elsewhere: set = set()
    for path, document in directory_workflows().items():
        if path != WORKFLOW:
            called_elsewhere |= set(called_workflows(document))
    return {path: document for path, document in documents.items()
            if path == WORKFLOW
            or (path not in called_elsewhere and set(events(document)) == {WORKFLOW_CALL})}


def check_push_conditions(documents: dict, problems: list) -> None:
    """A job or a step of ci.yaml, or of a workflow only ci.yaml calls, gated on a push event,
    or on github.ref being a branch ref, is refused. A push condition decides nothing: the
    workflow has no push trigger. A github.ref one decides nothing on a pull request or
    in the queue, where github.ref is the pull request's merge ref or the queue's own branch and
    never the ref the comparison names; on a dispatch, of a branch or a tag, and on the daily
    scheduled run, the changes job's ref step, whose shell test reads case, is what an if: reads
    to tell whether the run is of main (the comment above). Dead code
    that reads as live is worse than none - a step held back by `if: github.event_name ==
    'push'` runs in no run of this workflow while its text says it runs on main - so a later pull
    request may not bring one back. Read off the if: text, one comparison at a time: a committer
    who writes the same test as a function call is the review's to catch. Which files it reads,
    and why it is not every file ci.yaml calls, is ci_only_documents above; each refusal names
    the file the condition is in."""
    for path, document in ci_only_documents(documents).items():
        for job_id, job in (document.get("jobs") or {}).items():
            job = job or {}
            refs = conditions(job)
            for step, condition in refs:
                for found in dict.fromkeys(m.group(0) for m in PUSH_CONDITION.finditer(condition)):
                    where = where_if(job_id, step)
                    runs = (f"{WORKFLOW} runs" if path == WORKFLOW
                            else f"{path} runs only as part of {WORKFLOW}, which runs")
                    if PUSH_EVENT.fullmatch(found):
                        why = f"{runs} on no push"
                    else:
                        why = (f"{runs} on a pull request and in the merge queue, where github.ref is a "
                               f"merge ref or the queue's branch and never the ref the comparison names, and "
                               f"on a dispatch and the daily scheduled run, where whether the run is of main "
                               f"is read by the changes job's ref step, whose shell test reads case where "
                               f"`==` does not")
                    problems.append(error(path, f"{where} has `if: {squash(condition)}`, which tests "
                                                f"`{found}`: {why}; {PUSH_INSTEAD}"))


# ------------------------------------------------------- the re-run of a merge-group run
# A group is tested once, so every job of a re-run attempt of a merge-group run must skip. The
# term that does it is a job's own: `gh run rerun --failed` leaves out a `changes` that
# succeeded and hands the attempt that job's outputs again, so an `if:` testing only
# `needs.changes.outputs.<x>` runs the job in full on an attempt the group has no use for, and
# its report step posts a ci-ok on the dead group's head. A job that runs on merge_group alone
# (`cancel-started` and `worker-image`) needs only the attempt half, so each job is asked for one
# term and never for both.
#
# A job named for a required check (REQUIRED_CHECKS) is asked for neither, and refused one,
# because a skip is no safe outcome for it: a job an `if:` holds back is skipped, and a skipped
# job's check run is a passing required check, so the term that saves every other job from a dead
# group would hand that group the check it merges on, concluded by nothing. Each of those jobs
# runs on every attempt and refuses an attempt above the first in a step, which fails and makes
# the check a failure; .github/ci-notes/ci.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own
# and .github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step say so.
# A MERGE_GROUP_CHECKS job is the exception, held as a merge-group-only job is: its name is an
# expression that is the required check only where a group's first attempt runs it
# (workflow_paths.MERGE_GROUP_CHECK_IF), so a skip posts that expression's text and no check of
# the required name, and a re-run attempt leaves the first attempt's check standing.
RERUN_GUARD = ("(github.event_name != 'merge_group' || github.run_attempt == '1')",
               re.compile(r"\(\s*github\.event_name\s*!=\s*'merge_group'\s*\|\|"
                          r"\s*github\.run_attempt\s*==\s*'1'\s*\)"))
MERGE_GROUP_ONLY = re.compile(r"github\.event_name\s*==\s*'merge_group'")
ATTEMPT_ONE = re.compile(r"github\.run_attempt\s*==\s*'1'")


def check_rerun_guard(document: dict, problems: list) -> None:
    """Each job of ci.yaml but the REQUIRED_CHECKS ones must hold, in its own `if:`, the term that
    skips it on a re-run attempt of a merge-group run: the disjunction RERUN_GUARD names, or, for a
    merge-group-only job, `github.run_attempt == '1'`. A job that runs only where the run selects as
    a pull request holds it too, though no merge group selects so: the term costs nothing there.
    A job named for a required check must hold neither, for the reason above: its skip is a passing
    required check. Read off the if: text, as check_push_conditions is: the same test written
    another way is the review's to catch.

    It reads ci.yaml alone, and no workflow ci.yaml calls: the `if:` this rule is about is the
    caller job's, which stays in ci.yaml whatever file holds that job's steps, and a called
    file's own jobs run or skip with the caller that started them."""
    wanted, found = RERUN_GUARD
    for job_id, job in (document.get("jobs") or {}).items():
        condition = str((job or {}).get("if", ""))
        if job_id in REQUIRED_CHECKS and job_id not in MERGE_GROUP_CHECKS:
            if found.search(condition) or ATTEMPT_ONE.search(condition):
                problems.append(error(WORKFLOW, f"job {job_id} is named for a check main's ruleset "
                                                f"requires and its if: holds a term that skips it on a re-run attempt of a "
                                                f"merge-group run: a skipped job's check run is a passing required check, so that "
                                                f"attempt would merge on {job_id} concluded by nothing; drop the term and refuse "
                                                f"the attempt in a step of the job instead"))
            continue
        if found.search(condition):
            continue
        if MERGE_GROUP_ONLY.search(condition):
            if not ATTEMPT_ONE.search(condition):
                problems.append(error(WORKFLOW, f"job {job_id} runs on merge_group and its if: has no "
                                                f"`github.run_attempt == '1'`, so a re-run attempt of a merge-group run runs it "
                                                f"again on a group that is tested already"))
            continue
        problems.append(error(WORKFLOW, f"job {job_id}'s if: has no `{wanted}`, so a re-run attempt of a "
                                        f"merge-group run runs it again on a group that is tested already; `gh run rerun --failed` "
                                        f"does not re-run the `changes` that succeeded, so no job may lean on that job's skip for "
                                        f"this"))


# ---------------------------------------------------------------- the cache round trip
# The one suffix a save of a fill workflow may add to its restores' key: the commit the fill built.
# A family saved under it is filled again on every push, each entry under a key of its own, and a
# restore of the bare key takes the newest of them by prefix.
COMMIT_SUFFIX = "-${{ github.sha }}"
# A save's key that is the key a restore step of its job computed, as actions/cache/restore gives
# it in its cache-primary-key output: the key as that step evaluated it, before the build ran.
COMPUTED_KEY = re.compile(r"\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.cache-primary-key\s*\}\}")


def cache_family(key: str) -> str:
    """The family a cache key names: its text up to the first expression - the Go version the
    entry is keyed on - without the separator that joins the two."""
    return key.split("${{")[0].strip().rstrip("-")


def path_lines(value) -> list:
    """A cache step's path:, as the ordered list of directories it names."""
    return [line.strip() for line in str(value).splitlines() if line.strip()]


# The actions that restore a cache entry, and those that save one: actions/cache restores, and
# registers a post-job save. Every reader of restores and saves below takes its action from these.
RESTORE_ACTIONS = ("actions/cache/restore", "actions/cache")
SAVE_ACTIONS = ("actions/cache/save", "actions/cache")


def job_cache_steps(job: dict, action: str) -> list:
    """Every cache step of one job that restores (`restore`, RESTORE_ACTIONS) or saves (`save`,
    SAVE_ACTIONS), as (its family, its with:); actions/cache is one of each."""
    actions = RESTORE_ACTIONS if action == "restore" else SAVE_ACTIONS
    return [(cache_family(str((step.get("with") or {}).get("key", ""))), step.get("with") or {})
            for step in ((job or {}).get("steps") or [])
            if str((step or {}).get("uses", "")).split("@")[0] in actions]


def cache_steps(document: dict, action: str, path: str) -> list:
    """Every expanded step of a workflow that restores or saves, as job_cache_steps reads `action`
    (actions/cache is one of each), as (its job, its family, its with:)."""
    return [(job_id, family, given)
            for _, job_id, job in cache_jobs({path: document})
            for family, given in job_cache_steps(job, action)]


# The composite actions of this repository, whose steps a job runs as its own.
ACTIONS_DIR = ".github/actions"
# The one expression of a composite action's restore that action_restores resolves for a call of
# the action: a whole `${{ inputs.<name> }}`, read in any case as GitHub reads a context and an
# input's name (`${{ INPUTS.Job }}` is the input job), which takes the value input_values gives that
# input in the call. Every other expression keeps its text: `${{ runner.os }}` and
# `${{ github.sha }}` read alike in the job that calls the action and in the fill that saves its
# entry.
INPUT_EXPRESSION = re.compile(r"\$\{\{\s*inputs\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}", re.I)
# The inputs context in an expression, in any case and spelling GitHub reads (`inputs['job']`,
# `format('{0}', inputs.job)`); a name inside a quote, or after a dot, is none. One left after
# action_restores' resolution reads an input that has no value in the call, or reads it in an
# expression this check does not evaluate.
INPUT_READ = re.compile(r"(?<![\w.'\"-])inputs(?![\w-])", re.I)


@cache
def local_actions() -> dict:
    directory = REPO / ACTIONS_DIR
    if not directory.is_dir():
        return {}
    loaded = {path.relative_to(REPO).as_posix(): load_repository_yaml(path)
              for path in sorted(directory.glob("*/action.y*ml"))}
    return {path: action if isinstance(action, dict) else {} for path, action in loaded.items()}


@cache
def cache_action_dirs() -> set[str]:
    """The local composite actions whose own steps use actions/cache."""
    return {
        action_path.rsplit("/", 1)[0]
        for action_path, action in local_actions().items()
        if any(str((inner or {}).get("uses", "")).split("@")[0] in RESTORE_ACTIONS + SAVE_ACTIONS
               for inner in ((action.get("runs") or {}).get("steps") or []))
    }


def save_key(step: dict, steps: list) -> str | None:
    """The key a save (SAVE_ACTIONS) among `steps` writes: its own key's text, or under
    `steps.<id>.outputs.cache-primary-key` (COMPUTED_KEY) the key of the actions/cache/restore of
    `steps` with that id, the one cache action whose outputs hold cache-primary-key (actions/cache
    declares cache-hit alone); None where no such step is, as for another job's output."""
    key = str((step.get("with") or {}).get("key", "")).strip()
    named = COMPUTED_KEY.fullmatch(key)
    if not named:
        return key
    restore = next((s for s in steps if str((s or {}).get("id", "")) == named.group(1)
                    and str((s or {}).get("uses", "")).split("@")[0] == "actions/cache/restore"), None)
    return None if restore is None else str((restore.get("with") or {}).get("key", "")).strip()


def save_families(steps: list, where: str) -> tuple:
    """(The families the saves (SAVE_ACTIONS) among `steps` write, the saves among them whose
    family cannot be read), for one job or one composite action, `where` naming it. A save's key is
    save_key's; one under a computed key that names no actions/cache/restore of those steps cannot
    be read, nor can a key whose text starts with an expression. A key's hashFiles() is read like
    any other expression after the family's text."""
    families, unread = set(), []
    for step in steps:
        if str((step or {}).get("uses", "")).split("@")[0] not in SAVE_ACTIONS:
            continue
        key = save_key(step, steps)
        if key is None:
            unread.append(f"the save of {where} under `{str((step.get('with') or {}).get('key', '')).strip()}`, "
                          f"which names no actions/cache/restore of its steps")
            continue
        family = cache_family(key)
        if family:
            families.add(family)
        else:
            unread.append(f"the save of {where} under `{key}`, whose key starts with an expression")
    return families, unread


def restores_of(documents: dict) -> dict:
    """Every restore of the given workflows, as family -> [(where it is, its with:)]. Given the
    document set workflow_documents loads - ci.yaml, and each local workflow one of its jobs calls:
    dispatch-browser.yaml's binaries job restores go-browser-binaries, and its multiprocess,
    embedder and visual jobs go-envoy and go-envoy-test, for ci.yaml's dispatch-browser job - it
    is every restore of ci.yaml's run;
    paired against ci.yaml alone, a save that only a called workflow restores would read as a fill
    nobody wants. Given the rest of the directory, it is the restores of the release builds and
    the other workflows. The set holds each file once however many of ci.yaml's jobs name it, so
    each restore is taken once."""
    restores = defaultdict(list)
    for path, job_id, job in cache_jobs(documents):
        for family, given in job_cache_steps(job, "restore"):
            restores[family].append((f"job {job_id} of {path}", given))
    return restores


# A cache path's root that a GitHub runner gives a `container:` job's steps as another directory
# than a bare job's: runner.temp and github.workspace are under the runner's work directory, which
# the runner rewrites in every environment value of a container step, the action's INPUT_PATH among
# them, to /__w (actions/runner Handler.cs AddInputsToEnvironment, StepHost.cs
# TranslateToContainerPath, ContainerInfo.cs's path mappings), and ~ is the container's own home,
# /github/home (ContainerOperationProvider.cs). actions/cache hashes the path as the step gets it
# into the entry's version (actions/toolkit cacheUtils.ts getCacheVersion), and unpacks the entry
# relative to the workspace, so the first two miss in a container every entry a bare job saved, and
# the third unpacks where the container job does not read it.
RUNNER_REWRITTEN = re.compile(r"(\$\{\{\s*(runner\.temp|github\.workspace)\s*\}\}|~)(/|$)")


def container_restores(workflows: dict) -> dict:
    """Every restore that runs in a job with a `container:`, as family -> [(where it is, its
    with:)]: the job's own actions/cache/restore steps, and those of each composite action of this
    repository that the job uses (dispatch-browser.yaml's shard and alone jobs run setup-bazel's)."""
    restores = defaultdict(list)
    for path, job_id, job in cache_jobs(workflows):
        if job.get("container") is not None:
            for family, given in job_cache_steps(job, "restore"):
                restores[family].append((f"job {job_id} of {path}", given))
    for family, calls in action_restores(workflows).items():
        for path, job_id, action, given in calls:
            if ((workflows[path].get("jobs") or {}).get(job_id) or {}).get("container") is not None:
                restores[family].append((f"action {action} in job {job_id} of {path}", given))
    return restores


def input_values(action: dict, call: dict) -> dict:
    """The value, as text, of each input a composite action (its parsed action file) declares, in
    one call of it (the step that uses it), keyed by the input's name in lower case, since GitHub
    reads an input's name in any case: the scalar the call's with: gives the input, or for an
    input the call leaves out, the scalar the action declares as its default. An input with
    neither, or whose value is null, a mapping or a list, takes no value here."""
    given = call.get("with") if isinstance(call.get("with"), dict) else {}
    given = {str(name).lower(): value for name, value in given.items()}
    declared = action.get("inputs") if isinstance(action.get("inputs"), dict) else {}
    values = {}
    for declared_name, spec in declared.items():
        name = str(declared_name).lower()
        if name in given:
            value = given[name]
        else:
            value = spec.get("default") if isinstance(spec, dict) else None
        if isinstance(value, (str, bool, int, float)):
            values[name] = str(value).lower() if isinstance(value, bool) else str(value)
    return values


def resolved(text: str, values: dict) -> str:
    """text with each `${{ inputs.<name> }}` (INPUT_EXPRESSION) whose input takes a value in
    `values` replaced by its GitHub text, the name read in any case; an unknown input stays as
    written so the cache-key refusal can name it."""
    return INPUT_EXPRESSION.sub(lambda read: text_of(values[read.group(1).lower()])
                                if read.group(1).lower() in values else read.group(0), text)

# Only the two read-only verbs of the existing fill producer can supply a dynamic cache matrix.
# Its units reader also supplies the selector; this check never derives a second list of jobs.
CACHE_MATRIX_PROGRAM = "bazel/cache-fill.sh"
UNIT_PROGRAM = "bazel/bazel-select.sh"
MATRIX_READ = re.compile(r"(?<![\w.'\"-])matrix(?![\w-])", re.I)


@cache
def cache_matrix_output(verb: str) -> list:
    try:
        done = subprocess.run(["bash", CACHE_MATRIX_PROGRAM, verb], cwd=REPO,
                              capture_output=True, text=True, check=True)
        rows = json.loads(done.stdout)
        if not isinstance(rows, list) or not all(isinstance(row, dict) for row in rows):
            raise ValueError(f"{verb} printed no JSON array of matrix objects")
        return rows
    except (OSError, subprocess.CalledProcessError, ValueError) as failure:
        detail = failure.stderr if isinstance(failure, subprocess.CalledProcessError) else str(failure)
        raise RepositoryInputError(CACHE_MATRIX_PROGRAM, ValueError(f"{verb}: {detail}")) from failure


def cache_matrix_include(document: dict, expression: str):
    """Resolve a known fill producer; other runtime outputs remain explicitly unknown."""
    read = re.fullmatch(r"\$\{\{\s*fromJSON\(needs\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\)\s*\}\}",
                        expression, re.I)
    if read:
        source = (document.get("jobs") or {}).get(read.group(1)) or {}
        output = str((source.get("outputs") or {}).get(read.group(2), ""))
        step_read = re.fullmatch(r"\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\s*\}\}", output)
        if step_read:
            producers = [step for step in source.get("steps") or [] if step.get("id") == step_read.group(1)]
            if len(producers) == 1:
                lines = script_lines(str(producers[0].get("run", "")))
                for verb in ("matrix", "platforms"):
                    if f'echo "{step_read.group(2)}=$({CACHE_MATRIX_PROGRAM} {verb})" >> "$GITHUB_OUTPUT"' in lines:
                        return cache_matrix_output(verb)
    return Unknown(f"cache matrix include {expression!r} has no statically known output-producing step")


def cache_matrix_rows(document: dict, job: dict, inputs: dict) -> list:
    """Resolve each matrix part independently, using the fill producer for its dynamic include.
    The include is read as resolved_matrix reads every part, as GitHub reads a job's strategy.
    No job's event or changed targets are evaluated here."""
    matrix = (job.get("strategy") or {}).get("matrix", {})
    evaluator = Evaluator({"inputs": inputs}, strategy=True)
    try:
        if isinstance(matrix, dict) and isinstance(matrix.get("include"), str):
            included = matrix["include"]
            try:
                included = interpolate(included, evaluator)
            except Unresolved:
                included = cache_matrix_include(document, included)
            matrix = {**matrix, "include": included}
        rows, _ = resolved_matrix(matrix, evaluator)
        return rows
    except Refused as failure:
        raise RepositoryInputError(CACHE_MATRIX_PROGRAM, failure) from failure


def workflow_cache_inputs(path: str, seen: tuple = ()) -> list:
    """Each call's known typed inputs. Unknown inputs stay absent for the cache-key refusal."""
    if path in seen:
        raise RepositoryInputError(CACHE_MATRIX_PROGRAM, ValueError(f"recursive workflow calls through {path}"))
    workflows = directory_workflows()
    document = workflows.get(path) or {}
    calls = []
    for caller_path, caller in workflows.items():
        for job in (caller.get("jobs") or {}).values():
            if str((job or {}).get("uses", "")).removeprefix("./") != path:
                continue
            for values in workflow_cache_inputs(caller_path, (*seen, path)):
                calls.append({name.lower(): value for name, value in
                              workflow_inputs(document, job.get("with") or {}, {"inputs": values}).items()})
    return calls or [{name.lower(): value for name, value in workflow_inputs(document, {}, {}).items()}]


@cache
def unit_answer() -> dict:
    """`bazel/bazel-select.sh units` over the tree, parsed: {caller: {unit: its legs, patterns and
    runs}}. Rules 14 and 20 read this one answer. A workflow fixture with no unit declares no
    dependency on that producer, and reads as declaring no unit."""
    if not any(any(str(key) == "BAZEL_UNIT" or str(key).startswith("BAZEL_UNIT_")
                   for key in ((job or {}).get("env") or {}))
               for document in directory_workflows().values()
               for job in (document.get("jobs") or {}).values()):
        return {}
    try:
        done = subprocess.run(["bash", UNIT_PROGRAM, "units"], cwd=REPO,
                              capture_output=True, text=True, check=True)
        units = json.loads(done.stdout)
        if not isinstance(units, dict) or not all(isinstance(by_unit, dict) for by_unit in units.values()):
            raise ValueError("units printed no JSON object of callers' units")
        return units
    except (OSError, subprocess.CalledProcessError, ValueError) as failure:
        detail = failure.stderr if isinstance(failure, subprocess.CalledProcessError) else str(failure)
        raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"units: {detail}")) from failure


@cache
def cache_unit_runs() -> dict:
    """The unit reader's concrete run shapes, including each evaluated setup-bazel call."""
    try:
        found = defaultdict(list)
        for by_unit in unit_answer().values():
            for unit in by_unit.values():
                for run in unit["runs"]:
                    if not isinstance(run.get("matrix"), dict) or not isinstance(run.get("setup_bazel_calls"), list):
                        raise ValueError("a unit run lacks matrix or setup_bazel_calls")
                    key = run["workflow"], run["job"]
                    if run not in found[key]:
                        found[key].append(run)
        return found
    except (ValueError, KeyError, TypeError, AttributeError) as failure:
        raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"units: {failure}")) from failure


def cache_text(value, inputs: dict, matrix):
    """Resolve known input and matrix tokens, returning the text and unknown matrix reads.
    Resolving each token independently preserves a known family before an unknown key suffix."""
    unread = []
    text = resolved(text_of(value), inputs)

    def matrix_value(span):
        start, body_start, body_end, end = span
        expression = text[start:end]
        if not MATRIX_READ.search(text[body_start:body_end]):
            return expression
        try:
            return text_of(interpolate(expression, Evaluator({"matrix": matrix})))
        except Unresolved as failure:
            unread.append(failure)
            return expression

    return substitute_embedded(text, matrix_value), unread



def cache_condition_runs(holder: dict, values: dict) -> bool:
    """Skip only conditions proved false from the action's inputs.

    A leading false input conjunct still disables a restore when later conjuncts read GitHub
    fields unavailable to this static reader. Never apply that shortcut across an OR."""
    try:
        condition = one_line(str(holder.get("if", ""))).removeprefix("${{").removesuffix("}}").strip()
        if "||" not in condition:
            while match := re.fullmatch(r"(inputs\.[\w-]+\s*(?:==|!=)\s*'(?:[^']|'')*')\s*&&\s*(.+)", condition, re.I):
                if not runs({"if": match[1]}, Evaluator({"inputs": values}), "cache input gate"):
                    return False
                condition = match[2]
        return runs(holder, Evaluator({"inputs": values}), "cache reader")
    except Refused:
        return True


def cache_relevant(step: dict, path: str, values: dict, *, by_matrix: bool = True) -> bool:
    """Whether a step's inputs need resolving before cache families can be compared. With
    by_matrix, a restore whose key reads a matrix property is relevant too: the matrix's values
    can give it a family its text does not name."""
    used = str(step.get("uses", ""))
    if used.removeprefix("./").rstrip("/") in cache_action_dirs():
        return True
    action_name = used.split("@")[0]
    if action_name in SAVE_ACTIONS:
        return True
    if action_name in RESTORE_ACTIONS:
        key = resolved(str((step.get("with") or {}).get("key", "")), values)
        return (path in CACHE_WORKFLOWS or bool(cache_family(key))
                or by_matrix and any(MATRIX_READ.search(key[body_start:body_end])
                                     for _, body_start, body_end, _ in embedded_expressions(key)))
    return False


def matrix_needed(steps: list, values: dict) -> bool:
    """Whether any of these steps' inputs reads a matrix property."""
    for step in steps:
        for value in (step.get("with") or {}).values():
            text = resolved(str(value), values)
            if any(MATRIX_READ.search(text[body_start:body_end])
                   for _, body_start, body_end, _ in embedded_expressions(text)):
                return True
    return False


def cache_setup_steps(steps: list, native, path: str, job_id: str) -> list:
    """A job's steps, each a mapping, with each setup-bazel step given the job and restore switches
    of the unit run's next evaluated call, as that run sets Bazel up. With no unit run the steps
    keep their inputs. A call that is missing or incomplete, or one no step takes, is refused."""
    setup_calls = iter(native["setup_bazel_calls"]) if native is not None else None
    shaped = []
    for step in steps:
        step = step or {}
        if str(step.get("uses", "")).removeprefix("./") == ".github/actions/setup-bazel" and setup_calls is not None:
            call = next(setup_calls, None)
            if (call is None or "job" not in call
                    or not all(isinstance(call.get(flag), bool)
                               for flag in ("restore_cache", "restore_disk_cache"))):
                raise RepositoryInputError(UNIT_PROGRAM,
                                           ValueError(f"{path} job {job_id}: incomplete setup_bazel_calls"))
            step = {**step, "with": {**(step.get("with") or {}), "job": call["job"],
                                    "restore-cache": input_enabled(call["restore_cache"]),
                                    "restore-disk-cache": input_enabled(call["restore_disk_cache"])}}
        shaped.append(step)
    if setup_calls is not None and next(setup_calls, None) is not None:
        raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"{path} job {job_id}: extra setup_bazel_calls"))
    return shaped


def cache_rows(native, document: dict, job: dict, relevant: list, values: dict) -> list:
    """The matrix rows a run's cache inputs are read in. A unit run gives its own row, with an
    Unknown for each axis the unit reader left unresolved and the row does not hold, or one Unknown
    row when it left the whole matrix unresolved. A job with no unit run reads its strategy only
    when a relevant step reads a matrix property, and otherwise runs once with no matrix."""
    if native is not None:
        runtime = native.get("unresolved_matrix") or {}
        return [Unknown(str(runtime["matrix"]))] if "matrix" in runtime else [
            {**native["matrix"], **{key: Unknown(f"matrix.{key} cannot be resolved: {raw}")
                                    for key, raw in runtime.items()
                                    if key not in ("include", "exclude") and key not in native["matrix"]}}]
    return cache_matrix_rows(document, job, values) if matrix_needed(relevant, values) else [{}]


def cache_row_steps(steps: list, relevant: list, row, path: str, job_id: str, values: dict) -> list:
    """The steps as one matrix row runs them: each relevant step's inputs resolved by cache_text,
    every other step as it is. A refused input, or an unread one of a step that stays cache-relevant
    without its matrix reads, is refused."""
    expanded = []
    for step in steps:
        if step not in relevant:
            expanded.append(step)
            continue
        try:
            given, unread = {}, []
            for name, value in (step.get("with") or {}).items():
                given[name], unknown = cache_text(value, values, row)
                unread.extend(unknown)
        except Refused as failure:
            raise RepositoryInputError(CACHE_MATRIX_PROGRAM,
                                       ValueError(f"{path} job {job_id}: {failure}")) from failure
        step = {**step, "with": given}
        if unread and cache_relevant(step, path, values, by_matrix=False):
            raise RepositoryInputError(CACHE_MATRIX_PROGRAM,
                                       ValueError(f"{path} job {job_id} step {step_label(step)!r}: "
                                                  f"cannot resolve cache inputs: {unread[0]}"))
        # Only a wholly runtime-selected family remains unread. A known
        # family, save or cache action must resolve every matrix input.
        expanded.append(step)
    return expanded


def cache_jobs(documents: dict):
    """Jobs with each call's inputs and cache-relevant matrix properties resolved. Other
    expressions keep their text, so a runner's key still pairs with the fill on that runner."""
    unit_runs = cache_unit_runs()
    for path, document in documents.items():
        for values in workflow_cache_inputs(path):
            for job_id, job in (document.get("jobs") or {}).items():
                job = job or {}
                if not cache_condition_runs(job, values):
                    continue
                steps = job.get("steps") or []
                for native in unit_runs.get((path, job_id), [None]):
                    shaped = cache_setup_steps(steps, native, path, job_id)
                    relevant = [step for step in shaped if cache_relevant(step, path, values)]
                    for row in cache_rows(native, document, job, relevant, values):
                        expanded = cache_row_steps(shaped, relevant, row, path, job_id, values)
                        yield path, job_id, {**job, "steps": expanded}


def action_restores(documents: dict) -> dict:
    """Every restore of a composite action of this repository, once for each step of a job of the
    given workflows that uses the action, as family -> [(the workflow, the job, the action, the
    restore's with: as that call runs it)]: setup-bazel's bazel-repository and bazel-disk for each
    job that sets Bazel up, and architecture-check's and spec-check's for the steps that run them.
    In a call's key and paths each `${{ inputs.<name> }}` (INPUT_EXPRESSION) is the value
    input_values gives that input in the call, and every other expression is kept as text, so lint's
    call (`job: lint`) restores bazel-disk under `bazel-disk-${{ runner.os }}-${{ runner.arch }}-[lint]`;
    the family is read from that key. An input that has no such value is left as it is written, for
    check_action_restores to refuse. An action another action uses is not followed."""
    actions = {path.rsplit("/", 1)[0]: (path, action) for path, action in local_actions().items()}
    restores = defaultdict(list)
    for path, job_id, job in cache_jobs(documents):
        for call in job.get("steps") or []:
            used = str((call or {}).get("uses", "")).removeprefix("./").rstrip("/")
            if used not in actions:
                continue
            action_path, action = actions[used]
            values = input_values(action, call)
            for step in ((action.get("runs") or {}).get("steps") or []):
                if (str((step or {}).get("uses", "")).split("@")[0] not in RESTORE_ACTIONS
                        or not cache_condition_runs(step, values)):
                    continue
                given = step.get("with") or {}
                run = {**given, "key": resolved(str(given.get("key", "")), values),
                       "path": resolved(str(given.get("path", "")), values)}
                family = cache_family(run["key"])
                if family:
                    restores[family].append((path, job_id, action_path, run))
    return restores


def saves_of(caches: dict, where: str, problems: list) -> list:
    """Every save of the fill workflow `where`, as (its job, its family, its key as its restores
    write it, its with:). A save under COMPUTED_KEY of a restore step of its own job takes that step's key text,
    the key the restore computed before the build; a save naming any other step is refused, and
    so is a save whose own key holds hashFiles(): the save evaluates it after the build, and the
    build can change the files it hashes (a go command may add the checksums it fetched to go.sum
    or go.work.sum), so the key it saves under need not be the one the restores ask for. On the
    repository, go-envoy-infra's save hashed its module files again and every push missed its
    lookup (run 45088325195: lookup ...-85ddfce1..., save ...-f2bbc22a...)."""
    saves = []
    for _, job_id, job in cache_jobs({where: caches}):
        steps = job.get("steps") or []
        for step in steps:
            if str((step or {}).get("uses", "")).split("@")[0] not in SAVE_ACTIONS:
                continue
            given = step.get("with") or {}
            key = str(given.get("key", "")).rstrip()
            if "hashFiles(" in key:
                problems.append(error(where, f"job {job_id} saves under `{key}`, which holds hashFiles(): the "
                                             f"save evaluates it after the build, which can change a file it hashes, "
                                             f"so the entry can land under a key no restore asks for; save under "
                                             f"the key the lookup computed, `${{{{ steps.<id>.outputs.cache-primary-key }}}}`"))
                continue
            computed = key
            key = save_key(step, steps)
            if key is None:
                problems.append(error(where, f"job {job_id} saves under `{computed}`, but no "
                                             f"actions/cache/restore of that job has the id "
                                             f"{COMPUTED_KEY.fullmatch(computed.strip()).group(1)}, "
                                             f"so nothing says which key the entry lands under"))
                continue
            key = key.rstrip()
            saves.append((job_id, cache_family(key), key, given))
    return saves


def check_cache_round_trip(documents: dict, problems: list) -> None:
    """The fill workflows (CACHE_WORKFLOWS: ci-caches.yaml, and ci-caches-changes.yaml, which fills
    the changes job's changes-git entry in a concurrency group of its own) fill on a push to main the entries
    ci.yaml's run restores - its own jobs' restores, and those of the local workflows they call -
    so each family's save must carry
    exactly the key and the paths its restores name, or for the key, that key followed by
    COMMIT_SUFFIX: a key or a path that drifts apart makes every restore miss, and nothing fails -
    each job just rebuilds from nothing what the fill already built. A save under the key and the
    commit is a fill made again on every push: no entry then carries the restores' key itself, and
    GitHub gives each restore the newest entry whose key starts with it; any other suffix is
    drift, a restore key that itself names the commit is drift, and one family saved both ways is
    refused, in one fill workflow or across two, since its entry under the bare key would win every
    restore. A save's key is its own
    text, or the text of the restore step of its job whose computed key it names (saves_of says
    why a hashFiles() of its own is refused). A family is the key's text up to its first
    expression, and it is what
    pairs a save with the restores to hold it to; the keys are compared as text and the paths as
    the ordered lists of lines they name. A family ci.yaml restores that no fill workflow saves is
    no fault when another workflow of the directory saves it: docs-site.yaml saves go-docs.
    A family no save writes is one: its restore misses on every run and nothing fails, as a
    restore whose family name is misspelled does (`go-envoy-tests-` for go-envoy-test), so every
    restore of the directory names a family some save writes: a workflow's own, and each restore of
    a composite action of .github/actions that a step of a workflow's job uses, as that call runs it
    (action_restores). The saves read for it are those of every workflow and of every composite
    action of .github/actions (save_families says how a key's family is read). A save whose family
    cannot be read leaves the refusal unable to say that
    no save writes the family, so the refusal then names each such save rather than saying none
    exists. The other way round is one too, a family nothing restores being a fill nobody reads.

    A fill workflow's own restores of a family it saves under the commit are what the fill builds
    on, and have one shape: no lookup-only at all (an expression can evaluate to true), so the
    newest entry downloads, and exactly its key followed by `-` as restore-keys, which no entry of
    another Go version starts with. Every other restore of a fill workflow is a lookup, which must
    be `lookup-only: true` with no
    restore-keys: the question it asks is whether that exact key is already there, the entry it
    would download is read by nothing in that workflow, and a prefix hit would answer for an older
    key and skip the build that fills this one. A fill workflow that is not in the repository saves
    nothing, and so has nothing to hold. Every refusal of a save or of a fill's restore names the
    fill workflow it is in.

    The restores are collected from every document of the set, ci.yaml and each workflow its
    jobs call, since a job that gives its steps to a called file takes its restore there with
    them and the entry it reads is the same one; each refusal names the file the restore is in.

    The key and the paths are held for every other workflow of the directory too: a release
    build (release.yaml's go-daemon, release-envoy-infra.yaml's go-envoy-infra), the nightly
    browser re-record (go-envoy) and the fill workflows' own restores read the entries they fill,
    and a restore there that drifts from the save misses as silently as one of ci.yaml's. Only
    the existence check above stays ci.yaml's: a fill is for ci.yaml's run, so a family only
    another workflow restores is still a fill ci.yaml does not read. A family a composite action
    restores for a job of ci.yaml's run counts as read there. Each call of such an action, in
    ci.yaml's run or in another workflow, is held to the fill workflows' saves of the family by its
    own key and paths, as its inputs make them (action_restores, check_action_restores).

    A family a job without a `container:` saves and a job with one restores (container_restores:
    its own restore, or a composite action's it uses, in any workflow of the directory) names no
    path under runner.temp, github.workspace or ~ (RUNNER_REWRITTEN): the runner gives the
    container job's steps those as other paths than the saving job's, so the entry's version or
    the directory it unpacks into differs, and the restore never brings back what the fill saved.
    Setup-bazel's shared caches use the same absolute path in bare and container jobs.

    Outside the fill workflows, a save of the Bazel disk cache, recognised by its key's family
    (bazel-disk) or by a path the fills' own Bazel disk saves name, must admit only a pull request
    from this repository, and a save whose key cannot be read is refused, since it may be one
    (check_pr_disk_cache_saves)."""
    workflows = directory_workflows()
    fills = {path: workflows[path] for path in CACHE_WORKFLOWS if path in workflows}
    if not fills:
        return
    others = {path: document for path, document in directory_workflows().items() if path not in documents}
    restores = restores_of(documents)
    read_by_actions = action_restores(documents)
    elsewhere = restores_of(others)
    # Each call's restores of a composite action, by family: ci.yaml's run's, then every other
    # workflow's.
    action_calls = defaultdict(list)
    for family, calls in (*read_by_actions.items(), *action_restores(others).items()):
        action_calls[family] += calls
    in_containers = container_restores({**directory_workflows(), **documents})
    per_file = {where: saves_of(caches, where, problems) for where, caches in fills.items()}
    saves = [(where, *save) for where, file_saves in per_file.items() for save in file_saves]
    saved_anywhere, unread = set(), []
    restored_families = []
    for path, job_id, job in cache_jobs({**directory_workflows(), **documents}):
        families, missed = save_families(job.get("steps") or [], f"job {job_id} of {path}")
        saved_anywhere |= families
        unread += missed
        restored_families.extend((path, job_id, family) for family, _ in job_cache_steps(job, "restore"))
    for path, action in local_actions().items():
        families, missed = save_families(((action.get("runs") or {}).get("steps")) or [], path)
        saved_anywhere |= families
        unread += missed
    if unread:
        why = (f"which no actions/cache/save this check can read writes. It cannot read the family "
               f"of {'; '.join(unread)}, so one of those may write it: give such a save a key whose "
               f"text names its family, or name a family a save writes "
               f"({', '.join(sorted(saved_anywhere))})")
    else:
        why = (f"which no actions/cache/save of any workflow or local action of this repository "
               f"writes: the restore misses on every run and nothing fails, the job building from "
               f"nothing what it meant to restore; name a family a save writes "
               f"({', '.join(sorted(saved_anywhere))})")
    for path, job_id, family in restored_families:
        if not family or family in saved_anywhere:
            continue
        problems.append(error(path, f"job {job_id} restores cache family {family}, {why}"))
    for family, calls in action_calls.items():
        if family in saved_anywhere:
            continue
        for path, job_id, action, _ in calls:
            problems.append(error(path, f"job {job_id}, through action {action}, restores cache family {family}, {why}"))
    refilled_in, bare_in = defaultdict(set), defaultdict(set)
    for where, _, family, key, _ in saves:
        (refilled_in if key.endswith(COMMIT_SUFFIX) else bare_in)[family].add(where)
    for family in sorted(refilled_in.keys() & bare_in.keys()):
        problems.append(error(sorted(bare_in[family])[0],
                              f"family {family} is saved both under `{COMMIT_SUFFIX}` (in "
                              f"{', '.join(sorted(refilled_in[family]))}) and without it (in "
                              f"{', '.join(sorted(bare_in[family]))}): the entry under the restores' own key wins every "
                              f"restore as an exact match, so the fills under the commit reach nobody"))
    for where, job_id, family, key, given in saves:
        paths = path_lines(given.get("path", ""))
        if family not in restores and family not in read_by_actions:
            problems.append(error(where, f"job {job_id} saves cache family {family}, which no "
                                         f"actions/cache/restore of {WORKFLOW} or of a workflow it calls "
                                         f"reads; this workflow exists to fill what {WORKFLOW} restores, so a "
                                         f"family nothing restores is a fill nobody reads: restore it there, "
                                         f"or drop the save"))
            continue
        for restore_where, restored in restores[family] + elsewhere.get(family, []):
            restored_key = str(restored.get("key", "")).rstrip()
            restored_paths = path_lines(restored.get("path", ""))
            expected = restored_key + COMMIT_SUFFIX if key.endswith(COMMIT_SUFFIX) else restored_key
            if key != expected:
                why = drift_why(key, restored_key)
                problems.append(error(where, f"job {job_id} saves family {family} under key "
                                             f"`{key}`, but {restore_where} restores it under "
                                             f"`{restored_key}`: a save's key must be the restore's, or the "
                                             f"restore's followed by `{COMMIT_SUFFIX}`; {why}"))
            if paths != restored_paths:
                problems.append(error(where, f"job {job_id} saves family {family} from "
                                             f"{', '.join(paths) or '(no path)'}, but {restore_where} restores "
                                             f"it into {', '.join(restored_paths) or '(no path)'}: the "
                                             f"entry then holds other directories than the job reads, and the job rebuilds what "
                                             f"the fill already built"))
        if ((fills[where].get("jobs") or {}).get(job_id) or {}).get("container") is None:
            for restore_where, restored in in_containers.get(family, []):
                rewritten = [path for path in dict.fromkeys(paths + path_lines(restored.get("path", "")))
                             if RUNNER_REWRITTEN.match(path)]
                if rewritten:
                    problems.append(error(where, f"job {job_id} saves family {family} on the runner, and "
                                                 f"{restore_where}, which runs in a container:, restores it, "
                                                 f"naming {', '.join(rewritten)}: the runner gives a container "
                                                 f"job's steps runner.temp and github.workspace as paths under "
                                                 f"/__w and ~ as /github/home, so actions/cache hashes another "
                                                 f"path into the entry's version or unpacks it where the job "
                                                 f"does not read it, and the restore never brings back what the "
                                                 f"fill saved; name one fixed absolute path outside the work "
                                                 f"directory and the home, as setup-bazel's /tmp/legion-bazel "
                                                 f"(.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel)"))
    read = restores.keys() | read_by_actions.keys()
    check_action_restores(saves, {family: calls for family, calls in action_calls.items() if family in read}, problems)
    disk_paths = {line for _, _, family, _, given in saves if is_bazel_disk(family)
                  for line in path_lines(given.get("path", ""))}
    check_pr_disk_cache_saves(disk_paths, problems)
    for where, caches in fills.items():
        refilled = {family for _, family, key, _ in per_file[where] if key.endswith(COMMIT_SUFFIX)}
        check_fill_restores(where, caches, refilled, problems)


def drift_why(key: str, restored_key: str) -> str:
    """Why a save's key that is neither a restore's nor the restore's followed by COMMIT_SUFFIX
    fails: one that starts with the restore's key is taken only by prefix and piles up, any other
    misses."""
    if restored_key and key.startswith(restored_key):
        return (f"that restore takes it only by prefix, and this workflow deletes the entries a fill "
                f"replaced only once one under `{COMMIT_SUFFIX}` is there, so under any other suffix each "
                f"fill's entry piles up beside the last")
    return ("a restore whose key is not the save's misses every time, and nothing fails - the job "
            "rebuilds from nothing instead")


def serves(key: str, restored: dict) -> bool:
    """Whether a fill's save under `key` writes the entry a restore (its with:) asks for: the save's
    key is the restore's, or the restore's followed by COMMIT_SUFFIX."""
    restored_key = str(restored.get("key", "")).rstrip()
    return key in (restored_key, restored_key + COMMIT_SUFFIX)


def is_bazel_disk(family: str) -> bool:
    """Whether a save's family (cache_family) is the Bazel disk cache's: bazel-disk, or bazel-disk-
    followed by more key text before its first expression."""
    return family == "bazel-disk" or family.startswith("bazel-disk-")


def disk_save_why(key: str, paths: list, disk_paths: set) -> str | None:
    """Why a save under `key` from `paths` saves the Bazel disk cache: "" where its key's family is
    that cache's (is_bazel_disk), the directories of `disk_paths` it names otherwise, or None where
    neither holds."""
    if is_bazel_disk(cache_family(key)):
        return ""
    named = [line for line in paths if line in disk_paths]
    if not named:
        return None
    return f"; it saves {', '.join(named)}, the directory the fill workflows' Bazel disk saves name"


def check_pr_disk_cache_saves(disk_paths: set, problems: list) -> None:
    """Outside the fill workflows (CACHE_WORKFLOWS), Bazel disk saves belong only to
    same-repository pull requests.

    A save (SAVE_ACTIONS, so actions/cache's post-job save too) of a composite action or of a job
    of a workflow outside them is a Bazel disk save when its key's family or a path: of
    `disk_paths`, the fills' own Bazel disk directories, says so (disk_save_why). Its own if: is
    evaluated with the shared Actions reader for every event and head repository, and the save is
    refused unless it runs only for a pull request from this repository. Same-repository equality
    (`head.repo.full_name == github.repository`) is the trust boundary, so a branch of this
    repository saves even if the base repository itself is a fork, while fork PRs, deleted forks
    (null head repo), non-PR events and unmodelled contexts are refused. Each save is read as
    written, an action's if: under its inputs' defaults, and each job's call of a local action
    under the inputs it gives, following that action's own calls of other local actions
    (local_action_steps, rule 19's walk). Four limits: a save whose key and path are both other
    expressions, such as formal-models' fuzz-corpus save under
    `${{ steps.fuzz-cache.outputs.path }}`, is not recognised; a job's own with: values are read
    as written, so an expression there, such as a workflow_call input or a matrix value, is not
    evaluated; the reader takes failure() and cancelled() as false, as on a run where every step
    before succeeded, so a save under either is judged never to run and passes; and a local
    action whose directory holds no action file, or whose file loads as nothing (empty, or
    comments alone), is not followed, where rule 19 names it as an action that may save; one
    whose file fails to read or parse fails the check. A save whose key save_key cannot resolve
    is refused, since it may be one."""
    fills = ", ".join(Path(path).name for path in CACHE_WORKFLOWS)

    def admits_more(step: dict, inputs: dict) -> str | None:
        """What a save's own if:, read under `inputs`, admits beyond a pull request from this
        repository, or the reader's refusal of it; None where it admits nothing more."""
        try:
            for event, head_repo in product(
                    ("pull_request", "merge_group", "push", "schedule", "workflow_dispatch",
                     "pull_request_target", "pull_request_review", "issue_comment", "workflow_run",
                     "repository_dispatch", "workflow_call"),
                    ("example/project", "other/project", "cybermonklabs/legion", None)):
                context = {"inputs": inputs, "github": {
                    "event_name": event, "repository": "example/project",
                    "event": {"pull_request": {"head": {"repo": {"full_name": head_repo}}}}}}
                if runs(step, Evaluator(context), "Bazel disk cache save") and (
                        event != "pull_request" or head_repo != "example/project"):
                    return (f"admits event={event}, head_repo={head_repo!r} for "
                            f"repository='example/project'")
        except Refused as failure:
            return str(failure)
        return None

    def refusal(step: dict, steps: list, values: dict, inputs: dict, by: str) -> str | None:
        """This rule's refusal of a save among `steps`, its key and path read under `values` and
        its if: under `inputs`, or None."""
        given = step.get("with") or {}
        key = save_key(step, steps)
        if key is None:
            return (f"a cache save{by} under `{str(given.get('key', '')).strip()}` names no "
                    f"actions/cache/restore of its steps, so this check cannot read its key, and "
                    f"it may save the Bazel disk cache outside its shared fill; save under the key "
                    f"text or the key of a restore of the same steps")
        key = resolved(key, values)
        paths = path_lines(resolved(str(given.get("path", "")), values))
        why = disk_save_why(key, paths, disk_paths)
        if why is None:
            return None
        admitted = admits_more(step, inputs)
        if admitted is None:
            return None
        return (f"a save of the Bazel disk cache{by} under `{key}` outside the fill workflows "
                f"({fills}) must admit only same-repository pull requests: {admitted}{why}")

    def is_save(step) -> bool:
        return str((step or {}).get("uses", "")).split("@")[0] in SAVE_ACTIONS

    holders = [(path, action.get("runs") or {}, input_values(action, {}))
               for path, action in local_actions().items()]
    holders += [(path, job or {}, {}) for path, workflow in directory_workflows().items()
                if path not in CACHE_WORKFLOWS for job in (workflow.get("jobs") or {}).values()]
    for path, holder, inputs in holders:
        steps = holder.get("steps") or []
        for step in filter(is_save, steps):
            if (found := refusal(step, steps, {}, inputs, "")) is not None:
                problems.append(error(path, found))
    # A call adds a problem only for a save the read as written above did not refuse, and once
    # however many of its paths reach that save.
    written = {path.rsplit("/", 1)[0] for path in local_actions()}
    for path, workflow in directory_workflows().items():
        if path in CACHE_WORKFLOWS:
            continue
        for job_id, job in (workflow.get("jobs") or {}).items():
            for call in (job or {}).get("steps") or []:
                if not isinstance(call, dict):
                    continue
                reported = set()
                for chain, step in local_action_steps(call):
                    if step is None or not is_save(step):
                        continue
                    action_runs = chain[-1][1].get("runs")
                    steps = results_steps(action_runs if isinstance(action_runs, dict) else {})
                    if chain[-1][0] in written:
                        if refusal(step, steps, {}, input_values(chain[-1][1], {}), "") is not None:
                            continue
                    values = {}
                    for _, document, calling in chain:
                        given = calling.get("with") if isinstance(calling.get("with"), dict) else {}
                        values = input_values(document, {"with": {
                            name: resolved(value, values) if isinstance(value, str) else value
                            for name, value in given.items()}})
                    actions = " -> ".join(action for action, _, _ in chain)
                    by = f" by action {actions} in job {job_id}"
                    found = refusal(step, steps, values, values, by)
                    if found is not None and (chain[-1][0], repr(step)) not in reported:
                        reported.add((chain[-1][0], repr(step)))
                        problems.append(error(path, found))


def check_action_restores(saves: list, calls: dict, problems: list) -> None:
    """The fill workflows' saves, as check_cache_round_trip has them (the fill workflow, the job, the
    family, the key, its with:), against the calls of composite actions that restore a family
    ci.yaml's run reads (`calls`: family -> action_restores' calls, of ci.yaml's run and of every
    other workflow). Each call is held on its own, by its key and paths as its inputs make them,
    since calls with other inputs ask for other keys of one family: lint's call of setup-bazel asks
    for bazel-disk under `...-[lint]`, and a call by another job would ask under that job's id.

    A save serves a call whose key it is, or whose key followed by COMMIT_SUFFIX, and must name that
    call's paths. A save that serves no call is refused beside each call no save serves, or beside
    every call when each is served, for its key and for its paths, as a save is beside a workflow's
    restore whose key it is not. A call no save serves is refused on its own where no such save is
    left to name it. A call of a family a fill workflow saves whose key or paths still read an
    input (INPUT_READ) is refused, since this check cannot say which entry it asks for, and no save
    is held to it; the calls of a family no fill workflow saves are not read here."""
    for family, found in calls.items():
        filled = [(where, job_id, key, given) for where, job_id, saved, key, given in saves if saved == family]
        if not filled:
            continue
        held = []
        for path, job_id, action, run in found:
            restored_key, restored_paths = str(run.get("key", "")).rstrip(), path_lines(run.get("path", ""))
            if any(INPUT_READ.search(QUOTED_STRING.sub(" ", body))
                   for text in (restored_key, str(run.get("path", "")))
                   for body in quote_aware_expressions(text)):
                problems.append(error(path, f"job {job_id} restores cache family {family} through action {action} "
                                            f"under key `{restored_key}` into {', '.join(restored_paths) or '(no path)'}, "
                                            f"a key or a path that still reads an input of the action: this check "
                                            f"resolves only a whole `${{{{ inputs.<name> }}}}`, to the scalar the "
                                            f"call's with: gives that input or else to the scalar default the action "
                                            f"declares for it, so it cannot say which entry the restore asks for or "
                                            f"hold the fill's save to it; give the input such a value"))
                continue
            held.append((path, job_id, action, run))
        unserved = [call for call in held if not any(serves(key, call[3]) for _, _, key, _ in filled)]
        stray = False
        for where, save_job, key, given in filled:
            paths = path_lines(given.get("path", ""))
            paired = [call for call in held if serves(key, call[3])]
            stray = stray or not paired
            for path, job_id, action, run in paired or unserved or held:
                restored_key = str(run.get("key", "")).rstrip()
                restored_paths = path_lines(run.get("path", ""))
                if not paired:
                    problems.append(error(where, f"job {save_job} saves family {family} under key `{key}`, but "
                                                 f"action {action} restores it under `{restored_key}` where job "
                                                 f"{job_id} of {path} calls it: a save's key must be the restore's, "
                                                 f"or the restore's followed by `{COMMIT_SUFFIX}`; "
                                                 f"{drift_why(key, restored_key)}"))
                if paths != restored_paths:
                    problems.append(error(where, f"job {save_job} saves family {family} from "
                                                 f"{', '.join(paths) or '(no path)'}, but action {action} restores it "
                                                 f"into {', '.join(restored_paths) or '(no path)'} where job {job_id} "
                                                 f"of {path} calls it: the entry then holds other directories than the "
                                                 f"job reads, and the job rebuilds what the fill already built"))
        if stray:
            continue
        saved = ", ".join(f"`{key}` (job {save_job} of {where})" for where, save_job, key, _ in filled)
        for path, job_id, action, run in unserved:
            problems.append(error(path, f"job {job_id} restores cache family {family} through action {action} under "
                                        f"`{str(run.get('key', '')).rstrip()}`, but no save of a fill workflow is "
                                        f"under that key or that key followed by `{COMMIT_SUFFIX}`: they save the "
                                        f"family only under {saved}, and a call takes no entry saved for a call with "
                                        f"other inputs, so this restore misses every time, and nothing fails - the "
                                        f"job rebuilds from nothing instead"))


def check_fill_restores(where: str, caches: dict, refilled: set, problems: list) -> None:
    """The restores of one fill workflow, as check_cache_round_trip's second paragraph says: one of
    a family it saves under the commit (`refilled`) downloads the newest entry, and every other one
    is a lookup."""
    for job_id, family, given in cache_steps(caches, "restore", where):
        given_lookup = given.get("lookup-only")
        lookup_text = str(given_lookup).strip().lower() if isinstance(given_lookup, bool) else str(given_lookup).strip()
        restore_keys = given.get("restore-keys")
        if family in refilled:
            prefix = str(given.get("key", "")).rstrip() + "-"
            # The fill's restore of such a family has one shape: no lookup-only at all (an
            # expression such as `${{ true }}` can evaluate to true, and this check does not
            # evaluate expressions), and exactly its key and a `-` as restore-keys.
            if given_lookup is not None:
                problems.append(error(where, f"job {job_id}'s actions/cache/restore of family "
                                             f"{family} is `lookup-only: {lookup_text}`, but this workflow saves the family "
                                             f"under `{COMMIT_SUFFIX}`, filling it again on every push: the fill builds "
                                             f"on the newest entry, so its restore must download it, or each fill "
                                             f"compiles everything from nothing; leave lookup-only out"))
            if path_lines(restore_keys or "") != [prefix]:
                problems.append(error(where, f"job {job_id}'s actions/cache/restore of family "
                                             f"{family} has restore-keys {', '.join(path_lines(restore_keys or '')) or '(none)'}, "
                                             f"but a family this workflow saves under `{COMMIT_SUFFIX}` takes exactly "
                                             f"`{prefix}`: the newest entry of the same Go, which a shorter prefix "
                                             f"would let an entry of another Go stand in for"))
            continue
        if lookup_text.lower() != "true":
            problems.append(error(where, f"job {job_id}'s actions/cache/restore of family "
                                         f"{family} is not `lookup-only: true`: it asks only whether that exact key is already "
                                         f"there, and the entry a restore downloads is read by no step of this workflow"))
        if restore_keys is not None:
            problems.append(error(where, f"job {job_id}'s actions/cache/restore of family "
                                         f"{family} has restore-keys: a prefix hit would answer for an older key, and the build "
                                         f"that fills this one would be skipped, leaving the key empty"))


# ------------------------------------------------- the fill that runs a reader's build step
# Rule 17's table, ci-caches.yaml's fill of the go-browser-binaries family: each entry is (the
# fill's job, the workflow and the job whose restore it fills, the directory both run in, and the
# step pairs, each (the reader's step, the fill's step, the text both run)). The binaries job of
# dispatch-browser.yaml builds the Go binaries the browser legs run, since the shard and alone
# jobs run them in a container with no Go (that file says why), and the fill runs the same texts,
# which the cache keys of the objects both make are computed from. TABLE, the file this table is
# in, is what a refusal about an entry names.
TABLE = ".github/scripts/ci_workflow_rules.py"
BINARIES_FILL_JOB = "browser-binaries"
BROWSER_SITE = ".github/workflows/dispatch-browser.yaml"
BROWSER_BINARIES = "binaries"
BROWSER_BINARIES_DIR = "packages/envoy"
BROWSER_BINARIES_STEP = "Build the binaries the browser suite runs"
BROWSER_BINARIES_SCRIPT = """\
mkdir -p "$RUNNER_TEMP/dispatch-e2e-bin"
CGO_ENABLED=0 go build -ldflags='-s -w' -o "$RUNNER_TEMP/dispatch-e2e-bin/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
CGO_ENABLED=0 go build -ldflags='-s -w' -o "$RUNNER_TEMP/dispatch-e2e-bin/broker" ./cmd/cipherd"""
# The step that reads the stacks' connection limit before a browser step starts its stacks
# (e2e/harness-postgres.ts takes it as DISPATCH_E2E_PG_CONNECTIONS), for the shard and alone jobs.
BROWSER_CONNECTIONS_STEP = "Read the connections each stack's Postgres must allow"
BROWSER_CONNECTIONS_SCRIPT = """\
connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT\""""
BINARIES_FILLS = [(BINARIES_FILL_JOB, BROWSER_SITE, BROWSER_BINARIES, BROWSER_BINARIES_DIR, [
    (BROWSER_BINARIES_STEP, f"{BROWSER_BINARIES_STEP}, as the binaries job does", BROWSER_BINARIES_SCRIPT),
    (BROWSER_CONNECTIONS_STEP, f"{BROWSER_CONNECTIONS_STEP}, as the binaries job does", BROWSER_CONNECTIONS_SCRIPT),
])]


# What a step of a rule 17 pair may not carry, beside what around_reason already refuses. GOCACHE
# is the directory go writes its objects into, and GOPROXY where it fetches modules from: neither
# enters an object's cache key, but for this rule they are not alike. A GOCACHE on the fill's
# build step sends every object somewhere the cache/save step's `~/.cache/go-build` does not hold,
# and go-cache-working-set.sh's end then deletes what the restore brought, so the fill saves an
# empty entry while every text matches; on the reader's step it sends the objects the restore
# brought somewhere the build does not read. GOPROXY is left alone (GO_ENV_ALLOWED): both files set
# it in their workflow env, and where a module comes from changes no key. A step's `if:` is refused
# for the same reason as GOCACHE: a step that does not run compiles nothing, and the rule would say
# the fill runs what the job runs.
def binaries_step_reason(document: dict, job: dict, step: dict) -> str:
    if step.get("if") is not None:
        return f"it runs under `if: {if_spelt(step)}`, so it may run nothing at all"
    for where, env in (("the workflow's", document.get("env")), ("the job's", job.get("env")),
                       ("its own", step.get("env"))):
        if isinstance(env, dict) and "GOCACHE" in env:
            return (f"{where} env sets GOCACHE, which moves go's build cache off the ~/.cache/go-build the "
                    "family is saved from and restored into")
    return around_reason(document, job_up_to(job, step, including=False), [step])


def spelt(value) -> str:
    """A value as the workflow spells it: YAML reads an unquoted true or false as a boolean, which
    str() would name True or False."""
    return str(value).lower() if isinstance(value, bool) else str(value).strip()


def if_spelt(step: dict) -> str:
    return spelt(step["if"])


# The inputs of actions/setup-go that choose the Go a job builds with: go-version-file and
# go-version, its version; go-download-base-url, the distribution setup-go downloads it from -
# another distribution's toolchain has another build ID, so every object misses; and architecture,
# the architecture whose Go setup-go installs - that Go's default GOARCH changes the key of every
# object, and the readers' restore-keys carry only runner.arch. Rule 17 holds them alike on both
# sides of an entry before each paired step, since the readers' restore-keys carry no Go version.
# A setup-go step with an `if:` of its own may install no Go at all, so the rule refuses it; one
# that gives neither go-version-file nor go-version installs none, so it counts as no setup-go
# step.
SETUP_GO_INPUTS = ("go-version-file", "go-version", "go-download-base-url", "architecture")


def setup_go_for(job: dict, step: dict) -> dict | None:
    """The last actions/setup-go step of `job` before `step` that gives a go-version-file or a
    go-version, or None: one that gives neither installs no Go, so it counts as none."""
    for earlier in reversed(job_up_to(job, step, including=False)["steps"]):
        earlier = earlier or {}
        given = setup_go_given(earlier)
        if (str(earlier.get("uses", "")).split("@")[0] == "actions/setup-go"
                and (given["go-version-file"] or given["go-version"])):
            return earlier
    return None


def setup_go_given(step: dict) -> dict:
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    return {name: "" if given.get(name) is None else str(given[name]) for name in SETUP_GO_INPUTS}


def setup_go_shown(given: dict) -> str:
    return "`" + ", ".join(f"{name}: {value}" for name, value in given.items() if value) + "`"


def check_binaries_fill(fills: list, problems: list) -> None:
    """Rule 17. Each entry of `fills` (BINARIES_FILLS) is (the fill's job of ci-caches.yaml, the workflow and the
    job whose cache family it fills, the directory both run in, and the step pairs, each (the
    reader's step, the fill's step, the text both run)). An object of Go's build cache is kept
    under a key computed from the command that made it - the compiler's flags, CGO_ENABLED and
    the other GO* variables that enter the build, and the source it compiles - so a fill whose
    steps drift from the reader's saves an entry with which the reader compiles again each package
    whose key the drift changes, and nothing fails: with a cgo drift, the binaries job's build step
    compiles again 427 of the 1,034 packages of its whole build closure on every run, as measured
    on a go-envoy-test entry, a family filled with cgo on; with another Go, every package.

    So each step of a pair, the fill's and the reader's, must exist and run the entry's text
    (pin_difference: the whole text, nothing parsed), in the entry's directory (step_workdir),
    with nothing around it that can move what its go commands compile or whether they run at all
    (binaries_step_reason: the step's own `if:`, a GOCACHE, and around_reason's own - an env: name
    outside GO_ENV_ALLOWED, an earlier step writing $GITHUB_ENV or $GITHUB_PATH or running `go env
    -w`, a shell or a container). Holding whole texts rather than the go commands read out of them
    leaves no shape of a command this rule cannot read: a `GOFLAGS=` prefix, a `time`, a continued
    line and an `export` each make the text another one, named by its first line that differs. A
    missing job or step of
    either side fails, each in its own words, and so does an entry that names no step pair, or a
    text that is empty, or a workflow the repository does not have: each would hold the fill to
    nothing.

    Both jobs must set Go up alike before each pair: the last actions/setup-go step before each
    paired step (setup_go_for) must give the same SETUP_GO_INPUTS - go-version-file, go-version,
    go-download-base-url and architecture - on both sides, each compared as text, an absent one as
    empty, or the error names the fill's file, its job, the paired step and both setups. A side
    with no such step fails, naming its file, its job and the paired step, since that step then
    builds on whatever Go the runner carries; a setup-go step that gives neither go-version-file
    nor go-version installs no Go, so it counts as none, and one with an `if:` of its own is
    refused, since it may install no Go at all. The remedy a side with none is given is to set Go
    up there as the other side's job does where the other side's last setup-go before its step
    installs Go, and else to set both jobs' Go up from one go-version-file, such as the go.mod of
    the entry's directory. Go keys every object on the toolchain that compiled it -
    go-download-base-url chooses the distribution setup-go downloads, and another distribution's
    toolchain has another build ID; architecture chooses the architecture whose Go setup-go
    installs, and that Go's default GOARCH changes the key of every object - and the readers'
    restore-keys carry no Go version and, of the architecture, only runner.arch, so an entry a
    fill on another Go saved is restored, and every object of it misses. And each step of
    the reader's job whose run: holds a go command (go_lines) must be the reader's step of a pair:
    the fill does not run any other, so the job restores the entry and that step's own packages
    miss on every run, with nothing failing.

    What this rule does not compare: a job's `if:` - the fill job's is
    `(inputs.only || 'all') == 'all'`, the selection every fill job of ci-caches.yaml but the
    Bazel and Dispatch build ones carries, and no rule holds a fill job's `if:` for any family;
    the runner, whose OS and architecture the readers' restore-keys carry too, so an entry another
    OS or architecture filled is never restored - the binaries job then compiles everything, and
    its restore step shows the miss as "Cache not found" - and no rule holds the runner of any
    other fill family either; and GOPROXY, which decides where a module comes from and enters no
    key. A tree with no ci-caches.yaml fills nothing, and so has nothing to hold, and one with
    neither the fill job nor the reader's workflow holds neither side of the pair.

    The table is an argument, so a test can hold the rule to an entry of its own; check() passes
    BINARIES_FILLS."""
    workflows = directory_workflows()
    if CACHE_WORKFLOW not in workflows:
        return
    caches = workflows[CACHE_WORKFLOW]
    for fill_job, reader_path, reader_job, workdir, pairs in fills:
        if fill_job not in caches.get("jobs", {}) and reader_path not in workflows and not (REPO / reader_path).is_file():
            continue
        if not pairs or any(not str(text).strip() for _, _, text in pairs):
            problems.append(error(TABLE, f"BINARIES_FILLS' entry for job {fill_job} names no step pair, or a pair "
                                         f"whose text is empty, so rule 17 would hold that fill to nothing; give each "
                                         f"pair the text both its steps run"))
            continue
        if reader_path not in workflows and not (REPO / reader_path).is_file():
            problems.append(error(TABLE, f"BINARIES_FILLS' entry for job {fill_job} names {reader_path}, which this "
                                         f"repository does not have, so rule 17 would hold that fill to nothing; name "
                                         f"the workflow whose job restores the family, or drop the entry with the fill"))
            continue
        reader = workflows[reader_path] if reader_path in workflows else (load_repository_yaml(REPO / reader_path) or {})
        directory = clean_dir(workdir)
        # What a step on another Go costs, and where a go-version-file both jobs can share is.
        why = (f"the restore-keys of {reader_path}'s {reader_job} job carry no Go version, so that job restores an "
               f"entry a fill on another Go saved, and every object of it misses, with nothing failing")
        go_mod = "go.mod" if directory == "." else f"{directory}/go.mod"
        sides = [
            (CACHE_WORKFLOW, caches, fill_job,
             f"so nothing fills the family {reader_path}'s {reader_job} job restores and that job compiles its "
             f"binaries from nothing on every run"),
            (reader_path, reader, reader_job,
             f"so the family job {fill_job} of {CACHE_WORKFLOW} fills is restored by no job, and the fill saves an "
             f"entry nothing reads"),
        ]
        jobs = [(document.get("jobs") or {}).get(job_id) for _, document, job_id, _ in sides]
        for (path, _, job_id, absent), job in zip(sides, jobs):
            if not isinstance(job, dict):
                problems.append(error(path, f"this workflow has no job {job_id}, which {TABLE}'s BINARIES_FILLS "
                                            f"names, {absent}; name the job there, or drop the entry"))
        if not all(isinstance(job, dict) for job in jobs):
            continue
        for reader_step, fill_step, text in pairs:
            text = str(text)
            found = []
            for (path, document, job_id, _), job, name, other in zip(sides, jobs,
                                                                     (fill_step, reader_step),
                                                                     (reader_step, fill_step)):
                step = next((s for s in job.get("steps") or [] if str((s or {}).get("name", "")) == name), None)
                found.append(step)
                if step is None:
                    problems.append(error(path, f"job {job_id} has no step \"{name}\", which {TABLE}'s BINARIES_FILLS "
                                                f"pairs with \"{other}\" of the other side, so that pair is "
                                                f"held to nothing; rename the step in both files and in the table"))
                    continue
                ran_in = step_workdir(document, job, step)
                drift = [d for d in (pin_difference(str(step.get("run", "")), text),
                                     "" if ran_in == directory else f"it runs in {ran_in}, the pair's in {directory}",
                                     binaries_step_reason(document, job, step)) if d]
                if drift:
                    problems.append(error(path, f"job {job_id}'s step \"{name}\" is not what {TABLE}'s BINARIES_FILLS "
                                                f"gives its pair: {'; '.join(drift)}. The fill's objects are kept under "
                                                f"the keys of the commands that made them, so a fill that runs another "
                                                f"text, elsewhere, under another environment or not at all saves an entry "
                                                f"with which {reader_path}'s {reader_job} job compiles again each package "
                                                f"whose key the drift changes or whose object it leaves out, with nothing "
                                                f"failing; make both steps run the pair's text there again, or change "
                                                f"the table with both"))
            if None in found:
                continue
            setups = [setup_go_for(job, step) for job, step in zip(jobs, found)]
            installs = [setup is not None and setup.get("if") is None for setup in setups]
            for (path, _, job_id, _), setup, name, other_installs in zip(sides, setups, (fill_step, reader_step),
                                                                          installs[::-1]):
                if setup is None:
                    fix = ("set Go up there as the other side's job does" if other_installs else
                           f"set both jobs' Go up from one go-version-file, such as {go_mod}")
                    problems.append(error(path, f"job {job_id} has no actions/setup-go step that gives a go-version-file "
                                                f"or go-version before \"{name}\", a step {TABLE}'s BINARIES_FILLS "
                                                f"pairs, so that step builds on whatever Go the runner carries: {why}; "
                                                f"{fix}"))
                elif setup.get("if") is not None:
                    problems.append(error(path, f"job {job_id}'s last actions/setup-go step before \"{name}\", a step "
                                                f"{TABLE}'s BINARIES_FILLS pairs, has an `if:` of its own: it runs under "
                                                f"`if: {if_spelt(setup)}`, so it may install no Go at all, and that step "
                                                f"then builds on whatever Go the runner carries: {why}; set Go up there "
                                                f"with no `if:`"))
            if all(installs):
                given = [setup_go_given(setup) for setup in setups]
                if given[0] != given[1]:
                    problems.append(error(CACHE_WORKFLOW, f"job {fill_job}'s last actions/setup-go step before "
                                                          f"\"{fill_step}\" gives {setup_go_shown(given[0])}, where "
                                                          f"{reader_path}'s {reader_job} job's last before "
                                                          f"\"{reader_step}\", the step {TABLE}'s BINARIES_FILLS pairs "
                                                          f"with it, gives {setup_go_shown(given[1])}: {why}; give both "
                                                          f"jobs' actions/setup-go steps the same "
                                                          f"{', '.join(SETUP_GO_INPUTS[:-1])} and {SETUP_GO_INPUTS[-1]}"))
        paired = {str(reader_step) for reader_step, _, _ in pairs}
        for step in jobs[1].get("steps") or []:
            step = step or {}
            commands = go_lines(str(step.get("run", "")))
            if commands and str(step.get("name", "")) not in paired:
                problems.append(error(reader_path, f"job {reader_job}'s step \"{step_label(step)}\" runs `{commands[0]}`, "
                                                   f"and no pair of {TABLE}'s BINARIES_FILLS names it: job {fill_job} of "
                                                   f"{CACHE_WORKFLOW} does not run that step, so this job restores the "
                                                   f"entry and that step's own packages miss on every run, with nothing "
                                                   f"failing; add it to BINARIES_FILLS and run its text in the fill, or "
                                                   f"move it out of this job"))


# ------------------------------------------------- the one workflow a merge group runs
MERGE_GROUP = "merge_group"


def check_one_merge_group_workflow(problems: list) -> None:
    """ci.yaml is the only workflow of this repository that runs on a merge group.

    What holds it there is ci-ok-report.sh: it POSTs the failing ci-ok of a merge-group run the
    reporting job's own result decides, rather than waiting for the ci-ok job, so the queue
    learns the group is doomed while the rest of the run is still going. A POSTed check run
    joins the Actions App's first check suite at that commit rather than the posting run's
    (measured on pull request #2860 at 57182d42), and a ci-ok in a suite the queue does not read
    is a ci-ok the queue does not have: #2847 was refused with `Required status check "ci-ok" is
    expected` while a green ci-ok sat in PR Title's suite. That POST therefore lands where the
    queue reads it only because ci.yaml is
    the one workflow a merge group starts, which makes its suite the first one. A second
    merge_group workflow puts the early POST back in another suite, and nothing in ci.yaml would
    say so: the workflow that broke it is the new file. So the rule is about every other
    workflow, and names the file it found."""
    for name, document in directory_workflows().items():
        if name == WORKFLOW or MERGE_GROUP not in events(document):
            continue
        problems.append(error(name, f"{name} runs on {MERGE_GROUP}, which only {WORKFLOW} may: "
                                    f"ci-ok-report.sh POSTs the failing ci-ok of a merge-group run the reporting job's own "
                                    f"result decides, and a POSTed check run joins the Actions App's first check suite at that "
                                    f"commit rather than the posting run's, so a second {MERGE_GROUP} workflow can hold that "
                                    f"first suite and the queue never reads the POST - measured on pull request #2847, which "
                                    f"the queue refused to enqueue with `Required status check \"ci-ok\" is expected` while a "
                                    f"green ci-ok sat in another workflow's check suite. Run this work on pull_request, or "
                                    f"move it into {WORKFLOW}"))


# ------------------------------------------------- the jobs that run the results action
# Rule 18: a job of any workflow that runs the results action runs go test only as one of the
# lines of REPORT_FORMS. Its reading of one job's lines, report_lines, is rule 19 (j)'s too,
# which holds each job of ci-results.yaml that uploads its report to the same lines.
#
# The path of the step this rule looks for: a job with a step whose uses: names it is held to
# REPORT_FORMS.
RESULTS_ACTION = "./.github/actions/dispatch-results"


def runs_results_action(steps) -> bool:
    """Whether one of a job's steps, each a mapping, runs RESULTS_ACTION."""
    return any(str(s.get("uses", "")).split("@")[0].rstrip("/") == RESULTS_ACTION for s in steps)


# The lines a job that runs RESULTS_ACTION, or a job of ci-results.yaml that uploads its report
# (rule 19 (j)), may run go test with, each a whole line of a run: script, word for word. go test
# -json runs the test binary with -test.v=test2json, whose frame lines carry a mark. A -v or
# -test.v of any other value replaces it, so a test could print a line that reads as its own pass.
# No line here passes one, and each value bash fills in stands in double quotes after the flag
# that takes it (-C "$dir", -run "^($names)\$"), so it is never a flag. The second line runs the
# models command (tools/models/cmd/models), which writes the report's go test -json events itself:
# a package models:<id> with a test per property, whose frame lines it marks, and the events of the
# go test it runs for a model's Go comparison, which it starts with -json and no -v. Its `--` ends
# its flags, so a model id a spec file names, each word of "${models[@]}", is never a flag. A job
# that needs another command adds its line here, with a row of its own in
# ci-workflow-rules.test.sh.
REPORT_FORMS = (
    'go -C "$dir" test -json -count=1 -run "^($names)\\$" . | tee -a "$RUNNER_TEMP/spec-report/report.jsonl" '
    '| jq -rj \'select(.Action=="output") | .Output\' || status=1',
    '"$RUNNER_TEMP/models" run --depth "$MODELS_DEPTH" --enforce-limit --report "$RUNNER_TEMP/spec-report/report.jsonl" '
    '--summary "$GITHUB_STEP_SUMMARY" -- "${models[@]}" || status=$?',
)
# REPORT_FORMS as the refusals of rules 18 and 19 show it: each line in backticks, joined by "; ".
REPORT_FORMS_SHOWN = "; ".join(f"`{form}`" for form in REPORT_FORMS)
# A line that holds the word go and, after it, the word test is a go test this rule holds to
# REPORT_FORMS. The rule reads each line as text, not as bash: it keeps the reporting command on the
# list, and does not look for a go test that a script hides.
GO_TEST = re.compile(r"\bgo\b.*\btest\b")


def report_lines(steps) -> tuple:
    """Of one job's steps, each a mapping: how many lines of its run: steps are lines of
    REPORT_FORMS, and each other line that GO_TEST matches, but a comment, as (its step, the line
    stripped), in the order the job runs them."""
    listed, others = 0, []
    for step in steps:
        for line in str(step.get("run", "")).splitlines():
            text = line.strip()
            if text in REPORT_FORMS:
                listed += 1
            elif not text.startswith("#") and GO_TEST.search(text):
                others.append((step, text))
    return listed, others


def check_report_steps(workflows: dict, problems: list) -> list:
    """A job of any of workflows ({a repository-relative path: its parsed document}) that runs
    RESULTS_ACTION runs go test only as a line of REPORT_FORMS: each other line of its run: steps
    that GO_TEST matches, but a comment, is refused, and so is the job when no line of it is one of
    REPORT_FORMS (report_lines reads both). A job that does not run the action is not read. Returns
    its one report line, which says how many jobs and lines it read, so a run that read none says
    so."""
    jobs = listed = 0
    for path, document in workflows.items():
        for job_id, job in ((document or {}).get("jobs") or {}).items():
            steps = [s for s in (job or {}).get("steps") or [] if isinstance(s, dict)]
            if not runs_results_action(steps):
                continue
            jobs += 1
            listed_in_job, others = report_lines(steps)
            listed += listed_in_job
            for step, text in others:
                problems.append(error(path, f"{path} job {job_id} step \"{step_label(step)}\" runs `{text}`, "
                                            f"which is not on the list of lines a job that runs "
                                            f"{RESULTS_ACTION} may run go test with: {REPORT_FORMS_SHOWN}"))
            if not listed_in_job:
                problems.append(error(path, f"{path} job {job_id} runs {RESULTS_ACTION}, and no run: step of it "
                                            f"runs a line of the list a job that runs it may run go test with: "
                                            f"{REPORT_FORMS_SHOWN}"))
    return [f"{RESULTS_ACTION}: run by {jobs} job(s), which run {listed} listed go test line(s)"]


# ------------------------------------------------- the workflows that report CI results
# Rule 19. .github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name
# one of its jobs, and each such job uploads its report as one run artifact named for the job;
# Dispatch reads the run and the artifact with its own GitHub App and writes each result itself. It
# is a reusable workflow: .github/workflows/ci-results-push.yaml, which runs on a push of a branch,
# calls main's copy of it at the depth ci, and its own schedule runs it on main at the depth deep.
# Dispatch takes a run only of main's copy and reads the caller at the run's commit, and a push run
# runs the pushed branch's code, whose log is public in this public repository. So the rule holds,
# letter by letter (RESULTS_WHY says why each), the triggers of the two files, the call, the steps
# of each job that reports and the report's artifact, holds each program check of the spec files to
# a job of ci-results.yaml that reports, and refuses in either file every stored secret, ID token
# and join of the tailnet. A job reports when a step of it uses actions/upload-artifact
# (UPLOAD_ACTION); the letters j and l hold each such job, p the caller's one job and the pair, a,
# d, k and q both files, and the others the whole of ci-results.yaml, its spec files for m.
CI_RESULTS = f"{WORKFLOW_DIR}/ci-results.yaml"
CI_RESULTS_PUSH = f"{WORKFLOW_DIR}/ci-results-push.yaml"
# The spec files: each regular file directly in this directory whose name ends in the suffix, as
# specgraph's IsFile takes them for spec-check and for Dispatch's results route.
SPEC_DIR = ".dispatch/spec"
SPEC_SUFFIX = ".yaml"
RESULTS_TRIGGERS = (WORKFLOW_CALL, "schedule")
PUSH_TRIGGERS = ("push",)
RESULTS_BRANCHES_IGNORE = ["main", "gh-readonly-queue/**", "dependabot/**"]
RESULTS_CRON = "23 3 * * *"
# The call's one input, the depth, with its two keys (a description beside them is free), and the
# depth of a run as the workflow reads it: a call that passes no depth gets the default, ci, and a
# scheduled run has no inputs, so it reads deep.
DEPTH_INPUT = "depth"
DEPTH_KEYS = {"type": "string", "default": "ci"}
DEPTH = f"(inputs.{DEPTH_INPUT} || 'deep')"
# The runner of each job, and the one of job formal-models (MODELS_JOB, below), the runner
# ci-caches.yaml fills the elan home on.
RESULTS_RUNNER = "ubuntu-24.04"
MODELS_RUNNER = "ubuntu-24.04-arm"
GO_CHECKS = "go-checks"
GO_CHECKS_IF = f"{DEPTH} == 'ci'"
MODELS_JOB = "formal-models"
CORPUS_SAVE = "corpus-save"
CORPUS_SAVE_USES = re.compile(r"actions/cache/save@[0-9a-f]{40}")
CORPUS_FAMILY = "models-fuzz-corpus-"
CORPUS_SAVE_IF = "${{ !cancelled() && " + DEPTH + " == 'deep' }}"
UPLOAD_ACTION = "actions/upload-artifact"
UPLOAD_USES = re.compile(r"actions/upload-artifact@[0-9a-f]{40}")
REPORT_ATTEMPT = "${{ github.run_attempt }}"
REPORT_PATH = "${{ runner.temp }}/spec-report/report.jsonl"
REPORT_RETENTION = 7
RESULTS_ORDER = ("checks", "tests", "upload")
RESULTS_IFS = {
    "tests": "${{ steps.checks.outputs.count != '0' }}",
    "upload": "${{ always() && steps.checks.outcome == 'success' && steps.checks.outputs.count != '0' }}",
}


def upload_inputs(job_id: str) -> dict:
    """The one `with:` of step upload of job job_id, rule (j)'s: the artifact named for the job
    and its run attempt, which is the name Dispatch reads the attempt's report by."""
    return {
        "name": f"spec-report--{job_id}--{REPORT_ATTEMPT}",
        "path": REPORT_PATH,
        "retention-days": REPORT_RETENTION,
    }


# Rule (p): the keys of the caller's one job, each with the one value it holds, and a job's uses:
# that names ci-results.yaml, by its local path or as this repository's file at any ref (GitHub
# reads the owner and the repository in any case), which no workflow but the caller holds.
RESULTS_CALL = {
    "permissions": {"contents": "read"},
    "uses": f"cybermonklabs/legion/{CI_RESULTS}@main",
}
RESULTS_CALL_USES = re.compile(r"(?:\./|(?i:cybermonklabs/legion/))" + re.escape(CI_RESULTS) + r"(?:@.*)?", re.S)
# Rule (q): the action that joins the tailnet, which no step of either file uses, as none uses
# RESULTS_ACTION, which writes results to Dispatch through the secrets broker.
TAILNET_ACTION = "tailscale/github-action"
# Why each letter holds what it holds, as each refusal of it says.
RESULTS_WHY = {
    "a": (f"{CI_RESULTS} runs on a call and on the daily schedule on main, and {CI_RESULTS_PUSH}, which calls it, "
          f"on a push of a branch alone: Dispatch takes a run of the two files on those events alone, "
          f"pull_request_target and workflow_run run this repository's workflow, with a token that can write to it, "
          f"for a change a fork made, a push run of {CI_RESULTS} itself runs a branch's own copy, which gives no "
          f"result (rule (p)), and every other trigger is one these rules have not read"),
    "c": (f"a run's saved cache entry is restored by later runs, every branch's for an entry a scheduled run saves on "
          f"main, so a save carries what a step of the job wrote, a branch's test code on a push run, into an entry "
          f"other runs take as their own, and this repository's entries are saved by its fill workflows (rule 14). "
          f"The one save admitted is job {MODELS_JOB}'s step {CORPUS_SAVE}: actions/cache/save pinned by a full "
          f"commit SHA, under a key that starts with {CORPUS_FAMILY}, with `if: {CORPUS_SAVE_IF}`, after step "
          f"upload, so it saves at the depth deep alone, once the report is uploaded: on the schedule, which runs "
          f"main's commit and saves the entry every branch restores, or on a push run of a branch whose caller asks "
          f"for the depth deep, whose entry GitHub keeps in that branch's own scope, where no other branch or main "
          f"restores it"),
    "d": ("GitHub prints a configuration variable's value in the log unmasked, and a variable is an input no file of "
          "this public repository shows: no job of these files holds a private input, and a public one is written "
          "in the file"),
    "i": (f"a push run runs the pushed branch's code, and a GitHub-hosted runner ends with its job, so nothing that "
          f"code wrote outlives it into a later run, main's scheduled run among them, and a label that names another "
          f"image, ubuntu-latest among them, can move to one the jobs' steps were never run on; job {MODELS_JOB} runs "
          f"on {MODELS_RUNNER}, since ci-caches.yaml fills the elan home its Lean models read on that runner alone, "
          f"and ci.yaml's {MODELS_JOB} job (ci-job-formal-models.yaml) runs the same checks there, where each "
          f"model's limit was measured, and every other job on {RESULTS_RUNNER}"),
    "j": (f"GitHub lists a run's artifacts for the run, not for an attempt, so a rerun that uploads nothing would "
          f"leave an earlier attempt's report to be read for it; Dispatch reads each job's report for the attempt "
          f"from the artifact spec-report--<job id>--{REPORT_ATTEMPT} and takes a check's result only from the "
          f"report of the job the check names, so step upload is {UPLOAD_ACTION} pinned by a full commit SHA and "
          f"uploads the one report, {REPORT_PATH}, under that exact name, with `retention-days: {REPORT_RETENTION}`, "
          f"the days Dispatch has to read it; steps tests and upload follow step checks with no step between them "
          f"that could change the report, and with no check to run each is skipped, so a push no check names uploads "
          f"nothing; and each go test of the job is a line of ci_workflow_rules.py's REPORT_FORMS, and one is, since "
          f"go test -json runs the test binary with -test.v=test2json, whose frame lines carry a mark, and a -v "
          f"replaces it, so a test could print a line that reads as its own pass; job {MODELS_JOB}'s line runs the "
          f"models command, which writes those go test -json events itself, with `--` before the model ids so no id "
          f"a spec file names is read as a flag"),
    "k": (f"a call that passes no depth runs at the input's default, ci, and a scheduled run, which has no inputs, at "
          f"the depth deep, so another input, key or default changes what a run runs, and a secrets key declares a "
          f"stored secret for the jobs (rule (q)); the schedule is the one daily run on main; and Dispatch takes a "
          f"push run of {CI_RESULTS_PUSH} of any branch, and main's results are the schedule's, so branches-ignore "
          f"with main is what keeps a push run of main out, with the merge queue's and Dependabot's branches, and a "
          f"branches, tags, paths or paths-ignore key changes which pushes run"),
    "l": ("a job with no `name:` makes a check run named by its id, `<caller job> / <id>` on a push run, and Dispatch "
          "reads the job of each result from that name, so a `name:` gives the check run a name that is no job of "
          "the file"),
    "m": (f"Dispatch takes a check's result only from the report of the job the check names, the artifact "
          f"spec-report--<job id>--{REPORT_ATTEMPT}, so a check whose job is no job of {CI_RESULTS} that uploads "
          f"its report never gets a result"),
    "n": (f"{GO_CHECKS} runs at the depth ci alone, a push's, so the daily schedule on main, which runs at the depth "
          f"deep, starts no run of it"),
    "p": (f"Dispatch takes a result only from a run of main's copy of the workflow, one whose referenced workflows "
          f"name {CI_RESULTS} at refs/heads/main, since a branch's own copy is a file anyone who can push the "
          f"branch can edit, so {CI_RESULTS_PUSH}'s one job calls main's copy, {RESULTS_CALL['uses']}, and neither "
          f"file is there without the other; Dispatch reads the caller at the run's commit and takes a push run "
          f"only where its one job has `permissions: {{contents: read}}`, since the called jobs can hold no "
          f"permission the caller's job does not grant and they need none but the read of the repository, and the "
          f"call, with at most `with: {{depth: ci | deep}}` and no secrets:, in any form, since no called job reads "
          f"a stored secret and inherit hands them every one, no name:, so its check runs are named by the job "
          f"ids, no if:, so every push it runs on reaches the call, and no other key; rule (p) holds main's own "
          f"caller to that shape with no with:, so main's call runs at the depth ci; and no other workflow calls "
          f"{CI_RESULTS}, since a call runs the called jobs on the caller's trigger, with the caller's "
          f"permissions and whatever secrets it passes, so another caller could start them on a trigger these "
          f"rules have not read"),
    "q": (f"Dispatch reads the run and its artifact with its own GitHub App and writes each result itself, so no job "
          f"needs a private input, and a push run runs the pushed branch's code, which can print what its job holds "
          f"to the public log of this public repository or hand on a token the job can read: so no expression of "
          f"either file reads the secrets context, in any spelling, no job or workflow of either file grants "
          f"`id-token: write`, whose token a service that trusts GitHub's tokens takes as this repository's "
          f"workflow, and no step joins the tailnet ({TAILNET_ACTION}) or writes results to Dispatch through the "
          f"secrets broker ({RESULTS_ACTION})"),
}
# How rule 14's key/path scan and rules 19 (d) and (q) read a GitHub expression
# (quote_aware_expressions): it ends at the first `}}` outside a single-quoted string
# (QUOTED_STRING), and a quoted string reads no context. They look for inputs, vars and secrets
# in any case. A name inside a quote, or after a dot (steps.secrets), is no context.
EXPRESSION_OPEN = "${{"
QUOTED_STRING = re.compile(STRING)
VARS_CONTEXT = re.compile(r"(?<![\w.'\"-])vars(?![\w-])", re.I)
SECRETS_CONTEXT = re.compile(r"(?<![\w.'\"-])secrets(?![\w-])", re.I)


def results_label(step: dict) -> str:
    return str(step.get("id") or step_label(step))


def results_steps(job: dict) -> list:
    return [step for step in job.get("steps") or [] if isinstance(step, dict)]


def results_step(document: dict, job_id, index: int) -> dict:
    job = (document.get("jobs") or {}).get(job_id)
    step = ((job.get("steps") or []) if isinstance(job, dict) else [])[index]
    return step if isinstance(step, dict) else {}


def action_of(step: dict) -> str:
    """The action a step's uses: names, without its ref and in lower case, since GitHub reads a
    remote action's owner and repository in any case; empty for a step with no uses:."""
    return str(step.get("uses", "")).strip().split("@")[0].rstrip("/").lower()


def uploads_report(steps) -> bool:
    return any(action_of(step) == UPLOAD_ACTION for step in steps)


def strings_of(node, path: tuple = ()):
    if isinstance(node, dict):
        for key, value in node.items():
            yield from strings_of(value, path + (key,))
    elif isinstance(node, list):
        for index, value in enumerate(node):
            yield from strings_of(value, path + (index,))
    elif isinstance(node, str):
        yield path, node


def quote_aware_expressions(text: str):
    """Each `${{ … }}` expression of a string, as GitHub reads it: it ends at the first `}}` outside
    a single-quoted string (actions/runner's TemplateReader), so a `}}` inside quotes ends nothing.
    An expression with no end runs to the end of the string.
    The cursor only advances, keeping the scan linear even for incomplete workflow text."""
    start = text.find(EXPRESSION_OPEN)
    while start != -1:
        position, inside = start + len(EXPRESSION_OPEN), False
        while position < len(text) and (inside or not text.startswith("}}", position)):
            if text[position] == "'":
                inside = not inside
            position += 1
        yield text[start + len(EXPRESSION_OPEN):position]
        start = text.find(EXPRESSION_OPEN, position + 2)


def results_place(file: str, document: dict, path: tuple) -> str:
    """Where a string of one of rule 19's two files (file, parsed as document) stands, for a
    message, given the keys and indexes that lead to it (path): its job and step, when it is in
    one, and the keys that lead to it there."""
    def keys(parts: tuple) -> str:
        text = ""
        for part in parts:
            text += f"[{part}]" if isinstance(part, int) else ("." if text else "") + ("on" if part is True else str(part))
        return text
    if len(path) > 2 and path[0] == "jobs":
        rest = path[2:]
        if len(rest) > 2 and rest[0] == "steps" and isinstance(rest[1], int):
            step = results_step(document, path[1], rest[1])
            return f"{file} job {path[1]} step {results_label(step)}'s {keys(rest[2:])}"
        return f"{file} job {path[1]}'s {keys(rest)}"
    return f"{file}'s {keys(path)}"


@cache
def action_document(action: str):
    """The parsed action.yml, else action.yaml, of the local action directory `action`, or None
    where it holds neither; a file the loader refuses raises, and is read again next time."""
    names = [name for name in ("action.yml", "action.yaml") if (REPO / action / name).is_file()]
    return load_repository_yaml(REPO / action / names[0]) if names else None


def local_action_steps(step: dict, seen: frozenset = frozenset()):
    """Each step that a call of a local action (`uses: ./<dir>`, read from <dir>'s action.yml or
    action.yaml) reaches, at any depth, in the order they stand: (the calls from `step` down, each
    a (directory, document, calling step) triple, the step reached). An action among `seen`, or
    already on the way down, is not entered; an action that cannot be read ends its chain with
    document None, and the step is None."""
    action = clean_dir(str(step.get("uses", "")).split("@")[0]) if step.get("uses") else ""
    if not str(step.get("uses", "")).startswith("./") or action in seen:
        return
    document = action_document(action)
    if document is None:
        yield ((action, None, step),), None
        return
    runs = document.get("runs") if isinstance(document, dict) else None
    for inner in results_steps(runs if isinstance(runs, dict) else {}):
        yield ((action, document, step),), inner
        for chain, reached in local_action_steps(inner, seen | {action}):
            yield ((action, document, step),) + chain, reached


def own_cache_save(step: dict) -> str | None:
    """How a step's own uses:, its action read as action_of names it, saves a cache, or None where
    it saves none: actions/cache, whose post step saves; actions/cache/save; and actions/setup-go
    with any cache input but false, whose post step saves the Go caches. A local action's uses:
    starts with `./`, so it is none of them."""
    action = action_of(step)
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    if action in ("actions/cache", "actions/cache/save"):
        return action if action.endswith("/save") else f"{action}, whose post step saves"
    if action == "actions/setup-go":
        return (None if spelt(given.get("cache", True)) == "false"
                else "actions/setup-go, whose cache input is not false")
    return None


def cache_save(step: dict) -> str | None:
    """How a step saves a cache, or None where it saves none: actions/cache, whose post step
    saves; actions/cache/save; actions/setup-go with any cache input but false, whose post step
    saves the Go caches; and a local action whose steps save one, at any depth. A remote action is
    read as action_of names it, its owner and repository in any case, as GitHub reads them; a local
    action's path keeps its case, since the runner reads it from the checkout's file system. A
    local action this rule cannot read may save one, so it is named as one."""
    found = own_cache_save(step)
    if found is not None:
        return found
    for chain, inner in local_action_steps(step):
        if inner is None:
            found = f"./{chain[-1][0]}, which this rule cannot read, so it may save one"
        else:
            found = own_cache_save(inner)
        if found:
            # Each action on the way down names the step of its own that led there.
            below = [calling for _, _, calling in chain[1:]] + ([] if inner is None else [inner])
            for (action, _, _), led in reversed(list(zip(chain, below))):
                found = f"./{action}, whose step {step_label(led)} saves one: {found}"
            return found
    return None


def corpus_save_faults(steps: list, index: int) -> list:
    step = steps[index]
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    ids = [str(s.get("id", "")) for s in steps]
    faults = []
    if not CORPUS_SAVE_USES.fullmatch(str(step.get("uses", "")).strip()):
        faults.append("its uses: is not actions/cache/save pinned by a full commit SHA")
    if not str(given.get("key", "")).startswith(CORPUS_FAMILY):
        faults.append(f"its key does not start with {CORPUS_FAMILY}")
    if "if" not in step or if_spelt(step) != CORPUS_SAVE_IF:
        faults.append(f"its if: is not `{CORPUS_SAVE_IF}`")
    if "upload" not in ids[:index]:
        faults.append("it does not stand after step upload")
    return faults


def program_checks(refuse) -> list:
    """Each program check of the spec files, as (its file, its id, the job its test names): a
    YAML document of a spec file with `type: check`, `procedure: program` and a test mapping that
    names a job. A spec file this rule cannot parse as YAML is refused, naming it; the spec-check
    job holds the tree's other rules. No spec directory holds no check."""
    directory = REPO / SPEC_DIR
    if not directory.is_dir():
        return []
    try:
        paths = sorted(p for p in directory.iterdir()
                       if p.name.endswith(SPEC_SUFFIX) and not p.is_symlink() and p.is_file())
    except Exception as exc:
        raise RepositoryInputError(SPEC_DIR, exc) from exc
    found = []
    for path in paths:
        name = f"{SPEC_DIR}/{path.name}"
        try:
            documents = list(yaml.load_all(read_repository_text(path), Loader=UniqueKeyLoader))
        except yaml.YAMLError as exc:
            refuse("m", f"{name}:", f"cannot be read as YAML ({squash(str(exc))}), so whether its program checks "
                                    f"name a job of {CI_RESULTS} is unknown", name)
            continue
        for document in documents:
            test = document.get("test") if isinstance(document, dict) else None
            if isinstance(test, dict) and "job" in test and document.get("type") == "check" \
                    and document.get("procedure") == "program":
                found.append((name, str(document.get("id", "")), str(test["job"])))
    return found


def results_shown(value) -> str:
    """A parsed value of one of rule 19's two files in a message: a mapping or a list as JSON,
    anything else as the workflow spells it."""
    return json.dumps(value, default=str) if isinstance(value, (dict, list)) else spelt(value)


def held_keys(value) -> str:
    """What a key of one of rule 19's two files holds, for a message: a mapping's keys, else the
    value itself, as JSON."""
    return json.dumps(list(value) if isinstance(value, dict) else value, default=str)


def same(value, wanted) -> bool:
    """Whether a parsed value of one of rule 19's two files is exactly `wanted`, its types
    included: a mapping with the same keys, each holding the same value; a list with the same
    values in the same order; and anything else of wanted's own type and equal to it, so a
    boolean is compared as a boolean, and a 1 is no true and no "1"."""
    if isinstance(wanted, dict):
        return (isinstance(value, dict) and set(value) == set(wanted)
                and all(same(value[key], wanted[key]) for key in wanted))
    if isinstance(wanted, list):
        return isinstance(value, list) and len(value) == len(wanted) and all(map(same, value, wanted))
    return type(value) is type(wanted) and value == wanted


def check_private_inputs(file: str, document: dict, refuse) -> None:
    """Rules (d) and (q) over one of rule 19's two files (file, parsed as document): no expression
    of it, each read whole as quote_aware_expressions reads it, and an `if:` read whole, reads the
    vars context or the secrets context outside a quoted string; no `permissions:` of the file or
    of a job grants `id-token: write`, by that key or as write-all; and no step uses
    TAILNET_ACTION or RESULTS_ACTION."""
    for path, text in strings_of(document):
        # An if: is an expression whole where it holds no ${{ }}.
        expressions = list(quote_aware_expressions(text)) or ([text] if path[-1:] == ("if",) else [])
        for expression in dict.fromkeys(squash(e) for e in expressions):
            # A quoted string reads no context, so its text is blanked before the contexts are read.
            read = QUOTED_STRING.sub(" ", expression)
            if VARS_CONTEXT.search(read):
                refuse("d", results_place(file, document, path), f"reads the vars context in `{expression}`", file)
            if SECRETS_CONTEXT.search(read):
                refuse("q", results_place(file, document, path), f"reads the secrets context in `{expression}`",
                       file)

    jobs = document.get("jobs") if isinstance(document.get("jobs"), dict) else {}
    owners = [(f"{file}'s permissions", document)]
    owners += [(f"{file} job {job_id}'s permissions", job) for job_id, job in jobs.items() if isinstance(job, dict)]
    for where, owner in owners:
        if "permissions" not in owner:
            continue
        permissions = owner["permissions"]
        if isinstance(permissions, dict) and spelt(permissions.get("id-token")) == "write":
            refuse("q", where, "grant `id-token: write`", file)
        elif spelt(permissions) == "write-all":
            refuse("q", where, "are `write-all`, which grants `id-token: write`", file)

    for job_id, job in jobs.items():
        for step in results_steps(job if isinstance(job, dict) else {}):
            action, where = action_of(step), f"{file} job {job_id} step {results_label(step)}"
            if action == TAILNET_ACTION or action.startswith(f"{TAILNET_ACTION}/"):
                refuse("q", where, f"uses `{spelt(step['uses'])}`, which joins the tailnet", file)
            elif runs_results_action([step]):
                refuse("q", where, f"uses `{spelt(step['uses'])}`, the results action, which writes results to "
                                   f"Dispatch through the secrets broker", file)


def check_results_caller(caller: dict, refuse) -> None:
    file = CI_RESULTS_PUSH
    triggers = events(caller)
    for trigger in triggers:
        if trigger not in PUSH_TRIGGERS:
            refuse("a", file, f"runs on {trigger}", file)
    push = triggers.get("push")
    if "push" not in triggers:
        refuse("k", f"{file}'s on", "has no push", file)
    elif not isinstance(push, dict) or list(push) != ["branches-ignore"]:
        refuse("k", f"{file}'s on.push", f"holds {held_keys(push)}, where it holds the one key branches-ignore", file)
    elif not same(push["branches-ignore"], RESULTS_BRANCHES_IGNORE):
        refuse("k", f"{file}'s on.push.branches-ignore", f"is {json.dumps(push['branches-ignore'], default=str)}, where "
                                                         f"it is exactly {json.dumps(RESULTS_BRANCHES_IGNORE)}", file)

    jobs = caller.get("jobs") if isinstance(caller.get("jobs"), dict) else {}
    if len(jobs) != 1:
        named = f" ({', '.join(map(str, jobs))})" if jobs else ""
        refuse("p", file, f"holds {len(jobs)} jobs{named}, where it holds exactly one, the call", file)
    keys = list(RESULTS_CALL)
    for job_id, job in jobs.items():
        where = f"{file} job {job_id}"
        job = job if isinstance(job, dict) else {}
        for key in job:
            if key not in RESULTS_CALL:
                refuse("p", where, f"has the key {key}, where its keys are exactly {', '.join(keys[:-1])} and "
                                   f"{keys[-1]}", file)
        for key, wanted in RESULTS_CALL.items():
            if key not in job:
                refuse("p", where, f"has no {key}, where it has exactly `{key}: {results_shown(wanted)}`", file)
            elif not same(job[key], wanted):
                refuse("p", where, f"has `{key}: {results_shown(job[key])}`, where it has exactly "
                                   f"`{key}: {results_shown(wanted)}`", file)

    check_private_inputs(file, caller, refuse)


def check_results_workflow(document: dict, refuse) -> None:
    jobs = {job_id: job if isinstance(job, dict) else {} for job_id, job in (document.get("jobs") or {}).items()}
    reporting = [job_id for job_id, job in jobs.items() if uploads_report(results_steps(job))]

    triggers = events(document)
    for trigger in triggers:
        if trigger not in RESULTS_TRIGGERS:
            refuse("a", CI_RESULTS, f"runs on {trigger}")
    call, schedule = triggers.get(WORKFLOW_CALL), triggers.get("schedule")
    on_call = f"{CI_RESULTS}'s on.{WORKFLOW_CALL}"
    if WORKFLOW_CALL not in triggers:
        refuse("k", f"{CI_RESULTS}'s on", f"has no {WORKFLOW_CALL}")
    elif not isinstance(call, dict) or list(call) != ["inputs"]:
        refuse("k", on_call, f"holds {held_keys(call)}, where it holds exactly the one key inputs")
    else:
        inputs = call["inputs"]
        if not isinstance(inputs, dict) or list(inputs) != [DEPTH_INPUT]:
            refuse("k", f"{on_call}.inputs", f"holds {held_keys(inputs)}, where it holds the one input {DEPTH_INPUT}")
        elif not (isinstance(inputs[DEPTH_INPUT], dict)
                  and same({key: value for key, value in inputs[DEPTH_INPUT].items() if key != "description"},
                           DEPTH_KEYS)):
            refuse("k", f"{on_call}.inputs.{DEPTH_INPUT}", f"is {json.dumps(inputs[DEPTH_INPUT], default=str)}, "
                                                           f"where it is exactly {json.dumps(DEPTH_KEYS)}, with a "
                                                           f"description or none")
    wanted_schedule = [{"cron": RESULTS_CRON}]
    if "schedule" not in triggers:
        refuse("k", f"{CI_RESULTS}'s on", "has no schedule")
    elif not same(schedule, wanted_schedule):
        refuse("k", f"{CI_RESULTS}'s on.schedule", f"is {json.dumps(schedule, default=str)}, where it is exactly "
                                                   f"{json.dumps(wanted_schedule)}")

    check_private_inputs(CI_RESULTS, document, refuse)

    for job_id, job in jobs.items():
        steps = results_steps(job)
        runner = MODELS_RUNNER if job_id == MODELS_JOB else RESULTS_RUNNER
        if job.get("runs-on") != runner:
            refuse("i", f"{CI_RESULTS} job {job_id}", f"runs on {json.dumps(job.get('runs-on'), default=str)}, where job "
                                                      f"{job_id} runs on {runner}")
        for index, step in enumerate(steps):
            where = f"{CI_RESULTS} job {job_id} step {results_label(step)}"
            save = cache_save(step)
            if save is None:
                continue
            if job_id == MODELS_JOB and step.get("id") == CORPUS_SAVE:
                faults = corpus_save_faults(steps, index)
                if faults:
                    refuse("c", where, f"saves a cache ({save}), and {'; '.join(faults)}")
                continue
            refuse("c", where, f"saves a cache ({save})")

    if GO_CHECKS in jobs:
        given = jobs[GO_CHECKS].get("if")
        if given is None or spelt(given) != GO_CHECKS_IF:
            refuse("n", f"{CI_RESULTS} job {GO_CHECKS}", (f"has `if: {spelt(given)}`" if given is not None
                                                          else "has no if:") + f", where it has `if: {GO_CHECKS_IF}`")

    for job_id in reporting:
        job, steps = jobs[job_id], results_steps(jobs[job_id])
        where = f"{CI_RESULTS} job {job_id}"
        if "name" in job:
            refuse("l", where, f"has `name: {spelt(job['name'])}`")
        by_id = {}
        for step in steps:
            by_id.setdefault(str(step.get("id", "")), step)

        ids = [str(step.get("id", "")) for step in steps]
        missing = [step_id for step_id in RESULTS_ORDER if step_id not in ids]
        for step_id in missing:
            refuse("j", where, f"has no step {step_id}")
        if not missing:
            at = [ids.index(step_id) for step_id in RESULTS_ORDER]
            if at != list(range(at[0], at[0] + len(RESULTS_ORDER))):
                ran = ", ".join(results_label(step) for step in steps[min(at):max(at) + 1])
                refuse("j", where, f"runs {ran}, where steps {', '.join(RESULTS_ORDER)} run in that order with no "
                                   f"other step between them")
        for step_id, wanted in RESULTS_IFS.items():
            if step_id not in by_id:
                continue
            if "if" not in by_id[step_id]:
                refuse("j", f"{where} step {step_id}", f"has no if:, where it has `if: {wanted}`")
            elif if_spelt(by_id[step_id]) != wanted:
                refuse("j", f"{where} step {step_id}", f"has `if: {if_spelt(by_id[step_id])}`, where it has "
                                                       f"`if: {wanted}`")
        if "upload" in by_id:
            upload, wanted = by_id["upload"], upload_inputs(job_id)
            uses = spelt(upload.get("uses", ""))
            if not UPLOAD_USES.fullmatch(uses):
                refuse("j", f"{where} step upload", f"has `uses: {uses}`, where it uses {UPLOAD_ACTION} pinned by a "
                                                    f"full commit SHA")
            if "with" not in upload:
                refuse("j", f"{where} step upload", f"has no with:, where it has exactly "
                                                    f"`with: {results_shown(wanted)}`")
            elif not same(upload["with"], wanted):
                refuse("j", f"{where} step upload", f"has `with: {results_shown(upload['with'])}`, where it has "
                                                    f"exactly `with: {results_shown(wanted)}`")
        # Rule 18's reading of a job's go test lines, held to the same list.
        listed, others = report_lines(steps)
        for step, text in others:
            refuse("j", f"{where} step {results_label(step)}", f"runs `{text}`, which is not a line of "
                                                               f"ci_workflow_rules.py's REPORT_FORMS: {REPORT_FORMS_SHOWN}")
        if not listed:
            refuse("j", where, f"runs no line of ci_workflow_rules.py's REPORT_FORMS: {REPORT_FORMS_SHOWN}")

    for name, check_id, job in program_checks(refuse):
        if job not in reporting:
            refuse("m", f"{name}:", f"check {check_id} names job {job}, which no job of {CI_RESULTS} that uploads "
                                    f"its report ({UPLOAD_ACTION}) is (its jobs: {', '.join(reporting) or 'none'})",
                   name)


def check_ci_results_workflow(problems: list) -> None:
    """Rule 19: .github/workflows/ci-results.yaml, the reusable workflow whose jobs upload their
    reports, and .github/workflows/ci-results-push.yaml, which calls it on a push, hold the shape
    Dispatch takes a run of, and no stored secret, ID token or join of the tailnet, and each
    program check of the spec files names a job of ci-results.yaml that reports, each letter as
    RESULTS_WHY says why:

    (a) ci-results.yaml runs on workflow_call and on the schedule, and ci-results-push.yaml on a
        push, and neither on any other trigger;
    (c) no step of any job saves a cache (cache_save), but job formal-models' step corpus-save in
        the one shape RESULTS_WHY gives, which saves at the depth deep alone (CORPUS_SAVE_IF);
    (d) no expression of either file, an `if:` read whole, reads the vars context;
    (i) job formal-models of ci-results.yaml runs on ubuntu-24.04-arm (MODELS_RUNNER), and each
        other job on ubuntu-24.04 (RESULTS_RUNNER);
    (j) in each job that reports, steps checks, tests and upload run in that order with no other
        step between them, tests and upload each with its one `if:` of RESULTS_IFS; step upload
        uses UPLOAD_ACTION pinned by a full commit SHA (UPLOAD_USES), and its `with:` is exactly
        upload_inputs of the job, compared with its types (same); and each line of the job's run:
        steps that holds a go test is a line of REPORT_FORMS, and one is, as report_lines, rule
        18's reading, reads them;
    (k) the triggers of ci-results.yaml are exactly the call, whose one key is inputs, the one
        input depth with DEPTH_KEYS and a description or none, and the one schedule
        RESULTS_CRON; those of ci-results-push.yaml are exactly the push with branches-ignore
        RESULTS_BRANCHES_IGNORE; each of these shapes is compared with its types (same);
    (l) no job that reports carries a `name:`;
    (m) each program check of the spec files names, as its job, a job of ci-results.yaml that
        reports;
    (n) job go-checks carries `if: (inputs.depth || 'deep') == 'ci'` (GO_CHECKS_IF), so it runs
        at the depth ci alone;
    (p) ci-results-push.yaml holds exactly one job, whose keys are exactly those of RESULTS_CALL,
        each with its one value there, compared with its types (same): `permissions: {contents:
        read}` and the call of main's copy of ci-results.yaml, so a secrets: in any form, a with:,
        a name: and an if: are refused; neither file is there without the other; and no job of
        another workflow file of the directory, ci-results.yaml itself among them, calls
        ci-results.yaml (RESULTS_CALL_USES: its local path, or this repository's file at any ref),
        whatever it passes;
    (q) in either file, no expression, an `if:` read whole, reads the secrets context, in any
        spelling (SECRETS_CONTEXT); no `permissions:` of the file or of a job grants `id-token:
        write`, by that key or as write-all; and no step uses TAILNET_ACTION, which joins the
        tailnet, or RESULTS_ACTION, which writes results through the secrets
        broker (check_private_inputs reads both files for (d) and (q)).

    It reads the files through directory_workflows, and passes, reading nothing more, when the
    directory holds neither; with one alone it is refused under (p), naming the one missing, and
    the letters read the one there. Each refusal names its letter, the file and the job or step."""
    workflows = directory_workflows()
    document, caller = workflows.get(CI_RESULTS), workflows.get(CI_RESULTS_PUSH)
    if document is None and caller is None:
        return

    def refuse(letter: str, where: str, what: str, file: str = CI_RESULTS) -> None:
        problems.append(error(file, f"{where} {what}: rule 19 ({letter}) of check-workflow-files.sh refuses it, since "
                                    f"{RESULTS_WHY[letter]}"))

    if caller is None:
        refuse("p", CI_RESULTS_PUSH, f"is missing, while {CI_RESULTS} is there")
    else:
        check_results_caller(caller, refuse)
    if document is None:
        refuse("p", CI_RESULTS, f"is missing, while {CI_RESULTS_PUSH} is there", CI_RESULTS_PUSH)
    else:
        check_results_workflow(document, refuse)

    for name, workflow in workflows.items():
        jobs = workflow.get("jobs") if name != CI_RESULTS_PUSH and isinstance(workflow, dict) else None
        for job_id, job in (jobs if isinstance(jobs, dict) else {}).items():
            uses = str(job.get("uses", "")).strip() if isinstance(job, dict) else ""
            if RESULTS_CALL_USES.fullmatch(uses):
                refuse("p", f"{name} job {job_id}", f"calls `{uses}`, where no workflow but {CI_RESULTS_PUSH} calls "
                                                    f"{CI_RESULTS}", name)


# ------------------------------------------------- the jobs ci-ok's accounting reads
# Rule 16. ci-ok.sh fails a job its classes say the first job selected unless the job succeeded,
# and ci-ok-report.sh reads every selected job's result for the verdict it posts; both read each
# job's class off its own if: (ci-ok-classes.jq). What they read only holds while ci.yaml's jobs
# keep the shape below.
#
# Lists of ci-ok's four classes, one name for each, which nothing reads: ci-ok-classes.jq reads
# each job's class off its own if:. A list of every job beside the jobs is the line two pull
# requests that each add a job both edit, and a list nothing reads would stand beside the jobs
# unremarked.
OLD_CLASS_LISTS = ("CI_OK_SELECTED_BY", "CI_OK_PULL_REQUEST_ONLY", "CI_OK_MERGE_GROUP_ONLY", "CI_OK_ALWAYS_RUN")
# The program every reader of ci-ok's classes runs (ci_ok_classes.py), whose unclassified jobs this
# rule refuses. Read from the tree checked, as every other input of the check is.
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
# Each of the two carries the one `name:` dispatch_name gives it, and no other. GitHub evaluates
# a job's name only when the job runs. ci-ok runs on every event, and is named `ci-ok` on every
# run but a limited dispatch (limited_dispatch): a dispatch of any ref other than exactly
# refs/heads/main, or, where ci.yaml's dispatch takes the input formal-models-deep, any dispatch
# that sets it, which runs formal-models alone. pr-title runs on every run but
# a draft's (PR_TITLE_IF), and its steps check nothing on a dispatch or a scheduled run, where it
# carries a name of its own. A draft's run skips it, leaves the name unevaluated, and its check
# run carries the expression's text, which is no pr-title either. A dispatch of a branch tests the
# branch's own tree, not its merge with the base, and its check runs land on the branch's head,
# which is a pull request's head: under the plain name that commit would carry a second ci-ok with
# another tree's verdict.
#
# Whether a dispatch is of main is read by a shell test in the changes job (REF_STEP), not by an
# expression: GitHub's `==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false
# for the branches refs/heads/Main and refs/heads/MAIN, which git accepts. The step writes
# is_main=true only for exactly refs/heads/main, and the changes job hands it on as REF_OUTPUT.
# pr-title needs no job, so it cannot read that output, and its name carries the event alone.
#
# A MERGE_GROUP_CHECKS check (workflow_paths.py) is posted on a pull request's head by another
# workflow, so its ci.yaml job runs on a merge group's first attempt and on a scheduled run
# (MERGE_GROUP_CHECK_JOB_IF) and carries merge_group_check_name's expression, which is the check on
# that attempt alone.
VERDICT_JOB = "ci-ok"
REF_OUTPUT = "ref_is_main"
REF_OUTPUT_VALUE = "${{ steps.ref.outputs.is_main }}"
REF_STEP_ID = "ref"
REF_STEP_NAME = "Read whether this run's ref is exactly refs/heads/main"
REF_STEP_RUN = ('if [ "$GITHUB_REF" = refs/heads/main ]; then echo is_main=true; else echo is_main=false; fi '
                '>> "$GITHUB_OUTPUT"')


def limited_dispatch(deep_dispatch: bool) -> str:
    """The expression true on a dispatch whose ci-ok must not be the required check's: one of a ref
    other than exactly refs/heads/main, and, where the dispatch takes formal-models-deep, one that
    sets it, which runs formal-models alone at the depth deep."""
    off_main = f"needs.changes.outputs.{REF_OUTPUT} != 'true'"
    scope = f"(inputs.formal-models-deep || {off_main})" if deep_dispatch else off_main
    return f"github.event_name == 'workflow_dispatch' && {scope}"


def dispatch_name(job_id: str, limited: str) -> str:
    """The required check's name expression; a limited dispatch names its verdict separately."""
    if job_id == VERDICT_JOB:
        return f"${{{{ {limited} && 'ci-ok (dispatch)' || 'ci-ok' }}}}"
    return ("${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || "
            "github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}")


# pr-title's one `if:`: every event this file runs on, a draft's pull request apart, so its name is
# evaluated on a dispatch and a scheduled run too.
PR_TITLE_IF = "${{ !github.event.pull_request.draft }}"
# The verdict job's step that sets every other ci-ok on the head to its conclusion, and the one
# `if:` it carries (reconcile_condition): it runs after a failed verdict (always()), on no limited
# dispatch, since every other ci-ok on such a head is a pull request's or the queue's, and
# not where the hold step runs (HOLD_TERM): a merge group's first attempt whose verdict failed,
# where every ci-ok posted on the head is failure already and the hold must be the job's last
# step (.github/scripts/ci-ok-hold.sh's header).
RECONCILE_STEP = "Set every other ci-ok on this head to this job's conclusion"
HOLD_TERM = "steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1'"


def reconcile_condition(limited: str) -> str:
    return f"${{{{ always() && !({limited}) && !({HOLD_TERM}) }}}}"


# ci.yaml's env entry naming the jobs outside ci-ok's accounting: the job that exists to stop a
# doomed merge-group run, VERDICT_JOB, which reports no verdict to itself, every other
# REQUIRED_CHECKS job, whose own check run the queue reads, and the jobs a pull request alone runs
# that no merge group waits for (changelog-fragments).
EXEMPT_LIST = "CI_OK_EXEMPT"


def quoted_names(named: str) -> set:
    """The single-quoted strings of a `name:` that is an expression, which are the names it can
    evaluate to, and nothing for a plain name."""
    return set(re.findall(r"'([^']*)'", named)) if "${{" in named else set()


# A job that can be named ci-ok must not keep always() true after the whole run is cancelled.
# Only job conditions are read: the verdict's reconcile step still needs always(). A
# single-quoted string calls nothing; ci_router_outputs.STRING reads one ('' is a quote inside it).
STRING_LITERAL = re.compile(STRING)
ALWAYS_FUNCTION = re.compile(r"\balways\s*\(\s*\)", re.I)


def check_ci_ok_cancellation(document: dict, problems: list) -> None:
    """Refuse always() in the job-level `if:` of a job that can carry VERDICT_JOB: one whose id is
    that name with no `name:`, one whose plain `name:` is that name, or one whose `name:`
    expression holds it among quoted_names' literals. always() is true on a cancelled run too,
    which would start the verdict on a runner after the whole run is cancelled. It reads neither a
    step's condition nor a call inside a quoted string, and it checks the workflow's structure, not
    how GitHub ends a cancelled run."""
    for job_id, job in (document.get("jobs") or {}).items():
        job = job or {}
        named = str(job.get("name", job_id))
        if named != VERDICT_JOB and VERDICT_JOB not in quoted_names(named):
            continue
        condition = str(job.get("if", ""))
        if ALWAYS_FUNCTION.search(STRING_LITERAL.sub("''", condition)):
            problems.append(error(WORKFLOW, f"job {job_id} can carry {VERDICT_JOB} (`name: {squash(named)}`) and its "
                                            f"`if:` calls `always()` (`if: {squash(condition)}`), which is true on a "
                                            f"cancelled run too: use `!cancelled()` so failures and skips still reach "
                                            f"the verdict without starting it after the whole run is cancelled"))


def check_ci_ok(documents: dict, problems: list) -> None:
    """Rule 16. ci-ok-classes.jq leaves unclassified a job CI_OK_EXEMPT does not name whose if:
    tests two outputs of changes, or one for not 'true', since ci-ok.sh judges a job by one output
    and fails a job in no class; this rule refuses each such job, and works no class out again.
    The env binds no list of those classes (OLD_CLASS_LISTS). Every job but `changes` must end
    with the report step, or a merge-group run that job's failure decides posts no ci-ok until
    the verdict job has waited for every other job, and a job that calls a workflow must hand that
    workflow `ci-ok-changes` for its job's report step. Each REQUIRED_CHECKS name is a job of this
    file that carries the name dispatch_name gives it, or for a MERGE_GROUP_CHECKS name the one
    merge_group_check_name gives it, no other job carries it or a name expression that can
    evaluate to it, VERDICT_JOB's reconcile step (RECONCILE_STEP) carries reconcile_condition, and
    VERDICT_JOB must need every job of the file but itself and the exempt ones: a job outside its
    needs: ends after the verdict that says nothing about it. A job EXEMPT_LIST names is outside
    all of that: it is in no class, it needs no report step, and it must carry none, since ci-ok.sh
    fails a result for a job in no class; it passes no `ci-ok-changes` either, the input a called
    workflow's report step reads. A job that can carry VERDICT_JOB, by any of the three names
    check_ci_ok_cancellation reads, must not call always() in its job-level `if:`.

    It judges ci.yaml's jobs alone: the classes are read off ci.yaml's jobs, and a job that gave
    its steps to a called file keeps its caller here, which is the job ci-ok's verdict needs and the
    one the report step of the called file names. What that called file owes is checked from here
    all the same, through the caller's `uses:`, read out of the document set."""
    import ci_ok_classes

    document = documents[WORKFLOW]
    check_ci_ok_cancellation(document, problems)
    dispatch = events(document).get("workflow_dispatch") or {}
    deep_dispatch = "formal-models-deep" in ((dispatch.get("inputs") or {}) if isinstance(dispatch, dict) else {})
    limited = limited_dispatch(deep_dispatch)
    reconcile_if = reconcile_condition(limited)
    jobs = document.get("jobs") or {}
    env = document.get("env") or {}
    for name in OLD_CLASS_LISTS:
        if name in env:
            problems.append(error(WORKFLOW, f"the env binds {name}, a list of ci-ok's classes, which ci-ok reads off "
                                            f"each job's if: ({CLASSES_PROGRAM}): delete it"))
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
            want_name = merge_group_check_name(job_id) if merge_group else dispatch_name(job_id, limited)
            if named != want_name:
                carried = f"carries `name: {named}`" if "name" in (job or {}) else "carries no `name:`"
                kind = " that another workflow posts on a pull request's head" if merge_group else ""
                others = (f"every other run that runs the job reports {job_id}" if job_id == VERDICT_JOB else
                          f"a pull request's and a merge group's run report {job_id}, and a dispatch of main "
                          f"and a scheduled run, which carry no pull request's text to check, report "
                          f"{job_id} (dispatch) and {job_id} (schedule)")
                dispatched = ("a workflow_dispatch run of any ref but exactly refs/heads/main, or any formal-models-deep "
                              "dispatch, which runs formal-models alone," if job_id == VERDICT_JOB and deep_dispatch
                              else "a workflow_dispatch run of any ref but exactly refs/heads/main, which tests that ref's "
                                   "tree rather than a merge with the base,")
                why = (f"it reports {job_id} on a merge group's first attempt alone, a scheduled run, which no "
                       f"merge group started, reports {job_id} (schedule), and every run that skips it posts the "
                       f"expression's text, never a passing {job_id}" if merge_group else
                       f"{dispatched} reports under a name of its own and never sits beside "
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
        if isinstance(step, dict) and step.get("name") == RECONCILE_STEP and str(step.get("if", "")) != reconcile_if:
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB}'s step \"{RECONCILE_STEP}\" carries `if: "
                                            f"{squash(str(step.get('if', '')))}`: give it `if: {reconcile_if}`, so that "
                                            f"it runs after a failed verdict, on no limited workflow_dispatch run (one of "
                                            f"a ref other than exactly refs/heads/main, or one that runs formal-models "
                                            f"alone), since such a dispatch's verdict is no pull request's and must set "
                                            f"none of a pull request's ci-ok check runs, and not after the hold step, "
                                            f"which must end the job"))
    # The output the name and the reconcile step read, and the one step that writes it.
    changes = jobs.get(ROUTER_JOB) or {}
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
        if job_id == ROUTER_JOB:
            continue
        if job_id in exempt:
            # An exempt job must report nothing: ci-ok.sh fails a result for a job in no class,
            # and the job is in none.
            hands_changes = str((job.get("with") or {}).get("ci-ok-changes", "")) != ""
            if hands_changes or any((step or {}).get("uses") == REPORT_ACTION for step in job.get("steps") or []):
                problems.append(error(WORKFLOW, f"job {job_id} is in {EXEMPT_LIST}, yet it reports to "
                                                f"ci-ok, which fails a result for a job in none of its classes; drop the "
                                                f"{REPORT_ACTION} step and any `ci-ok-changes`, or drop {job_id} from "
                                                f"{EXEMPT_LIST}"))
            continue
        if "uses" in job:
            if str((job.get("with") or {}).get("ci-ok-changes", "")) != REPORT_CHANGES:
                problems.append(error(WORKFLOW, f"job {job_id} calls {job['uses']} without "
                                                f"`ci-ok-changes: {REPORT_CHANGES}`, so the called job cannot report to ci-ok"))
            # The called file is the set's: workflow_documents parsed every workflow ci.yaml calls,
            # and a `uses:` the set does not hold is either a workflow of another repository or a
            # path this repository has not got, which workflow_documents has already refused.
            path = str(job["uses"]).removeprefix("./")
            called = documents.get(path) or {}
            callers = workflow_callers(document).get(path, [job_id])
            # Only the jobs of that file this caller runs (called_job_owners): a file several
            # jobs call holds one job per caller, each reporting under its own caller's id.
            called_jobs = {name: j for name, j in (called.get("jobs") or {}).items()
                           if job_id in called_job_owners(callers, name)}
            # The job that reports is the called workflow's job whose last step is the report:
            # always() first, so it runs after a failed step too, and ended only by the call's own
            # condition (the ci-ok-changes input, in docs-site.yaml and worker-image.yaml alike). Its
            # `job:` is the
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


# ------------------------------------------------- the aggregate of each unit
# Rule 20. A unit runs whichever of its tests the change selected, so the check of the job that
# runs its legs proves no fixed set of tests. Each unit `bazel/bazel-select.sh units` lists whose
# steps run Bazel's `test` has one aggregate: a job of the unit's workflow named
# `unit <caller>/<unit>`, so its check reads `<caller> / unit <caller>/<unit>`, whose
# UNIT_RESULT_ACTION step judges the legs the selector planned. The job that runs the legs (the
# producer) reads the unit's plan in a `mode: plan` step of the same action and hands its state on
# as a job output; the aggregate needs the producer, runs where that output is `planned` and the run
# is not cancelled, reads the repository alone, and passes the producer's one result for every leg.
# So an unselected unit's aggregate is skipped, and a failed, cancelled, missing or skipped planned
# leg refuses it. A unit no Bazel test runs in has none: the action judges test evidence alone.
UNIT_RESULT_ACTION = "./.github/actions/ci-unit-result"
UNIT_CHANGES = "${{ inputs.ci-ok-changes }}"
UNIT_PERMISSIONS = {"contents": "read"}
# The two terms of a plan step's `if:`: it runs after a failed step, so a refused plan fails the
# producer then too, and only on a call whose `changes` succeeded, since a fail-open run and a call
# that passes no `ci-ok-changes` have no plan, and a refusal there would fail a producer whose
# tests passed.
PLAN_OPENS = "${{ !cancelled() &&"
PLAN_SUCCESS = "fromJSON(inputs.ci-ok-changes || '{}').result == 'success'"
INPUT_COMPARED = re.compile(r"inputs\.([A-Za-z0-9_-]+)\s*==\s*'([^']*)'")
STATE_OUTPUT = re.compile(r"\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.state\s*\}\}")
AGGREGATE_IF = re.compile(r"\$\{\{ (?:inputs\.job == '(?P<caller>[^']*)' && )?!cancelled\(\) && "
                          r"needs\.(?P<producer>[A-Za-z0-9_-]+)\.outputs\.(?P<output>[A-Za-z0-9_-]+) == 'planned' \}\}")


@dataclass(frozen=True)
class UnitStep:
    """A UNIT_RESULT_ACTION step that names a unit, under one caller of ci.yaml it runs for, with
    its `unit:` and its job's name read through that caller's literal inputs."""
    caller: str
    path: str
    job_id: str
    job: dict
    step: dict
    unit: str
    name: str

    @property
    def plan(self) -> bool:
        return str((self.step.get("with") or {}).get("mode", "evaluate")) == "plan"

    @property
    def where(self) -> str:
        return f"job {self.job_id} of {self.path}"


def runs_for(holder: dict, given: dict) -> bool:
    """Whether a job or step of a called file runs for a caller that passes the literal inputs
    `given`: not when its `if:` compares an input with literals none of which is the caller's value
    of that input (`inputs.job == 'envoy-infra-build'`, `inputs.lane == 'pull-request'`)."""
    condition = str(holder.get("if") or "")
    for key, value in given.items():
        compared = [literal for name, literal in INPUT_COMPARED.findall(condition) if name == key]
        if compared and value not in compared:
            return False
    return True


def read_through(text, given: dict) -> str:
    """`text` with each `${{ inputs.<name> }}` the caller passes as a literal read as that value."""
    return CALLER_VALUE.sub(lambda named: given.get(named.group(1), named.group(0)), squash(str(text)))


def unit_steps(documents: dict) -> list:
    """A UnitStep for each UNIT_RESULT_ACTION step with a `unit:` in a workflow ci.yaml calls, under
    each caller whose literal inputs run its job and the step (runs_for)."""
    ci_jobs = documents[WORKFLOW].get("jobs") or {}
    found = []
    for path, callers in workflow_callers(documents[WORKFLOW]).items():
        for job_id, job in ((documents.get(path) or {}).get("jobs") or {}).items():
            steps = [step for step in job.get("steps") or [] if isinstance(step, dict)
                     and step.get("uses") == UNIT_RESULT_ACTION and "unit" in (step.get("with") or {})]
            for caller in called_job_owners(callers, job_id):
                given = {str(key): str(value) for key, value in ((ci_jobs.get(caller) or {}).get("with") or {}).items()
                         if "${{" not in str(value)}
                if runs_for(job, given):
                    found += [UnitStep(caller, path, job_id, job, step, read_through(step["with"]["unit"], given),
                                       read_through(job.get("name", job_id), given))
                              for step in steps if runs_for(step, given)]
    return found


def aggregate_faults(found: UnitStep, workflow: str, producer: str, documents: dict, steps: list) -> list:
    """What keeps `found`, an evaluating step, from being the aggregate of its unit, whose legs job
    `producer` of `workflow` runs, each fault a clause naming what to write instead. `steps` are
    every UnitStep, the producer's plan step among them."""
    unit, job, faults = found.unit, found.job, []
    given = found.step.get("with") or {}
    if found.name != f"unit {unit}":
        faults.append(f"is named `{found.name}`: name it `unit {unit}`, so that its check reads "
                      f"`{found.caller} / unit {unit}`")
    if found.path != workflow:
        faults.append(f"is not in {workflow}, whose job {producer} runs unit {unit}'s legs")
        return faults
    needs = job.get("needs") or []
    needs = [needs] if isinstance(needs, str) else [str(need) for need in needs]
    if needs != [producer]:
        faults.append(f"needs {', '.join(needs) or 'no job'}: give it `needs: {producer}`, the job that runs unit "
                      f"{unit}'s legs and reads its plan")
    result = f"${{{{ needs.{producer}.result }}}}"
    if squash(str(given.get("result", ""))) != result:
        faults.append(f"passes `result: {squash(str(given.get('result', '')))}`: pass `result: {result}`, the one "
                      f"result of every leg of unit {unit}")
    if squash(str(given.get("changes", ""))) != UNIT_CHANGES:
        faults.append(f"passes `changes: {squash(str(given.get('changes', '')))}`: pass `changes: {UNIT_CHANGES}`, "
                      f"the selector's answer the plan of unit {unit} is read from")
    if job.get("permissions") != UNIT_PERMISSIONS:
        faults.append("does not hold `permissions: contents: read` alone: it posts no check, and its checkout and "
                      "downloads need only the read of the repository")
    gate = AGGREGATE_IF.fullmatch(squash(str(job.get("if", ""))))
    want_if = (f"${{{{ !cancelled() && needs.{producer}.outputs.<output> == 'planned' }}}}, with `inputs.job == "
               f"'{found.caller}' &&` first where the file has more than one caller")
    if not gate or gate["producer"] != producer or gate["caller"] not in (None, found.caller):
        faults.append(f"carries `if: {squash(str(job.get('if', '')))}`: give it `if: {want_if}`, so that it is "
                      f"skipped where the selector planned no leg of unit {unit} and judges every run that planned one")
        return faults
    source = ((documents.get(workflow) or {}).get("jobs") or {}).get(producer) or {}
    output = str((source.get("outputs") or {}).get(gate["output"], ""))
    read = STATE_OUTPUT.fullmatch(output.strip())
    plans = [one for one in steps if one.plan and read and one.caller == found.caller and one.path == workflow
             and one.job_id == producer and one.step.get("id") == read.group(1)]
    if not plans:
        faults.append(f"reads output {gate['output']} of job {producer}, which is no `steps.<id>.outputs.state` of a "
                      f"`mode: plan` step of {UNIT_RESULT_ACTION} in that job: read unit {unit}'s plan there")
        return faults
    plan = plans[0]
    if plan.unit != unit:
        faults.append(f"reads the plan of unit {plan.unit} (step {read.group(1)} of job {producer}), not unit {unit}'s")
    if squash(str((plan.step.get("with") or {}).get("changes", ""))) != UNIT_CHANGES:
        faults.append(f"reads a plan whose step {read.group(1)} of job {producer} does not pass `changes: {UNIT_CHANGES}`")
    condition = squash(str(plan.step.get("if", "")))
    if not condition.startswith(PLAN_OPENS) or PLAN_SUCCESS not in condition:
        faults.append(f"reads a plan whose step {read.group(1)} of job {producer} carries `if: {condition}`: open it with "
                      f"`!cancelled() &&` and hold `{PLAN_SUCCESS}`, so a refused plan fails {producer} after a failed "
                      f"step too, and a call with no plan refuses none")
    order = [step for step in source.get("steps") or [] if isinstance(step, dict)]
    reports = [index for index, step in enumerate(order) if step.get("uses") == REPORT_ACTION]
    if reports and order.index(plan.step) > reports[0]:
        faults.append(f"reads a plan whose step {read.group(1)} of job {producer} comes after its ci-ok report step, "
                      f"which then reports the job without that step's refusal")
    return faults


def check_unit_aggregates(documents: dict, problems: list) -> None:
    """Rule 20: each unit the unit reader lists whose steps run Bazel's `test` has exactly one
    aggregate under its caller, a UnitStep that evaluates it and whose shape aggregate_faults
    accepts; a unit no Bazel test runs in has none; and no step of UNIT_RESULT_ACTION names a unit
    the reader does not list, or a unit of another caller than the one it runs under."""
    units = {f"{caller}/{name}": entry for caller, by_unit in unit_answer().items() for name, entry in by_unit.items()}
    steps = unit_steps(documents)
    aggregates = defaultdict(list)
    for found in steps:
        entry = units.get(found.unit)
        if found.unit.split("/", 1)[0] != found.caller or entry is None:
            why = (f"which is no unit of {found.caller}, the caller it runs under" if entry is not None
                   else f"which `{UNIT_PROGRAM} units` does not list, as no BAZEL_UNIT of the workflows declares it")
            problems.append(error(found.path, f"{found.where} names unit {found.unit} to {UNIT_RESULT_ACTION} under "
                                              f"ci.yaml's {found.caller}, {why}: name a unit the reader lists for "
                                              f"that caller, or drop the step"))
            continue
        if found.plan:
            continue
        commands = sorted({str(step.get("command")) for run in entry.get("runs") or [] for step in run.get("steps") or []})
        if "test" not in commands:
            ran = f"`bazel {' '.join(commands)}` and no `bazel test`" if commands else "no Bazel step"
            problems.append(error(found.path, f"{found.where} evaluates unit {found.unit}, whose steps run {ran}, so "
                                              f"{UNIT_RESULT_ACTION}, which judges test evidence alone, refuses it whenever "
                                              f"it is planned: drop the job"))
            continue
        aggregates[found.unit].append(found)
    for unit, entry in sorted(units.items()):
        runs = entry.get("runs") or []
        if not any(step.get("command") == "test" for run in runs for step in run.get("steps") or []):
            continue
        producers = sorted({(str(run["workflow"]), str(run["job"])) for run in runs})
        found = aggregates.get(unit) or []
        if len(producers) != 1:
            problems.append(error(producers[0][0] if producers else WORKFLOW,
                                  f"unit {unit} runs its legs in {len(producers)} jobs "
                                  f"({', '.join(f'{job} of {path}' for path, job in producers)}), and its aggregate "
                                  f"needs the one job that runs them and reads its plan"))
            continue
        (workflow, producer), = producers
        if not found:
            problems.append(error(workflow, f"unit {unit} runs Bazel tests in job {producer} of {workflow}, and no job "
                                            f"evaluates it with {UNIT_RESULT_ACTION}: add its aggregate, a job named "
                                            f"`unit {unit}` that needs {producer}, so that its check "
                                            f"`{unit.split('/', 1)[0]} / unit {unit}` passes only when every leg the "
                                            f"selector planned ran and passed"))
            continue
        if len(found) > 1:
            problems.append(error(found[0].path, f"unit {unit} has {len(found)} aggregates "
                                                 f"({', '.join(sorted(one.where for one in found))}): keep one, so "
                                                 f"that one check names it"))
        for one in found:
            for fault in aggregate_faults(one, workflow, producer, documents, steps):
                problems.append(error(one.path, f"{one.where}, the aggregate of unit {unit}, {fault}"))


# ------------------------------------------------- what check-workflow-files.sh runs
def check(documents: dict | None = None, reported_inputs: set[str] | None = None,
          refused_workflows: set[str] | None = None) -> tuple:
    """Every rule of this module over the tree at the working directory, as (the refusals, the
    report lines). The rules that hold the router (ROUTER_RULES: 12, 13, 14, 16, 17 and 20) read
    ci.yaml and every workflow its jobs call, and run where ci.yaml holds ROUTER_JOB; the
    others (15, 18 and 19) read the workflow directory, and run on every tree. When `documents` is
    given ({repo-relative-path: parsed_doc} for every clean workflow in WORKFLOW_DIR), the rules
    reuse those already-parsed mappings instead of re-reading and re-parsing every workflow.
    `refused_workflows` names the workflow files check-workflow-files.sh's rules 3 and 4 refused
    (one that cannot be read or composed, or that repeats a key or writes one as an alias): where
    the read of one of them stops these rules, they return no refusal of their own, since what
    they would read of that file is unknown and a second refusal of the same fault would say
    nothing more. Any other read that stops them, of a workflow file that composes but cannot be
    constructed or of an action file among them, keeps the refusals already found and adds its
    own annotation, unless `reported_inputs`, the action files whose read or syntax errors rule 11
    already reported, names that file."""
    global _PRELOADED_WORKFLOWS
    problems: list = []
    report: list = []
    previous = _PRELOADED_WORKFLOWS
    if documents is not None:
        _PRELOADED_WORKFLOWS = {path: normalize_workflow(doc) for path, doc in documents.items()}
    try:
        workflows = directory_workflows()
        router = workflows.get(WORKFLOW)
        if isinstance(router, dict) and ROUTER_JOB in (router.get("jobs") or {}):
            router_docs = workflow_documents(problems)
            for rule in ROUTER_RULES:
                rule(router_docs, problems)
        check_one_merge_group_workflow(problems)
        report += check_report_steps(workflows, problems)
        check_ci_results_workflow(problems)
    except RepositoryInputError as refusal:
        if refusal.path in (refused_workflows or ()):
            return [], report
        if refusal.path not in (reported_inputs or ()):
            problems.append(refusal.annotation())
    finally:
        _PRELOADED_WORKFLOWS = previous
    return list(dict.fromkeys(problems)), report

ROUTER_RULES = (
    check_push_conditions,
    lambda documents, problems: check_rerun_guard(documents[WORKFLOW], problems),
    check_cache_round_trip,
    check_ci_ok,
    lambda documents, problems: check_binaries_fill(BINARIES_FILLS, problems),
    check_unit_aggregates,
)
