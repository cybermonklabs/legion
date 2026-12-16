"""The rules about ci.yaml and the workflows beside it that check-workflow-files.sh runs as its rules
12 to 14 and 18 (its header numbers and says each): what no condition in ci.yaml may say, the
job ci.yaml keeps for each check another workflow posts on a pull request's head, what the cache
fill workflows (CACHE_WORKFLOWS) must save for the entries ci.yaml restores, and what a job that
runs the results action may run go test with. None reads which files a change touched.

check() runs them all over the tree at the working directory, the repository root: the push and
cache rules over ci.yaml and every workflow its jobs call, where the tree holds a ci.yaml, the
merge-group job rule over a ci.yaml that holds the router job, and the others over the workflow directory, which directory_workflows reads once for every rule that walks
it. Each refusal is an Annotation naming the file it is about; check-workflow-files.sh prints each
as a workflow command of its own.

The readers below serve these rules: the loader that refuses a repeated key, the calls of a
workflow, and a step's label and conditions.
"""

import json
import re
from collections import defaultdict
from dataclasses import dataclass
from functools import cache
from pathlib import Path

import yaml

from workflow_expressions import (STRING, Evaluator, Refused, Unknown, Unresolved, embedded_expressions, interpolate,
                                  resolved_matrix, runs, substitute_embedded, text_of, workflow_inputs)

from workflow_paths import (MERGE_GROUP_CHECK_JOB_IF, MERGE_GROUP_CHECKS, UniqueKeyLoader, events,
                            merge_group_check_name, one_line)

WORKFLOW = ".github/workflows/ci.yaml"
# The job of WORKFLOW that names a run's route and selects its tests, which every work job needs,
# and which makes it the router: a ci.yaml without it (a test's fixture of another rule) is held to
# no rule 13.
ROUTER_JOB = "targets"
VERDICT_JOB = "ci-ok"
# The workflow that fills, on a push to main, the Go and Bazel cache families WORKFLOW's jobs restore.
CACHE_WORKFLOW = ".github/workflows/ci-caches.yaml"
CACHE_WORKFLOWS = (CACHE_WORKFLOW,)
REPO = Path.cwd().resolve()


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
# that carries one keeps its id, its `needs:` and its whole if: condition and holds its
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


def clean_dir(path: str) -> str:
    return path.strip().removeprefix("./").rstrip("/") or "."


# ---------------------------------------------------------------- the conditions ci.yaml cannot hold
# ci.yaml runs on no push, so an if: testing for a push event decides nothing (`== 'push'` never
# holds and `!= 'push'` always does). The comparison is read either way round, as a GitHub
# expression may be written; its string is single-quoted, a double-quoted one being no expression
# at all.
def comparison(left: str, right: str) -> str:
    return rf"{left}\s*[=!]=\s*{right}|{right}\s*[=!]=\s*{left}"


PUSH_EVENT = re.compile(comparison(r"github\.event_name", "'push'"))
# Where the work such a condition would gate belongs.
PUSH_INSTEAD = (f"a cache that must be filled on a push to main belongs in {CACHE_WORKFLOW}; "
                f"a job that must run at main's tip runs in the daily scheduled run, which selects "
                f"every job, as does the workflow_dispatch .github/workflows/main-bypass-check.yaml "
                f"sends for a push to main that no passing run tested")
