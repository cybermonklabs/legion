"""The rules about ci.yaml that stand on their own: what no `if:` of it may say, what every job's
`if:` must say, what the cache fill workflows (CACHE_WORKFLOWS) must save
for the entries ci.yaml restores, which packages the daemon fill job's race build must compile
and what ci-caches.yaml's browser-binaries fill must run, which workspaces
ci_job_reads.py's WORKSPACES must name,
that no other workflow of this repository runs on a merge group, what
.github/workflows/ci-results.yaml, the workflow that reports CI results, with ci-results-push.yaml,
which calls it, and the program checks of .dispatch/spec must hold, that the producers file
(.github/wait-in-place-producers.yaml) names each job's wait-in-place producers, and which jobs a
dispatch may start, read through .github/scripts/ci-job-graph.jq as the scope step's selector
reads them. None of them
reads a filter, a gate or the closure of a go command, so none belongs in the filter-coverage
engine beside them; check-ci-filters.sh's header numbers them 10, 12, 11, 13, 14, 16, 25, 27,
28, 29 and 30, and ci_filter_coverage.main()
is what runs them, over the documents it already loaded where the rule reads only those - the
rerun-guard rule over ci.yaml alone, since the `if:` it reads is the caller job's; the cache
rule over ci.yaml and every workflow its jobs call, since a job's restore moves with its steps,
and over every other workflow of the directory, which it reads itself, for the key and paths,
since a release build's restore misses as silently; the push-condition rule over
ci.yaml and the called files that are ci.yaml's alone (ci_only_documents says why not the
others, and reads the directory to find them) - the workspace rule over the
root manifest and the WORKSPACES table main() hands it, the race-fill rules over ci-caches.yaml
and the RACE_FILLS and RACE_FILL_SCRIPTS entries main() hands them the same way, and the
binaries-fill rule over ci-caches.yaml, the workflow each BINARIES_FILLS entry names and that
table, since what this module imports is the engine's names, never the data's, and the
merge-group rule over the workflow directory, which it reads itself, as the ci-results rule reads
ci-results.yaml and ci-results-push.yaml there and the spec files of .dispatch/spec itself; the
producers rule over ci.yaml, the workflows its jobs call and the producers file, which it reads
itself, and the request rule over ci.yaml, the producers file and the changes job's outputs as
ci.yaml reads them, in the file its changes job calls (ci_filter_coverage.read_router), through the
job graph it runs jq on, read from the tree checked as the classes program rule 7 runs is. Rule 26,
the report rule, is ci_report_rule.py's.

It sits beside that engine (and workflow_paths.py, the path model) in the repository it checks,
and imports the engine's names for ci.yaml, ci-caches.yaml and the fill workflows rule 11 reads,
the repository root, the checks
main's ruleset requires, the readers of a job's `uses:` and of the jobs of a called workflow each
caller runs, the three
helpers that read an `if:`, the comparison an Exact entry makes of a pinned step's text, the
reader of the lines of a script that hold a go command, a step's label and the
readers of what surrounds a step (its directory, its env, the steps before it), the path
model's reader of a workflow's `on:` and its loader that refuses a repeated key, the scope step's
and the filter step's ids, the flag shape and the request outputs of rule 19, the reader of an
output an `if:` tests, and the report
rule's name of the results action, its list of go test lines and its reading of one job's lines.
main()
imports this module rather than the other way round, so the imports of the engine and of the
report rule here are of modules Python has finished loading by then.
"""

import json
import re
from collections import defaultdict
from functools import cache
from pathlib import Path

import yaml


from ci_filter_coverage import (
    CACHE_WORKFLOW,
    CACHE_WORKFLOWS,
    EXPRESSION,
    GATE_REF,
    REPO,
    REQUEST_OUTPUTS,
    SAME_HEAD_OUTPUT,
    WORKFLOW,
    RepositoryInputError,
    around_reason,
    called_job_owners,
    called_workflows,
    clean_dir,
    conditions,
    error,
    go_lines,
    job_up_to,
    load_repository_yaml,
    pin_difference,
    read_repository_text,
    read_router,
    script_lines,
    squash,
    step_label,
    step_workdir,
    where_if,
    workflow_callers,
)
from ci_report_rule import REPORT_FORMS_SHOWN, RESULTS_ACTION, report_lines, runs_results_action
from workflow_paths import MERGE_GROUP_CHECKS, REQUIRED_CHECKS, UniqueKeyLoader, events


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
                f"holds only the changes job's two entries, which must land once per commit; a job that must "
                f"run at main's tip runs in the workflow_dispatch .github/workflows/main-bypass-check.yaml sends "
                f"and in the daily scheduled run, which both select every job")
# The one `on:` a workflow this rule reads beyond ci.yaml may declare, and the directory and the
# two suffixes GitHub reads it in, which this rule and the merge-group rule at the foot of this
# module both walk.
WORKFLOW_CALL = "workflow_call"
WORKFLOW_DIR = ".github/workflows"
WORKFLOW_SUFFIXES = (".yaml", ".yml")


@cache
def directory_workflows() -> dict:
    """Every workflow of this repository, as {its repository-relative path: the parsed document},
    in path order. The six rules that walk the directory - the push-condition rule (through
    ci_only_documents), the cache rule, the filter-input rule (check_filter_inputs of
    ci_filter_coverage, rule 21), the merge-group rule, the report rule (check_report_steps of
    ci_report_rule, rule 26) and the results-workflow rule (check_ci_results_workflow, rule 27) -
    read this one answer, the filter-input rule and the report rule as main() hands it to them:
    parsing each file for each of them is a second read of every workflow in the repository."""
    try:
        paths = sorted(p for p in (REPO / WORKFLOW_DIR).iterdir() if p.suffix in WORKFLOW_SUFFIXES)
    except Exception as exc:
        raise RepositoryInputError(WORKFLOW_DIR, exc) from exc
    return {f"{WORKFLOW_DIR}/{path.name}": load_repository_yaml(path) or {} for path in paths}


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
# needs only the attempt half, so each job is asked for one term and never for both. No job of
# ci.yaml runs on merge_group alone: its cancel is a step of changes.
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
PULL_REQUEST_ONLY = re.compile(r"github\.event_name\s*==\s*'pull_request'")
ATTEMPT_ONE = re.compile(r"github\.run_attempt\s*==\s*'1'")


def check_rerun_guard(document: dict, problems: list) -> None:
    """Each job of ci.yaml but the REQUIRED_CHECKS ones and those that run only on pull requests
    must hold, in its own `if:`, the term that skips it on a re-run attempt of a merge-group run:
    the disjunction RERUN_GUARD names, or, for a merge-group-only job, `github.run_attempt == '1'`.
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
        if PULL_REQUEST_ONLY.fullmatch(condition.strip()):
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


def job_cache_steps(job: dict, action: str) -> list:
    """Every actions/cache/<action> step of one job, as (its family, its with:)."""
    return [(cache_family(str((step.get("with") or {}).get("key", ""))), step.get("with") or {})
            for step in ((job or {}).get("steps") or [])
            if str((step or {}).get("uses", "")).split("@")[0] == f"actions/cache/{action}"]


def cache_steps(document: dict, action: str) -> list:
    """Every actions/cache/<action> step of a workflow, as (its job, its family, its with:)."""
    return [(job_id, family, given)
            for job_id, job in (document.get("jobs") or {}).items()
            for family, given in job_cache_steps(job or {}, action)]


# The composite actions of this repository, whose steps a job runs as its own.
ACTIONS_DIR = ".github/actions"


@cache
def local_actions() -> dict:
    directory = REPO / ACTIONS_DIR
    if not directory.is_dir():
        return {}
    return {path.relative_to(REPO).as_posix(): load_repository_yaml(path) or {}
            for path in sorted(directory.glob("*/action.y*ml"))}


def save_families(steps: list, where: str) -> tuple:
    """(The families the actions/cache/save steps among `steps` write, the saves among them whose
    family cannot be read), for one job or one composite action, `where` naming it. A save under
    `steps.<id>.outputs.cache-primary-key` writes the family of the actions/cache/restore of those
    steps with that id; one that names no such step (another job's output, or a step that is no
    restore) cannot be read, nor can a key whose text starts with an expression. A key's
    hashFiles() is read like any other expression after the family's text."""
    families, unread = set(), []
    for step in steps:
        if str((step or {}).get("uses", "")).split("@")[0] != "actions/cache/save":
            continue
        key = str((step.get("with") or {}).get("key", "")).strip()
        named = COMPUTED_KEY.fullmatch(key)
        if named:
            restore = next((s for s in steps if str((s or {}).get("id", "")) == named.group(1)
                            and str((s or {}).get("uses", "")).split("@")[0] == "actions/cache/restore"), None)
            if restore is None:
                unread.append(f"the save of {where} under `{key}`, which names no actions/cache/restore of its steps")
                continue
            key = str((restore.get("with") or {}).get("key", "")).strip()
        family = cache_family(key)
        if family:
            families.add(family)
        else:
            unread.append(f"the save of {where} under `{key}`, whose key starts with an expression")
    return families, unread


