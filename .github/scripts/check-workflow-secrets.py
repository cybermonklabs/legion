#!/usr/bin/env python3
"""No stored secret is readable from a job whose code a pull request can change.

A job of a workflow GitHub starts on a pull request's events (pull_request, pull_request_review,
pull_request_review_comment), on the merge queue's group (merge_group) or on another run or a
comment it may check a pull request out for (pull_request_target, workflow_run, issue_comment) runs
code its pull request can change: on the first two families GitHub runs the pull request's own
workflow files, so a step the pull request adds can print any secret its job can read. A push or a
dispatched run of any branch runs that branch's workflow files the same way. So no stored secret
is a repository secret: each lives in a GitHub Environment whose branch policy admits runs from main
only, and this check holds every workflow on .github/workflows to that, so a job that reads one
reads it where only main's workflow files run.

What it refuses, reporting every fault of every file in one run:

  1. a job that one of those events can start, directly or through any chain of local reusable
     workflow calls, and that names a stored secret: `secrets.X` or `secrets['X']` for any X but
     GITHUB_TOKEN (GitHub's generated token, no stored secret), in any case, or the whole context
     (`toJSON(secrets)`, `secrets[inputs.name]`), in the job or in the workflow's own `env:` and
     other top-level keys, which reach every job. A reusable workflow that no local workflow calls
     has callers this check cannot read, so it counts as one those events start. The exceptions
     are private-names.yaml's two jobs, each in its fixed shape (scanner_gap below), which each
     holds whether or not it reads the list;
  2. a job of any other event that names a stored secret outside ALLOWED, or one of ALLOWED while
     its `environment:` is not a literal name ALLOWED lists for that secret: DEPLOY_KEY on
     `release`, PRIVATE_NAME_TERMS on `release` or `private-names`;
  3. a job that forwards a stored secret to a reusable workflow (`secrets:` naming one) or hands it
     every secret (`secrets: inherit`): a called workflow's job reads its secret from its own
     Environment, which `on.workflow_call` cannot pass;
  4. .github/workflows/pr-title-repair.yaml, the completion handler of old pr-title.yaml rows, in
     any shape but its fixed one (handler_gap below), although it names no stored secret: it holds
     `actions: write` on a workflow_run event, so another trigger or condition, a scope, a secret,
     a step or a checkout of a head is refused;
  5. a directory with no workflow file, a file that is not YAML or has no `on:`: UNKNOWN, never
     clean.

Comments and string literals name nothing: the check reads every `${{ … }}` expression of the
parsed YAML, with its quoted strings blanked. A job's or a step's `if:`, which GitHub reads as an
expression without `${{ }}`, cannot read the secrets context at all.

This is a check on the workflow files main carries, and on a pull request's: what makes a stored
secret unreadable from a pull request's own workflow files is that no repository secret exists and
each Environment admits main alone, which the repository's settings hold.

Run from anywhere: .github/scripts/check-workflow-secrets.py [repository root]
CI runs it in ci.yaml's ci-filters job and in .github/workflows/workflow-files.yaml, and its tests
(check-workflow-secrets.test.sh) in ci.yaml's test job.
"""

from pathlib import Path
import json
import re
import sys

import yaml

from workflow_paths import MERGE_GROUP_CHECKS, events as workflow_events

# The events on which a job runs code its pull request can change, as the module docstring says.
UNTRUSTED_EVENTS = {
    "pull_request", "pull_request_review", "pull_request_review_comment", "merge_group",
    "pull_request_target", "workflow_run", "issue_comment",
}
# The event of a reusable workflow no local workflow calls: its callers are unknown.
UNKNOWN_CALLER = "workflow_call (no local caller)"
# Each stored secret a job may read, and the Environments that hold it. Each admits main only.
ALLOWED = {"DEPLOY_KEY": {"release"}, "PRIVATE_NAME_TERMS": {"release", "private-names"}}
WHOLE = "<the whole secrets context or a computed name>"

OPEN = "${{"
LITERAL = re.compile(r"'(?:[^']|'')*'")
CONTEXT = re.compile(r"(?<![\w.])secrets\b", re.IGNORECASE)
MEMBER = re.compile(r"\s*(?:\.\s*(\w+)|\[\s*'(\w+)'\s*\]|\[\s*\"(\w+)\"\s*\])")