# The one `on:` a workflow this rule reads beyond ci.yaml may declare, and the directory and the
# two suffixes GitHub reads it in.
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
    in path order. The four rules that walk the directory - the push-condition rule (through
    ci_only_documents), the cache rule, the report rule (check_report_steps) and the
    results-workflow rule (check_ci_results_workflow) - read this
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
    .github/workflows/ci-job-envoy-go.yaml and ci-job-envoy-go-race-docs.yaml hold the other
    case: nothing else calls them and they run on workflow_call alone, so a push condition in
    one of them decides nothing, as in ci.yaml."""
    called_elsewhere: set = set()
    for path, document in directory_workflows().items():
        if path != WORKFLOW:
            called_elsewhere |= set(called_workflows(document))
    return {path: document for path, document in documents.items()
            if path == WORKFLOW
            or (path not in called_elsewhere and set(events(document)) == {WORKFLOW_CALL})}


# An expression that reads the secrets context: `${{ ... secrets ... }}`, in any case.
SECRETS_EXPRESSION = re.compile(r"\$\{\{[^}]*(?<![\w.'\"-])secrets(?![\w-])", re.I)


def check_merge_group_jobs(document: dict, problems: list) -> None:
    """Rule 13. No pull_request_target run comes on a merge group, so for each MERGE_GROUP_CHECKS
    check (workflow_paths.py), which another workflow posts on a pull request's head, the router
    ci.yaml holds the job that posts it on a group: a job of the check's id, named by
    merge_group_check_name's expression, with `if: MERGE_GROUP_CHECK_JOB_IF` (a group's first
    attempt, the scheduled run and the first attempt of the merge bot's dispatch), needing no job,
    and reading no secret, through the secrets
    context or a `secrets:` key, since a merge group runs a pull request's own copy of this file.
    VERDICT_JOB does not need it, its own check run being the required check, except in a ci.yaml
    whose dispatch declares merge-bot-staging: the merge bot reads ci-ok alone, so on its staging
    dispatch the verdict must need the check's job and fail unless it succeeded (ci.yaml's verdict
    step judges it there and nowhere else). A ci.yaml without ROUTER_JOB is held to none of this."""
    jobs = document.get("jobs") or {}
    if not isinstance(jobs, dict) or ROUTER_JOB not in jobs:
        return
    verdict = jobs.get(VERDICT_JOB) if isinstance(jobs.get(VERDICT_JOB), dict) else {}
    needed = verdict.get("needs") or []
    needed = {str(needed)} if isinstance(needed, str) else {str(need) for need in needed}
    dispatch = (events(document) or {}).get("workflow_dispatch")
    staging_aware = "merge-bot-staging" in ((dispatch.get("inputs") or {}) if isinstance(dispatch, dict) else {})
    for check in MERGE_GROUP_CHECKS:
        job = jobs.get(check)
        if not isinstance(job, dict):
            problems.append(error(WORKFLOW, f"this file has no {check} job: no pull_request_target run comes on a "
                                            f"merge group, so a group gets the check {check}, which main's ruleset "
                                            f"and the merge bot read, only from a job of this file of that id"))
            continue
        name = str(job.get("name", check))
        if name != merge_group_check_name(check):
            problems.append(error(WORKFLOW, f"job {check} carries `name: {squash(name)}`: give it "
                                            f"`name: {merge_group_check_name(check)}`, so its check run is {check} "
                                            f"on a merge group's first attempt alone"))
        condition = squash(str(job.get("if", "")))
        if condition.startswith("${{") and condition.endswith("}}"):
            condition = squash(condition[3:-2])
        if condition != MERGE_GROUP_CHECK_JOB_IF:
            problems.append(error(WORKFLOW, f"job {check} carries `if: {condition}`: give it "
                                            f"`if: {MERGE_GROUP_CHECK_JOB_IF}`, the conditions its name holds, so it "
                                            f"runs on a merge group's first attempt, on a scheduled run and on the "
                                            f"first attempt of the merge bot's dispatch, and nowhere else"))
        if job.get("needs"):
            problems.append(error(WORKFLOW, f"job {check} needs {job.get('needs')}: it needs no job, so no failure "
                                            f"or skip elsewhere in the run withholds the check {check} from a group"))
        if "secrets" in job or SECRETS_EXPRESSION.search(json.dumps(job)):
            problems.append(error(WORKFLOW, f"job {check} reads a secret: a merge group runs a pull request's own "
                                            f"copy of this file, which could print it; the job runs the public "
                                            f"rules alone, and the deployment's list stays with "
                                            f"{MERGE_GROUP_CHECKS[check]}"))
        if staging_aware and check not in needed:
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB} does not need {check}: the merge bot reads "
                                            f"{VERDICT_JOB} alone, so on its staging dispatch the verdict must need "
                                            f"{check} and fail unless it succeeded"))
        if not staging_aware and check in needed:
            problems.append(error(WORKFLOW, f"job {VERDICT_JOB} needs {check}, whose own check run is the required "
                                            f"check {check}: the verdict waits for nothing of it"))


def check_push_conditions(documents: dict, problems: list) -> None:
    """A job or a step of ci.yaml, or of a workflow only ci.yaml calls, gated on a push event is
    refused: the workflow has no push trigger, so the condition decides nothing. Dead code that
    reads as live is worse than none - a step held back by `if: github.event_name == 'push'` runs
    in no run of this workflow while its text says it runs on main - so a later pull request may
    not bring one back. Read off the if: text, one comparison at a time: a committer who writes the
    same test as a function call is the review's to catch. Which files it reads, and why it is not
    every file ci.yaml calls, is ci_only_documents above; each refusal names the file the condition
    is in."""
    for path, document in ci_only_documents(documents).items():
        for job_id, job in (document.get("jobs") or {}).items():
            job = job or {}
            for step, condition in conditions(job):
                for found in dict.fromkeys(m.group(0) for m in PUSH_EVENT.finditer(condition)):
                    runs = (f"{WORKFLOW} runs" if path == WORKFLOW
                            else f"{path} runs only as part of {WORKFLOW}, which runs")
                    problems.append(error(path, f"{where_if(job_id, step)} has `if: {squash(condition)}`, which "
                                                f"tests `{found}`: {runs} on no push; {PUSH_INSTEAD}"))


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
# The one expression of a cache step's key, restore-keys and path that rule 14 resolves for a call:
# a whole `${{ inputs.<name> }}`, read in any case as GitHub reads a context and an input's name
# (`${{ INPUTS.Key }}` is the input key), which takes the value the call gives that input:
# input_values' for a composite action, workflow_cache_inputs' for a called workflow. Every other
# expression keeps its text: `${{ runner.os }}` and `${{ github.sha }}` read alike in the job that
# calls the action and in the fill that saves its entry.
INPUT_EXPRESSION = re.compile(r"\$\{\{\s*inputs\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}", re.I)
# The inputs context in an expression, in any case and spelling GitHub reads (`inputs['key']`,
# `format('{0}', inputs.key)`); a name inside a quote, or after a dot, is none. One left after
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
    document set workflow_documents loads - ci.yaml, and each local workflow one of its jobs calls -
    it is every restore of ci.yaml's run;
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

MATRIX_READ = re.compile(r"(?<![\w.'\"-])matrix(?![\w-])", re.I)


def cache_matrix_rows(path: str, job: dict, inputs: dict) -> list:
    """Resolve each matrix part independently. An include that only a run gives (a needs output)
    stays unknown, so a cache input that reads it is refused. The repository fill's platform
    matrix chooses its runner, while its cache keys read runner.os and runner.arch, not matrix
    inputs. No job's event or changed targets are evaluated here."""
    matrix = (job.get("strategy") or {}).get("matrix", {})
    evaluator = Evaluator({"inputs": inputs})
    try:
        if isinstance(matrix, dict) and isinstance(matrix.get("include"), str):
            included = matrix["include"]
            try:
                included = interpolate(included, evaluator)
            except Unresolved:
                included = Unknown(f"cache matrix include {included!r} is known only at run time")
            matrix = {**matrix, "include": included}
        rows, _ = resolved_matrix(matrix, evaluator)
        return rows
    except Refused as failure:
        raise RepositoryInputError(path, failure) from failure