def restores_of(documents: dict) -> dict:
    """Every restore of the given workflows, as family -> [(where it is, its with:)]. Given the
    document set the engine loads - ci.yaml, and each local workflow one of its jobs calls:
    dispatch-browser.yaml's binaries job restores go-browser-binaries, and its multiprocess,
    embedder and visual jobs go-envoy and go-envoy-test, for ci.yaml's dispatch-browser job - it
    is every restore of ci.yaml's run;
    paired against ci.yaml alone, a save that only a called workflow restores would read as a fill
    nobody wants. Given the rest of the directory, it is the restores of the release builds and
    the other workflows. The set holds each file once however many of ci.yaml's jobs name it, so
    each restore is taken once."""
    restores = defaultdict(list)
    for path, document in documents.items():
        for job_id, family, given in cache_steps(document, "restore"):
            restores[family].append((f"job {job_id} of {path}", given))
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
    for job_id, job in (caches.get("jobs") or {}).items():
        steps = (job or {}).get("steps") or []
        for step in steps:
            if str((step or {}).get("uses", "")).split("@")[0] != "actions/cache/save":
                continue
            given = step.get("with") or {}
            key = str(given.get("key", "")).rstrip()
            if "hashFiles(" in key:
                problems.append(error(where, f"job {job_id} saves under `{key}`, which holds hashFiles(): the "
                                             f"save evaluates it after the build, which can change a file it hashes, "
                                             f"so the entry can land under a key no restore asks for; save under "
                                             f"the key the lookup computed, `${{{{ steps.<id>.outputs.cache-primary-key }}}}`"))
                continue
            named = COMPUTED_KEY.fullmatch(key.strip())
            if named:
                restore = next((s for s in steps if str((s or {}).get("id", "")) == named.group(1)
                                and str((s or {}).get("uses", "")).split("@")[0] == "actions/cache/restore"), None)
                if restore is None:
                    problems.append(error(where, f"job {job_id} saves under `{key}`, but no "
                                                 f"actions/cache/restore of that job has the id {named.group(1)}, "
                                                 f"so nothing says which key the entry lands under"))
                    continue
                key = str((restore.get("with") or {}).get("key", "")).rstrip()
            saves.append((job_id, cache_family(key), key, given))
    return saves


def check_cache_round_trip(documents: dict, problems: list) -> None:
    """The fill workflows (CACHE_WORKFLOWS: ci-caches.yaml, and ci-caches-changes.yaml, which fills
    the changes job's entries in a concurrency group of its own) fill on a push to main the entries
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
    restore of the directory names a family some save writes. The saves read for it are those of
    every workflow and of every composite action of .github/actions (save_families says how a
    key's family is read). A save whose family cannot be read leaves the refusal unable to say that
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
    another workflow restores is still a fill ci.yaml does not read."""
    fills = {path: load_repository_yaml(REPO / path) or {} for path in CACHE_WORKFLOWS if (REPO / path).is_file()}
    if not fills:
        return
    restores = restores_of(documents)
    elsewhere = restores_of({path: document for path, document in directory_workflows().items()
                             if path not in documents})
    per_file = {where: saves_of(caches, where, problems) for where, caches in fills.items()}
    saves = [(where, *save) for where, file_saves in per_file.items() for save in file_saves]
    saved_anywhere, unread = set(), []
    for path, document in {**directory_workflows(), **documents}.items():
        for job_id, job in (document.get("jobs") or {}).items():
            families, missed = save_families((job or {}).get("steps") or [], f"job {job_id} of {path}")
            saved_anywhere |= families
            unread += missed
    for path, action in local_actions().items():
        families, missed = save_families(((action.get("runs") or {}).get("steps")) or [], path)
        saved_anywhere |= families
        unread += missed
    for path, document in {**directory_workflows(), **documents}.items():
        for job_id, family, _ in cache_steps(document, "restore"):
            if not family or family in saved_anywhere:
                continue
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
            problems.append(error(path, f"job {job_id} restores cache family {family}, {why}"))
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
        if family not in restores:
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
                if restored_key and key.startswith(restored_key):
                    why = (f"that restore takes it only by prefix, and this workflow deletes the entries a fill "
                           f"replaced only once one under `{COMMIT_SUFFIX}` is there, so under any other suffix each "
                           f"fill's entry piles up beside the last")
                else:
                    why = ("a restore whose key is not the save's misses every time, and nothing fails - the job "
                           "rebuilds from nothing instead")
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
    for where, caches in fills.items():
        refilled = {family for _, family, key, _ in per_file[where] if key.endswith(COMMIT_SUFFIX)}
        check_fill_restores(where, caches, refilled, problems)


def check_fill_restores(where: str, caches: dict, refilled: set, problems: list) -> None:
    """The restores of one fill workflow, as check_cache_round_trip's second paragraph says: one of
    a family it saves under the commit (`refilled`) downloads the newest entry, and every other one
    is a lookup."""
    for job_id, family, given in cache_steps(caches, "restore"):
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


# ------------------------------------------- the race builds that fill the race lanes' caches
# What makes a line of ci-caches.yaml a race build this rule holds: a `go test` running with
# -race, in a job ci_job_reads.py's RACE_FILLS names (the daemon's family's DAEMON_RACE_FILL_JOB
# and the envoy race lane's ENVOY_RACE_FILL_JOB). Spelled as the engine's tag-run triggers are, so
# `-racy` is not the flag and a go vet or go build line is no such command, and read through
# script_lines, so a comment is no trigger. The packages are the words beginning `./`, which is
# how a go command names one and how go_legs.py prints that same list for the race legs; the
# `-o /dev/null` of the build is no package. TABLE, the file the lists are in, is the workspaces
# section's constant below: both rules name that one file, so there is one spelling of it here. A
# race build of a job no entry names fills another family's cache, for another lane, and is not
# this rule's: the envoy-infra job's fills envoy-infra-build's unit step.
RACE_TEST = re.compile(r"\bgo\s+(?:-C\s+\S+\s+)?test\b")
RACE_FLAG = re.compile(r"(?<![\w-])-race\b")


def race_builds(document: dict, only_job: str) -> list:
    """Every race build of a workflow's job only_job: (the job, its line, the packages that line
    names)."""
    return [(job_id, line, [word for word in line.split() if word.startswith("./")])
            for job_id, job in (document.get("jobs") or {}).items() if job_id == only_job
            for step in ((job or {}).get("steps") or [])
            for line in script_lines(str((step or {}).get("run", "")))
            if RACE_TEST.search(line) and RACE_FLAG.search(line)]


def check_race_fill_packages(fills: list, problems: list) -> None:
    """Each entry of `fills` is (job, the name of the constant naming it, the package words its
    race build must name, the name of the list they come from, the step that restores the cache,
    the jobs that restore it, and the clause saying which steps follow the list): the race build
    of ci-caches.yaml's job `job` compiles exactly the packages of its lane. The workflow fills on
    a push to main the build cache the lane's race steps restore, so the two sides must name one
    set: a package the fill compiles and the lane does not leaves the entry holding a race binary
    no job ever restores, and a package the lane runs that the fill leaves out is linked from
    nothing in every run of that step. Neither fails anything - it is the silence
    check_cache_round_trip is about one level up, where the entry is found and holds the wrong
    objects - and the daemon's command drifted twice for want of this rule: the fill kept
    ./internal/record/ after #2867 took it out of the lane. The packages are held as a set and in
    order, each spelled as a command spells it
    (./internal/daemon/, ./internal/dispatch/delivery/...), since a command that reads in another
    order than the list is one a reader must sort before comparing, and an unreadable pair is
    where the next drift hides. A job with no race build at all fails too, rather than passing
    quietly: this rule exists to hold that one command, so a tree without it is a lane nothing
    fills, not a rule with nothing to do; and so does a workflow with no such job. A race build of
    any other job fills another family, and this rule does not read it. A ci-caches.yaml that is
    not in the repository fills nothing, and so has nothing to hold.

    The entries are an argument, as check_workspace_table's table is: main() holds
    ci_job_reads.py already, and nothing here imports it - the engine's names are all this module
    takes."""
    if not (REPO / CACHE_WORKFLOW).is_file():
        return
    caches = load_repository_yaml(REPO / CACHE_WORKFLOW) or {}
    for job, job_name, wanted, list_name, step, jobs, steps in fills:
        wanted = list(wanted)
        if job not in (caches.get("jobs") or {}):
            problems.append(error(CACHE_WORKFLOW, f"this workflow has no job {job}, which {TABLE}'s {job_name} names "
                                                  f"as the one that fills the cache {step} restores, so nothing "
                                                  f"fills it and that step links {', '.join(wanted) or '(no package)'} from nothing "
                                                  f"on every run; name the fill job there, or drop this rule with the lane it holds"))
            continue
        builds = race_builds(caches, job)
        if not builds:
            problems.append(error(CACHE_WORKFLOW, f"no step of job {job} runs a `go test` with -race, so "
                                                  f"nothing fills the build cache {step} restores and that step links "
                                                  f"{', '.join(wanted) or '(no package)'} from nothing on every run; put the race build "
                                                  f"back, or drop this rule with the lane it holds"))
            continue
        for job_id, line, named in builds:
            where = f"job {job_id}'s race build"
            extra = [package for package in named if package not in wanted]
            missing = [package for package in wanted if package not in named]
            for package in extra:
                problems.append(error(CACHE_WORKFLOW, f"{where} names {package}, which {TABLE}'s {list_name} "
                                                      f"does not ({', '.join(named)} against {', '.join(wanted) or '(no package)'}): this "
                                                      f"build fills the cache {step} restores, so it compiles a race binary "
                                                      f"no job of {jobs} restores, and nothing fails; either the command follows the "
                                                      f"list, or the package joins {list_name}, the one place the lane is named - "
                                                      f"{steps}"))
            for package in missing:
                problems.append(error(CACHE_WORKFLOW, f"{TABLE}'s {list_name} names {package}, which {where} "
                                                      f"does not ({', '.join(wanted)} against {', '.join(named) or '(no package)'}): the "
                                                      f"fill then misses a race binary {step} links from nothing on every "
                                                      f"run, and nothing fails; either the command follows the list, or the package leaves "
                                                      f"{list_name}, the one place the lane is named - {steps}"))
            if named != wanted and not extra and not missing:
                problems.append(error(CACHE_WORKFLOW, f"{where} names {', '.join(named)}, where {TABLE}'s "
                                                      f"{list_name} has {', '.join(wanted)}: the same packages in another order, so the "
                                                      f"fill is right and only a reader who sorts both lists can see that it is; spell the "
                                                      f"command as the list reads, so the next change to either shows as a difference"))


