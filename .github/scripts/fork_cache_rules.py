"""Rules 20–23 of check-workflow-files.sh: no fork's pull-request run reaches a cache.

These are plan refusals 5–8, moved out of the deleted standalone secrets checker:

20 (5). A job reached by pull_request, pull_request_review or pull_request_review_comment,
    directly or through local reusable calls, must have effective literal cache-mode: none.
    Effective means its own key, else its workflow's, else its caller's, on every path. A job is
    kept off a fork's run by a top-level SAME_REPOSITORY conjunct; a conjunct false on every
    FORK_EVENTS event; or, in ci.yaml alone, FORK_TERM when the caller passes no fork input that
    can be true. Without a status function, it also skips when any needed job cannot run.
21 (6). Every workflow/job cache-mode is one of CACHE_MODES. No workflow a none caller calls,
    at any depth, declares any cache-mode: GitHub refuses that key under a none caller.
22 (7). Every restore in a workflow FORK_EVENTS reaches, and every local composite action,
    holds SAME_REPOSITORY as a top-level conjunct in its own if:. Restores are actions/cache or
    actions/cache/restore; setup-go, setup-python or setup-java without literal cache: false;
    setup-node with a package-manager cache input or without package-manager-cache: false;
    build-push-action with cache-from type=gha; and oven-sh/setup-bun unless its no-cache is
    BUN_NO_CACHE (the setup-bun wrapper's off-main expression). head.repo.full_name == '' is
    refused: it is true for a deleted fork.
23 (8). Every pull_request_target job holds SAME_REPOSITORY. Every workflow_run job holds
    RUN_PAIR, either as a top-level conjunct or behind one of RUN_PAIR_BEHIND's event guards.
    RUN_NAME_FORM stays accepted in image-candidate.yaml alone, as check-release-credentials.sh
    requires there.

Conjuncts are read outside quotes/parentheses; a pair inside || is not a conjunct. Event-only
exclusion reads github.event_name comparisons, not arbitrary expressions. Each path is read
separately and every finding is returned in one run. Unknown composite YAML is refused, never
silently passed. Tests: fork-cache-rules.test.sh (CR1–CR16, CR18, CR20); CR17 is the unchanged-base
inventory and CR19 is check-workflow-files.test.sh's rule 9 cases.
"""

import json
import re
from pathlib import Path

import yaml
from workflow_paths import events as workflow_events

FORK_EVENTS = {"pull_request", "pull_request_review", "pull_request_review_comment"}
SAME_REPOSITORY = "github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id"
CACHE_KEY = "cache-mode"
CACHE_MODES = ("read", "write", "write-only", "none")
CI_WORKFLOW = ".github/workflows/ci.yaml"
FORK_TERM = f"{SAME_REPOSITORY} || inputs.fork"
STATUS_FUNCTION = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(")
EVENT_IS = re.compile(r"github\.event_name\s*==\s*'([^']*)'|'([^']*)'\s*==\s*github\.event_name")
DELETED_FORK = re.compile(r"head\.repo\.full_name\s*==\s*''|''\s*==\s*[\w.]*head\.repo\.full_name")
BUN_NO_CACHE = "${{ github.ref != 'refs/heads/main' }}"
RUN_PAIR = "github.event.workflow_run.head_repository.id == github.event.repository.id"
RUN_PAIR_BEHIND = (f"github.event_name == 'workflow_dispatch' || {RUN_PAIR}",
                   f"github.event_name != 'workflow_run' || {RUN_PAIR}")
RUN_NAME_FORM = "github.event.workflow_run.head_repository.full_name == github.repository"
RUN_NAME_FORM_PATH = ".github/workflows/image-candidate.yaml"
ACTIONS = ".github/actions"


def jobs_of(document):
    jobs = document.get("jobs")
    return {str(name): job if isinstance(job, dict) else {} for name, job in jobs.items()} if isinstance(jobs, dict) else {}


def callee_of(job, documents):
    callee = str(job.get("uses", "")).strip().removeprefix("./")
    return callee if callee in documents else None


def triggers_of(documents):
    """Each workflow's own events and the events of every local caller, at any depth."""
    triggers = {path: set(map(str, workflow_events(doc))) - {"workflow_call"} for path, doc in documents.items()}
    changed = True
    while changed:
        changed = False
        for path, document in documents.items():
            for job in jobs_of(document).values():
                target = callee_of(job, documents)
                if target is not None and not triggers[path] <= triggers[target]:
                    triggers[target] |= triggers[path]
                    changed = True
    return triggers


def words(condition):
    text = " ".join(str(condition).split())
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2].strip()
    return text