# private-names.yaml's two jobs, the only pull-request jobs that read a stored secret: the scan job,
# which posts the private-names check on a pull request's head, and the edit job, which posts
# pr-title at an edit of the title or the body. No name here holds the word CodeQL's clear-text
# logging query reads as a secret ("trusted"), since this check prints its reasons.
SCAN_JOB, EDIT_JOB = "private-names", "pr-title"
SCANNER_PATH = MERGE_GROUP_CHECKS[SCAN_JOB]
SAME_REPOSITORY = "github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id"
TEXT_EDIT = "(github.event.changes.title || github.event.changes.body)"
CHECKOUT = re.compile(r"actions/checkout@[0-9a-f]{40}")
PINNED_CHECKOUT = "actions/checkout pinned to a commit (actions/checkout@<40 hex digits>)"
SETUP_GO = "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e"
TERMS = "${{ secrets.PRIVATE_NAME_TERMS }}"
TREE_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"'
TEXT_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"'
REPAIR_RUN = ('go run ./ci/cmd/pr-title-repair edit repair --repo "$GITHUB_REPOSITORY" --pull-request "$PR_NUMBER" '
              '--head "$PR_HEAD" --edited-at "$PR_UPDATED_AT" --apply')
NOT_CANCELLED = "${{ !cancelled() }}"
HOSTED = {"ubuntu-24.04", "ubuntu-24.04-arm"}
SCANNER_WORKFLOW_KEYS = {"name", "run-name", "on", True, "concurrency", "permissions", "jobs"}
SCANNER_JOB_KEYS = {"name", "if", "runs-on", "timeout-minutes", "environment", "env", "permissions", "steps"}
READ_SCOPES = {"contents": "read", "issues": "read", "pull-requests": "read"}
MAIN_CHECKOUT_WITH = {"path": "trusted", "persist-credentials": False}
HEAD_WITH = {"ref": "${{ github.event.pull_request.head.sha }}", "path": "candidate", "persist-credentials": False}
TREE_ENV = {"PRIVATE_NAME_TERMS": TERMS, "PRIVATE_NAME_SCAN_ROOT": "${{ github.workspace }}/candidate"}
TEXT_ENV = {"GH_TOKEN": "${{ github.token }}", "PRIVATE_NAME_TERMS": TERMS}
SETUP_GO_WITH = {"go-version-file": "trusted/tools/go.mod", "go-download-base-url": "https://go.dev/dl", "token": "",
                 "cache": False}
# Steps 6 and 7 of the edit job each stop at 3 minutes and leave its conclusion to the text check.
# The checkouts and scan stop at 2 minutes each, the text step at 7; the job's 21 minutes leave
# those two their full 6 minutes, plus 2 minutes for setup and post steps.
REPAIR_BOUNDS = {"continue-on-error": True, "timeout-minutes": 3}
EDIT_JOB_TIMEOUT = 21


def checkout(what, fixed, wanted):
    return what, fixed, "uses", CHECKOUT, PINNED_CHECKOUT, "with", wanted


def command(what, fixed, run, wanted):
    return what, fixed, "run", re.compile(re.escape(run)), run, "env", wanted


def setup_go(what, fixed):
    return what, fixed, "uses", re.compile(re.escape(SETUP_GO)), SETUP_GO, "with", SETUP_GO_WITH


# Step 1 of the scan job, the edit job and the handler alike.
MAIN_CHECKOUT = checkout("step 1, the checkout of main's commit at trusted/", {}, MAIN_CHECKOUT_WITH)