def check_race_fill_scripts(fills: list, problems: list) -> None:
    """Each (fill job, script, its workdir, its compile call) of `fills` is a ci-caches.yaml job
    that fills a family whose race step runs a script: the job's steps in that workdir run the
    script's compile call, exactly as written, and no `go test` with -race of their own. The
    script holds the package list and -race the race step runs, so the fill and the step cannot
    name other packages or flags only while the fill reaches them through that script; a race
    build the fill wrote itself is the copy this rule exists to stop, and nothing fails when it
    drifts. A line that names the script with any other arguments fails too, naming the line, as
    does a fill job that is gone or never calls the script.

    The table is an argument, as check_race_fill_packages' list is: main() holds ci_job_reads.py,
    and nothing here imports it."""
    if not (REPO / CACHE_WORKFLOW).is_file():
        return
    jobs = (load_repository_yaml(REPO / CACHE_WORKFLOW) or {}).get("jobs") or {}
    for job_id, script, workdir, call in fills:
        name = script.rsplit("/", 1)[-1]
        if job_id not in jobs:
            problems.append(error(CACHE_WORKFLOW, f"this workflow has no job {job_id}, which {TABLE} names as the one "
                                                  f"that fills the race objects {script} compiles; name the fill job there, "
                                                  f"or drop the entry with the step it serves"))
            continue
        calls = 0
        for step in (jobs[job_id] or {}).get("steps") or []:
            if (step or {}).get("working-directory", "") != workdir:
                continue
            for line in script_lines(str((step or {}).get("run", ""))):
                if name in line:
                    if line == call:
                        calls += 1
                    else:
                        problems.append(error(CACHE_WORKFLOW, f"job {job_id} runs `{line}`, where the fill runs "
                                                              f"`{call}` and nothing else of {script}: the step that "
                                                              f"restores this cache runs the script's other mode, so any "
                                                              f"other call compiles objects the step does not link"))
                elif RACE_TEST.search(line) and RACE_FLAG.search(line):
                    problems.append(error(CACHE_WORKFLOW, f"job {job_id} runs `{line}`, a race build of its own: "
                                                          f"its race objects come from `{call}`, which takes the "
                                                          f"packages and flags from {script}, so a copy of them here "
                                                          f"can drift from the step and nothing fails"))
        if calls != 1:
            problems.append(error(CACHE_WORKFLOW, f"job {job_id} runs `{call}` {calls} times in {workdir}, where it "
                                                  f"fills the race objects {script} compiles once: with none the step "
                                                  f"links them from nothing on every run"))


# ------------------------------------------------- the fill that runs a reader's build step
# What a step of a rule 25 pair may not carry, beside what around_reason already refuses. GOCACHE
# is the directory go writes its objects into, and GOPROXY where it fetches modules from: neither
# enters an object's cache key, so ENV_ALLOWED admits both for a step whose go commands a filter
# reads. For this rule they are not alike. A GOCACHE on the fill's build step sends every object
# somewhere the cache/save step's `~/.cache/go-build` does not hold, and go-cache-working-set.sh's
# end then deletes what the restore brought, so the fill saves an empty entry while every text
# matches; on the reader's step it sends the objects the restore brought somewhere the build does
# not read. GOPROXY is left alone: both files set it in their workflow env, and where a module
# comes from changes no key. A step's `if:` is refused for the same reason as GOCACHE: a step that
# does not run compiles nothing, and the rule would say the fill runs what the job runs.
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
# object, and the readers' restore-keys carry only runner.arch. Rule 25 holds them alike on both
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
    """Rule 25. Each entry of `fills` is (the fill's job of ci-caches.yaml, the workflow and the
    job whose cache family it fills, the directory both run in, and the step pairs, each (the
    reader's step, the fill's step, the text both run)). An object of Go's build cache is kept
    under a key computed from the command that made it - the compiler's flags, CGO_ENABLED and
    the other GO* variables that enter the build, and the source it compiles - so a fill whose
    steps drift from the reader's saves an entry with which the reader compiles again each package
    whose key the drift changes, and nothing fails: with a cgo drift, the binaries job's build step
    compiles again 427 of the 1,034 packages of its whole build closure on every run, as measured
    on a go-envoy-test entry, a family filled with cgo on; with another Go, every package.

    So each step of a pair, the fill's and the reader's, must exist and run the entry's text,
    compared as an Exact entry compares a step's (pin_difference: the whole text, nothing parsed),
    in the entry's directory (step_workdir), with nothing around it that can move what its go
    commands compile or whether they run at all (binaries_step_reason: the step's own `if:`, a
    GOCACHE, and around_reason's own - an env: name outside ENV_ALLOWED, an earlier step writing
    $GITHUB_ENV or $GITHUB_PATH or running `go env -w`, a shell or a container). Holding whole
    texts rather than the go commands read out of them leaves no shape of a command this rule
    cannot read: a `GOFLAGS=` prefix, a `time`, a continued line and an `export` each make the
    text another one, named by its first line that differs. The reader's steps are pinned to the
    same texts by their own Exact entries too; this rule holds them as well, so a fill is never
    held to a text its reader left, and a drift there is named by both. A missing job or step of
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
    `inputs.only != 'dispatch-builds'`, the selection every fill job of ci-caches.yaml but
    dispatch-builds carries, and no rule holds a fill job's `if:` for any family; the runner,
    whose OS and architecture the readers' restore-keys carry too, so an entry another OS or
    architecture filled is never restored - the binaries job then compiles everything, and its
    restore step shows the miss as "Cache not found" - and no rule holds the runner of any other
    fill family either; and GOPROXY, which decides where a module comes from and enters no key. A
    tree with no ci-caches.yaml fills nothing, and so has nothing to hold.

    The table is an argument, as check_race_fill_packages' is: main() holds ci_job_reads.py, and
    nothing here imports it."""
    if not (REPO / CACHE_WORKFLOW).is_file():
        return
    caches = load_repository_yaml(REPO / CACHE_WORKFLOW) or {}
    for fill_job, reader_path, reader_job, workdir, pairs in fills:
        if not pairs or any(not str(text).strip() for _, _, text in pairs):
            problems.append(error(TABLE, f"BINARIES_FILLS' entry for job {fill_job} names no step pair, or a pair "
                                         f"whose text is empty, so rule 25 would hold that fill to nothing; give each "
                                         f"pair the text both its steps run"))
            continue
        if not (REPO / reader_path).is_file():
            problems.append(error(TABLE, f"BINARIES_FILLS' entry for job {fill_job} names {reader_path}, which this "
                                         f"repository does not have, so rule 25 would hold that fill to nothing; name "
                                         f"the workflow whose job restores the family, or drop the entry with the fill"))
            continue
        reader = load_repository_yaml(REPO / reader_path) or {}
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


# ---------------------------------------------------------------- the workspaces and the table
# The root manifest, whose workspaces ci_job_reads.py's WORKSPACES must name one for one, and the
# file that table is in. Both are named in the errors below, each in the one it is about.
MANIFEST = "package.json"
TABLE = ".github/scripts/ci_job_reads.py"


