"""The rules about ci.yaml and the workflows beside it that check-workflow-files.sh runs as its rules
12 to 17 (its header numbers and says each): what no condition in ci.yaml may say, what every
job's condition must say, what the cache fill workflows (CACHE_WORKFLOWS) must save for the entries ci.yaml
restores, that no other workflow of this repository runs on a merge group, the shape of ci.yaml's
jobs that ci-ok's accounting reads, with no `always()` in the job condition of a job that can carry
ci-ok, and what ci-caches.yaml's browser-binaries fill must run. None of them reads which files a
change touched.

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
    in path order. The three rules that walk the directory - the push-condition rule (through
    ci_only_documents), the cache rule and the merge-group rule - read this one answer: parsing
    each file for each of them is a second read of every workflow in the repository. When check()
    is given pre-parsed documents from check-workflow-files.sh, those are reused directly without
    re-parsing from disk."""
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


# The actions that restore a cache entry, and those that save one: actions/cache restores and
# registers a post-job save.
# Rule 14 compares a step's action, as action_of reads it, with these.
RESTORE_ACTIONS = ("actions/cache/restore", "actions/cache")
SAVE_ACTIONS = ("actions/cache/save", "actions/cache")


def job_cache_steps(job: dict, action: str) -> list:
    """Every cache step of one job that restores (`restore`, RESTORE_ACTIONS) or saves (`save`,
    SAVE_ACTIONS), as (its family, its with:); actions/cache is one of each."""
    actions = RESTORE_ACTIONS if action == "restore" else SAVE_ACTIONS
    return [(cache_family(str((step.get("with") or {}).get("key", ""))), step.get("with") or {})
            for step in ((job or {}).get("steps") or [])
            if action_of(step or {}) in actions]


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
        if any(action_of(inner or {}) in RESTORE_ACTIONS + SAVE_ACTIONS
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
                    and action_of(s or {}) == "actions/cache/restore"), None)
    return None if restore is None else str((restore.get("with") or {}).get("key", "")).strip()