def workflow_cache_inputs(path: str, seen: tuple = ()) -> list:
    """Each call's known typed inputs. Unknown inputs stay absent for the cache-key refusal."""
    if path in seen:
        raise RepositoryInputError(path, ValueError(f"recursive workflow calls through {path}"))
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
    for path, document in documents.items():
        for values in workflow_cache_inputs(path):
            for job_id, job in (document.get("jobs") or {}).items():
                job = job or {}
                if not cache_condition_runs(job, values):
                    continue
                steps = [step or {} for step in job.get("steps") or []]
                relevant = [step for step in steps if cache_relevant(step, path, values)]
                rows = cache_matrix_rows(path, job, values) if matrix_needed(relevant, values) else [{}]
                for row in rows:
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
                            raise RepositoryInputError(path,
                                                       ValueError(f"{path} job {job_id}: {failure}")) from failure
                        step = {**step, "with": given}
                        if unread and cache_relevant(step, path, values, by_matrix=False):
                            raise RepositoryInputError(path,
                                                       ValueError(f"{path} job {job_id} step {step_label(step)!r}: "
                                                                  f"cannot resolve cache inputs: {unread[0]}"))
                        # Only a wholly runtime-selected family remains unread. A known
                        # family, save or cache action must resolve every matrix input.
                        expanded.append(step)
                    yield path, job_id, {**job, "steps": expanded}