def check_workspace_table(workspaces: list, problems: list) -> None:
    """The root manifest's workspaces and ci_job_reads.py's WORKSPACES name the same packages.
    A frozen `bun install` reads every workspace manifest, so bun_job() declares each of
    WORKSPACES as a read of every Bun job, and the engine holds every filter gating such a job to
    all of them. A workspace the table leaves out is therefore a manifest no filter has to select,
    and a change to that package starts no job at all - which is how packages/cipher-client came
    to have its typecheck and its tests run nowhere. The other way round is a read every Bun job
    declares of a manifest no install reads. The table is an argument because main() holds it
    already, and because nothing here imports ci_job_reads: the engine's names are all this
    module takes.

    The manifest is read as `.github/scripts/check-bun-workspace-manifests.sh#root_manifest` reads it,
    at every shape, since the two checks are about the same list and a list one of them cannot
    read is not a list the other may pass over: a root manifest that is missing or is not valid
    JSON, and a `workspaces` that is not a list or holds anything but non-empty strings, are
    named rather than taken for an empty list, which would hold the table to nothing - and would
    do it exactly where every read WORKSPACES feeds is wrong anyway, since a tree with no root
    manifest runs no `bun install` the table could describe. An empty array is accepted, as that
    script accepts it: a root that declares no workspace is consistent with a table that names
    none, and a table that names one is caught below as an entry the manifest does not list. A
    trailing slash is stripped on both sides, since `packages/x/` and `packages/x` are one
    workspace to bun, and a rule that stripped it on one side alone would report the table as
    missing a workspace it names in the other spelling."""
    if not (REPO / MANIFEST).is_file():
        problems.append(error(MANIFEST, f"the root manifest is missing, so {TABLE}'s WORKSPACES is held to "
                                        f"nothing while every read it gives each Bun job names a manifest this tree does not have"))
        return
    try:
        manifest = json.loads(read_repository_text(REPO / MANIFEST))
    except json.JSONDecodeError as json_error:
        problems.append(error(MANIFEST, f"the root manifest is not valid JSON ({json_error.msg} at line "
                                        f"{json_error.lineno}), so its workspaces cannot be held to {TABLE}'s WORKSPACES"))
        return
    found = manifest.get("workspaces") if isinstance(manifest, dict) else None
    if not isinstance(found, list) or not all(isinstance(w, str) and w for w in found):
        problems.append(error(MANIFEST, "workspaces must be an array of workspace paths for "
                                        f"{TABLE}'s WORKSPACES to be held to it"))
        return
    declared = [workspace.removesuffix("/") for workspace in found]
    table = [workspace.removesuffix("/") for workspace in workspaces]
    for workspace in declared:
        if workspace in table:
            continue
        problems.append(error(MANIFEST, f"workspaces names {workspace}, which {TABLE}'s WORKSPACES does "
                                        f"not: a frozen `bun install` reads that manifest in every Bun job, so until the table "
                                        f"names it no filter has to select it, and a change to the package starts no job at all"))
    for workspace in table:
        if workspace in declared:
            continue
        problems.append(error(TABLE, f"WORKSPACES names {workspace}, which the root manifest's workspaces "
                                     f"does not: every Bun job then declares a read of {workspace}/package.json that no install "
                                     f"of this repository reads"))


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


# ------------------------------------------------- the workflows that report CI results
# Rule 27. .github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name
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
RESULTS_RUNNER = "ubuntu-24.04"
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
# ci_report_rule.RESULTS_ACTION, which wrote results to Dispatch through the secrets broker.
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
          f"other runs take as their own, and this repository's entries are saved by its fill workflows (rule 11). "
          f"The one save admitted is job {MODELS_JOB}'s step {CORPUS_SAVE}: actions/cache/save pinned by a full "
          f"commit SHA, under a key that starts with {CORPUS_FAMILY}, with `if: {CORPUS_SAVE_IF}`, after step "
          f"upload, so it saves at the depth deep alone, once the report is uploaded: on the schedule, which runs "
          f"main's commit and saves the entry every branch restores, or on a push run of a branch whose caller asks "
          f"for the depth deep, whose entry GitHub keeps in that branch's own scope, where no other branch or main "
          f"restores it"),
    "d": ("GitHub prints a configuration variable's value in the log unmasked, and a variable is an input no file of "
          "this public repository shows: no job of these files holds a private input, and a public one is written "
          "in the file"),
    "i": ("a push run runs the pushed branch's code, and a GitHub-hosted runner ends with its job, so nothing that "
          "code wrote outlives it into a later run, main's scheduled run among them, and a label that names another "
          "image, ubuntu-latest among them, can move to one the jobs' steps were never run on"),
    "j": (f"GitHub lists a run's artifacts for the run, not for an attempt, so a rerun that uploads nothing would "
          f"leave an earlier attempt's report to be read for it; Dispatch reads each job's report for the attempt "
          f"from the artifact spec-report--<job id>--{REPORT_ATTEMPT} and takes a check's result only from the "
          f"report of the job the check names, so step upload is {UPLOAD_ACTION} pinned by a full commit SHA and "
          f"uploads the one report, {REPORT_PATH}, under that exact name, with `retention-days: {REPORT_RETENTION}`, "
          f"the days Dispatch has to read it; steps tests and upload follow step checks with no step between them "
          f"that could change the report, and with no check to run each is skipped, so a push no check names uploads "
          f"nothing; and each go test of the job is a line of ci_report_rule.py's REPORT_FORMS, and one is, since "
          f"go test -json runs the test binary with -test.v=test2json, whose frame lines carry a mark, and a -v "
          f"replaces it, so a test could print a line that reads as its own pass"),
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
# The contexts rules (d) and (q) look for in a GitHub expression (EXPRESSION): vars and secrets, in
# any case. A name inside a quote, or after a dot (steps.secrets), is no context.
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


def results_place(file: str, document: dict, path: tuple) -> str:
    """Where a string of one of rule 27's two files (file, parsed as document) stands, for a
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


def cache_save(step: dict, seen: frozenset = frozenset()) -> str | None:
    """How a step saves a cache, or None where it saves none: actions/cache, whose post step
    saves; actions/cache/save; actions/setup-go with any cache input but false, whose post step
    saves the Go caches; and a local action whose steps save one, at any depth. A local action
    this rule cannot read may save one, so it is named as one."""
    action = clean_dir(str(step.get("uses", "")).split("@")[0]) if step.get("uses") else ""
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    if action in ("actions/cache", "actions/cache/save"):
        return action if action.endswith("/save") else f"{action}, whose post step saves"
    if action == "actions/setup-go":
        return None if spelt(given.get("cache", True)) == "false" else "actions/setup-go, whose cache input is not false"
    if not str(step.get("uses", "")).startswith("./") or action in seen:
        return None
    document = next((load_repository_yaml(REPO / action / name) for name in ("action.yml", "action.yaml")
                     if (REPO / action / name).is_file()), None)
    if document is None:
        return f"./{action}, which this rule cannot read, so it may save one"
    runs = document.get("runs") if isinstance(document, dict) else None
    for inner in results_steps(runs if isinstance(runs, dict) else {}):
        found = cache_save(inner, seen | {action})
        if found:
            return f"./{action}, whose step {step_label(inner)} saves one: {found}"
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
    """A parsed value of one of rule 27's two files in a message: a mapping or a list as JSON,
    anything else as the workflow spells it."""
    return json.dumps(value, default=str) if isinstance(value, (dict, list)) else spelt(value)


def held_keys(value) -> str:
    """What a key of one of rule 27's two files holds, for a message: a mapping's keys, else the
    value itself, as JSON."""
    return json.dumps(list(value) if isinstance(value, dict) else value, default=str)


def same(value, wanted) -> bool:
    """Whether a parsed value of one of rule 27's two files is exactly `wanted`, its types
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
    """Rules (d) and (q) over one of rule 27's two files (file, parsed as document): no expression
    of it, an `if:` read whole, reads the vars context or the secrets context; no `permissions:` of
    the file or of a job grants `id-token: write`, by that key or as write-all; and no step uses
    TAILNET_ACTION or RESULTS_ACTION."""
    for path, text in strings_of(document):
        # An if: is an expression whole where it holds no ${{ }}.
        expressions = EXPRESSION.findall(text) or ([text] if path[-1:] == ("if",) else [])
        for expression in dict.fromkeys(squash(e) for e in expressions):
            if VARS_CONTEXT.search(expression):
                refuse("d", results_place(file, document, path), f"reads the vars context in `{expression}`", file)
            if SECRETS_CONTEXT.search(expression):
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
        if job.get("runs-on") != RESULTS_RUNNER:
            refuse("i", f"{CI_RESULTS} job {job_id}", f"runs on {json.dumps(job.get('runs-on'), default=str)}, where every job "
                                                      f"runs on {RESULTS_RUNNER}")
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
        # Rule 26's reading of a job's go test lines, held to the same list.
        listed, others = report_lines(steps)
        for step, text in others:
            refuse("j", f"{where} step {results_label(step)}", f"runs `{text}`, which is not a line of "
                                                               f"ci_report_rule.py's REPORT_FORMS: {REPORT_FORMS_SHOWN}")
        if not listed:
            refuse("j", where, f"runs no line of ci_report_rule.py's REPORT_FORMS: {REPORT_FORMS_SHOWN}")

    for name, check_id, job in program_checks(refuse):
        if job not in reporting:
            refuse("m", f"{name}:", f"check {check_id} names job {job}, which no job of {CI_RESULTS} that uploads "
                                    f"its report ({UPLOAD_ACTION}) is (its jobs: {', '.join(reporting) or 'none'})",
                   name)