# Each job's steps, each as: what it is; the other keys it must carry exactly (`if`, `id`,
# `working-directory`, `continue-on-error`, `timeout-minutes`), none where it names none; the key
# that names its action or its command, the pattern that value must match and how a reason names
# it; and the `with:` or `env:` it must carry exactly. A step may carry a `name:` beside them, and
# nothing else.
SCAN_STEPS = (
    MAIN_CHECKOUT,
    checkout("step 2, the checkout of the head at candidate/", {}, HEAD_WITH),
    command("step 3, the scan of candidate/", {}, TREE_RUN, TREE_ENV),
    command("step 4, the check of the pull request's text", {"if": NOT_CANCELLED}, TEXT_RUN, TEXT_ENV),
)
EDIT_STEPS = (
    checkout("step 1, the checkout of main's commit at trusted/", {"timeout-minutes": 2}, MAIN_CHECKOUT_WITH),
    checkout("step 2, the checkout of the head at candidate/",
             {"if": SAME_REPOSITORY, "timeout-minutes": 2}, HEAD_WITH),
    command("step 3, the scan of candidate/", {"if": SAME_REPOSITORY, "timeout-minutes": 2}, TREE_RUN, TREE_ENV),
    command("step 4, the check of the pull request's text with the list",
            {"if": f"${{{{ !cancelled() && {SAME_REPOSITORY} }}}}", "timeout-minutes": 7},
            TEXT_RUN, {"STEP_TIMEOUT_MINUTES": 7, **TEXT_ENV}),
    command("step 5, the public-only check of a fork's text",
            {"if": f"${{{{ !cancelled() && !({SAME_REPOSITORY}) }}}}", "timeout-minutes": 7},
            TEXT_RUN, {"STEP_TIMEOUT_MINUTES": 7, "GH_TOKEN": "${{ github.token }}", "PRIVATE_NAME_PUBLIC_ONLY": "yes"}),
    setup_go("step 6, the setup of Go for the repair", {"id": "setup-go", "if": NOT_CANCELLED, **REPAIR_BOUNDS}),
    command("step 7, the repair of the head's newest pr-title.yaml row",
            {"if": "${{ !cancelled() && steps.setup-go.outcome == 'success' }}", **REPAIR_BOUNDS,
             "working-directory": "trusted/tools"},
            REPAIR_RUN, {"GITHUB_TOKEN": "${{ github.token }}", "PR_NUMBER": "${{ github.event.pull_request.number }}",
                         "PR_HEAD": "${{ github.event.pull_request.head.sha }}",
                         "PR_UPDATED_AT": "${{ github.event.pull_request.updated_at }}"}),
)
# Each job, as: its `if:` and what that `if:` keeps out, its permissions and how a reason names
# them, and its steps. Only the edit job holds `actions: write`, which its repair step uses.
SCANNER_JOBS = {
    SCAN_JOB: (f"{SAME_REPOSITORY} && !{TEXT_EDIT} && (github.event.action != 'edited' || github.event.changes.base)",
               "which keeps a fork's pull request and an edit of the title or the body out",
               READ_SCOPES, "contents, issues and pull-requests read alone", SCAN_STEPS),
    EDIT_JOB: (TEXT_EDIT, "which runs it for an edit of the title or the body alone",
               {"actions": "write", **READ_SCOPES}, "actions write and contents, issues and pull-requests read alone",
               EDIT_STEPS),
}

# The completion handler of old pr-title.yaml rows: on a `PR Title` run's completion it runs main's
# repair helper with the run's id alone, in one job that takes a runner only for a failed or
# cancelled run and holds `actions: write` beside the two reads its helper needs. It names no
# stored secret, and holds its shape all the same: a workflow_run job runs main's file, and this
# one may re-run another workflow's run.
HANDLER_PATH = ".github/workflows/pr-title-repair.yaml"
HANDLER_JOB = "repair"
HANDLER_TRIGGER = {"workflow_run": {"workflows": ["PR Title"], "types": ["completed"]}}
HANDLER_IF = "github.event.workflow_run.conclusion == 'failure' || github.event.workflow_run.conclusion == 'cancelled'"
HANDLER_SCOPES = {"actions": "write", "contents": "read", "pull-requests": "read"}
HANDLER_WORKFLOW_KEYS = {"name", "on", True, "permissions", "jobs"}
HANDLER_JOB_KEYS = {"if", "runs-on", "timeout-minutes", "permissions", "steps"}
HANDLER_TIMEOUT = 10
HANDLER_RUN = 'go run ./ci/cmd/pr-title-repair completion repair --repo "$GITHUB_REPOSITORY" --run "$LEGACY_RUN_ID" --apply'
HANDLER_STEPS = (
    MAIN_CHECKOUT,
    setup_go("step 2, the setup of Go for the repair", {}),
    command("step 3, the completion repair", {"working-directory": "trusted/tools"}, HANDLER_RUN,
            {"GITHUB_TOKEN": "${{ github.token }}", "LEGACY_RUN_ID": "${{ github.event.workflow_run.id }}"}),
)


def texts(value):
    """Every string of a parsed YAML value, keys included."""
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for key, child in value.items():
            yield from texts(key)
            yield from texts(child)
    elif isinstance(value, list):
        for child in value:
            yield from texts(child)


