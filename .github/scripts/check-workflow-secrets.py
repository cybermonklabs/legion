#!/usr/bin/env python3
"""No stored secret is readable from a job whose code a pull request can change, and no run a fork's
pull request starts reaches a cache.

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

A fork's pull request runs its own workflow files too, and a fork's run that can read or write this
repository's Actions cache can read what a trusted run saved and plant what a trusted run restores.
GitHub denies a job every cache access where its `cache-mode` is `none`, whatever its steps do, so
the fork's runs take that denial (.github/ci-notes/ci.md#the-fork-entry-ci-forkyaml), and every
restore keeps a condition that skips a fork's run besides. PAIR below is the same-repository pair,
`github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id`: true on a
same-repository pull request and on every event that carries no pull request, and false on a
fork's, a deleted fork's included. It refuses as well:

  5. a job that a pull_request, pull_request_review or pull_request_review_comment event starts,
     directly or through local reusable workflow calls, that can run on a fork's run, and whose
     effective `cache-mode` is not the literal `none`. Effective means the job's own key, else its
     workflow's, else that of the caller job, read the same way, on each path from the workflow
     the event starts; each path is read on its own, and a refusal names every path it holds on.
     A job cannot run on a fork's run where a top-level conjunct of its own `if:` is false on every
     pull-request event (FORK_EVENTS: such as `github.event_name == 'merge_group'`, read from the
     `github.event_name` comparisons alone), or is PAIR, or, in ci.yaml alone, is FORK_TERM, on a
     path whose caller passes no `fork` input that can be true (ci-fork.yaml's call passes `fork:
     true`, where FORK_TERM holds on a fork's run); or where its `if:` calls no status function
     (always(), success(), failure(), cancelled()) and a job it needs cannot run. A job that calls
     a workflow of another repository, or one this check does not hold, is held to the key itself;
  6. a `cache-mode` key, of a workflow or of a job, whose value is not one of the literals
     CACHE_MODES (GitHub reads no expression there), and any `cache-mode` key in a workflow that a
     job whose own key, or its workflow's, is `none` calls at any depth: GitHub refuses such a
     callee's key under a `none` caller when it validates the run;
  7. a cache restore whose `if:` lacks PAIR as a top-level conjunct, in a workflow that rule 5's
     events reach and in every composite action under .github/actions: `actions/cache` or
     `actions/cache/restore`; `actions/setup-go`, `actions/setup-python` or `actions/setup-java`
     whose `cache` input is not the literal false; `actions/setup-node` with a `cache` input, or
     without `package-manager-cache: false`; `docker/build-push-action` whose `cache-from` holds a
     `type=gha` cache; and oven-sh/setup-bun, which only the setup-bun wrapper
     (.github/actions/setup-bun) runs, unless its `no-cache` is BUN_NO_CACHE, which is true off
     main. A restore whose `if:` holds `head.repo.full_name == ''` is refused whatever else it
     holds: that term is true on a deleted fork's pull request;
  8. a job of a pull_request_target workflow without PAIR as a top-level conjunct of its `if:`, and
     a job of a workflow_run workflow without RUN_PAIR as a top-level conjunct, or as the right side
     of `github.event_name == 'workflow_dispatch' ||` or `github.event_name != 'workflow_run' ||`
     (RUN_PAIR_BEHIND). The name form RUN_NAME_FORM, which check-release-credentials.sh holds
     image-candidate.yaml to, is accepted in that file alone.

An unreadable composite action is UNKNOWN for rule 7, never clean; a root with no .github/actions
holds no composite action.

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
# The four steps, each as: what it is, the keys it may carry, the key that names its action or its
# command, the pattern that value must match and how a reason names it, and the `with:` or `env:` it
# must carry exactly.
SCANNER_STEPS = (
    ("step 1, the checkout of main's commit at trusted/", {"name", "uses", "with"}, "uses", CHECKOUT,
     PINNED_CHECKOUT, "with", {"path": "trusted", "persist-credentials": False}),
    ("step 2, the checkout of the head at candidate/", {"name", "uses", "with"}, "uses", CHECKOUT,
     PINNED_CHECKOUT, "with",
     {"ref": "${{ github.event.pull_request.head.sha }}", "path": "candidate", "persist-credentials": False}),
    ("step 3, the scan of candidate/", {"name", "env", "run"}, "run", re.compile(re.escape(TREE_RUN)),
     TREE_RUN, "env", {"PRIVATE_NAME_TERMS": TERMS, "PRIVATE_NAME_SCAN_ROOT": "${{ github.workspace }}/candidate"}),
    ("step 4, the check of the pull request's text", {"name", "if", "env", "run"}, "run",
     re.compile(re.escape(TEXT_RUN)), TEXT_RUN, "env", {"GH_TOKEN": "${{ github.token }}", "PRIVATE_NAME_TERMS": TERMS}),
)

# Rules 5 to 8 (the module docstring). The events whose runs a fork's pull request starts with the
# workflow files of its own head.
FORK_EVENTS = {"pull_request", "pull_request_review", "pull_request_review_comment"}
CACHE_KEY = "cache-mode"
CACHE_MODES = ("read", "write", "write-only", "none")
NO_CACHE = "none"
# ci.yaml's term for the jobs the fork entry's call runs: the pair, or the call's `fork: true`
# (.github/ci-notes/ci.md#the-fork-entry-ci-forkyaml). Accepted in that file alone.
CI_WORKFLOW = ".github/workflows/ci.yaml"
FORK_INPUT = "fork"
FORK_TERM = f"{SAME_REPOSITORY} || inputs.{FORK_INPUT}"
STATUS_FUNCTION = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(")
EVENT_IS = re.compile(r"github\.event_name\s*==\s*'([^']*)'|'([^']*)'\s*==\s*github\.event_name")
DELETED_FORK = re.compile(r"head\.repo\.full_name\s*==\s*''|''\s*==\s*[\w.]*head\.repo\.full_name")
# The no-cache of the setup-bun wrapper's oven-sh/setup-bun step: true off main, so a pull request's
# run neither restores nor saves Bun.
BUN_NO_CACHE = "${{ github.ref != 'refs/heads/main' }}"
RUN_PAIR = "github.event.workflow_run.head_repository.id == github.event.repository.id"
RUN_PAIR_BEHIND = (f"github.event_name == 'workflow_dispatch' || {RUN_PAIR}",
                   f"github.event_name != 'workflow_run' || {RUN_PAIR}")
RUN_NAME_FORM = "github.event.workflow_run.head_repository.full_name == github.repository"
RUN_NAME_FORM_PATH = ".github/workflows/image-candidate.yaml"
ACTIONS = ".github/actions"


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


def scanner_gap(document, job):
    """The first requirement private-names.yaml's job does not meet, or None where it meets them all.

    It is its workflow's one job and runs on pull_request_target alone, so GitHub takes the workflow
    from main; skips a fork's pull request, whose head it would refuse to check out and whose author
    could probe the list through its verdict; reads the list from the private-names Environment;
    holds read scopes only; and runs four steps: main's commit checked out at trusted/, the head at
    candidate/ with no credential left behind, and trusted/'s private-name check over candidate/ and
    trusted/'s pull-request text check, each by its fixed path. No other job, workflow or job
    default, container, service, shell, working directory, environment variable or extra step may
    change what those run, so the head's files are only ever read."""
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
    if set(job.get("env") or {}) - {"JOB_TIMEOUT_MINUTES"}:
        return f"the job's env sets {shown(set(job.get('env') or {}) - {'JOB_TIMEOUT_MINUTES'})}, which reaches every step"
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
        if step.get(given) != wanted:
            fixed_lines = ", ".join(f"`{as_yaml(key, wanted[key])}`" for key in sorted(wanted))
            return (f"{what} carries another {given}: than its fixed one: {differences(step.get(given), wanted)}; "
                    f"its fixed {given}: is {fixed_lines}")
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