def check_ci_results_workflow(problems: list) -> None:
    """Rule 27: .github/workflows/ci-results.yaml, the reusable workflow whose jobs upload their
    reports, and .github/workflows/ci-results-push.yaml, which calls it on a push, hold the shape
    Dispatch takes a run of, and no stored secret, ID token or join of the tailnet, and each
    program check of the spec files names a job of ci-results.yaml that reports, each letter as
    RESULTS_WHY says why:

    (a) ci-results.yaml runs on workflow_call and on the schedule, and ci-results-push.yaml on a
        push, and neither on any other trigger;
    (c) no step of any job saves a cache (cache_save), but job formal-models' step corpus-save in
        the one shape RESULTS_WHY gives, which saves at the depth deep alone (CORPUS_SAVE_IF);
    (d) no expression of either file, an `if:` read whole, reads the vars context;
    (i) each job of ci-results.yaml runs on ubuntu-24.04;
    (j) in each job that reports, steps checks, tests and upload run in that order with no other
        step between them, tests and upload each with its one `if:` of RESULTS_IFS; step upload
        uses UPLOAD_ACTION pinned by a full commit SHA (UPLOAD_USES), and its `with:` is exactly
        upload_inputs of the job, compared with its types (same); and each line of the job's run:
        steps that holds a go test is a line of ci_report_rule.REPORT_FORMS, and one is, as
        ci_report_rule.report_lines, rule 26's reading, reads them;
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
        tailnet, or ci_report_rule.RESULTS_ACTION, which writes results through the secrets
        broker (check_private_inputs reads both files for (d) and (q)).

    It reads the files through directory_workflows, and passes, reading nothing more, when the
    directory holds neither; with one alone it is refused under (p), naming the one missing, and
    the letters read the one there. Each refusal names its letter, the file and the job or step."""
    workflows = directory_workflows()
    document, caller = workflows.get(CI_RESULTS), workflows.get(CI_RESULTS_PUSH)
    if document is None and caller is None:
        return

    def refuse(letter: str, where: str, what: str, file: str = CI_RESULTS) -> None:
        problems.append(error(file, f"{where} {what}: rule 27 ({letter}) of check-ci-filters.sh refuses it, since "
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


# ------------------------------------------------- the producers each job waits for in place (rule 28)
# A job that waits in place for a producer, rather than through `needs:`, names the producers in
# the WAIT_IN_PLACE_PRODUCERS env of its wait step (space-separated job ids of ci.yaml), and the
# producers file lists the same ids for it, which `.github/scripts/ci-job-graph.jq#prerequisites`
# reads, so a request of the job starts its producers beside it. A wait step without its entry
# would wait on a request for a producer the request never started; an entry without its step
# would start a producer nothing waits for.
PRODUCERS_FILE = ".github/wait-in-place-producers.yaml"
WAIT_ENV = "WAIT_IN_PLACE_PRODUCERS"


def read_producers() -> tuple:
    """The producers file's entries, and None; or None and why the file cannot be read: it is
    missing, the YAML parser refuses it, or it holds no mapping."""
    path = REPO / PRODUCERS_FILE
    if not path.is_file():
        return None, "it is missing"
    try:
        entries = load_repository_yaml(path)
    except RepositoryInputError as exc:
        return None, f"it cannot be read: {exc.cause}"
    if not isinstance(entries, dict):
        return None, "it holds no mapping of job ids to lists of producer job ids (an empty file is `{}`)"
    return entries, None


def wait_producers(documents: dict) -> dict:
    """{a job of ci.yaml: the producers the WAIT_ENV of a step of it names}, the steps of a job a
    workflow it calls holds among them (called_job_owners says which of that file's jobs run under
    it). A job with no such step is not in it."""
    document = documents[WORKFLOW]
    callers = workflow_callers(document)
    named: dict = defaultdict(set)
    for job_id, job in (document.get("jobs") or {}).items():
        job = job if isinstance(job, dict) else {}
        steps = list(job.get("steps") or [])
        path = str(job.get("uses", "")).removeprefix("./")
        for called_id, called in ((documents.get(path) or {}).get("jobs") or {}).items():
            if job_id in called_job_owners(callers.get(path, [job_id]), called_id):
                steps += (called or {}).get("steps") or []
        for step in steps:
            env = (step or {}).get("env") if isinstance(step, dict) else None
            if isinstance(env, dict) and WAIT_ENV in env:
                named[job_id] |= set(str(env[WAIT_ENV]).split())
    return named


def check_wait_producers(documents: dict, problems: list) -> None:
    """Rule 28: for each job of ci.yaml, the producers the WAIT_ENV of its wait steps name equal
    the producers file's entry for it; every key and every producer of the file is a job id of
    ci.yaml, and no key has an empty list. A missing or unreadable file is refused: the selector
    reads it on every request. A job that names a producer of its entry in its `needs:` too is
    refused, and so is an entry for the changes job or a ci-ok job. Reads ci.yaml and the
    workflows its jobs call."""
    entries, unread = read_producers()
    if unread is not None:
        problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE} is refused by rule 28: {unread}, and the scope "
                                              f"step's selector reads it for every request's closure"))
        return
    ids = set((documents[WORKFLOW].get("jobs") or {}))
    file_entries: dict = {}
    for key, value in entries.items():
        if str(key) not in ids:
            problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE} has an entry for {key}, which is no job id of "
                                                  f"{WORKFLOW}"))
            continue
        if not (isinstance(value, list) and all(isinstance(p, str) for p in value)):
            problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE}'s entry for {key} is {value!r}, and an entry "
                                                  f"is a list of producer job ids of {WORKFLOW}"))
            continue
        if not value:
            problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE}'s entry for {key} is an empty list: a job that "
                                                  f"waits for no producer has no entry"))
            continue
        for producer in value:
            if producer not in ids:
                problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE}'s entry for {key} names {producer}, which is "
                                                      f"no job id of {WORKFLOW}"))
        file_entries[str(key)] = set(value)
    named = wait_producers(documents)
    for job_id in sorted(ids):
        waits, listed = named.get(job_id, set()), file_entries.get(job_id)
        if listed is None and str(job_id) in map(str, entries):
            continue  # refused above
        listed = listed or set()
        if waits == listed:
            continue
        shown_waits = " ".join(sorted(waits)) or "nothing"
        shown_listed = " ".join(sorted(listed)) or "no entry"
        problems.append(error(PRODUCERS_FILE, f"job {job_id} of {WORKFLOW} waits in place for {shown_waits} (the "
                                              f"{WAIT_ENV} of its wait steps), and {PRODUCERS_FILE} names "
                                              f"{shown_listed} for it: the two must name the same producers, so that "
                                              f"a request of {job_id} starts each producer it waits for and no other"))

    # A job that still needs a producer it waits for starts only once that producer has ended, so
    # its wait step has nothing left to wait for.
    jobs = documents[WORKFLOW].get("jobs") or {}
    for key in sorted(file_entries):
        job = jobs.get(key)
        needs = job.get("needs") if isinstance(job, dict) else None
        needs = {needs} if isinstance(needs, str) else {str(n) for n in needs} if isinstance(needs, list) else set()
        for producer in sorted(needs & file_entries[key]):
            problems.append(error(WORKFLOW, f"job {key} of {WORKFLOW} waits in place for {producer} "
                                            f"({PRODUCERS_FILE}'s entry for it) and still needs it, so GitHub starts "
                                            f"{key} only once {producer} has ended and its wait step waits for "
                                            f"nothing: rule 28 refuses it; drop {producer} from its `needs:`"))

    # The changes job decides which jobs run, and a ci-ok job (ci-ok, or an id that opens with
    # ci-ok) decides the run's verdict: neither waits in place for a producer.
    for key in sorted(file_entries):
        if key == "changes" or key.startswith("ci-ok"):
            problems.append(error(PRODUCERS_FILE, f"{PRODUCERS_FILE} has an entry for {key}, a job that decides the "
                                                  f"run (changes, or a ci-ok job) and waits in place for nothing: "
                                                  f"rule 28 refuses it"))