def expressions(text):
    """Each `${{ … }}` expression of a string, as GitHub reads it: it ends at the first `}}` outside
    a single-quoted string (actions/runner's TemplateReader), so a `}}` inside quotes ends nothing.
    An expression with no end runs to the end of the string."""
    start = text.find(OPEN)
    while start != -1:
        position, quoted = start + len(OPEN), False
        while position < len(text) and (quoted or not text.startswith("}}", position)):
            if text[position] == "'":
                quoted = not quoted
            position += 1
        yield text[start + len(OPEN):position]
        start = text.find(OPEN, position + 2)


def stored_names(value):
    """Each stored secret's name a value's expressions read, upper-cased as GitHub matches them,
    or WHOLE."""
    for text in texts(value):
        for expression in expressions(text):
            # A quoted string reads no context; it is blanked in place, so offsets stay, and an
            # index's quoted operand is read back from the expression itself.
            blanked = LITERAL.sub(lambda match: " " * len(match.group()), expression)
            for reference in CONTEXT.finditer(blanked):
                member = MEMBER.match(expression, reference.end())
                name = member and next(group for group in member.groups() if group)
                yield name.upper() if name else WHOLE


def trigger_names(document):
    """The workflow's own trigger events, as workflow_paths.events reads `on:`."""
    return {str(event) for event in workflow_events(document)}


def shown(keys):
    return ", ".join(sorted(str(key) for key in keys))


def as_yaml(key, value):
    """One `key: value` line, as YAML writes it. A reason is printed on one `::error::` line, so the
    value stays on its line: `safe_dump` is given no width to fold a long scalar at, and a value it
    would write over several lines (a mapping, a list, a string holding a line break) is written as
    JSON, which YAML reads too."""
    if isinstance(value, str) and "\n" not in value:
        return yaml.safe_dump({key: value}, default_flow_style=False, sort_keys=False,
                              width=float("inf")).strip()
    return f"{key}: {json.dumps(value, default=str)}"


def differences(have, wanted):
    """Each key in which a step's `with:` or `env:` differs from its fixed one, with what it holds."""
    have = have if isinstance(have, dict) else {}
    found = []
    for key in sorted(set(have) | set(wanted), key=str):
        if key not in wanted:
            found.append(f"{key} is not in it")
        elif key not in have:
            found.append(f"{key} is missing")
        elif have[key] != wanted[key]:
            held, fixed = (as_yaml(key, value).partition(": ")[2] for value in (have[key], wanted[key]))
            found.append(f"{key} is {held}, not {fixed}")
    return "; ".join(found)


def environment_name(job):
    """The job's Environment as a literal name, or None (none, or one an expression names)."""
    environment = job.get("environment")
    if isinstance(environment, dict):
        environment = environment.get("name")
    if isinstance(environment, str) and "${{" not in environment:
        return environment
    return None


def carried(key, value):
    """How a reason names a step's key: `key: value` as YAML writes it, or no key: where it has none."""
    return f"no {key}:" if value is None else f"`{as_yaml(key, value)}`"