def top_level(text, operator):
    """Split an expression on an operator outside quoted strings and brackets."""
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
    return parts + [text[start:].strip()]


def unwrapped(text):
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
    text = unwrapped(words(condition))
    if not text or len(top_level(text, "||")) > 1:
        return [text] if text else []
    parts = top_level(text, "&&")
    return [text] if len(parts) == 1 else [term for part in parts for term in conjuncts(part)]


def never_on_fork_events(text):
    text = unwrapped(text)
    either = top_level(text, "||")
    if len(either) > 1:
        return all(never_on_fork_events(part) for part in either)
    both = top_level(text, "&&")
    if len(both) > 1:
        return any(never_on_fork_events(part) for part in both)
    named = EVENT_IS.fullmatch(text)
    return bool(named) and (named.group(1) or named.group(2) or "").lower() not in FORK_EVENTS


def fork_runnable(path, document, fork_input):
    """Jobs not excluded by their own if: or by an implicitly successful needs chain."""
    jobs = jobs_of(document)
    runs = {name: not any(term == SAME_REPOSITORY or never_on_fork_events(term)
                         or (path == CI_WORKFLOW and term == FORK_TERM and not fork_input)
                         for term in conjuncts(job.get("if", ""))) for name, job in jobs.items()}
    changed = True
    while changed:
        changed = False
        for name, job in jobs.items():
            needs = job.get("needs") or []
            needs = [needs] if isinstance(needs, str) else needs
            if (runs[name] and not STATUS_FUNCTION.search(str(job.get("if", "")))
                    and any(not runs.get(str(need), True) for need in needs)):
                runs[name] = False
                changed = True
    return {name for name, run in runs.items() if run}


def fork_reach(documents):
    """Each reached leaf job -> [(caller route, (effective mode, source))], separately per path."""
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
                      given.get("fork") not in (None, False, "false"), mode, seen | {callee})
            else:
                reached.setdefault((path, name), []).append((route, mode))

    for path, document in documents.items():
        events = set(map(str, workflow_events(document))) & FORK_EVENTS
        if events:
            visit(path, f"{' and '.join(sorted(events))} starts {path}", False, (None, ""), {path})
    return reached


def cache_keys(document):
    found = [("its workflow-level key", document[CACHE_KEY])] if CACHE_KEY in document else []
    return found + [(f"job {name}", job[CACHE_KEY]) for name, job in jobs_of(document).items() if CACHE_KEY in job]


def called_from(path, documents):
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
    action = str(step.get("uses", "")).strip().split("@")[0].rstrip("/").lower()
    given = step.get("with") if isinstance(step.get("with"), dict) else {}
    if action in ("actions/cache", "actions/cache/restore"):
        return action
    if action in ("actions/setup-go", "actions/setup-python", "actions/setup-java") and not literal_false(given.get("cache")):
        return f"{action} without `cache: false`"
    manager = given.get("cache")
    if action == "actions/setup-node" and ((manager is not None and str(manager).strip() and not literal_false(manager))
                                           or not literal_false(given.get("package-manager-cache"))):
        return "actions/setup-node with a `cache` input or without `package-manager-cache: false`"
    if action == "docker/build-push-action" and "type=gha" in re.sub(r"\s", "", str(given.get("cache-from", ""))).lower():
        return "docker/build-push-action with a `type=gha` cache-from"
    if action == "oven-sh/setup-bun" and words(given.get("no-cache", "")) != words(BUN_NO_CACHE):
        return f"oven-sh/setup-bun whose no-cache is not `{BUN_NO_CACHE}`"
    return None


def restore_gap(step):
    if DELETED_FORK.search(words(step.get("if", ""))):
        return "its if: holds `head.repo.full_name == ''`, which is true on a deleted fork's pull request"
    if SAME_REPOSITORY not in conjuncts(step.get("if", "")):
        return f"its if: holds no `{SAME_REPOSITORY}` as a top-level conjunct, so a fork's run restores it"
    return None


