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
     is private-names.yaml's job in its fixed shape (trusted_scanner below): it reads
     PRIVATE_NAME_TERMS and runs only the base branch's two scripts, over the pull request's head
     checked out beside them as data;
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
each Environment admits main alone, which the repository's settings hold (dispatch://INFRA-6739's
plan names the calls that set them).

Run from anywhere: .github/scripts/check-workflow-secrets.py [repository root]
CI runs it in ci.yaml's ci-filters job and in .github/workflows/workflow-files.yaml, and its tests
(check-workflow-secrets.test.sh) in ci.yaml's test job.
"""

from pathlib import Path
import re
import sys

import yaml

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

# private-names.yaml's job, the one pull-request job that reads a stored secret.
TRUSTED_PATH = ".github/workflows/private-names.yaml"
TRUSTED_JOB = "private-names"
SAME_REPOSITORY = "github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id"
CHECKOUT = re.compile(r"actions/checkout@[0-9a-f]{40}")
TERMS = "${{ secrets.PRIVATE_NAME_TERMS }}"
TREE_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"'
TEXT_RUN = '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"'
HOSTED = {"ubuntu-24.04", "ubuntu-24.04-arm"}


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


def events(document):
    """The workflow's own trigger events."""
    value = document.get("on", document.get(True))
    if isinstance(value, str):
        return {value}
    if isinstance(value, (list, dict)) and value:
        return {str(event) for event in value}
    raise ValueError("the workflow has no readable on: trigger")


def environment_name(job):
    """The job's Environment as a literal name, or None (none, or one an expression names)."""
    environment = job.get("environment")
    if isinstance(environment, dict):
        environment = environment.get("name")
    if isinstance(environment, str) and "${{" not in environment:
        return environment
    return None


def trusted_scanner(path, name, document, job):
    """private-names.yaml's job as it must stay to read the term list on a pull request's event.

    It runs on pull_request_target alone, so GitHub takes the workflow from main; skips a fork's
    pull request, whose head it would refuse to check out and whose author could probe the list
    through its verdict; reads the list from the private-names Environment; holds read scopes only;
    and runs four steps: main's commit checked out at trusted/, the head at candidate/ with no
    credential left behind, and trusted/'s private-name check over candidate/ and trusted/'s
    pull-request text check, each by its fixed path. No workflow or job default, container, service
    or extra step may change what those run, so the head's files are only ever read."""
    if path != TRUSTED_PATH or name != TRUSTED_JOB or events(document) != {"pull_request_target"}:
        return False
    if set(document) - {"name", "on", True, "concurrency", "permissions", "jobs"} or document.get("permissions") != {}:
        return False
    if set(job) - {"name", "if", "runs-on", "timeout-minutes", "environment", "env", "permissions", "steps"}:
        return False
    if (job.get("if") != SAME_REPOSITORY or job.get("runs-on") not in HOSTED
            or environment_name(job) != "private-names" or set(job.get("env") or {}) - {"JOB_TIMEOUT_MINUTES"}
            or job.get("permissions") != {"contents": "read", "issues": "read", "pull-requests": "read"}):
        return False
    steps = job.get("steps")
    if not isinstance(steps, list) or len(steps) != 4 or not all(isinstance(step, dict) for step in steps):
        return False
    trusted, candidate, tree, text = steps
    return (
        set(trusted) <= {"name", "uses", "with"} and bool(CHECKOUT.fullmatch(str(trusted.get("uses"))))
        and trusted.get("with") == {"path": "trusted", "persist-credentials": False}
        and set(candidate) <= {"name", "uses", "with"} and bool(CHECKOUT.fullmatch(str(candidate.get("uses"))))
        and candidate.get("with") == {"ref": "${{ github.event.pull_request.head.sha }}", "path": "candidate",
                                      "persist-credentials": False}
        and set(tree) <= {"name", "env", "run"} and str(tree.get("run", "")).strip() == TREE_RUN
        and tree.get("env") == {"PRIVATE_NAME_TERMS": TERMS, "PRIVATE_NAME_SCAN_ROOT": "${{ github.workspace }}/candidate"}
        and set(text) <= {"name", "if", "env", "run"} and str(text.get("run", "")).strip() == TEXT_RUN
        and text.get("env") == {"GH_TOKEN": "${{ github.token }}", "PRIVATE_NAME_TERMS": TERMS}
    )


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
        documents[relative] = document
    return documents


def triggers_of(documents):
    """Each workflow's events: its own, and every event of each local workflow that calls it, at any
    depth. A workflow_call file no local workflow calls gets UNKNOWN_CALLER."""
    triggers = {}
    for path, document in documents.items():
        try:
            triggers[path] = events(document) - {"workflow_call"}
        except ValueError as error:
            raise ValueError(f"UNKNOWN: {path}: {error}, so its jobs were not checked") from error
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
        if "workflow_call" in events(document) and path not in called:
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
            shown = ", ".join(sorted(names))
            if untrusted:
                if names <= {"PRIVATE_NAME_TERMS"} and trusted_scanner(path, name, document, job):
                    continue
                problems.append(f"{where}: names stored secret {shown}, but {', '.join(untrusted)} can start it, "
                                f"and there a pull request can change the code; only GITHUB_TOKEN, and "
                                f"private-names.yaml's job in its fixed shape, are allowed")
                continue
            if "uses" in job:
                problems.append(f"{where}: forwards stored secret {shown} to {job['uses']}; the called workflow's "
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