def scanner_gap(document, name, job, shared):
    """The first requirement a job of private-names.yaml does not meet, or None where it meets them all.

    `shared` is the workflow's own keys but `jobs:` and `on:`, which reach every job.

    Its workflow holds the two jobs of SCANNER_JOBS and no other, runs on pull_request_target alone,
    so GitHub takes the workflow from main, and names no stored secret outside its jobs. Each job
    reads the list from the private-names Environment, names it only in the fixed `env:` of the
    steps that read it, and runs its fixed steps, each by its fixed path and under its fixed `if:`,
    whether or not that `if:` skips the step for an event. The scan job runs for a pull request of
    this repository at any event but an edit of the title or the body, so it skips a fork's, whose
    head it would refuse to check out and whose author could probe the list through its verdict; it
    holds read scopes only and runs four steps: main's commit checked out at trusted/, the head at
    candidate/ with no credential left behind, trusted/'s private-name check over candidate/ and
    trusted/'s pull-request text check. The edit job runs at an edit of the title or the body, a
    fork's among them, and runs seven: main's commit at trusted/ for every head; the head's
    checkout, the scan and the text check with the list, each only where the head is of this
    repository (SAME_REPOSITORY); the text check public-only, with no secret, only where it is not;
    and setup-go pinned to a commit and trusted/tools' repair helper, which alone uses the
    `actions: write` the edit job holds beside the read scopes. Those two alone carry
    `continue-on-error: true` and `timeout-minutes: 3`. The checkouts and scan stop at 2 minutes
    each, and either text check stops at 7, with STEP_TIMEOUT_MINUTES bounding gh-read.sh's wait
    within that step. The job's 21 minutes leave steps 6 and 7 their full 6 minutes after the
    preceding steps' combined 13, plus 2 minutes for setup and post steps. Thus their failure,
    a hang stopped at 3 minutes among them, leaves the job's conclusion, and so `pr-title`, to the
    text check; no other step carries `continue-on-error`, so each other step's failure fails its
    job. No other job, workflow or job default, container, service, shell, working directory,
    environment variable or extra step may change what those run, so the head's files are only
    ever read."""
    jobs = set(document["jobs"])
    if jobs - set(SCANNER_JOBS):
        return (f"its workflow holds jobs beside {shown(SCANNER_JOBS)} ({shown(jobs - set(SCANNER_JOBS))}), "
                f"which run outside these requirements")
    if set(SCANNER_JOBS) - jobs:
        return f"its workflow holds no job {shown(set(SCANNER_JOBS) - jobs)}, so its jobs are not the two this check holds"
    if trigger_names(document) != {"pull_request_target"}:
        return f"its workflow runs on {shown(trigger_names(document))}, not on pull_request_target alone"
    if set(document) - SCANNER_WORKFLOW_KEYS:
        return f"its workflow carries {shown(set(document) - SCANNER_WORKFLOW_KEYS)}, which can change what its steps run"
    if document.get("permissions") != {}:
        return "its workflow's permissions are not {}"
    named = set(stored_names(shared))
    if named:
        return f"its workflow's own keys name stored secret {shown(named)}, which reaches every job"
    wanted_if, keeps, scopes, scopes_said, wanted_steps = SCANNER_JOBS[name]
    if set(job) - SCANNER_JOB_KEYS:
        return f"the job carries {shown(set(job) - SCANNER_JOB_KEYS)}, which can change what its steps run"
    if job.get("if") != wanted_if:
        return f"its if: is not `{wanted_if}`, {keeps}"
    if job.get("runs-on") not in HOSTED:
        return f"it runs on {job.get('runs-on')}, not a GitHub-hosted runner ({shown(HOSTED)})"
    if environment_name(job) != "private-names":
        return "its environment is not private-names"
    if set(job.get("env") or {}) - {"JOB_TIMEOUT_MINUTES"}:
        return f"the job's env sets {shown(set(job.get('env') or {}) - {'JOB_TIMEOUT_MINUTES'})}, which reaches every step"
    if job.get("permissions") != scopes:
        return f"its permissions are not {scopes_said}"
    outside = set(stored_names({key: value for key, value in job.items() if key != "steps"}))
    if outside:
        return f"the job's own keys name stored secret {shown(outside)}, which only the fixed env: of a step may"
    timeout = job.get("timeout-minutes")
    if name == EDIT_JOB and (type(timeout) is not int or timeout != EDIT_JOB_TIMEOUT):
        return (f"its timeout-minutes is not the integer {EDIT_JOB_TIMEOUT}, which leaves steps 6 and 7 their "
                "6 minutes after the preceding steps' 13, plus 2 minutes for setup and post steps")
    return steps_gap(job.get("steps"), wanted_steps)


def steps_gap(steps, wanted_steps):
    """The first of a job's steps that is not its fixed one, or None where each is: as many steps as
    wanted, each carrying its name and its fixed keys alone, by its fixed action or command, with
    its fixed `with:` or `env:`, and naming no stored secret in its name. A fixed key holds its
    value's type as well, so `continue-on-error: 1` is no `true` and `timeout-minutes: "3"` no 3. A
    step whose fixed keys hold no `continue-on-error` carries none, so its failure fails the job."""
    if not isinstance(steps, list) or len(steps) != len(wanted_steps) or not all(isinstance(s, dict) for s in steps):
        return f"it does not run exactly its {len(wanted_steps)} steps"
    for step, (what, fixed_keys, does, pattern, fixed, given, wanted) in zip(steps, wanted_steps):
        extra = set(step) - ({"name", does, given} | set(fixed_keys))
        if "continue-on-error" in extra:
            return f"{what} carries continue-on-error, which would let the job succeed where this step fails"
        if extra:
            return f"{what} carries {shown(extra)}, which can change what it runs"
        value = str(step.get(does, "")).strip()
        if not pattern.fullmatch(value):
            return f"{what} {'uses' if does == 'uses' else 'runs'} `{value}`, not {fixed}"
        for key, fixed_value in fixed_keys.items():
            held = step.get(key)
            if type(held) is not type(fixed_value) or held != fixed_value:
                return f"{what} carries {carried(key, held)}, not {carried(key, fixed_value)}"
        if step.get(given) != wanted:
            fixed_lines = ", ".join(f"`{as_yaml(key, wanted[key])}`" for key in sorted(wanted))
            return (f"{what} carries another {given}: than its fixed one: {differences(step.get(given), wanted)}; "
                    f"its fixed {given}: is {fixed_lines}")
        named = set(stored_names(step.get("name", "")))
        if named:
            return f"{what} names stored secret {shown(named)} in its name, which only its fixed env: may"
    return None