# ------------------------------------------------- which jobs a dispatch starts (rule 29)
# A job that a request may name starts on a successful request of it and on no other dispatch, and
# every other job is skipped on every dispatch (the architect's Decision 16 of dispatch://INFRA-7843).
# Which jobs a request may name, each request's closure, the flags of the changes job and its step
# gates are read by running .github/scripts/ci-job-graph.jq, the program the scope step's selector
# runs, over ci.yaml and the producers file, so the rule and the selector read one program. Each
# such job, one CI_OK_EXEMPT names included, is held to a closed list of top-level conjuncts of its
# `if:`, split as that program splits a condition (its conjuncts function: `${{ }}` off, at the
# top-level `||`, then at the top-level `&&`, each part's enclosing parentheses off), and compared
# with spaces collapsed.
JOB_GRAPH = ".github/scripts/ci-job-graph.jq"
GRAPH_PROGRAM = """include "ci-job-graph";
. as $graph
| ($graph.workflow.jobs // {} | keys) as $ids
| ($graph | flags) as $flags
| {reasons: (reduce $ids[] as $id ({}; .[$id] = ($graph | dispatch_reason($id)))),
   by_name: [$ids[] | select(named_reason(.) != null)],
   closures: (reduce $ids[] as $id ({}; .[$id] = ($graph | prerequisites($id)))),
   needs_closures: (reduce $ids[] as $id ({}; .[$id] = ($graph | .producers = {} | prerequisites($id)))),
   conjuncts: (reduce $ids[] as $id ({}; .[$id] = ($graph | conjuncts($id)))),
   flags: $flags,
   gates: ($graph | step_gates($flags))}"""
# The conjuncts of the list that are one text each, by kind: a status function, which needs a
# dispatch term beside it; the draft term; the rerun term (check_rerun_guard's RERUN_GUARD); the
# bare dispatch term, which needs changes to succeed on a dispatch; and the skip term, which keeps
# a job off a skip run (lint's and priority-conflicts'): on every dispatch same_head_run is empty,
# so it holds there, and it reads an output of changes, so the job must need changes.
DISPATCH_TERM = "(github.event_name != 'workflow_dispatch' || needs.changes.result == 'success')"
SKIP_TERM = f"!needs.changes.outputs.{SAME_HEAD_OUTPUT}"
FIXED_FORMS = {
    "!cancelled()": "status",
    "always()": "status",
    "!github.event.pull_request.draft": "draft",
    RERUN_GUARD[0][1:-1]: "rerun",
    DISPATCH_TERM[1:-1]: "bare",
    SKIP_TERM: "same_head",
}
# A positive test of an output, bare (an own flag's, or a shared flag's) or inside today's
# fail-open term (an own flag's alone); ID_TERM, below id_term, is the dispatch term with a job's id.
FLAG_TEST = re.compile(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+) == 'true'")
FAIL_OPEN_TEST = re.compile(r"needs\.changes\.result != 'success' \|\| needs\.changes\.outputs\.([A-Za-z0-9_-]+) == "
                            r"'true'")
# The skip guard of a need (the architect's Decision 13 of dispatch://INFRA-7843): a job of the
# job's own `needs:` that ran, whatever it concluded. Beside a status function, which turns off
# GitHub's implicit success(), it keeps the job off every run whose need was skipped.
SKIP_GUARD = re.compile(r"needs\.([A-Za-z0-9_-]+)\.result != 'skipped'")
# The request term (plan of INFRA-7844, D1): the job starts only on a request whose closure names
# it, beside its own flag, which the request writes. It holds on no run but such a request, whose
# requested_jobs alone holds the id in its quotes, so it is no start gate of its own: the flag is.
# With another job's id it reads that job's request, so a request of the job, the one run that
# should start it, leaves it skipped. It reads an output of changes, so the job must need changes.
REQUEST_TERM = re.compile(r"contains\(needs\.changes\.outputs\.requested_jobs, '\"([A-Za-z0-9_-]+)\"'\)")
# Every status function but a bare success(), each of which turns off GitHub's implicit success()
# over a job's needs.
STATUS_FUNCTION = re.compile(r"!?\s*\b(?:always|cancelled|failure)\s*\(\s*\)", re.I)
# What the release comparison (two-builds-previous and no job) writes, as ci-scope.sh writes it,
# and the work jobs it starts, those of run 47314027746 that this rule holds, which R2
# (dispatch://INFRA-7843/spec) keeps.
RELEASE_FLAGS = ("dispatch_two_builds", "dispatch_two_builds_go")
RELEASE_JOBS = ("lint", "priority-conflicts", "dispatch-two-builds")


def id_term(job_id: str) -> str:
    """The dispatch term with the id of `job_id`: true on every run but a dispatch, and on a
    dispatch after changes succeeded, when no request was made or the request's closure names it."""
    return (f"(github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && "
            f"(!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, "
            f"'\"{job_id}\"')))")


# The dispatch term with an id, its id the one group: id_term's text, so what the rule accepts is
# what LIST_SHOWN tells the author.
ID_TERM = re.compile(re.escape(id_term("JOBID")[1:-1]).replace("JOBID", "([A-Za-z0-9_-]+)"))
LIST_SHOWN = (f"rule 29's list holds, at the top level of the `if:` of a job a request may name, exactly one start "
              f"gate, its own flag `needs.changes.outputs.<own> == 'true'` (an output of changes no other such job "
              f"tests, in the flag shape of rule 19), bare or inside `(needs.changes.result != 'success' || "
              f"needs.changes.outputs.<own> == 'true')` beside the bare dispatch term, or the dispatch term with its "
              f"own id `{id_term('<id>')}`; and beside it only `!cancelled()` or `always()` with a dispatch term, "
              f"`!github.event.pull_request.draft`, `{RERUN_GUARD[0]}`, the bare dispatch term `{DISPATCH_TERM}`, "
              f"`needs.changes.outputs.<flag> == 'true'` of a flag another such job tests too, beside the dispatch "
              f"term with its own id, `needs.<id>.result != 'skipped'` of a job <id> of its own `needs:`, the "
              f"skip term `{SKIP_TERM}` on a job that needs changes, and the request term "
              f"`contains(needs.changes.outputs.requested_jobs, '\"<id>\"')` with its own id, beside its own flag, on "
              f"a job that needs changes")


def needs_of(job) -> list:
    needs = (job or {}).get("needs") if isinstance(job, dict) else None
    return [needs] if isinstance(needs, str) else [str(n) for n in needs or []]


