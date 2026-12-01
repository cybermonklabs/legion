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
     has callers this check cannot read, so it counts as one those events start. The one exception
     is private-names.yaml's job in its fixed shape (scanner_gap below);
  2. a job of any other event that names a stored secret outside ALLOWED, or one of ALLOWED while
     its `environment:` is not a literal name ALLOWED lists for that secret: DEPLOY_KEY on
     `release`, PRIVATE_NAME_TERMS on `release` or `private-names`;
  3. a job that forwards a stored secret to a reusable workflow (`secrets:` naming one) or hands it
     every secret (`secrets: inherit`): a called workflow's job reads its secret from its own
     Environment, which `on.workflow_call` cannot pass;
  4. a directory with no workflow file, a file that is not YAML or has no `on:`: UNKNOWN, never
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

# private-names.yaml's job, the one pull-request job that reads a stored secret: the job that posts
# the private-names check on a pull request's head. No name here holds the word CodeQL's
# clear-text logging query reads as a secret ("trusted"), since this check prints its reasons.
SCANNER_JOB = "private-names"
SCANNER_PATH = MERGE_GROUP_CHECKS[SCANNER_JOB]
SAME_REPOSITORY = "github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id"
CHECKOUT = re.compile(r"actions/checkout@[0-9a-f]{40}")
PINNED_CHECKOUT = "actions/checkout pinned to a commit (actions/checkout@<40 hex digits>)"
TERMS = "${{ secrets.PRIVATE_NAME_TERMS }}"
TREE_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"'
TEXT_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"'
HOSTED = {"ubuntu-24.04", "ubuntu-24.04-arm"}
SCANNER_WORKFLOW_KEYS = {"name", "on", True, "concurrency", "permissions", "jobs"}
SCANNER_JOB_KEYS = {"name", "if", "runs-on", "timeout-minutes", "environment", "env", "permissions", "steps"}
READ_SCOPES = {"contents": "read", "issues": "read", "pull-requests": "read"}
STEP_LIMIT = "STEP_TIMEOUT_MINUTES"
JOB_LIMIT = "JOB_TIMEOUT_MINUTES"
# The four steps, each as: what it is, the keys it may carry, the key that names its action or its
# command, the pattern that value must match and how a reason names it, and the `with:` or `env:` it
# must carry exactly. A step whose keys admit timeout-minutes, step 4 alone, carries it as a whole
# number written as one, and its env: may hold STEP_LIMIT beside the fixed one, as that same whole
# number alone, for gh-read.sh's wait: never an expression, a secret or another name.
SCANNER_STEPS = (
    ("step 1, the checkout of main's commit at trusted/", {"name", "uses", "with"}, "uses", CHECKOUT,
     PINNED_CHECKOUT, "with", {"path": "trusted", "persist-credentials": False}),
    ("step 2, the checkout of the head at candidate/", {"name", "uses", "with"}, "uses", CHECKOUT,
     PINNED_CHECKOUT, "with",
     {"ref": "${{ github.event.pull_request.head.sha }}", "path": "candidate", "persist-credentials": False}),
    ("step 3, the scan of candidate/", {"name", "env", "run"}, "run", re.compile(re.escape(TREE_RUN)),
     TREE_RUN, "env", {"PRIVATE_NAME_TERMS": TERMS, "PRIVATE_NAME_SCAN_ROOT": "${{ github.workspace }}/candidate"}),
    ("step 4, the check of the pull request's text", {"name", "if", "timeout-minutes", "env", "run"}, "run",
     re.compile(re.escape(TEXT_RUN)), TEXT_RUN, "env", {"GH_TOKEN": "${{ github.token }}", "PRIVATE_NAME_TERMS": TERMS}),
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


def whole_number(value):
    """Whether a parsed YAML value is a whole number written as one: an int, not a bool (which
    Python counts as an int), a string or an expression."""
    return type(value) is int and value >= 0


def scanner_gap(document, job):
    """The first requirement private-names.yaml's job does not meet, or None where it meets them all.

    It is its workflow's one job and runs on pull_request_target alone, so GitHub takes the workflow
    from main; skips a fork's pull request, whose head it would refuse to check out and whose author
    could probe the list through its verdict; reads the list from the private-names Environment;
    holds read scopes only; and runs four steps: main's commit checked out at trusted/, the head at
    candidate/ with no credential left behind, and trusted/'s private-name check over candidate/ and
    trusted/'s pull-request text check, each by its fixed path. The job may carry a timeout-minutes,
    a whole number, and set JOB_TIMEOUT_MINUTES in its env to that same whole number, for
    gh-read.sh's wait; the text check alone may carry a timeout-minutes of its own, a whole number,
    and set STEP_TIMEOUT_MINUTES in its env to that same whole number. Either name written as
    anything else, or set where its job or step carries no timeout-minutes, is refused. No other
    job, workflow or job default, container, service, shell, working directory, environment
    variable or extra step may change what those run, so the head's files are only ever read."""
    if set(document["jobs"]) != {SCANNER_JOB}:
        return (f"its workflow holds jobs beside {SCANNER_JOB} ({shown(set(document['jobs']) - {SCANNER_JOB})}), "
                f"which run outside these requirements")
    if trigger_names(document) != {"pull_request_target"}:
        return f"its workflow runs on {shown(trigger_names(document))}, not on pull_request_target alone"
    if set(document) - SCANNER_WORKFLOW_KEYS:
        return f"its workflow carries {shown(set(document) - SCANNER_WORKFLOW_KEYS)}, which can change what its steps run"
    if document.get("permissions") != {}:
        return "its workflow's permissions are not {}"
    if set(job) - SCANNER_JOB_KEYS:
        return f"the job carries {shown(set(job) - SCANNER_JOB_KEYS)}, which can change what its steps run"
    if job.get("if") != SAME_REPOSITORY:
        return f"its if: is not `{SAME_REPOSITORY}`, which keeps a fork's pull request out"
    if job.get("runs-on") not in HOSTED:
        return f"it runs on {job.get('runs-on')}, not a GitHub-hosted runner ({shown(HOSTED)})"
    if environment_name(job) != "private-names":
        return "its environment is not private-names"
    if "timeout-minutes" in job and not whole_number(job["timeout-minutes"]):
        return f"the job carries `{as_yaml('timeout-minutes', job['timeout-minutes'])}`, not a whole number of minutes"
    env = job.get("env") or {}
    if set(env) - {JOB_LIMIT}:
        return f"the job's env sets {shown(set(env) - {JOB_LIMIT})}, which reaches every step"
    if isinstance(env, dict) and JOB_LIMIT in env:
        if "timeout-minutes" not in job:
            return f"the job's env sets {JOB_LIMIT} but the job carries no timeout-minutes, the one value it may hold"
        if not whole_number(env[JOB_LIMIT]) or env[JOB_LIMIT] != job["timeout-minutes"]:
            return (f"the job's env carries `{as_yaml(JOB_LIMIT, env[JOB_LIMIT])}`, not its timeout-minutes, "
                    f"the whole number {job['timeout-minutes']}")
    if job.get("permissions") != READ_SCOPES:
        return "its permissions are not contents, issues and pull-requests read alone"
    steps = job.get("steps")
    if not isinstance(steps, list) or len(steps) != len(SCANNER_STEPS) or not all(isinstance(s, dict) for s in steps):
        return f"it does not run exactly its {len(SCANNER_STEPS)} steps"
    for step, (what, keys, does, pattern, fixed, given, wanted) in zip(steps, SCANNER_STEPS):
        if set(step) - keys:
            return f"{what} carries {shown(set(step) - keys)}, which can change what it runs"
        value = str(step.get(does, "")).strip()
        if not pattern.fullmatch(value):
            return f"{what} {'uses' if does == 'uses' else 'runs'} `{value}`, not {fixed}"
        if "timeout-minutes" in step and not whole_number(step["timeout-minutes"]):
            return (f"{what} carries `{as_yaml('timeout-minutes', step['timeout-minutes'])}`, "
                    f"not a whole number of minutes")
        have = step.get(given)
        if "timeout-minutes" in keys and isinstance(have, dict) and STEP_LIMIT in have:
            if "timeout-minutes" not in step:
                return f"{what} sets {STEP_LIMIT} in its {given}: but carries no timeout-minutes, the one value it may hold"
            if not whole_number(have[STEP_LIMIT]) or have[STEP_LIMIT] != step["timeout-minutes"]:
                return (f"{what} carries `{as_yaml(STEP_LIMIT, have[STEP_LIMIT])}` in its {given}:, not its "
                        f"timeout-minutes, the whole number {step['timeout-minutes']}")
            have = {key: held for key, held in have.items() if key != STEP_LIMIT}
        if have != wanted:
            fixed_lines = ", ".join(f"`{as_yaml(key, wanted[key])}`" for key in sorted(wanted))
            beside = f", and {STEP_LIMIT} may stand beside it as its timeout-minutes" if "timeout-minutes" in keys else ""
            return (f"{what} carries another {given}: than its fixed one: {differences(have, wanted)}; "
                    f"its fixed {given}: is {fixed_lines}{beside}")
    return None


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
        for name, job in document["jobs"].items():
            job = job or {}
            where = f"{path}: job {name}"
            if job.get("secrets") == "inherit":
                problems.append(f"{where}: `secrets: inherit` hands a reusable workflow every secret; a called "
                                f"workflow's job reads what it needs from its own Environment")
            names = set(stored_names([shared, job])) - {"GITHUB_TOKEN"}
            if not names:
                continue
            listed = ", ".join(sorted(names))
            if untrusted:
                if path == SCANNER_PATH and name == SCANNER_JOB and names <= {"PRIVATE_NAME_TERMS"}:
                    gap = scanner_gap(document, job)
                    if gap is None:
                        continue
                    problems.append(f"{where}: names stored secret {listed}, and only this job in its fixed shape "
                                    f"may read it on {', '.join(untrusted)}, but {gap}")
                    continue
                problems.append(f"{where}: names stored secret {listed}, but {', '.join(untrusted)} can start it, "
                                f"and there a pull request can change the code; only GITHUB_TOKEN, and "
                                f"private-names.yaml's job in its fixed shape, are allowed")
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