def handler_gap(document):
    """The first requirement pr-title-repair.yaml does not meet, or None where it meets them all.

    It runs on workflow_run alone, for the completion of the `PR Title` workflow's runs; its
    permissions are {} but for its one job, `repair`, which runs only where the completed run
    failed or was cancelled, on a GitHub-hosted runner for at most HANDLER_TIMEOUT minutes, with
    `actions: write`, `contents: read` and `pull-requests: read` alone, and runs three steps: main's
    commit checked out at trusted/ with no credential left behind (no ref, so no head's file),
    setup-go pinned to a commit, and trusted/tools' repair helper given the run's id through `env:`.
    It names no stored secret, and no other key of the workflow or the job may change what those
    run."""
    if set(document) - HANDLER_WORKFLOW_KEYS:
        return f"its workflow carries {shown(set(document) - HANDLER_WORKFLOW_KEYS)}, which can change what its steps run"
    triggers = [document[key] for key in (True, "on") if key in document]
    if triggers != [HANDLER_TRIGGER]:
        return "its trigger is not workflow_run alone, on the completion of the PR Title workflow alone"
    if document.get("permissions") != {}:
        return "its workflow's permissions are not {}"
    named = set(stored_names(document)) - {"GITHUB_TOKEN"}
    if named:
        return f"it names stored secret {shown(named)}, and it reads none"
    jobs = document["jobs"]
    if set(jobs) != {HANDLER_JOB}:
        return f"its jobs are {shown(jobs)}, not the one job {HANDLER_JOB}"
    job = jobs[HANDLER_JOB] if isinstance(jobs[HANDLER_JOB], dict) else {}
    if set(job) - HANDLER_JOB_KEYS:
        return f"the job carries {shown(set(job) - HANDLER_JOB_KEYS)}, which can change what its steps run"
    if job.get("if") != HANDLER_IF:
        return f"its if: is not `{HANDLER_IF}`, which takes a runner only for a run that failed or was cancelled"
    if job.get("runs-on") not in HOSTED:
        return f"it runs on {job.get('runs-on')}, not a GitHub-hosted runner ({shown(HOSTED)})"
    timeout = job.get("timeout-minutes")
    if isinstance(timeout, bool) or not isinstance(timeout, int) or not 1 <= timeout <= HANDLER_TIMEOUT:
        return f"its timeout-minutes is {timeout}, not a whole number from 1 to {HANDLER_TIMEOUT}"
    if job.get("permissions") != HANDLER_SCOPES:
        return "its permissions are not actions write, contents read and pull-requests read alone"
    return steps_gap(job.get("steps"), HANDLER_STEPS)


def load(root):
    """Every workflow of the root, as {its repository-relative path: its document}."""
    directory = root / ".github/workflows"
    paths = sorted(p for p in directory.iterdir() if p.suffix in (".yaml", ".yml") and p.is_file())
    if not paths:
        raise ValueError(f"UNKNOWN: no workflow file was found under {directory}, so nothing was checked")
    documents = {}
    for path in paths:
        relative = path.relative_to(root).as_posix()
        try:
            document = yaml.safe_load(path.read_text())
        except yaml.YAMLError as error:
            raise ValueError(f"UNKNOWN: {relative} is not YAML ({error}), so its jobs were not checked") from error
        if not isinstance(document, dict) or not isinstance(document.get("jobs"), dict):
            raise ValueError(f"UNKNOWN: {relative} holds no jobs mapping, so its jobs were not checked")
        if not trigger_names(document):
            raise ValueError(f"UNKNOWN: {relative} has no readable on: trigger, so its jobs were not checked")
        documents[relative] = document
    return documents