def check_request_conditions(document: dict, problems: list) -> None:
    """Rule 29: each job a request may name starts on a successful request of it and on no other
    dispatch, and each job the list does not reach is skipped on every dispatch.

    The jobs a request may name are every job of ci.yaml that
    `.github/scripts/ci-job-graph.jq#dispatch_reason` refuses neither itself nor any member of its
    closure. Each is held to LIST_SHOWN: a top-level `||` is refused, and so is any other conjunct,
    naming it; a test of an output that is no flag (ci-job-graph.jq's flags), or of a step gate (its
    step_gates), own or shared, naming the job that reads the gate; a shared flag's test without the
    dispatch term with the job's own id; no start gate, or a second; a status function without a dispatch
    term; the fail-open term without the bare one; the dispatch term with an id, the skip term
    (SKIP_TERM), or the request term (REQUEST_TERM), on a job that does not need changes; the request
    term with another job's id; a skip guard `needs.<id>.result != 'skipped'`
    whose <id> is no job of the job's own `needs:`; and a job whose one gate is that term and whose
    `if:` holds a status function beside a need but changes that no skip guard names, which would
    start on the release comparison beside that skipped need.
    Read on a passing release comparison, as GitHub decides (a flag test holds there only for
    RELEASE_FLAGS, the request term holds nowhere, since requested_jobs is empty there, every other
    conjunct of the list holds, and each need but changes has to start
    there, or, beside a status function, each need a skip guard names), a job that starts there but
    RELEASE_JOBS is refused.

    A job that dispatch_reason does not refuse and whose closure holds a job it refuses is not
    reached by the list, and must be skipped on every dispatch: it must reach a job that
    dispatch_reason refuses by its `if:` (not by name: named_reason) through `needs:` alone, since the
    producers file is no `needs:` edge, and where its `if:` holds a status function but a bare
    success(), which turns GitHub's implicit success() off, it must hold `needs.<id>.result !=
    'skipped'` for a job <id> of its `needs:` on that path. A closure holding a job refused by name
    or no job at all is refused too.

    A workflow whose `on:` holds neither workflow_dispatch nor workflow_call, through which a
    dispatched caller runs it, never runs on a dispatch, so it has no job this rule holds."""
    if not set(events(document)) & {"workflow_dispatch", WORKFLOW_CALL}:
        return
    jobs = document.get("jobs") if isinstance(document.get("jobs"), dict) else {}
    producers, _ = read_producers()
    # Imported here, not at the top, as ci_filter_coverage's check_ci_ok imports it: only a run of
    # rule 29 or rule 7 needs the jq runner.
    import ci_ok_classes

    # What GRAPH_PROGRAM reads of the workflow with ci-job-graph.jq, the program read from the tree
    # checked, as the scope step reads it: each job's reason or null, the jobs refused by name,
    # each job's closure and its closure over `needs:` alone, each job's top-level conjuncts
    # (`{or, parts}`), the flags of the changes job and {each step gate: the jobs that read it}.
    # The changes job's outputs are handed to it as `changes_outputs`, beside ci.yaml, read as
    # ci.yaml reads them (read_router), in the file ci.yaml's changes job calls for its steps; a refusal
    # of that reading is rule 19's to report.
    changes, _ = read_router()
    try:
        graph = ci_ok_classes.run_jq(["-L", str(REPO / Path(JOB_GRAPH).parent), GRAPH_PROGRAM],
                                     {"workflow": document, "changes_outputs": changes.outputs if changes else {},
                                      "producers": producers or {}})
    except ci_ok_classes.Unreadable as refusal:
        problems.append(error(JOB_GRAPH, f"rule 29 runs {JOB_GRAPH} over {WORKFLOW}, and jq cannot: "
                                         f"{' '.join(str(refusal).split())}"))
        return
    reasons, by_name = graph["reasons"], set(graph["by_name"])

    def refused_in(members) -> list:
        return [m for m in members if m not in jobs or reasons.get(m)]

    held = {j for j in jobs if not reasons.get(j) and not refused_in(graph["closures"].get(j, []))}
    flags, gates = set(graph["flags"]), graph["gates"]
    testers: dict = defaultdict(set)
    for j in held:
        for name in GATE_REF.findall(str((jobs[j] or {}).get("if", ""))):
            if name not in REQUEST_OUTPUTS:
                testers[name].add(j)

    def refuse(j: str, what: str) -> None:
        problems.append(error(WORKFLOW, f"job {j}'s `if:` {what}; {LIST_SHOWN}"))

    kinds_of: dict = {}
    clean: set = set()
    for j in sorted(held):
        before = len(problems)
        entry = graph["conjuncts"].get(j) or {"or": False, "parts": []}
        conjuncts = [squash(c) for c in entry["parts"] if c.strip()]
        # A condition that is one `||` whole, its parentheses off, is one conjunct when it is a form
        # of the list (the dispatch term with an id, alone, is exempt-report's whole `if:`).
        if entry["or"] and not (FIXED_FORMS.get(conjuncts[0]) or ID_TERM.fullmatch(conjuncts[0])
                                or FAIL_OPEN_TEST.fullmatch(conjuncts[0])):
            refuse(j, f"is a top-level `||` of other terms, `{squash(str((jobs[j] or {}).get('if', '')))}`, which GitHub "
                      f"starts on every dispatch one side admits, whatever the request names")
            continue
        kinds = []
        needs = needs_of(jobs[j])
        for conjunct in conjuncts:
            fixed = FIXED_FORMS.get(conjunct)
            identified = ID_TERM.fullmatch(conjunct)
            tested = FAIL_OPEN_TEST.fullmatch(conjunct) or FLAG_TEST.fullmatch(conjunct)
            guarded = SKIP_GUARD.fullmatch(conjunct)
            requested = REQUEST_TERM.fullmatch(conjunct)
            if fixed:
                kinds.append((fixed, conjunct, None))
            elif requested and requested.group(1) == j:
                kinds.append(("request", conjunct, None))
            elif requested:
                refuse(j, f"holds `{conjunct}`, the request term with the id of {requested.group(1)}, not its own, so "
                          f"a request of {j}, the one run that should start it, leaves it skipped, and a request of "
                          f"{requested.group(1)} that writes {j}'s flag starts it beside {requested.group(1)}")
            elif identified and identified.group(1) == j:
                kinds.append(("id", conjunct, None))
            elif guarded and guarded.group(1) in needs:
                kinds.append(("skip", conjunct, guarded.group(1)))
            elif guarded:
                refuse(j, f"holds `{conjunct}`, and {guarded.group(1)} is no job of its `needs:` "
                          f"({', '.join(needs) or 'none'}), so that guard reads the result of no job {j} waits for "
                          f"and keeps {j} off no run whose need was skipped")
            elif tested:
                name, fail_open = tested.group(1), tested.re is FAIL_OPEN_TEST
                others = sorted(testers[name] - {j})
                if name not in flags:
                    refuse(j, f"tests `{conjunct}`, and {name} is no flag of the changes job, no output that opens "
                              f"with its own flag and reads its own filter, so the scope step turns it on for no "
                              f"request and it gates nothing a request of {j} can start")
                elif name in gates:
                    refuse(j, f"tests `{conjunct}`, and {name} is a step gate: job(s) {', '.join(sorted(gates[name]))} "
                              f"read it outside their `if:`, so an accepted request of any job writes it true and "
                              f"would start {j} beside it")
                elif others and fail_open:
                    refuse(j, f"holds `{conjunct}`, the fail-open term over {name}, which job(s) {', '.join(others)} "
                              f"test too: only a flag of the job's own may stand in it")
                else:
                    kinds.append(("shared" if others else "failopen" if fail_open else "own", conjunct, name))
            else:
                refuse(j, f"holds the conjunct `{conjunct}`, which is no form of rule 29's list, so whether a request "
                          f"of {j} starts it, and whether any other dispatch leaves it skipped, cannot be read")
        kinds_of[j] = kinds
        have = {kind for kind, _, _ in kinds}
        start = [conjunct for kind, conjunct, _ in kinds if kind in ("own", "failopen", "id")]
        status = [conjunct for kind, conjunct, _ in kinds if kind == "status"]
        if not start:
            refuse(j, "holds no start gate: neither a flag of its own nor the dispatch term with its own id, so no "
                      "request of it is what starts it")
        elif len(start) > 1:
            refuse(j, f"holds {len(start)} start gates ({'; '.join(f'`{s}`' for s in start)}), and the list asks for "
                      f"exactly one: with a flag of its own and the dispatch term with its id, a request of {j} needs "
                      f"both, and the flag is off on it unless its closure tests it")
        if status and not have & {"id", "bare"}:
            refuse(j, f"holds `{status[0]}` and no dispatch term, so a dispatch whose scope step published {j}'s flag "
                      f"and whose changes then failed starts it")
        for kind, conjunct, name in kinds:
            if kind == "shared" and "id" not in have:
                refuse(j, f"tests `{conjunct}`, a flag that job(s) {', '.join(sorted(testers[name] - {j}))} test too, "
                          f"without the dispatch term with its own id, so a request of one of them turns {name} on and "
                          f"starts {j} beside it")
            if kind == "failopen" and "bare" not in have:
                refuse(j, f"holds the fail-open term `{conjunct}` without the bare dispatch term `{DISPATCH_TERM}`, "
                          f"so a dispatch whose changes failed would start it")
        if "id" in have and "changes" not in needs:
            refuse(j, f"holds the dispatch term with its own id, and {j} does not need changes, whose result and "
                      f"requested_jobs that term reads")
        if "same_head" in have and "changes" not in needs:
            refuse(j, f"holds the skip term `{SKIP_TERM}`, and {j} does not need changes, whose same_head_run that "
                      f"term reads, so it never holds the job off a skip run")
        if "request" in have and "changes" not in needs:
            refuse(j, f"holds the request term with its own id, and {j} does not need changes, whose requested_jobs "
                      f"that term reads, so no request of it starts it")
        guarded_needs = {name for kind, _, name in kinds if kind == "skip"}
        unguarded = [n for n in needs if n != "changes" and n not in guarded_needs]
        if "id" in have and not have & {"own", "failopen", "shared"} and status and unguarded:
            refuse(j, f"starts on a dispatch by the dispatch term with its own id alone, which holds on every dispatch "
                      f"whose requested_jobs is empty, the release comparison among them, and holds `{status[0]}`, "
                      f"which turns off GitHub's implicit success() over its needs, with no skip guard for "
                      f"{', '.join(unguarded)} (`needs.<id>.result != 'skipped'`), so it starts there beside a skipped "
                      f"{unguarded[0]}; add that guard, or drop the status function, and GitHub skips {j} wherever "
                      f"that need is skipped")
        if len(problems) == before:
            clean.add(j)

    release: dict = {}

    def starts_on_release(j: str) -> bool:
        """Whether job j starts on a passing release comparison, read as GitHub decides; a job
        refused above counts as starting, so nothing it holds back is read as safe."""
        if j not in release:
            release[j] = True
            kinds = kinds_of.get(j, [])
            holds = all((kind not in ("own", "failopen", "shared") or name in RELEASE_FLAGS) and kind != "request"
                        for kind, _, name in kinds)
            if j in clean and holds:
                # Without a status function GitHub's implicit success() waits for every need but
                # changes; beside one, only a need a skip guard names has to have run.
                status = any(kind == "status" for kind, _, _ in kinds)
                guarded = {name for kind, _, name in kinds if kind == "skip"}
                holds = all(n in held and starts_on_release(n) for n in needs_of(jobs[j])
                            if n != "changes" and (not status or n in guarded))
            release[j] = j not in clean or holds
        return release[j]

    for j in sorted(clean):
        if j not in RELEASE_JOBS and starts_on_release(j):
            problems.append(error(WORKFLOW, f"job {j} starts on the release comparison, a dispatch that names "
                                            f"two-builds-previous and no job, on which the scope step writes "
                                            f"{' and '.join(RELEASE_FLAGS)} alone and requested_jobs is empty: the "
                                            f"jobs that may start there are {', '.join(RELEASE_JOBS)}, the work jobs "
                                            f"of run 47314027746, which R2 (dispatch://INFRA-7843/spec) keeps, so "
                                            f"rule 29 refuses {j} there"))

    for j in sorted(jobs):
        if j in held or reasons.get(j):
            continue
        members = refused_in(graph["closures"].get(j, []))
        named = [m for m in members if m not in jobs or m in by_name]
        if named:
            problems.append(error(WORKFLOW, f"job {j}'s closure holds {', '.join(named)}, which "
                                            f"{JOB_GRAPH}#dispatch_reason refuses by name or which is no job of "
                                            f"{WORKFLOW}, so rule 29 cannot read whether GitHub skips {j} on every "
                                            f"dispatch; no job may need {', '.join(named)}"))
            continue
        refused = set(refused_in(graph["needs_closures"].get(j, [])))
        if not refused:
            problems.append(error(WORKFLOW, f"job {j} is refused on a request only through {PRODUCERS_FILE}: its "
                                            f"closure holds {', '.join(members)}, which {JOB_GRAPH}#dispatch_reason "
                                            f"refuses ({reasons.get(members[0])}), as a producer, and the producers "
                                            f"file is no `needs:` edge, so GitHub starts {j} on a dispatch its own "
                                            f"`if:` admits, though no request of it is accepted; rule 29 refuses it: "
                                            f"give it a `needs:` on {members[0]}, or an `if:` that admits no "
                                            f"workflow_dispatch"))
            continue
        condition = str((jobs[j] or {}).get("if", ""))
        status = [squash(found) for found in STATUS_FUNCTION.findall(condition)]
        if not status:
            continue
        path = [n for n in needs_of(jobs[j])
                if n != "changes" and ({n} | set(graph["needs_closures"].get(n, []))) & refused]
        guards = {f"needs.{n}.result != 'skipped'" for n in path}
        if not guards & {squash(c) for c in (graph["conjuncts"].get(j) or {}).get("parts") or []}:
            problems.append(error(WORKFLOW, f"job {j}'s closure holds {', '.join(sorted(refused))}, which its `if:` "
                                            f"refuses on every dispatch, reached through its need "
                                            f"{', '.join(path)}, and {j}'s `if:` holds `{status[0]}`, which turns off "
                                            f"GitHub's implicit success() over its needs, with no top-level "
                                            f"`needs.{path[0]}.result != 'skipped'`, so it starts on a dispatch "
                                            f"beside a skipped {path[0]}: rule 29 refuses it, since a job the list "
                                            f"does not reach must be skipped on every dispatch"))