def action_restores(documents: dict) -> dict:
    """Every restore of a composite action of this repository, once for each step of a job of the
    given workflows that uses the action, as family -> [(the workflow, the job, the action, the
    restore's with: as that call runs it)]: setup-bazel's bazel-repository for each job that sets
    Bazel up, and architecture-check's and spec-check's for the steps that run them. In a call's
    key and paths each `${{ inputs.<name> }}` (INPUT_EXPRESSION) is the value input_values gives
    that input in the call, and every other expression is kept as text; the family is read from
    that key. A call's inputs also decide whether a restore's if: runs (setup-bazel's
    `restore-cache: 'false'` skips its restore). An input that has no such value is left as it is
    written, for check_action_restores to refuse. An action another action uses is not followed."""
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
    """The fill workflow (CACHE_WORKFLOWS: ci-caches.yaml) fills on a push to main the entries
    ci.yaml's run restores - its own jobs' restores, and those of the local workflows they call -
    and the entries other workflows restore (the nightly browser re-record, the release builds), so
    each family's save must carry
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
    expression and groups possible counterparts, not interchangeable key templates. Each save
    must serve a reader of ci.yaml's run, and each restore needs a serving save. Keys are compared
    as text and paths as ordered lists within those pairs. A family ci.yaml restores that no fill workflow saves is
    no fault when another workflow of the directory saves it: docs-site.yaml saves go-docs.
    A family no save writes is one: its restore misses on every run and nothing fails, as a
    restore whose family name is misspelled does (`go-envoy-tests-` for go-envoy-test), so every
    restore of the directory names a family some save writes: a workflow's own, and each restore of
    a composite action of .github/actions that a step of a workflow's job uses, as that call runs it
    (action_restores). The saves read for it are those of every workflow and of every composite
    action of .github/actions (save_families says how a key's family is read). A save whose family
    cannot be read leaves the refusal unable to say that
    no save writes the family, so the refusal then names each such save rather than saying none
    exists. The other way round is one too, a family no workflow but a fill workflow restores being
    a fill nobody reads.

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
    and a restore there that drifts from the save misses as silently as one of ci.yaml's. A family
    one of those workflows restores is read, as one ci.yaml's run restores is; a fill workflow's own
    restores of what it saves read nothing, so they count for no family. A family a composite action
    restores for a job of any of those workflows counts as read there. Each call of such an action, in
    ci.yaml's run or in another workflow, is held to the fill workflows' saves of the family by its
    own key and paths, as its inputs make them (action_restores, check_action_restores).

    A family a job without a `container:` saves and a job with one restores (container_restores:
    its own restore, or a composite action's it uses, in any workflow of the directory) names no
    path under runner.temp, github.workspace or ~ (RUNNER_REWRITTEN): the runner gives the
    container job's steps those as other paths than the saving job's, so the entry's version or
    the directory it unpacks into differs, and the restore never brings back what the fill saved.
    Setup-bazel's shared repository cache uses the same absolute path in bare and container jobs.

    No workflow or local action saves, restores or looks up the Bazel disk cache, as written or as
    a call's inputs make its key and paths (check_no_bazel_disk_cache)."""
    check_no_bazel_disk_cache(problems)
    workflows = directory_workflows()
    fills = {path: workflows[path] for path in CACHE_WORKFLOWS if path in workflows}
    if not fills:
        return
    others = {path: document for path, document in directory_workflows().items() if path not in documents}
    restores = restores_of(documents)
    read_by_actions = action_restores(documents)
    elsewhere = restores_of(others)
    # The families a workflow but the fill workflows restores, which make a fill one somebody reads.
    readers = {path: document for path, document in others.items() if path not in fills}
    read_elsewhere = restores_of(readers).keys() | action_restores(readers).keys()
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
        if family not in restores and family not in read_by_actions and family not in read_elsewhere:
            problems.append(error(where, f"job {job_id} saves cache family {family}, which no "
                                         f"actions/cache/restore of a workflow of this repository but the fill "
                                         f"workflows reads, so it is a fill nobody reads: restore it where it is "
                                         f"read, or drop the save"))
            continue
        has_reader = any(serves(key, restored) for _, restored in restores[family]) or any(
            serves(key, call[3]) for call in read_by_actions.get(family, []))
        family_keys = [saved_key for _, _, saved_family, saved_key, _ in saves if saved_family == family]
        for restore_where, restored in restores[family] + elsewhere.get(family, []):
            restored_key = str(restored.get("key", "")).rstrip()
            restored_paths = path_lines(restored.get("path", ""))
            expected = restored_key + COMMIT_SUFFIX if key.endswith(COMMIT_SUFFIX) else restored_key
            if key != expected and has_reader and any(serves(saved_key, restored) for saved_key in family_keys):
                continue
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