def triggers_of(documents):
    """Each workflow's events: its own, and every event of each local workflow that calls it, at any
    depth. A workflow_call file no local workflow calls gets UNKNOWN_CALLER."""
    triggers = {path: trigger_names(document) - {"workflow_call"} for path, document in documents.items()}
    called = set()
    changed = True
    while changed:
        changed = False
        for path, document in documents.items():
            for job in document["jobs"].values():
                target = str((job or {}).get("uses", "")).removeprefix("./")
                if target in triggers:
                    called.add(target)
                    if not triggers[path] <= triggers[target]:
                        triggers[target] |= triggers[path]
                        changed = True
    for path, document in documents.items():
        if "workflow_call" in trigger_names(document) and path not in called:
            triggers[path].add(UNKNOWN_CALLER)
    return triggers


def check(root):
    documents = load(root)
    triggers = triggers_of(documents)
    problems = []
    for path, document in documents.items():
        shared = {key: value for key, value in document.items() if key not in ("jobs", "on", True)}
        untrusted = sorted(triggers[path] & (UNTRUSTED_EVENTS | {UNKNOWN_CALLER}))
        # The completion handler holds its fixed shape whether or not it names a secret.
        if path == HANDLER_PATH and (gap := handler_gap(document)) is not None:
            problems.append(f"{path}: the completion handler of old pr-title.yaml rows holds its fixed trigger, "
                            f"condition, permissions and steps, but {gap}")
        for name, job in document["jobs"].items():
            job = job or {}
            where = f"{path}: job {name}"
            if job.get("secrets") == "inherit":
                problems.append(f"{where}: `secrets: inherit` hands a reusable workflow every secret; a called "
                                f"workflow's job reads what it needs from its own Environment")
            names = set(stored_names([shared, job])) - {"GITHUB_TOKEN"}
            listed = ", ".join(sorted(names))
            # Each of private-names.yaml's two jobs holds its fixed shape whether or not it reads the
            # list, so a job of that file that drops it cannot leave the shape unread.
            if path == SCANNER_PATH and name in SCANNER_JOBS and untrusted and names <= {"PRIVATE_NAME_TERMS"}:
                gap = scanner_gap(document, name, job, shared)
                if gap is not None and names:
                    problems.append(f"{where}: names stored secret {listed}, and only this job in its fixed shape "
                                    f"may read it on {', '.join(untrusted)}, but {gap}")
                elif gap is not None:
                    problems.append(f"{where}: reads no stored secret, but is one of the two jobs of "
                                    f"private-names.yaml, which hold their fixed shape on {', '.join(untrusted)}, "
                                    f"and {gap}")
                continue
            if not names:
                continue
            if untrusted:
                problems.append(f"{where}: names stored secret {listed}, but {', '.join(untrusted)} can start it, "
                                f"and there a pull request can change the code; only GITHUB_TOKEN, and "
                                f"private-names.yaml's two jobs in their fixed shape, are allowed")
                continue
            if "uses" in job:
                problems.append(f"{where}: forwards stored secret {listed} to {job['uses']}; the called workflow's "
                                f"job reads it from its own Environment")
                continue
            environment = environment_name(job)
            for stored in sorted(names):
                if stored not in ALLOWED:
                    problems.append(f"{where}: stored secret {stored} is outside the allowed list "
                                    f"({', '.join(sorted(ALLOWED))}, each on an Environment that admits main only)")
                elif environment not in ALLOWED[stored]:
                    problems.append(f"{where}: {stored} is read only on the Environment "
                                    f"{' or '.join(sorted(ALLOWED[stored]))}, each admitting main alone, but the "
                                    f"job's environment is {environment or 'none a literal name gives'}")
    for problem in problems:
        print(f"::error::{problem}")
    if problems:
        print(f"check-workflow-secrets: {len(problems)} problem(s) in {len(documents)} workflows", file=sys.stderr)
        return 1
    print(f"check-workflow-secrets: {len(documents)} workflows checked; every stored secret is read only on a "
          f"main-only Environment, and no job a pull request can change reads one")
    return 0


def main():
    root = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parents[2]
    try:
        return check(root)
    except (OSError, ValueError) as error:
        print(f"::error::check-workflow-secrets: {error}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