def words(condition):
    """An `if:` as the words of its expression: a whole `${{ … }}` is the expression itself, and a
    line break or a run of spaces is no difference."""
    text = " ".join(str(condition).split())
    if text.startswith(OPEN) and text.endswith("}}"):
        text = text[len(OPEN):-2].strip()
    return text


def top_level(text, operator):
    """The parts of an expression split at each `operator` (`&&` or `||`) outside quotes and
    brackets."""
    parts, depth, quoted, start, at = [], 0, False, 0, 0
    while at < len(text):
        char = text[at]
        if char == "'":
            quoted = not quoted
        elif not quoted and char in "([":
            depth += 1
        elif not quoted and char in ")]":
            depth -= 1
        elif not quoted and depth == 0 and text.startswith(operator, at):
            parts.append(text[start:at].strip())
            at += len(operator)
            start = at
            continue
        at += 1
    parts.append(text[start:].strip())
    return parts


def unwrapped(text):
    """The expression without the parentheses that enclose the whole of it."""
    text = text.strip()
    while text.startswith("(") and text.endswith(")"):
        depth, quoted = 0, False
        for at, char in enumerate(text):
            if char == "'":
                quoted = not quoted
            elif not quoted and char == "(":
                depth += 1
            elif not quoted and char == ")":
                depth -= 1
                if depth == 0 and at < len(text) - 1:
                    return text
        text = text[1:-1].strip()
    return text