# The Bazel disk cache's family and directory, which no actions/cache step may name: setup-bazel
# sets no --disk_cache, and the remote cache holds the builds and test results a job reuses
# (.github/ci-notes/ci-caches.md#the-remote-cache).
BAZEL_DISK_FAMILY = "bazel-disk"
BAZEL_DISK_PATH = "/tmp/legion-bazel/disk-cache"


def check_no_bazel_disk_cache(problems: list) -> None:
    """No actions/cache step (RESTORE_ACTIONS, SAVE_ACTIONS, a lookup-only restore among them) of a
    job of any workflow of the directory or of any local composite action names the Bazel disk
    cache: a key or a restore-keys line whose family (cache_family) is BAZEL_DISK_FAMILY or starts
    with it and a `-`, or a path: line that is BAZEL_DISK_PATH.

    Each `${{ inputs.<name> }}` (INPUT_EXPRESSION) of those fields takes the value its input has
    where the step runs, and an input with no value keeps its text. A composite action's step is
    read under the scalar defaults its action declares (input_values), and again under each job's
    call of the action, following that action's own calls of other local actions
    (local_action_steps); a call adds a refusal only for a step its action's defaults do not
    already refuse. A workflow's job, its own steps and the with: of its calls, is read under each
    set of inputs a caller gives the workflow (workflow_cache_inputs). A fill workflow is read too:
    such a step saves an entry no job reads, or restores one into a directory no Bazel command
    reads. Each refusal names the file, the job and the actions a call goes through where there
    are ones, and the step, once however many calls or input sets reach it."""
    cache_actions = RESTORE_ACTIONS + SAVE_ACTIONS
    reported = set()

    def named(step: dict, values: dict) -> list:
        given = step.get("with") if isinstance(step.get("with"), dict) else {}
        keys = [("key", resolved(str(given.get("key", "")), values).strip())]
        keys += [("restore-keys", line) for line in path_lines(resolved(str(given.get("restore-keys", "")), values))]
        found = [f"{field} `{line}`" for field, line in keys
                 if cache_family(line) == BAZEL_DISK_FAMILY
                 or cache_family(line).startswith(BAZEL_DISK_FAMILY + "-")]
        return found + [f"path {line}" for line in path_lines(resolved(str(given.get("path", "")), values))
                        if line.rstrip("/") == BAZEL_DISK_PATH]

    def refuse(path: str, where: str, step: dict, values: dict) -> None:
        found = named(step, values)
        refusal = error(path, f"{where}step {step_label(step)!r} uses {action_of(step)} on the "
                              f"Bazel disk cache ({', '.join(found)}), which no workflow or local "
                              f"action may save, restore or look up: setup-bazel sets no "
                              f"--disk_cache, and the remote cache holds the builds and test "
                              f"results a job reuses (.github/ci-notes/ci-caches.md#the-remote-cache)")
        if found and refusal not in reported:
            reported.add(refusal)
            problems.append(refusal)

    for path, action in local_actions().items():
        defaults = input_values(action, {})
        for step in results_steps(action["runs"] if isinstance(action.get("runs"), dict) else {}):
            if action_of(step) in cache_actions:
                refuse(path, "", step, defaults)
    written = {path.rsplit("/", 1)[0] for path in local_actions()}
    for path, workflow in directory_workflows().items():
        for inputs in workflow_cache_inputs(path):
            for job_id, job in (workflow.get("jobs") or {}).items():
                for call in results_steps(job or {}):
                    if action_of(call) in cache_actions:
                        refuse(path, f"job {job_id} ", call, inputs)
                    for chain, step in local_action_steps(call):
                        if step is None or action_of(step) not in cache_actions:
                            continue
                        if chain[-1][0] in written and named(step, input_values(chain[-1][1], {})):
                            continue
                        values = inputs
                        for _, document, calling in chain:
                            given = calling.get("with") if isinstance(calling.get("with"), dict) else {}
                            values = input_values(document, {"with": {
                                name: resolved(value, values) if isinstance(value, str) else value
                                for name, value in given.items()}})
                        actions = " -> ".join(action for action, _, _ in chain)
                        refuse(path, f"job {job_id}, through action {actions}, ", step, values)