def save_families(steps: list, where: str) -> tuple:
    """(The families the saves (SAVE_ACTIONS) among `steps` write, the saves among them whose
    family cannot be read), for one job or one composite action, `where` naming it. A save's key is
    save_key's; one under a computed key that names no actions/cache/restore of those steps cannot
    be read, nor can a key whose text starts with an expression. A key's hashFiles() is read like
    any other expression after the family's text."""
    families, unread = set(), []
    for step in steps:
        if action_of(step or {}) not in SAVE_ACTIONS:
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
    No job's event or changed targets are evaluated here."""
    matrix = (job.get("strategy") or {}).get("matrix", {})
    evaluator = Evaluator({"inputs": inputs})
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
def cache_unit_runs() -> dict:
    """The unit reader's concrete run shapes, including each evaluated setup-bazel call. A
    workflow fixture with no unit declares no dependency on that producer."""
    if not any(any(str(key) == "BAZEL_UNIT" or str(key).startswith("BAZEL_UNIT_")
                   for key in ((job or {}).get("env") or {}))
               for document in directory_workflows().values()
               for job in (document.get("jobs") or {}).values()):
        return {}
    try:
        done = subprocess.run(["bash", UNIT_PROGRAM, "units"], cwd=REPO,
                              capture_output=True, text=True, check=True)
        units = json.loads(done.stdout)
        found = defaultdict(list)
        for by_unit in units.values():
            for unit in by_unit.values():
                for run in unit["runs"]:
                    if not isinstance(run.get("matrix"), dict) or not isinstance(run.get("setup_bazel_calls"), list):
                        raise ValueError("a unit run lacks matrix or setup_bazel_calls")
                    key = run["workflow"], run["job"]
                    if run not in found[key]:
                        found[key].append(run)
        return found
    except (OSError, subprocess.CalledProcessError, ValueError, KeyError, TypeError) as failure:
        detail = failure.stderr if isinstance(failure, subprocess.CalledProcessError) else str(failure)
        raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"units: {detail}")) from failure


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
    action_name = action_of(step)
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
                    setup_calls = iter(native["setup_bazel_calls"]) if native is not None else None
                    shaped = []
                    for step in steps:
                        step = step or {}
                        if str(step.get("uses", "")).removeprefix("./") == ".github/actions/setup-bazel" and setup_calls is not None:
                            call = next(setup_calls, None)
                            if (call is None or "job" not in call
                                    or not all(isinstance(call.get(flag), bool)
                                               for flag in ("restore_cache", "restore_disk_cache"))):
                                raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"{path} job {job_id}: incomplete setup_bazel_calls"))
                            step = {**step, "with": {**(step.get("with") or {}), "job": call["job"],
                                                    "restore-cache": input_enabled(call["restore_cache"]),
                                                    "restore-disk-cache": input_enabled(call["restore_disk_cache"])}}
                        shaped.append(step)
                    if setup_calls is not None and next(setup_calls, None) is not None:
                        raise RepositoryInputError(UNIT_PROGRAM, ValueError(f"{path} job {job_id}: extra setup_bazel_calls"))

                    relevant = [step for step in shaped if cache_relevant(step, path, values)]
                    if native is not None:
                        runtime = native.get("unresolved_matrix") or {}
                        rows = [Unknown(str(runtime["matrix"]))] if "matrix" in runtime else [
                            {**native["matrix"], **{key: Unknown(f"matrix.{key} cannot be resolved: {raw}")
                                                    for key, raw in runtime.items()
                                                    if key not in ("include", "exclude") and key not in native["matrix"]}}]
                    else:
                        rows = cache_matrix_rows(document, job, values) if matrix_needed(relevant, values) else [{}]
                    for row in rows:
                        expanded = []
                        for step in shaped:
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
                if (action_of(step or {}) not in RESTORE_ACTIONS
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
            if action_of(step or {}) not in SAVE_ACTIONS:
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
    evaluated with the shared Actions reader for every event and head repository, at each of the
    four assignments of failure() and cancelled() (both false, failure() alone, cancelled() alone,
    both true). always() is true at each, and success() only where both are false.
    An actions/cache/save step may run on failure or cancellation, while actions/cache's post-job
    save is gated on success(). Rule 14 deliberately evaluates both action forms at all four
    assignments to fail closed. It can therefore refuse an actions/cache step whose post-job save
    would not execute in that state. The save is refused unless, at every assignment, it runs only
    for a pull request from this repository. Same-repository
    equality (`head.repo.full_name == github.repository`) is the trust boundary, so a branch of
    this repository saves even if the base repository itself is a fork, while fork PRs, deleted
    forks (null head repo), non-PR events and unmodelled contexts are refused. Each save is read as
    written, an action's if: under its inputs' defaults, and each job's call of a local action
    under the inputs it gives, following that action's own calls of other local actions
    (local_action_steps). Three limits: a save whose key and path are both other
    expressions, such as formal-models' fuzz-corpus save under
    `${{ steps.fuzz-cache.outputs.path }}`, is not recognised; a job's own with: values are read
    as written, so an expression there, such as a workflow_call input or a matrix value, is not
    evaluated; and a local action whose directory holds no action file, or whose file loads as
    nothing (empty, or comments alone), is not followed; one whose file fails to read or parse
    fails the check. A save whose key save_key cannot resolve is refused, since it may be one."""
    fills = ", ".join(Path(path).name for path in CACHE_WORKFLOWS)

    def admits_more(step: dict, inputs: dict) -> str | None:
        """What a save's own if:, read under `inputs` at each assignment of failure() and
        cancelled(), admits beyond a pull request from this repository, or the reader's refusal
        of it; None where it admits nothing more."""
        try:
            for event, head_repo, (failed, cancelled) in product(
                    ("pull_request", "merge_group", "push", "schedule", "workflow_dispatch",
                     "pull_request_target", "pull_request_review", "issue_comment", "workflow_run",
                     "repository_dispatch", "workflow_call"),
                    ("example/project", "other/project", "cybermonklabs/legion", None),
                    ((False, False), (True, False), (False, True), (True, True))):
                context = {"inputs": inputs, "github": {
                    "event_name": event, "repository": "example/project",
                    "event": {"pull_request": {"head": {"repo": {"full_name": head_repo}}}}}}
                evaluator = Evaluator(context, failure=failed, cancelled=cancelled)
                if runs(step, evaluator, "Bazel disk cache save") and (
                        event != "pull_request" or head_repo != "example/project"):
                    return (f"admits event={event}, head_repo={head_repo!r} for "
                            f"repository='example/project' with failure()={text_of(failed)}, "
                            f"cancelled()={text_of(cancelled)}")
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
        return action_of(step or {}) in SAVE_ACTIONS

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


# ------------------------------------------------- how a GitHub expression is read
# How rule 14's key/path scan reads a GitHub expression (quote_aware_expressions): it ends at the
# first `}}` outside a single-quoted string (QUOTED_STRING), and a quoted string reads no input.
EXPRESSION_OPEN = "${{"
QUOTED_STRING = re.compile(STRING)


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


# ------------------------------------------------- how a step's action is named and walked
# Rule 14 names the action of a step (action_of), and follows a job's call of a local action, and
# that action's calls of other local actions, to every step they reach (local_action_steps).
def action_of(step: dict) -> str:
    """The action a step's uses: names, without its ref and in lower case, since GitHub reads a
    remote action's owner and repository in any case; empty for a step with no uses:."""
    return str(step.get("uses", "")).strip().split("@")[0].rstrip("/").lower()


def results_steps(job: dict) -> list:
    return [step for step in job.get("steps") or [] if isinstance(step, dict)]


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


# ------------------------------------------------- what check-workflow-files.sh runs
def check(documents: dict | None = None, reported_inputs: set[str] | None = None,
          refused_workflows: set[str] | None = None) -> list:
    """Every rule of this module over the tree at the working directory, as the refusals. The
    rules that hold the router (ROUTER_RULES: 12, 13, 14, 16 and 17) read ci.yaml and every
    workflow its jobs call, and run where ci.yaml holds ROUTER_JOB; the other, 15, reads the
    workflow directory, and runs on every tree. When `documents` is given ({repo-relative-path:
    parsed_doc} for every clean workflow in WORKFLOW_DIR), the rules reuse those already-parsed
    mappings instead of re-reading and re-parsing every workflow. `refused_workflows` names the
    workflow files check-workflow-files.sh's rules 3 and 4 refused (one that cannot be read or
    composed, or that repeats a key or writes one as an alias): where the read of one of them
    stops these rules, they return no refusal of their own, since what they would read of that
    file is unknown and a second refusal of the same fault would say nothing more. Any other read
    that stops them, of a workflow file that composes but cannot be constructed or of an action
    file among them, keeps the refusals already found and adds its own annotation, unless
    `reported_inputs`, the action files whose read or syntax errors rule 11 already reported,
    names that file."""
    global _PRELOADED_WORKFLOWS
    problems: list = []
    previous = _PRELOADED_WORKFLOWS
    if documents is not None:
        _PRELOADED_WORKFLOWS = {path: normalize_workflow(doc) for path, doc in documents.items()}
    try:
        router = directory_workflows().get(WORKFLOW)
        if isinstance(router, dict) and ROUTER_JOB in (router.get("jobs") or {}):
            router_docs = workflow_documents(problems)
            for rule in ROUTER_RULES:
                rule(router_docs, problems)
        check_one_merge_group_workflow(problems)
    except RepositoryInputError as refusal:
        if refusal.path in (refused_workflows or ()):
            return []
        if refusal.path not in (reported_inputs or ()):
            problems.append(refusal.annotation())
    finally:
        _PRELOADED_WORKFLOWS = previous
    return list(dict.fromkeys(problems))

ROUTER_RULES = (
    check_push_conditions,
    lambda documents, problems: check_rerun_guard(documents[WORKFLOW], problems),
    check_cache_round_trip,
    check_ci_ok,
    lambda documents, problems: check_binaries_fill(BINARIES_FILLS, problems),
)