def conjuncts(condition):
    """The top-level conjuncts of an `if:`, each without enclosing parentheses: a parenthesised
    conjunction gives its own, and an expression whose top level holds `||` is one conjunct."""
    text = unwrapped(words(condition))
    if not text or len(top_level(text, "||")) > 1:
        return [text] if text else []
    parts = top_level(text, "&&")
    return [text] if len(parts) == 1 else [term for part in parts for term in conjuncts(part)]


def never_on_fork_events(text):
    """Whether an expression is false on every FORK_EVENTS event, read from its github.event_name
    comparisons alone: a disjunction whose every part is, a conjunction one of whose parts is, and a
    comparison of github.event_name with another event."""
    text = unwrapped(text)
    either = top_level(text, "||")
    if len(either) > 1:
        return all(never_on_fork_events(part) for part in either)
    both = top_level(text, "&&")
    if len(both) > 1:
        return any(never_on_fork_events(part) for part in both)
    named = EVENT_IS.fullmatch(text)
    return bool(named) and (named.group(1) or named.group(2) or "").lower() not in FORK_EVENTS


def kept_off(path, job, fork_input):
    """Whether the job's own `if:` keeps it off a fork's run (rule 5), on a path whose caller passes
    a `fork` input that can be true where fork_input is."""
    for term in conjuncts(job.get("if", "")):
        if term == SAME_REPOSITORY or never_on_fork_events(term):
            return True
        if path == CI_WORKFLOW and term == FORK_TERM and not fork_input:
            return True
    return False


def jobs_of(document):
    return {str(name): job if isinstance(job, dict) else {} for name, job in document["jobs"].items()}


def needed(job):
    needs = job.get("needs") or []
    return [str(needs)] if isinstance(needs, str) else [str(name) for name in needs]


def callee_of(job, documents):
    """The workflow of the root a job calls, or None."""
    callee = str(job.get("uses", "")).strip().removeprefix("./")
    return callee if callee in documents else None


def fork_runnable(path, document, fork_input):
    """The jobs of the workflow that can run on a fork's run, as rule 5 reads them: not kept off by
    their own `if:`, and, for a job whose `if:` calls no status function, needing none that cannot."""
    jobs = jobs_of(document)
    runs = {name: not kept_off(path, job, fork_input) for name, job in jobs.items()}
    changed = True
    while changed:
        changed = False
        for name, job in jobs.items():
            if (runs[name] and not STATUS_FUNCTION.search(str(job.get("if", "")))
                    and any(not runs.get(need, True) for need in needed(job))):
                runs[name] = False
                changed = True
    return {name for name, run in runs.items() if run}


def fork_reach(documents):
    """Rule 5's reading: each job a fork's pull request run reaches, as {(its file, its id): [(the
    path that reaches it, (its effective cache-mode, or None where nothing sets one, and where that
    is set))]}, one entry a path. A job that calls a workflow of the root is not one: its callee's
    jobs are, under the caller's key."""
    reached = {}

    def visit(path, route, fork_input, inherited, seen):
        document = documents[path]
        runnable = fork_runnable(path, document, fork_input)
        for name, job in jobs_of(document).items():
            if name not in runnable:
                continue
            if CACHE_KEY in job:
                mode = (job[CACHE_KEY], f"job {name}'s own")
            elif CACHE_KEY in document:
                mode = (document[CACHE_KEY], f"the workflow-level key of {path}")
            else:
                mode = inherited
            callee = callee_of(job, documents)
            if callee is not None and callee not in seen:
                given = job.get("with") if isinstance(job.get("with"), dict) else {}
                visit(callee, f"{route}, whose job {name} calls {callee}",
                      given.get(FORK_INPUT) not in (None, False, "false"), mode, seen | {callee})
                continue
            reached.setdefault((path, name), []).append((route, mode))

    for path, document in documents.items():
        events = trigger_names(document) & FORK_EVENTS
        if events:
            visit(path, f"{' and '.join(sorted(events))} starts {path}", False, (None, ""), {path})
    return reached