def check_action_restores(saves: list, calls: dict, problems: list) -> None:
    """The fill workflows' saves, as check_cache_round_trip has them (the fill workflow, the job, the
    family, the key, its with:), against the calls of composite actions that restore a family
    ci.yaml's run reads (`calls`: family -> action_restores' calls, of ci.yaml's run and of every
    other workflow). Each call is held on its own, by its key and paths as its inputs make them,
    since calls with other inputs can ask for other keys of one family.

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


def spelt(value) -> str:
    """A value as the workflow spells it: YAML reads an unquoted true or false as a boolean, which
    str() would name True or False."""
    return str(value).lower() if isinstance(value, bool) else str(value).strip()


# ------------------------------------------------- the jobs that run the results action
# Rule 18: a job of any workflow that runs the results action runs go test only as one of the
# lines of REPORT_FORMS.
#
# The path of the step this rule looks for: a job with a step whose uses: names it is held to
# REPORT_FORMS.
RESULTS_ACTION = "./.github/actions/dispatch-results"


def runs_results_action(steps) -> bool:
    """Whether one of a job's steps, each a mapping, runs RESULTS_ACTION."""
    return any(str(s.get("uses", "")).split("@")[0].rstrip("/") == RESULTS_ACTION for s in steps)


# The lines a job that runs RESULTS_ACTION may run go test with, each a whole line of a run:
# script, word for word. go test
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
# REPORT_FORMS as the refusals of rule 18 show it: each line in backticks, joined by "; ".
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


# ------------------------------------------------- the readers of steps and expressions
# How rule 14's key/path scan reads a GitHub expression (quote_aware_expressions): it ends at the
# first `}}` outside a single-quoted string (QUOTED_STRING), and a quoted string reads no context.
EXPRESSION_OPEN = "${{"
QUOTED_STRING = re.compile(STRING)


def results_steps(job: dict) -> list:
    return [step for step in job.get("steps") or [] if isinstance(step, dict)]


def action_of(step: dict) -> str:
    """The action a step's uses: names, without its ref and in lower case, since GitHub reads a
    remote action's owner and repository in any case; empty for a step with no uses:."""
    return str(step.get("uses", "")).strip().split("@")[0].rstrip("/").lower()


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


def same(value, wanted) -> bool:
    """Whether a parsed value is exactly `wanted`, its types
    included: a mapping with the same keys, each holding the same value; a list with the same
    values in the same order; and anything else of wanted's own type and equal to it, so a
    boolean is compared as a boolean, and a 1 is no true and no "1"."""
    if isinstance(wanted, dict):
        return (isinstance(value, dict) and set(value) == set(wanted)
                and all(same(value[key], wanted[key]) for key in wanted))
    if isinstance(wanted, list):
        return isinstance(value, list) and len(value) == len(wanted) and all(map(same, value, wanted))
    return type(value) is type(wanted) and value == wanted


# ------------------------------------------------- what check-workflow-files.sh runs
def check(documents: dict | None = None, reported_inputs: set[str] | None = None,
          refused_workflows: set[str] | None = None) -> tuple:
    """Every rule of this module over the tree at the working directory, as (the refusals, the
    report lines). Rules 12 and 14 read ci.yaml and every workflow its jobs call (workflow_documents),
    and run where the tree holds a ci.yaml; rule 13 reads ci.yaml where it holds ROUTER_JOB; the
    others (rule 18) read the workflow directory, and run on every tree. When `documents` is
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
        if WORKFLOW in workflows:
            check_merge_group_jobs(workflows[WORKFLOW], problems)
            run_documents = workflow_documents(problems)
            check_push_conditions(run_documents, problems)
            check_cache_round_trip(run_documents, problems)
        report += check_report_steps(workflows, problems)
    except RepositoryInputError as refusal:
        if refusal.path in (refused_workflows or ()):
            return [], report
        if refusal.path not in (reported_inputs or ()):
            problems.append(refusal.annotation())
    finally:
        _PRELOADED_WORKFLOWS = previous
    return list(dict.fromkeys(problems)), report