# ------------------------------------------------- the merge-group terms (rule 30)
# The merge queue's replacement run is a workflow_dispatch that reruns a merge group's lost work
# (.github/scripts/ci-replacement.sh), and each job and step that group's run would run must run
# on it, with the base that run gives it. So a condition that runs a job or a step only on a
# positive `github.event_name == 'merge_group'` test also admits a run whose changes job wrote
# merge_group_base, and a read of github.event.merge_group.base_sha falls back to it, in the
# spelling its place reads it in (GROUP_TERMS). The rerun guard
# `(github.event_name != 'merge_group' || github.run_attempt == '1')` is no positive test and holds
# on a replacement. The exceptions: a job CI_OK_EXEMPT names (outside ci-ok's accounting, it judges
# nothing a replacement owes), ci-ok's own steps among them, the ci-ok-report action, which no
# workflow file holds, and GROUP_TERM_PROBE, the one step of INFRA-7845 that ends its own runner on
# a merge group, by its file, its job and its name alone.
MERGE_GROUP_TEST = re.compile(r"github\.event_name\s*==\s*'merge_group'", re.I)
GROUP_BASE_READ = re.compile(r"github\.event\.merge_group\.base_sha", re.I)
# The term of each place: a job of ci.yaml reads the changes job's output, a step of changes its
# scope step's, and a job of a workflow ci.yaml calls the input its caller fills from the output.
GROUP_TERMS = {
    "job": "needs.changes.outputs.merge_group_base",
    "changes": "steps.scope.outputs.merge_group_base",
    "called": "inputs.merge-group-base",
}
GROUP_TERM_PROBE = (".github/workflows/ci-job-test.yaml", "test", "End this runner when the group adds the probe line")


def _expressions(text: str) -> list:
    """The expressions of a value: each `${{ }}` in it, or the whole value where it holds none (a
    bare `if:`)."""
    found = EXPRESSION.findall(text)
    return found if found else [text]


def _strings(value) -> list:
    """Every string a step or a job's value holds, at any depth."""
    if isinstance(value, str):
        return [value]
    if isinstance(value, dict):
        return [s for item in value.values() for s in _strings(item)]
    if isinstance(value, list):
        return [s for item in value for s in _strings(item)]
    return []


def _group_term_problems(file: str, where: str, holder: dict, term: str, own_if: bool, problems: list) -> None:
    """Rule 30 for one job or step `holder` of `file`: its condition (`own_if`, a step's, or a
    job's own) and every read of the group's base in it."""
    condition = str(holder.get("if", "")) if own_if else ""
    if MERGE_GROUP_TEST.search(condition) and term.lower() not in condition.lower():
        problems.append(error(file, f"{where} runs only on a merge group (`github.event_name == 'merge_group'`) and "
                                    f"its condition holds no term for the merge queue's replacement run: add "
                                    f"`|| {term} != ''` beside the merge-group test, so the replacement of the "
                                    f"group's lost work runs it as the group's run would (rule 30)"))
    values = [condition] if own_if else []
    values += _strings({k: v for k, v in holder.items() if k not in ("if", "steps")})
    for value in values:
        for expression in _expressions(value):
            if GROUP_BASE_READ.search(expression) and term.lower() not in expression.lower():
                problems.append(error(file, f"{where} reads github.event.merge_group.base_sha with no fallback to the "
                                            f"replacement run's recorded base: read "
                                            f"`github.event.merge_group.base_sha || {term}` (rule 30)"))
                return


def check_merge_group_terms(documents: dict, problems: list) -> None:
    """Rule 30: in ci.yaml and each workflow its jobs call, a job ci-ok judges, or a step of one,
    whose condition runs it only on a positive merge-group test without the replacement term, and a
    read of github.event.merge_group.base_sha with no fallback to the recorded base, naming the job,
    the step and the term. The exceptions are the comment's above."""
    document = documents[WORKFLOW]
    jobs = document.get("jobs") or {}
    try:
        exempt = set(json.loads(str((document.get("env") or {}).get("CI_OK_EXEMPT") or "[]")))
    except ValueError:
        exempt = set()
    changes, _ = read_router()
    router_path = str(changes.path.relative_to(REPO)) if changes else ""
    for job_id, job in jobs.items():
        job = job or {}
        if job_id in exempt:
            continue
        place = "changes" if job_id == "changes" else "job"
        _group_term_problems(WORKFLOW, f"job {job_id}", job, GROUP_TERMS["job"], True, problems)
        for step in job.get("steps") or []:
            step = step or {}
            _group_term_problems(WORKFLOW, f"job {job_id} step \"{step_label(step)}\"", step,
                                 GROUP_TERMS[place], True, problems)
    for path, callers in workflow_callers(document).items():
        judged = [caller for caller in callers if caller not in exempt]
        called = documents.get(path) or {}
        for called_id, called_job in (called.get("jobs") or {}).items():
            called_job = called_job or {}
            owners = [owner for owner in called_job_owners(callers, str(called_id)) if owner in judged]
            if not owners:
                continue
            where = f"job {owners[0]} of {WORKFLOW} (its called {path}, job {called_id})"
            _group_term_problems(path, where, called_job, GROUP_TERMS["called"], True, problems)
            for step in called_job.get("steps") or []:
                step = step or {}
                name = str(step.get("name", "")).strip()
                if (path, str(called_id), name) == GROUP_TERM_PROBE:
                    continue
                term = GROUP_TERMS["changes"] if path == router_path and called_id == "changes" else GROUP_TERMS["called"]
                _group_term_problems(path, f"{where} step \"{step_label(step)}\"", step, term, True, problems)