def cache_keys(document):
    """Each `cache-mode` key of a workflow, as (where it is, its value)."""
    found = [("its workflow-level key", document[CACHE_KEY])] if CACHE_KEY in document else []
    return found + [(f"job {name}", job[CACHE_KEY]) for name, job in jobs_of(document).items() if CACHE_KEY in job]


def called_from(path, documents):
    """Every workflow of the root the workflow calls, at any depth."""
    found, todo = [], [path]
    while todo:
        for job in jobs_of(documents[todo.pop()]).values():
            callee = callee_of(job, documents)
            if callee is not None and callee != path and callee not in found:
                found.append(callee)
                todo.append(callee)
    return found


def literal_false(value):
    return value is False or (isinstance(value, str) and value.strip().lower() == "false")


def restores(step):
    """What a step restores from the Actions cache, as rule 7 reads it, or None."""
    action = str(step.get("uses", "")).strip().split("@")[0].rstrip("/").lower()
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    if action in ("actions/cache", "actions/cache/restore"):
        return action
    if action in ("actions/setup-go", "actions/setup-python", "actions/setup-java") and not literal_false(given.get("cache")):
        return f"{action} without `cache: false`"
    manager = given.get("cache")
    if action == "actions/setup-node" and ((str(manager).strip() and manager is not None and not literal_false(manager))
                                           or not literal_false(given.get("package-manager-cache"))):
        return "actions/setup-node with a `cache` input or without `package-manager-cache: false`"
    if action == "docker/build-push-action" and "type=gha" in re.sub(r"\s", "", str(given.get("cache-from", ""))).lower():
        return "docker/build-push-action with a `type=gha` cache-from"
    if action == "oven-sh/setup-bun" and words(given.get("no-cache", "")) != words(BUN_NO_CACHE):
        return f"oven-sh/setup-bun whose no-cache is not `{BUN_NO_CACHE}`"
    return None


def restore_gap(step):
    """Why a restore's `if:` lets it run on a fork's run (rule 7), or None."""
    if DELETED_FORK.search(words(step.get("if", ""))):
        return "its if: holds `head.repo.full_name == ''`, which is true on a deleted fork's pull request"
    if SAME_REPOSITORY not in conjuncts(step.get("if", "")):
        return f"its if: holds no `{SAME_REPOSITORY}` as a top-level conjunct, so a fork's run restores it"
    return None


def step_label(index, step):
    return f"step {index + 1} ({step.get('name') or step.get('id') or str(step.get('uses', 'run')).split('@')[0]})"


def composite_actions(root):
    """Every composite action under .github/actions, as {its repository-relative path: its steps},
    and the UNKNOWN problem of each action file this check cannot read."""
    directory = root / ACTIONS
    found, unknown = {}, []
    if not directory.is_dir():
        return found, unknown
    for path in sorted(p for p in directory.rglob("*") if p.name in ("action.yml", "action.yaml") and p.is_file()):
        relative = path.relative_to(root).as_posix()
        try:
            document = yaml.safe_load(path.read_text())
        except (OSError, UnicodeDecodeError, yaml.YAMLError) as error:
            unknown.append(f"UNKNOWN: {relative} is not YAML ({' '.join(str(error).split())}), so its restores "
                           f"were not checked")
            continue
        runs = document.get("runs") if isinstance(document, dict) else None
        if not isinstance(runs, dict):
            unknown.append(f"UNKNOWN: {relative} holds no runs mapping, so its restores were not checked")
            continue
        if str(runs.get("using", "")).strip() != "composite":
            continue
        steps = runs.get("steps")
        if not isinstance(steps, list):
            unknown.append(f"UNKNOWN: {relative} is a composite action with no steps list, so its restores were "
                           f"not checked")
            continue
        found[relative] = [step for step in steps if isinstance(step, dict)]
    return found, unknown


def shown_mode(mode):
    value, where = mode
    return "set nowhere on that path" if value is None else f"`{as_yaml(CACHE_KEY, value)}`, {where}"