def composite_actions(root):
    found, unknown = {}, []
    for path in sorted((root / ACTIONS).rglob("*")):
        if path.name not in ("action.yml", "action.yaml") or not path.is_file():
            continue
        relative = path.relative_to(root).as_posix()
        try:
            document = yaml.safe_load(path.read_text())
            runs = document.get("runs") if isinstance(document, dict) else None
            if not isinstance(runs, dict):
                raise ValueError("no runs mapping")
            if runs.get("using") != "composite":
                continue
            if not isinstance(runs.get("steps"), list):
                raise ValueError("no steps list")
            found[relative] = [step for step in runs["steps"] if isinstance(step, dict)]
        except (OSError, UnicodeDecodeError, yaml.YAMLError, ValueError) as error:
            unknown.append((relative, f"UNKNOWN: cannot read composite action ({' '.join(str(error).split())})"))
    return found, unknown


def check(documents, root, problem):
    """Append each refusal through the workflow check's annotation callback; return a census."""
    documents = {str(path): doc for path, doc in documents.items() if isinstance(doc, dict)}
    triggers = triggers_of(documents)
    reach = fork_reach(documents)
    for (path, name), entries in reach.items():
        refused = []
        for route, (mode, source) in entries:
            if mode != "none":
                value = f"`cache-mode: {mode}`, {source}" if isinstance(mode, str) else json.dumps(mode)
                refused.append(f"{route} (cache-mode {value if mode is not None else 'set nowhere on that path'})")
        if refused:
            problem(Path(path), f"rule 20 (plan refusal 5): job {name}: a fork's pull request run reaches it "
                    f"({'; '.join(refused)}); require literal `cache-mode: none` on the job, workflow or caller")
    for path, document in documents.items():
        for where, value in cache_keys(document):
            if not (isinstance(value, str) and value in CACHE_MODES):
                problem(Path(path), f"rule 21 (plan refusal 6): {where} sets cache-mode: {json.dumps(value)}, "
                        f"which is none of the literals {', '.join(CACHE_MODES)}")
        for name, job in jobs_of(document).items():
            callee = callee_of(job, documents)
            if callee is not None and job.get(CACHE_KEY, document.get(CACHE_KEY)) == "none":
                for target in [callee] + called_from(callee, documents):
                    for where, _ in cache_keys(documents[target]):
                        problem(Path(target), f"rule 21 (plan refusal 6): {where} sets cache-mode, and job {name} "
                                f"of {path}, whose cache-mode is none, calls {target}: GitHub refuses a "
                                f"called workflow's cache-mode under a none caller")
    actions, unknown = composite_actions(root)
    for path, message in unknown:
        problem(Path(path), f"rule 22 (plan refusal 7): {message}")
    restore_steps = [(path, f"job {name} ", step, i) for path, doc in documents.items() if triggers[path] & FORK_EVENTS
                     for name, job in jobs_of(doc).items() for i, step in enumerate(job.get("steps") or [])
                     if isinstance(step, dict) and restores(step)]
    restore_steps += [(path, "", step, i) for path, steps in actions.items() for i, step in enumerate(steps) if restores(step)]
    for path, where, step, index in restore_steps:
        gap = restore_gap(step)
        if gap:
            label = step.get("name") or step.get("id") or str(step.get("uses", "run")).split("@")[0]
            problem(Path(path), f"rule 22 (plan refusal 7): {where}step {index + 1} ({label}): restores from the "
                    f"Actions cache ({restores(step)}), and {gap}")
    for path, document in documents.items():
        for name, job in jobs_of(document).items():
            terms = conjuncts(job.get("if", ""))
            if "pull_request_target" in triggers[path] and SAME_REPOSITORY not in terms:
                problem(Path(path), f"rule 23 (plan refusal 8): job {name}: pull_request_target runs it without "
                        f"`{SAME_REPOSITORY}` as a top-level conjunct")
            named = path == RUN_NAME_FORM_PATH and RUN_NAME_FORM in terms
            if "workflow_run" in triggers[path] and not (named or RUN_PAIR in terms or set(terms) & set(RUN_PAIR_BEHIND)):
                problem(Path(path), f"rule 23 (plan refusal 8): job {name}: workflow_run runs it without `{RUN_PAIR}` "
                        f"as a top-level conjunct or behind a dispatch/non-workflow_run guard; the full_name form "
                        f"is accepted in {RUN_NAME_FORM_PATH} alone")
    return len(reach), len(restore_steps), len(actions)