def fork_problems(root, documents, triggers):
    """Rules 5 to 8 over the root, as (their problems, the jobs rule 5 reaches, the restores rule 7
    reads, the composite actions it read)."""
    problems = []
    reach = fork_reach(documents)
    for (path, name), entries in reach.items():
        refused = [f"{route} (cache-mode {shown_mode(mode)})" for route, mode in entries if mode[0] != NO_CACHE]
        if refused:
            problems.append(f"{path}: job {name}: a fork's pull request run reaches it ({'; '.join(refused)}), and "
                            f"only a literal `cache-mode: none` on the job, its workflow or its caller job denies such "
                            f"a run the Actions cache; set it, or keep the job off a fork's run with "
                            f"`{SAME_REPOSITORY}` as a top-level conjunct of its if:")
    for path, document in documents.items():
        for where, value in cache_keys(document):
            if not (isinstance(value, str) and value in CACHE_MODES):
                problems.append(f"{path}: {where} sets `{as_yaml(CACHE_KEY, value)}`, which is none of the literals "
                                f"{', '.join(CACHE_MODES)}; GitHub reads no expression there")
    for path, document in documents.items():
        for name, job in jobs_of(document).items():
            callee = callee_of(job, documents)
            if callee is None or job.get(CACHE_KEY, document.get(CACHE_KEY)) != NO_CACHE:
                continue
            for reached in [callee] + [c for c in called_from(callee, documents) if c != callee]:
                for where, _ in cache_keys(documents[reached]):
                    problems.append(f"{reached}: {where} sets cache-mode, and job {name} of {path}, whose cache-mode "
                                    f"is none, calls {reached}: GitHub refuses a called workflow's cache-mode under a "
                                    f"none caller when it validates the run")
    read = 0
    reached_workflows = [path for path in documents if triggers[path] & FORK_EVENTS]
    for path in reached_workflows:
        for name, job in jobs_of(documents[path]).items():
            steps = job.get("steps") if isinstance(job.get("steps"), list) else []
            for index, step in enumerate(steps):
                what = isinstance(step, dict) and restores(step)
                if what:
                    read += 1
                    gap = restore_gap(step)
                    if gap:
                        problems.append(f"{path}: job {name} {step_label(index, step)}: restores from the Actions "
                                        f"cache ({what}) in a workflow a fork's pull request run reaches, and {gap}")
    actions, unknown = composite_actions(root)
    problems += unknown
    for path, steps in actions.items():
        for index, step in enumerate(steps):
            what = restores(step)
            if what:
                read += 1
                gap = restore_gap(step)
                if gap:
                    problems.append(f"{path}: {step_label(index, step)}: restores from the Actions cache ({what}) "
                                    f"in a composite action, which any job can run, and {gap}")
    for path, document in documents.items():
        events = triggers[path]
        for name, job in jobs_of(document).items():
            terms = conjuncts(job.get("if", ""))
            if "pull_request_target" in events and SAME_REPOSITORY not in terms:
                problems.append(f"{path}: job {name}: pull_request_target runs it with this repository's workflow "
                                f"files and token, and its if: holds no `{SAME_REPOSITORY}` as a top-level "
                                f"conjunct, so a fork's pull request starts it")
            named = path == RUN_NAME_FORM_PATH and RUN_NAME_FORM in terms
            if "workflow_run" in events and not (named or RUN_PAIR in terms or set(terms) & set(RUN_PAIR_BEHIND)):
                elsewhere = (f"; the name form `{RUN_NAME_FORM}` is accepted in {RUN_NAME_FORM_PATH} alone"
                             if RUN_NAME_FORM in terms else "")
                problems.append(f"{path}: job {name}: workflow_run runs it after a run a fork's pull request can "
                                f"start, and its if: holds no `{RUN_PAIR}` as a top-level conjunct, nor behind "
                                f"`{RUN_PAIR_BEHIND[0].split(' || ')[0]} ||` or `{RUN_PAIR_BEHIND[1].split(' || ')[0]} "
                                f"||`{elsewhere}")
    return problems, len(reach), read, len(actions)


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
    found, reached, read, actions = fork_problems(root, documents, triggers)
    problems += list(dict.fromkeys(found))
    for problem in problems:
        print(f"::error::{problem}")
    if problems:
        print(f"check-workflow-secrets: {len(problems)} problem(s) in {len(documents)} workflows and {actions} "
              f"composite actions", file=sys.stderr)
        return 1
    print(f"check-workflow-secrets: {len(documents)} workflows checked; every stored secret is read only on a "
          f"main-only Environment, and no job a pull request can change reads one; each of the {reached} jobs a "
          f"fork's pull request run reaches runs with cache-mode none, and each of the {read} cache restores of "
          f"the workflows it reaches and of the {actions} composite actions skips a fork's run")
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
