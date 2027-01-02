"""Replay pull request, staging and main events through the workflows' concurrency groups.

The replay evaluates each workflow's `concurrency` the way GitHub does and applies GitHub's rules:
a new run, or a running job, of a group cancels the running member when its group cancels in
progress and waits otherwise, and it replaces a waiting member either way. Group names match
without regard to case. A job whose `if` is false holds no group, and a skipped job that calls a
reusable workflow does not start it. An `if` without a status function needs every job it needs to
succeed, as on GitHub. Skipped jobs post their unevaluated names. The replay runs the one step that
reads the pull request (READ_STEP of READ_JOB) with a `gh` that answers from what the test says
GitHub's API returns. Every other job that starts succeeds with no outputs, and a job that skips
gives none. A run whose every job is skipped still joins its workflow-level group, cancels as above
and takes no runner. A pull request whose head conflicts with its base gets no pull_request run,
but its pull_request_target runs still start.

Two events of one head can start their runs in either order: a push to a draft and its "ready for
review" seconds later started the ready run first on #20707 (53146954669, then 53146973483 from
the push) and on #20181 (53142976659, then 53143035216). A test replays such an order by delivering
the events in the order GitHub started their runs. A required check counts only the newest run of
its workflow at a head (docs.github.com, "Troubleshooting required status checks"); `newest` finds it.

Each push's runs take their groups before the next push's events arrive. GitHub does not promise
that order, and the replay does not model a later push's run that takes its group first: on
cybermonklabs/legion from 2026-12-25 to 2026-12-29 no such reordering showed in run creation times
(0 of 10,807 consecutive pushes with CI runs on both heads).
"""

import copy
import functools
import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"

# Revisions from cybermonklabs/legion on 2026-12-29. On #16209, 5c42be62 had CI and Full CI runs
# when b824f168 replaced it at 13:05:56Z; b824f168 conflicted with main, GitHub started no
# pull_request run for it, and both runs of 5c42be62 ran to 14:10. 3d66a02b and 4150841f are a
# later clean push of the same pull request. 53e24d29 is the head of #15875. SIBLING_PR is a
# made-up second pull request from 5c42be62's branch to another base.
PR = 16209
REPLACED = "5c42be626306f194f9807c861250017e423ddc5e"
CONFLICTING = "b824f168da42dc388cffdffea56f9dc207ffdf4c"
CLEAN_BEFORE = "3d66a02b1a3a1c2696544d15e328460d98405241"
CLEAN_AFTER = "4150841f92d6f286ea132e557d22de112c7d8adb"
OTHER_PR = 15875
OTHER_HEAD = "53e24d29233ae0fea065b0cf249f8b7f2104b0e5"
SIBLING_PR = 99999
STAGING = "refs/heads/automation/merge-bot/01a2c1e9-3108-7758-88fd-6556cddb8727/1"
STAGING_SHA = "9fdc32debc43c873c6bde9d85658788a80f7aab0"
MAIN_SHA = "1600db055f3dd5565046118e71e4c8a2047dec50"

# main's group before the replaced-head cancel: the pull request number alone, so a new head's run
# cancelled the old one, and nothing cancelled it when the new head got no run.
OLD_CI_GROUP = (
    "${{ inputs.selection && format('{0}-', inputs.selection) || '' }}${{ github.event_name == 'push' && "
    "format('ci-merge-bot-{0}', github.run_id) || github.run_attempt != '1' && "
    "format('ci-pr-{0}-rerun-{1}-{2}', github.event.pull_request.number, github.run_id, github.run_attempt) || "
    "github.event.pull_request.draft && format('ci-pr-{0}-draft', github.event.pull_request.number) || "
    "format('ci-pr-{0}', github.event.pull_request.number) }}"
)
CANCELLERS = ("ci-replaced-head.yaml",)

# main's ci.yaml before a draft's run read the pull request: prepare-packages and ci skipped every run that
# a draft's event started, and such a run had a group of its own (#15636).
PRE_READY_READ = {"ci.yaml": [
    ("(!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true')",
     "!github.event.pull_request.draft"),
    ("(!inputs.selection || inputs.selection == 'required') &&\n      (github.event.pull_request.draft || ",
     "!github.event.pull_request.draft && (!inputs.selection || inputs.selection == 'required') &&\n      ("),
    ("github.run_attempt) || inputs.selection && format(",
     "github.run_attempt) || github.event.pull_request.draft && format('ci-pr-{0}-draft', "
     "github.event.pull_request.number) || inputs.selection && format("),
]}
# prepare-packages' step that reads the pull request as it is now, in a run that a draft's event started.
READ_JOB, READ_STEP = "prepare-packages", "draft"


def pull(head, draft=False, state="open", number=PR):
    """What GitHub's API returns for the pull request: its state, whether it is a draft, and its head."""
    return {"number": number, "state": state, "draft": draft, "head": {"sha": head}}


class Expression:
    """The part of GitHub's expression syntax that the workflows' concurrency settings use."""

    TOKEN = re.compile(r"\s*(?:(\d+(?:\.\d+)?)|('(?:[^']|'')*')|(&&|\|\||==|!=|<=|>=|[!<>().,\[\]*])|([A-Za-z_][\w-]*))")

    def __init__(self, text, context):
        self.tokens, self.pos, self.context = [], 0, context
        text = text.strip()
        at = 0
        while at < len(text):
            match = self.TOKEN.match(text, at)
            if not match or match.end() == at:
                raise ValueError(f"cannot read expression at {text[at:]!r}")
            number, string, operator, name = match.groups()
            if number is not None:
                self.tokens.append(("value", float(number)))
            elif string is not None:
                self.tokens.append(("value", string[1:-1].replace("''", "'")))
            elif operator is not None:
                self.tokens.append(("op", operator))
            else:
                self.tokens.append(("name", name))
            at = match.end()
            while at < len(text) and text[at].isspace():
                at += 1

    def peek(self):
        return self.tokens[self.pos] if self.pos < len(self.tokens) else (None, None)

    def take(self, op=None):
        token = self.peek()
        if op is not None and token != ("op", op):
            raise ValueError(f"expected {op!r}, found {token!r}")
        self.pos += 1
        return token

    def evaluate(self):
        value = self.disjunction()
        if self.pos != len(self.tokens):
            raise ValueError(f"unread tokens {self.tokens[self.pos:]!r}")
        return value

    def disjunction(self):
        value = self.conjunction()
        while self.peek() == ("op", "||"):
            self.take()
            right = self.conjunction()
            value = value if truthy(value) else right
        return value

    def conjunction(self):
        value = self.comparison()
        while self.peek() == ("op", "&&"):
            self.take()
            right = self.comparison()
            value = right if truthy(value) else value
        return value

    def comparison(self):
        value = self.unary()
        while self.peek() in (("op", "=="), ("op", "!=")):
            _, op = self.take()
            right = self.unary()
            value = equal(value, right) == (op == "==")
        return value

    def unary(self):
        if self.peek() == ("op", "!"):
            self.take()
            return not truthy(self.unary())
        return self.postfix()

    def postfix(self):
        value, spread = self.primary(), False
        while True:
            if self.peek() == ("op", "."):
                self.take()
                kind, name = self.take()
                if (kind, name) == ("op", "*"):  # an object filter: `labels.*.name` is the list of the labels' names
                    value = list(value.values()) if isinstance(value, dict) else value if isinstance(value, list) else None
                    spread = True
                elif spread and isinstance(value, list):
                    value = [item.get(name) for item in value if isinstance(item, dict)]
                else:
                    value = value.get(name) if isinstance(value, dict) else None
            elif self.peek() == ("op", "["):
                self.take()
                key = self.disjunction()
                self.take("]")
                value = value.get(key) if isinstance(value, dict) else None
            else:
                return value

    def primary(self):
        kind, value = self.take()
        if kind == "value":
            return value
        if kind == "op" and value == "(":
            inner = self.disjunction()
            self.take(")")
            return inner
        if kind == "name":
            if value in ("true", "false"):
                return value == "true"
            if value == "null":
                return None
            if self.peek() == ("op", "("):
                self.take()
                args = []
                while self.peek() != ("op", ")"):
                    args.append(self.disjunction())
                    if self.peek() == ("op", ","):
                        self.take()
                self.take(")")
                if value in STATUS_FUNCTIONS and "status" in self.context:
                    return status(value, self.context["status"])
                return call(value, args)
            return self.context.get(value)
        raise ValueError(f"unexpected token {value!r}")


STATUS_FUNCTIONS = ("success", "failure", "cancelled", "always")


def status(name, state):
    """GitHub's status functions in a job's `if`. state is {"needs": [the results of the jobs it needs],
    "cancelled": whether the run was cancelled}. A skipped or cancelled need is not a success."""
    if name == "always":
        return True
    if name == "cancelled":
        return state["cancelled"]
    if name == "failure":
        return any(result == "failure" for result in state["needs"])
    return not state["cancelled"] and all(result == "success" for result in state["needs"])


def truthy(value):
    return value not in (None, False, 0, "") and value == value


def number(value):
    if value is None:
        return 0.0
    if isinstance(value, bool):
        return float(value)
    if isinstance(value, (int, float)):
        return float(value)
    try:
        return float(value) if value.strip() else 0.0
    except ValueError:
        return float("nan")


def equal(left, right):
    if isinstance(left, str) and isinstance(right, str):
        return left.lower() == right.lower()
    if type(left) is type(right):
        return left == right
    return number(left) == number(right)


def text(value):
    if value is None:
        return ""
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, float):
        return str(int(value)) if value.is_integer() else str(value)
    return str(value)


def call(name, args):
    if name == "format":
        return re.sub(r"\{(\d+)\}", lambda m: text(args[1 + int(m.group(1))]), args[0])
    if name == "fromJSON":
        if not isinstance(args[0], str):
            raise ValueError("fromJSON of an unknown value is not modelled")
        return json.loads(args[0])
    if name == "contains":
        if args[0] is None:
            raise ValueError("contains of an unknown value is not modelled")
        if isinstance(args[0], list):
            return any(equal(item, args[1]) for item in args[0])
        return text(args[1]).lower() in text(args[0]).lower()
    if name == "endsWith":
        if args[0] is None:
            raise ValueError("endsWith of an unknown value is not modelled")
        return text(args[0]).lower().endswith(text(args[1]).lower())
    if name in ("success", "always"):
        return True
    if name in ("cancelled", "failure"):
        return False
    raise ValueError(f"function {name} is not modelled")


def interpolate(template, context):
    if not isinstance(template, str):
        return template
    parts = re.split(r"\$\{\{(.*?)\}\}", template)
    if len(parts) == 3 and parts[0] == parts[2] == "":
        return Expression(parts[1], context).evaluate()
    return "".join(part if i % 2 == 0 else text(Expression(part, context).evaluate()) for i, part in enumerate(parts))


def load(name, replace=()):
    return copy.deepcopy(parse(name, tuple(replace)))


@functools.lru_cache(maxsize=None)
def parse(name, replace):
    content = (WORKFLOWS / name).read_text()
    for old, new in replace:
        if old not in content:
            raise AssertionError(f"{name} holds no {old!r}")
        content = content.replace(old, new)
    return yaml.safe_load(content)


def triggers(workflow):
    on = workflow.get("on", workflow.get(True))
    if isinstance(on, str):
        return {on: None}
    if isinstance(on, list):
        return dict.fromkeys(on)
    return on or {}


def branch_matches(pattern, branch):
    regex = "".join(".*" if part == "**" else "[^/]*" if part == "*" else re.escape(part)
                    for part in re.split(r"(\*\*|\*)", pattern))
    return re.fullmatch(regex, branch) is not None


def triggered(workflow, event):
    settings = triggers(workflow)
    if event["name"] not in settings:
        return False
    rule = settings[event["name"]] or {}
    if event["name"] in ("pull_request", "pull_request_target"):
        return event["action"] in rule.get("types", ["opened", "synchronize", "reopened"])
    if event["name"] == "push":
        branch = event["ref"].removeprefix("refs/heads/")
        return any(branch_matches(pattern, branch) for pattern in rule.get("branches", ["**"]))
    return False


def entry(concurrency, context):
    if isinstance(concurrency, str):
        concurrency = {"group": concurrency}
    return (text(interpolate(concurrency["group"], context)),
            truthy(interpolate(concurrency.get("cancel-in-progress", False), context)),
            concurrency.get("queue") == "max")


def inputs_of(job, context):
    values = {}
    for key, value in (job.get("with") or {}).items():
        try:
            values[key] = interpolate(value, context)
        except ValueError:
            values[key] = f"<unmodelled {key}>"
    return values


def job_runs(job, context):
    """Whether a job's `if` lets it start. A condition the replay cannot evaluate counts as true."""
    condition = job.get("if", True)
    state = context.get("status", {"needs": [], "cancelled": False})
    if isinstance(condition, bool):
        return condition and status("success", state)
    condition = str(condition).strip()
    if condition.startswith("${{") and condition.endswith("}}"):
        condition = condition[3:-2]
    try:
        expression = Expression(condition, dict(context, status=state))
        has_status = any(kind == "name" and name in STATUS_FUNCTIONS and following == ("op", "(")
                         for (kind, name), following in zip(expression.tokens, expression.tokens[1:]))
        return (has_status or status("success", state)) and truthy(expression.evaluate())
    except ValueError:
        return True


def shown_name(job, job_id, *, context=None):
    name = job.get("name", job_id)
    if context is None:
        if name.startswith("${{") and name.endswith("}}"):
            return name[3:-2].strip()
        return name
    try:
        return text(interpolate(name, context))
    except ValueError:
        return job_id


def needs_of(job):
    needs = job.get("needs") or []
    return [needs] if isinstance(needs, str) else list(needs)


def read_pull_request(step, context):
    """Run READ_STEP under bash, as a runner runs a step, with a `gh` that fails its first
    context["read_failures"] calls and then answers from context["live"] through the step's own jq
    filter, and a `sleep` that returns at once. Without context["live"] the pull request is as the event
    describes it. Return the step's exit code and the outputs it wrote."""
    event = context["github"]["event"]["pull_request"]
    live = context.get("live")
    if live is None:
        live = pull(event["head"]["sha"], event["draft"], number=event["number"])
    env = {name: text(interpolate(value, context)) for name, value in (step.get("env") or {}).items()}
    return run_read(step["run"], tuple(sorted(env.items())), json.dumps(live, sort_keys=True),
                    event["number"], int(context.get("read_failures", 0)))


@functools.lru_cache(maxsize=None)
def run_read(script, env, live, number, failures):
    """read_pull_request's run; the same script, environment and answer give the same result."""
    with tempfile.TemporaryDirectory() as temp:
        temp = Path(temp)
        (temp / "bin").mkdir()
        (temp / "bin/gh").write_text(
            "#!/usr/bin/env bash\nset -euo pipefail\n"
            'echo "$*" >> "$STUB_CALLS"\n'
            '(( $(wc -l < "$STUB_CALLS") > STUB_FAILURES )) || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }\n'
            '[[ $# == 4 && $1 == api && $2 == "repos/$GITHUB_REPOSITORY/pulls/$STUB_NUMBER" && $3 == --jq ]] ||\n'
            '  { echo "gh stand-in: no answer for $*" >&2; exit 1; }\n'
            'jq -r "$4" <<< "$STUB_PULL"\n')
        (temp / "bin/sleep").write_text("#!/usr/bin/env bash\n")
        for tool in ("gh", "sleep"):
            (temp / "bin" / tool).chmod(0o755)
        output = temp / "output"
        output.touch()
        environment = dict(env, PATH=f"{temp / 'bin'}{os.pathsep}{os.environ['PATH']}",
                           GITHUB_REPOSITORY="cybermonklabs/legion", GITHUB_OUTPUT=str(output),
                           STUB_CALLS=str(temp / "calls"), STUB_FAILURES=str(failures),
                           STUB_NUMBER=str(number), STUB_PULL=live)
        done = subprocess.run(["bash", "-e", "-c", script], env=environment, capture_output=True, text=True,
                              timeout=60)
        written = dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
    return done.returncode, written


def ran(name, job, context):
    """The result and outputs of a job that starts. READ_JOB runs READ_STEP when the step's `if` lets it
    and fails when the step fails; its outputs are its `outputs` read against what the step wrote. Every
    other job succeeds with no outputs."""
    if name != READ_JOB:
        return {"result": "success", "outputs": {}}
    steps, result = {}, "success"
    for step in job.get("steps") or []:
        if step.get("id") == READ_STEP and "run" in step and job_runs(step, dict(context, steps=steps)):
            code, written = read_pull_request(step, context)
            steps[READ_STEP] = {"outputs": written, "outcome": "failure" if code else "success"}
            result = "failure" if code else result
    outputs = {}
    for key, value in (job.get("outputs") or {}).items():
        try:
            outputs[key] = text(interpolate(value, dict(context, steps=steps)))
        except ValueError:
            continue
    return {"result": result, "outputs": outputs}


def groups(workflow, context, workflows, prefix="", label=""):
    """The (group, cancel-in-progress, queue: max) entries a run holds, the jobs that start, the check
    names they post (a called workflow's job shows as `<caller job name> / <job name>`), and each
    job's result and outputs (`ran`), which the jobs that need it read."""
    jobs = workflow.get("jobs", {})
    entries = [entry(workflow["concurrency"], context)] if workflow.get("concurrency") else []
    results, started, checks = {}, [], []
    waiting = list(jobs)
    while waiting:
        name = next(name for name in waiting if all(need in results for need in needs_of(jobs[name])))
        waiting.remove(name)
        job = jobs[name]
        needs = {need: results[need] for need in needs_of(job)}
        job_context = dict(context, needs=needs, status={
            "needs": [need["result"] for need in needs.values()],
            "cancelled": context.get("status", {}).get("cancelled", False),
        })
        if not job_runs(job, job_context):
            results[name] = {"result": "skipped", "outputs": {}}
            checks.append(label + shown_name(job, name))
            continue
        results[name] = ran(name, job, job_context)
        started.append(prefix + name)
        if job.get("concurrency"):
            entries.append(entry(job["concurrency"], job_context))
        uses = job.get("uses", "")
        if uses.startswith("./.github/workflows/"):
            called = workflows[uses.removeprefix("./.github/workflows/")]
            inner, inner_started, inner_checks, inner_results = groups(
                called, dict(context, inputs=inputs_of(job, context)), workflows, f"{prefix}{name}/",
                f"{label}{shown_name(job, name, context=job_context)} / ")
            entries.extend(inner)
            started.extend(inner_started)
            checks.extend(inner_checks)
            results.update({f"{name}/{inner_name}": value for inner_name, value in inner_results.items()})
        else:
            checks.append(label + shown_name(job, name, context=job_context))
    return entries, started, checks, results


class Repository:
    def __init__(self, workflows):
        self.workflows = workflows
        self.entries = []
        self.runs = {}
        self.next_id = 1000

    def start(self, name, github, live=None, read_failures=0):
        self.next_id += 1
        run_id = str(self.next_id)
        context = {"github": dict(github, run_id=run_id, run_attempt="1"), "inputs": {}, "vars": {},
                   "live": live, "read_failures": read_failures}
        entries, jobs, checks, results = groups(self.workflows[name], context, self.workflows)
        head = (github["event"].get("pull_request") or {}).get("head", {}).get("sha") or github.get("sha")
        self.runs[run_id] = {"workflow": name, "state": "running", "jobs": jobs, "checks": checks, "head": head,
                             "results": results}
        for group, cancel, queue in entries:
            mine = {"run": run_id, "group": group, "state": "running"}
            for other in self.entries:
                if (other["group"].casefold() != group.casefold() or other["run"] == run_id or
                        other["state"] not in ("running", "pending")):
                    continue
                if (other["state"] == "pending" and not queue) or (other["state"] == "running" and cancel):
                    self.cancel(other["run"])
                else:
                    mine["state"] = "pending"
            self.entries.append(mine)
        if not jobs:
            self.end(run_id, "skipped")
        elif any(entry["run"] == run_id and entry["state"] == "pending" for entry in self.entries):
            self.runs[run_id]["state"] = "pending"
        return run_id

    def end(self, run_id, state):
        self.runs[run_id]["state"] = state
        for entry in self.entries:
            if entry["run"] == run_id:
                entry["state"] = state

    def cancel(self, run_id):
        self.end(run_id, "cancelled")

    def pull_request(self, action, number, head, before=None, conflict=False, target_first=False, draft=False,
                     live=None, read_failures=0):
        """Deliver one pull request event; return {workflow file: run id} of the runs it starts. live is
        what GitHub's API returns for the pull request when a run reads it (`pull`), and the first
        read_failures reads fail."""
        event = {"action": action, "number": number,
                 "pull_request": {"number": number, "draft": draft, "head": {"sha": head, "ref": f"pr-{number}"}}}
        if before:
            event.update(before=before, after=head)
        names = ["pull_request_target", "pull_request"] if target_first else ["pull_request", "pull_request_target"]
        started = {}
        for event_name in names:
            if event_name == "pull_request" and conflict:
                continue
            for name, workflow in sorted(self.workflows.items()):
                if triggered(workflow, {"name": event_name, "action": action}):
                    started[name] = self.start(name, {"event_name": event_name, "event": event,
                                                      "workflow": workflow.get("name"), "ref": f"refs/pull/{number}/merge"},
                                               live, read_failures)
        return started

    def push(self, ref, sha, before="0" * 40, message="fix: a change (#1)"):
        started = {}
        for name, workflow in sorted(self.workflows.items()):
            if triggered(workflow, {"name": "push", "ref": ref}):
                event = {"before": before, "after": sha, "head_commit": {"id": sha, "message": message}}
                started[name] = self.start(name, {"event_name": "push", "event": event,
                                                  "ref": ref, "sha": sha, "workflow": workflow.get("name")})
        return started

    def state(self, run_id):
        return self.runs[run_id]["state"]

    def newest(self, name, head):
        """The run of a workflow whose checks a required check reads at a head: the newest one."""
        runs = [run_id for run_id, run in self.runs.items() if run["workflow"] == name and run["head"] == head]
        return max(runs, key=int) if runs else None


def current_workflows(replace=None):
    replace = replace or {}
    return {path.name: load(path.name, replace.get(path.name, ())) for path in sorted(WORKFLOWS.glob("*.y*ml"))}


def old_workflows():
    workflows = {name: doc for name, doc in current_workflows().items() if name not in CANCELLERS}
    workflows["ci.yaml"]["concurrency"]["group"] = OLD_CI_GROUP
    return workflows


def replay(workflows, target_first):
    """Start the recorded runs, deliver the conflicting push; return run ids. Marking a pull request
    ready for review starts CI and Full CI; a push starts CI alone."""
    repo = Repository(workflows)
    runs = {}
    runs["staging"] = repo.push(STAGING, STAGING_SHA)["ci.yaml"]
    main = repo.push("refs/heads/main", MAIN_SHA)
    runs["release"], runs["main tip"] = main["release.yaml"], main["main-cache.yaml"]
    other = repo.pull_request("ready_for_review", OTHER_PR, OTHER_HEAD)
    runs["other ci"], runs["other full"] = other["ci.yaml"], other["ci-full.yaml"]
    replaced = repo.pull_request("ready_for_review", PR, REPLACED, target_first=target_first)
    runs["replaced ci"], runs["replaced full"] = replaced["ci.yaml"], replaced["ci-full.yaml"]
    sibling = repo.pull_request("ready_for_review", SIBLING_PR, REPLACED)
    runs["sibling ci"], runs["sibling full"] = sibling["ci.yaml"], sibling["ci-full.yaml"]
    repo.pull_request("synchronize", PR, CONFLICTING, before=REPLACED, conflict=True, target_first=target_first)
    return repo, runs


def clean_replay(workflows, target_first):
    repo = Repository(workflows)
    before = repo.pull_request("ready_for_review", PR, CLEAN_BEFORE, target_first=target_first)
    after = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, target_first=target_first)
    return repo, before, after


class ExpressionTest(unittest.TestCase):
    def test_operators_return_operands_and_compare_like_github(self):
        context = {"github": {"run_attempt": "1", "event": {
            "pull_request": {"number": 7, "draft": False, "title": "Release-Lane: urgent",
                             "body": "fix (#8)\n\nRelease-Lane: urgent only during incidents"},
            "head_commit": {"message": "fix (#7)\n\nRelease-Lane: Urgent"}}}}
        urgent_line = "endsWith(%s, fromJSON('\"\\nRelease-Lane: urgent\"'))"
        cases = {
            "github.run_attempt != '1' && 'rerun' || 'first'": "first",
            "github.event.pull_request.draft && 'draft' || 'ready'": "ready",
            "format('pr-{0}-{1}', github.event.pull_request.number, 'x')": "pr-7-x",
            "!(github.event.missing.value || '')": True,
            "'ABC' == 'abc'": True,
            "github.run_attempt == 1": True,
            urgent_line % "github.event.head_commit.message": True,
            urgent_line % "github.event.pull_request.title": False,
            urgent_line % "github.event.pull_request.body": False,
            "endsWith('fix (#7)', '(#7)')": True,
            "endsWith('fix (#7)', 'FIX')": False,
            "contains(fromJSON('[\"a\", \"B\"]'), 'b')": True,
        }
        for expression, expected in cases.items():
            with self.subTest(expression=expression):
                self.assertEqual(expected, Expression(expression, context).evaluate())

    def test_every_concurrency_setting_is_read(self):
        context = {"github": {"event_name": "push", "run_id": "1", "run_attempt": "1",
                              "event": {"head_commit": {"message": "fix: a change (#1)"}}}, "inputs": {}}
        workflows = current_workflows()
        for name, workflow in workflows.items():
            with self.subTest(workflow=name):
                groups(workflow, context, workflows)


class CancellerShapeTest(unittest.TestCase):
    def test_each_canceller_skips_every_job_and_holds_no_token(self):
        for name in CANCELLERS:
            workflow = load(name)
            with self.subTest(workflow=name):
                self.assertEqual({}, workflow["permissions"])
                self.assertEqual({"pull_request_target": {"types": ["synchronize"]}}, triggers(workflow))
                self.assertTrue(workflow["jobs"])
                self.assertTrue(all(job.get("if") is False for job in workflow["jobs"].values()))
                self.assertIs(True, workflow["concurrency"]["cancel-in-progress"])
                self.assertEqual("Cancel the CI of pull request ${{ github.event.pull_request.number }} head ${{ github.event.before }} replaced by ${{ github.event.after }}",
                                 workflow["run-name"])


class ReplacedHeadTest(unittest.TestCase):
    def check_both_orders(self, check, workflows):
        for target_first in (False, True):
            with self.subTest(pull_request_target_first=target_first):
                check(workflows, target_first)

    def conflicting_push_cancels_the_replaced_head(self, workflows, target_first):
        repo, runs = replay(workflows, target_first)
        self.assertEqual("cancelled", repo.state(runs["replaced ci"]))

    def nothing_else_is_cancelled(self, workflows, target_first):
        repo, runs = replay(workflows, target_first)
        for key in ("replaced full", "staging", "release", "main tip", "other ci", "other full", "sibling ci",
                    "sibling full"):
            self.assertEqual("running", repo.state(runs[key]), key)

    def clean_push_keeps_the_new_head(self, workflows, target_first):
        repo, before, after = clean_replay(workflows, target_first)
        self.assertEqual("cancelled", repo.state(before["ci.yaml"]))
        self.assertEqual("running", repo.state(after["ci.yaml"]))
        self.assertEqual("running", repo.state(before["ci-full.yaml"]))
        self.assertNotIn("ci-full.yaml", after)

    def current_head_gets_its_required_checks(self, workflows, target_first):
        """ci.yaml's `ci` job starts and posts the required check `ci` for every event that readies a
        head. Full CI starts, and posts `Larger package tests / ci`, when a pull request opens or becomes
        ready for review, and not on a reopen or a push."""
        for action, before in (("opened", None), ("synchronize", CLEAN_BEFORE), ("reopened", None),
                               ("ready_for_review", None)):
            with self.subTest(action=action):
                repo = Repository(workflows)
                started = repo.pull_request(action, PR, CLEAN_AFTER, before=before, target_first=target_first)
                self.assertIn("ci.yaml", started)
                self.assertEqual("running", repo.state(started["ci.yaml"]))
                self.assertIn("ci", repo.runs[started["ci.yaml"]]["jobs"])
                self.assertIn("ci", repo.runs[started["ci.yaml"]]["checks"])
                if action in ("synchronize", "reopened"):
                    self.assertNotIn("ci-full.yaml", started)
                    continue
                self.assertIn("ci-full.yaml", started)
                self.assertEqual("running", repo.state(started["ci-full.yaml"]))
                self.assertIn("larger/ci", repo.runs[started["ci-full.yaml"]]["jobs"])
                self.assertIn("Larger package tests / ci", repo.runs[started["ci-full.yaml"]]["checks"])

    def force_push_back_keeps_the_restored_heads_runs(self, workflows, target_first):
        """A -> B -> A: the CI runs of A's first push and of B end, and the run of A's second push goes on."""
        for conflict in (True, False):
            with self.subTest(middle_head_conflicts=conflict):
                repo = Repository(workflows)
                first = repo.pull_request("synchronize", PR, REPLACED, before="2" * 40, target_first=target_first)
                middle = repo.pull_request("synchronize", PR, CONFLICTING, before=REPLACED, conflict=conflict,
                                           target_first=target_first)
                restored = repo.pull_request("synchronize", PR, REPLACED, before=CONFLICTING, target_first=target_first)
                self.assertEqual("cancelled", repo.state(first["ci.yaml"]))
                if "ci.yaml" in middle:
                    self.assertEqual("cancelled", repo.state(middle["ci.yaml"]))
                self.assertEqual("running", repo.state(restored["ci.yaml"]))

    def full_ci_keeps_one_group_per_pull_request(self, workflows, target_first):
        """A push leaves Full CI running; marking the pull request ready again replaces it."""
        repo = Repository(workflows)
        first = repo.pull_request("ready_for_review", PR, CLEAN_BEFORE, target_first=target_first)
        repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, target_first=target_first)
        self.assertEqual("running", repo.state(first["ci-full.yaml"]))
        again = repo.pull_request("ready_for_review", PR, CLEAN_AFTER, target_first=target_first)
        self.assertEqual("cancelled", repo.state(first["ci-full.yaml"]))
        self.assertEqual("running", repo.state(again["ci-full.yaml"]))

    def posts_ci(self, repo, head):
        """Whether the head gets the required check `ci` from a run that tests it: the newest CI run at
        the head is not cancelled and starts the job ci under the name ci."""
        run = repo.runs[repo.newest("ci.yaml", head)]
        return run["state"] != "cancelled" and "ci" in run["jobs"] and "ci" in run["checks"]

    def late_draft_run_tests_the_ready_head(self, workflows, target_first):
        """#20707: a push to the draft, "ready for review" seconds later, and GitHub starts the push's run
        last. That run reads that the pull request is ready at its head, so it tests the head and posts
        `ci`, and the ready run, which the newer run hides, ends."""
        repo = Repository(workflows)
        ready = repo.pull_request("ready_for_review", PR, CLEAN_AFTER, target_first=target_first)
        late = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True,
                                 live=pull(CLEAN_AFTER), target_first=target_first)
        self.assertEqual(late["ci.yaml"], repo.newest("ci.yaml", CLEAN_AFTER))
        self.assertEqual("true", repo.runs[late["ci.yaml"]]["results"][READ_JOB]["outputs"].get("ready"))
        self.assertTrue(self.posts_ci(repo, CLEAN_AFTER))
        self.assertEqual("cancelled", repo.state(ready["ci.yaml"]))

    def draft_run_posts_no_ci_while_the_pull_request_is_a_draft(self, workflows, target_first):
        """A draft's event while the pull request is not ready at the run's head (still a draft, closed, or
        at a newer head): prepare-packages reads it and nothing else starts, so no job posts `ci`."""
        for action, before in (("opened", None), ("synchronize", CLEAN_BEFORE), ("reopened", None)):
            for live in (pull(CLEAN_AFTER, draft=True), pull(CLEAN_AFTER, state="closed"), pull(OTHER_HEAD)):
                with self.subTest(action=action, live=live):
                    repo = Repository(workflows)
                    draft = repo.pull_request(action, PR, CLEAN_AFTER, before=before, draft=True, live=live,
                                              target_first=target_first)
                    run = repo.runs[draft["ci.yaml"]]
                    self.assertEqual({"result": "success", "ready": "false"},
                                     {"result": run["results"][READ_JOB]["result"],
                                      "ready": run["results"][READ_JOB]["outputs"].get("ready")})
                    self.assertEqual(["prepare-packages"], run["jobs"])
                    self.assertNotIn("ci", run["checks"])
                    self.assertFalse(self.posts_ci(repo, CLEAN_AFTER))

    def ready_run_replaces_the_draft_run_of_its_head(self, workflows, target_first):
        """The usual order: the push's run starts first, and the ready run replaces it, whatever the push's
        run read."""
        for live in (pull(CLEAN_AFTER, draft=True), pull(CLEAN_AFTER)):
            with self.subTest(live=live):
                repo = Repository(workflows)
                draft = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True,
                                          live=live, target_first=target_first)
                ready = repo.pull_request("ready_for_review", PR, CLEAN_AFTER, target_first=target_first)
                self.assertEqual("cancelled", repo.state(draft["ci.yaml"]))
                self.assertEqual(ready["ci.yaml"], repo.newest("ci.yaml", CLEAN_AFTER))
                self.assertTrue(self.posts_ci(repo, CLEAN_AFTER))

    def read_is_tried_again_and_a_failed_read_posts_no_ci(self, workflows, target_first):
        """A read that fails four times and then answers lets the late run test the head. A read that
        fails five times, or only returns an answer that is not a state, a draft flag and a full head,
        fails prepare-packages, and the late run posts no `ci`."""
        for failures, live, posts in ((4, pull(CLEAN_AFTER), True), (5, pull(CLEAN_AFTER), False),
                                      (0, pull("a short head"), False)):
            with self.subTest(failures=failures, live=live):
                repo = Repository(workflows)
                repo.pull_request("ready_for_review", PR, CLEAN_AFTER, target_first=target_first)
                late = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True, live=live,
                                         read_failures=failures, target_first=target_first)
                run = repo.runs[late["ci.yaml"]]
                self.assertEqual("success" if posts else "failure", run["results"][READ_JOB]["result"])
                self.assertEqual(posts, "ci" in run["jobs"])
                self.assertEqual(posts, self.posts_ci(repo, CLEAN_AFTER))

    def test_an_empty_live_response_fails_the_read(self):
        for live in ({}, {"number": PR}):
            with self.subTest(live=live):
                repo = Repository(current_workflows())
                draft = repo.pull_request("opened", PR, CLEAN_AFTER, draft=True, live=live)
                run = repo.runs[draft["ci.yaml"]]
                self.assertEqual("failure", run["results"][READ_JOB]["result"])
                self.assertNotIn("ci", run["checks"])

    def test_a_failed_prerequisite_skips_ordinary_jobs_but_not_the_failure_handler(self):
        workflows = current_workflows()
        jobs = workflows["ci.yaml"]["jobs"]
        jobs["ordinary"] = {"needs": READ_JOB}
        jobs["failure-handler"] = {"needs": READ_JOB, "if": "failure()"}
        repo = Repository(workflows)
        draft = repo.pull_request("opened", PR, CLEAN_AFTER, draft=True, read_failures=5)
        run = repo.runs[draft["ci.yaml"]]
        self.assertEqual("failure", run["results"][READ_JOB]["result"])
        self.assertEqual("skipped", run["results"]["ordinary"]["result"])
        self.assertIn("failure-handler", run["jobs"])

    def test_a_conflicting_push_cancels_the_replaced_heads_ci_run(self):
        self.check_both_orders(self.conflicting_push_cancels_the_replaced_head, current_workflows())

    def test_the_old_configuration_left_the_replaced_heads_ci_run_running(self):
        repo, runs = replay(old_workflows(), False)
        self.assertEqual("running", repo.state(runs["replaced ci"]))
        with self.assertRaises(AssertionError):
            self.conflicting_push_cancels_the_replaced_head(old_workflows(), False)

    def test_full_ci_staging_release_main_and_other_pull_requests_keep_running(self):
        self.check_both_orders(self.nothing_else_is_cancelled, current_workflows())

    def test_a_clean_push_cancels_the_old_head_and_keeps_the_new_one(self):
        self.check_both_orders(self.clean_push_keeps_the_new_head, current_workflows())

    def test_every_event_that_readies_a_head_starts_its_required_checks(self):
        self.check_both_orders(self.current_head_gets_its_required_checks, current_workflows())

    def test_a_force_push_back_to_the_replaced_head_keeps_its_new_run(self):
        self.check_both_orders(self.force_push_back_keeps_the_restored_heads_runs, current_workflows())

    def test_full_ci_keeps_one_group_per_pull_request(self):
        self.check_both_orders(self.full_ci_keeps_one_group_per_pull_request, current_workflows())

    def test_a_draft_push_cancels_the_ready_run_it_replaced_and_starts_no_ready_check(self):
        repo = Repository(current_workflows())
        ready = repo.pull_request("ready_for_review", PR, CLEAN_BEFORE)
        draft = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True)
        self.assertEqual("cancelled", repo.state(ready["ci.yaml"]))
        self.assertNotIn("ci", repo.runs[draft["ci.yaml"]]["jobs"])
        self.assertNotIn("ci-full.yaml", draft)
        marked = repo.pull_request("ready_for_review", PR, CLEAN_AFTER)
        self.assertIn("ci", repo.runs[marked["ci.yaml"]]["jobs"])
        self.assertIn("larger/ci", repo.runs[marked["ci-full.yaml"]]["jobs"])
        self.assertEqual("cancelled", repo.state(ready["ci-full.yaml"]))
        self.assertEqual("running", repo.state(marked["ci-full.yaml"]))
        self.assertEqual("cancelled", repo.state(draft["ci.yaml"]))

    def test_a_draft_run_that_starts_after_the_ready_run_tests_the_head(self):
        self.check_both_orders(self.late_draft_run_tests_the_ready_head, current_workflows())

    def test_main_before_the_ready_read_left_the_head_without_ci_behind_a_late_draft_run(self):
        """The control: on main's workflow before this change, the late run of #20707 is the newest CI run
        at the head and posts no `ci`, while the ready run that would post it runs on, hidden."""
        workflows = current_workflows(PRE_READY_READ)
        repo = Repository(workflows)
        ready = repo.pull_request("ready_for_review", PR, CLEAN_AFTER)
        late = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True,
                                 live=pull(CLEAN_AFTER))
        self.assertEqual(late["ci.yaml"], repo.newest("ci.yaml", CLEAN_AFTER))
        self.assertEqual([], repo.runs[late["ci.yaml"]]["jobs"])
        self.assertFalse(self.posts_ci(repo, CLEAN_AFTER))
        self.assertEqual("running", repo.state(ready["ci.yaml"]))
        self.assertIn("ci", repo.runs[ready["ci.yaml"]]["checks"])
        with self.assertRaises(AssertionError):
            self.late_draft_run_tests_the_ready_head(workflows, False)

    def test_a_draft_that_is_not_ready_at_its_head_posts_no_ci(self):
        self.check_both_orders(self.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, current_workflows())

    def test_a_ready_run_replaces_the_draft_run_of_its_head(self):
        self.check_both_orders(self.ready_run_replaces_the_draft_run_of_its_head, current_workflows())

    def test_a_read_is_tried_again_and_a_failed_read_posts_no_ci(self):
        self.check_both_orders(self.read_is_tried_again_and_a_failed_read_posts_no_ci, current_workflows())

    def test_known_limit_a_late_draft_run_whose_read_fails_leaves_the_head_without_ci(self):
        """Not covered: when the late run cannot read the pull request, it has already replaced the ready
        run, and the head shows no `ci` until someone reruns all jobs of the late run. It never shows a
        passing `ci`."""
        repo = Repository(current_workflows())
        ready = repo.pull_request("ready_for_review", PR, CLEAN_AFTER)
        late = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE, draft=True,
                                 live=pull(CLEAN_AFTER), read_failures=5)
        self.assertEqual("cancelled", repo.state(ready["ci.yaml"]))
        self.assertEqual(late["ci.yaml"], repo.newest("ci.yaml", CLEAN_AFTER))
        self.assertEqual(["prepare-packages"], repo.runs[late["ci.yaml"]]["jobs"])
        self.assertNotIn("ci", repo.runs[late["ci.yaml"]]["checks"])

    def planning_steps(self, workflows, draft, steps):
        """The steps of prepare-packages after the read that start, given the event's draft flag and the
        read's step context; a step that starts writes no outputs."""
        job = workflows["ci.yaml"]["jobs"][READ_JOB]
        later = job["steps"][[step.get("id") for step in job["steps"]].index(READ_STEP) + 1:]
        context = {"github": {"event_name": "pull_request", "event": {"pull_request": {"draft": draft}}}}
        steps, started = dict(steps), []
        for step in later:
            if job_runs(step, dict(context, steps=steps)):
                started.append(step.get("id") or step.get("uses", "").split("@")[0])
                if step.get("id"):
                    steps[step["id"]] = {"outputs": {}, "outcome": "success"}
        return started

    def plan_starts_only_when_the_read_says_ready(self, workflows, target_first):
        """A ready event's run, and a draft's run that read ready, plan; a draft's run that read not ready,
        or whose read wrote nothing, starts no later step."""
        planned = ["actions/checkout", "merge", "plan"]
        read = lambda ready: {READ_STEP: {"outputs": {} if ready is None else {"ready": ready}, "outcome": "success"}}
        self.assertEqual(planned, self.planning_steps(workflows, False, {}))
        self.assertEqual(planned, self.planning_steps(workflows, True, read("true")))
        for ready in ("false", None):
            with self.subTest(ready=ready):
                self.assertEqual([], self.planning_steps(workflows, True, read(ready)))

    def test_prepare_packages_plans_only_when_the_read_says_ready(self):
        self.plan_starts_only_when_the_read_says_ready(current_workflows(), False)

    def test_known_limit_a_late_cancel_after_a_force_push_back_cancels_the_restored_head(self):
        """Not covered, and narrower than main. A -> conflicting B -> A, with B's events delivered after
        A's second push: B's cancel ends the restored head's CI run, which then shows only a cancelled
        `ci` until someone reruns all jobs. main keeps it, since a conflicting B starts no run there;
        main loses it only when B is clean and B's run comes late."""
        def restored_state(workflows, conflict):
            repo = Repository(workflows)
            repo.pull_request("synchronize", PR, REPLACED, before="2" * 40)
            restored = repo.pull_request("synchronize", PR, REPLACED, before=CONFLICTING)
            repo.pull_request("synchronize", PR, CONFLICTING, before=REPLACED, conflict=conflict)
            return repo.state(restored["ci.yaml"])
        self.assertEqual("cancelled", restored_state(current_workflows(), True))
        self.assertEqual("running", restored_state(old_workflows(), True))
        self.assertEqual("cancelled", restored_state(current_workflows(), False))
        self.assertEqual("cancelled", restored_state(old_workflows(), False))

    def test_known_limit_an_early_cancel_leaves_the_old_run_going(self):
        """Not covered, and narrower than main. B's cancel arrives before A's run takes its group: A's
        run goes on after a later clean push C, which on main would have cancelled it."""
        def old_state(workflows):
            repo = Repository(workflows)
            repo.pull_request("synchronize", PR, CONFLICTING, before=REPLACED, conflict=True)
            first = repo.pull_request("synchronize", PR, REPLACED, before="2" * 40)
            repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CONFLICTING)
            return repo.state(first["ci.yaml"])
        self.assertEqual("running", old_state(current_workflows()))
        self.assertEqual("cancelled", old_state(old_workflows()))

    def test_group_names_match_without_regard_to_case(self):
        holder = {"on": {"push": None}, "concurrency": {"group": "Probe-A"}, "jobs": {"hold": {}}}
        canceller = {"on": {"push": None}, "concurrency": {"group": "probe-a", "cancel-in-progress": True},
                     "jobs": {"cancel": {"if": False}}}
        repo = Repository({"a.yaml": holder, "b.yaml": canceller})
        started = repo.push("refs/heads/probe", "6" * 40)
        self.assertEqual("cancelled", repo.state(started["a.yaml"]))
        self.assertEqual("skipped", repo.state(started["b.yaml"]))

    def release_group_of(self, workflows, message):
        repo = Repository(workflows)
        run = repo.push("refs/heads/main", MAIN_SHA, message=message)["release.yaml"]
        return [entry["group"] for entry in repo.entries
                if entry["run"] == run and entry["group"].startswith("release-packages-")]

    def test_only_a_last_release_lane_line_puts_a_main_push_in_the_urgent_release_group(self):
        workflows = current_workflows()
        member = "Train-Run: 1\nTrain-Member: #1 " + "a" * 40
        crlf = "fix: a change (#1)\r\n\r\nTrain-Run: 1\r\nTrain-Member: #1 " + "a" * 40 + "\r\nRelease-Lane: urgent"
        cases = {
            "fix: a change (#1)": "release-packages-main",
            "fix: a change (#1)\n\nRelease-Lane: urgent": "release-packages-main-urgent",
            "fix: a change (#1)\n\n" + member + "\nRelease-Lane: urgent": "release-packages-main-urgent",
            "fix: a change (#1)\n\n" + member + "\nRelease-Lane: urgent\n": "release-packages-main-urgent",
            "fix: a change (#1)\n\n" + member + "\nrelease-lane: URGENT": "release-packages-main-urgent",
            crlf: "release-packages-main-urgent",
            crlf + "\r\n": "release-packages-main-urgent",
            crlf + "\r": "release-packages-main-urgent",
            "fix: a change (#1)\n\nRelease-Lane: urgent\n" + member: "release-packages-main",
            "fix: a change (#1)\n\n" + member + "\nRelease-Lane: urgent\n\n": "release-packages-main",
            "fix: a change (#1)\n\nRelease-Lane: urgent only during incidents": "release-packages-main",
            "fix: a change (#1)\n\nRelease-Lane: urgently": "release-packages-main",
            "fix: a change (#1)\n\nXRelease-Lane: urgent": "release-packages-main",
            "fix: a change (#1)\n\n> Release-Lane: urgent": "release-packages-main",
            "Release-Lane: urgent": "release-packages-main",
        }
        for message, group in cases.items():
            with self.subTest(message=message):
                self.assertEqual([group], self.release_group_of(workflows, message))

    def pull_request_text_takes_no_urgent_slot(self, workflows, target_first):
        bot = "\n\nTrain-Run: 41\nTrain-Member: #{0} " + "a" * 40 + "{1}"
        fenced = ("docs(release): explain the urgent lane (#9)\n\n## Change\n\nThe merge bot ends the message with\n\n"
                  "```\nRelease-Lane: urgent\n```\n\nfor a pull request with the label urgent-release.")
        bot_squash_without_run = "fix: b (#10)\n\nTrain-Member: #10 " + "b" * 40
        repo = Repository(workflows)

        def main(sha, message):
            return repo.push("refs/heads/main", sha, message=message)["release.yaml"]
        running = main("1" * 40, "fix(daemon): repair production (#7)" + bot.format(7, "\nRelease-Lane: urgent"))
        waiting = main("2" * 40, "fix(daemon): repair production again (#8)" + bot.format(8, "\nRelease-Lane: urgent"))
        copied = main("3" * 40, fenced)
        landed = main("4" * 40, bot_squash_without_run)
        self.assertEqual("pending", repo.state(waiting))
        self.assertNotEqual("cancelled", repo.state(running))
        for run in (copied, landed):
            held = [entry["group"] for entry in repo.entries
                    if entry["run"] == run and entry["group"].startswith("release-packages-")]
            self.assertEqual(["release-packages-main"], held)

    def test_pull_request_text_in_a_squash_message_neither_takes_nor_replaces_an_urgent_slot(self):
        self.pull_request_text_takes_no_urgent_slot(current_workflows(), False)

    def test_known_limit_a_merger_who_copies_a_body_that_ends_with_the_marker_copies_the_lane(self):
        message = "fix: b (#10)\n\nThe body ends with the marker.\n\nRelease-Lane: urgent"
        self.assertEqual(["release-packages-main-urgent"], self.release_group_of(current_workflows(), message))

    def test_a_staging_push_cancels_no_other_staging_run(self):
        repo = Repository(current_workflows())
        first = repo.push(STAGING, STAGING_SHA)["ci.yaml"]
        repo.push(STAGING.removesuffix("/1") + "/2", "4" * 40)
        repo.pull_request("synchronize", PR, CONFLICTING, before=REPLACED, conflict=True)
        self.assertEqual("running", repo.state(first))

    def test_a_reopen_of_the_same_head_replaces_its_first_attempt(self):
        repo = Repository(current_workflows())
        first = repo.pull_request("synchronize", PR, CLEAN_AFTER, before=CLEAN_BEFORE)
        second = repo.pull_request("reopened", PR, CLEAN_AFTER)
        self.assertEqual("cancelled", repo.state(first["ci.yaml"]))
        self.assertEqual("running", repo.state(second["ci.yaml"]))


class MutationTest(unittest.TestCase):
    """Each check above fails on a configuration that breaks the property it guards."""

    def fails(self, check, replace):
        workflows = current_workflows(replace)
        with self.assertRaises(AssertionError):
            for target_first in (False, True):
                check(ReplacedHeadTest(), workflows, target_first)

    def test_a_canceller_keyed_on_the_new_head_cancels_the_current_head(self):
        self.fails(ReplacedHeadTest.clean_push_keeps_the_new_head, {
            "ci-replaced-head.yaml": [("${{ github.event.before }}", "${{ github.event.pull_request.head.sha }}")],
        })

    def test_a_canceller_keyed_on_the_new_head_cancels_the_restored_head(self):
        self.fails(ReplacedHeadTest.force_push_back_keeps_the_restored_heads_runs, {
            "ci-replaced-head.yaml": [("${{ github.event.before }}", "${{ github.event.pull_request.head.sha }}")],
        })

    def test_a_ready_group_keyed_on_the_pull_request_alone_lets_the_canceller_hit_the_new_head(self):
        self.fails(ReplacedHeadTest.clean_push_keeps_the_new_head, {
            "ci.yaml": [("format('ci-pr-{0}-{1}', github.event.pull_request.number, github.event.pull_request.head.sha)",
                         "format('ci-pr-{0}', github.event.pull_request.number)")],
            "ci-replaced-head.yaml": [("-${{ github.event.before }}", "")],
        })

    def test_a_canceller_that_does_not_cancel_in_progress_misses_the_replaced_head(self):
        self.fails(ReplacedHeadTest.conflicting_push_cancels_the_replaced_head, {
            "ci-replaced-head.yaml": [("cancel-in-progress: true", "cancel-in-progress: false")],
        })

    def test_a_canceller_without_the_ci_prefix_misses_the_replaced_head(self):
        self.fails(ReplacedHeadTest.conflicting_push_cancels_the_replaced_head, {
            "ci-replaced-head.yaml": [("group: ci-pr-", "group: larger-ci-pr-")],
        })

    def test_groups_without_the_pull_request_number_cancel_another_pull_request_of_the_same_head(self):
        self.fails(ReplacedHeadTest.nothing_else_is_cancelled, {
            "ci.yaml": [("format('ci-pr-{0}-{1}', github.event.pull_request.number, github.event.pull_request.head.sha)",
                         "format('ci-pr-{0}', github.event.pull_request.head.sha)")],
            "ci-replaced-head.yaml": [("${{ github.event.pull_request.number }}-", "")],
        })

    def test_staging_runs_in_pull_request_groups_would_be_cancelled(self):
        self.fails(ReplacedHeadTest.nothing_else_is_cancelled, {
            "ci.yaml": [("github.event_name == 'push' && format('ci-merge-bot-{0}', github.run_id) || ", "")],
            "ci-replaced-head.yaml": [("ci-pr-${{ github.event.pull_request.number }}-${{ github.event.before }}", "ci-pr--")],
        })

    def test_a_canceller_aimed_at_the_full_ci_group_would_cancel_full_ci(self):
        self.fails(ReplacedHeadTest.nothing_else_is_cancelled, {
            "ci-replaced-head.yaml": [("ci-pr-${{ github.event.pull_request.number }}-${{ github.event.before }}",
                                       "larger-ci-pr-${{ github.event.pull_request.number }}")],
        })

    def test_a_canceller_aimed_at_the_release_group_would_cancel_the_release(self):
        self.fails(ReplacedHeadTest.nothing_else_is_cancelled, {
            "ci-replaced-head.yaml": [("ci-pr-${{ github.event.pull_request.number }}-${{ github.event.before }}",
                                       "release-packages-main")],
        })

    def test_a_canceller_aimed_at_the_main_cache_group_would_cancel_the_main_tip_run(self):
        self.fails(ReplacedHeadTest.nothing_else_is_cancelled, {
            "ci-replaced-head.yaml": [("ci-pr-${{ github.event.pull_request.number }}-${{ github.event.before }}",
                                       "Legion-Main-Cache")],
        })

    def test_full_ci_with_a_group_per_head_is_not_replaced_when_marked_ready_again(self):
        self.fails(ReplacedHeadTest.full_ci_keeps_one_group_per_pull_request, {
            "ci.yaml": [("inputs.selection && format('ci-pr-{0}', github.event.pull_request.number) || ", "")],
        })

    def test_a_ci_job_that_never_starts_leaves_the_head_without_its_required_check(self):
        self.fails(ReplacedHeadTest.current_head_gets_its_required_checks, {
            "ci.yaml": [("      (!cancelled() ||", "      false && (!cancelled() ||")],
        })

    def test_a_renamed_ci_check_leaves_the_head_without_its_required_check(self):
        self.fails(ReplacedHeadTest.current_head_gets_its_required_checks, {
            "ci.yaml": [("&& 'ci' || 'ci (not run)'", "&& 'renamed-ci' || 'ci (not run)'")],
        })

    def test_workflows_without_ready_for_review_leave_a_readied_head_without_checks(self):
        self.fails(ReplacedHeadTest.current_head_gets_its_required_checks, {
            "ci.yaml": [("types: [opened, synchronize, reopened, ready_for_review]", "types: [opened, synchronize, reopened]")],
            "ci-full.yaml": [("types: [opened, ready_for_review, labeled]", "types: [opened, labeled]")],
        })

    def test_full_ci_that_starts_on_a_reopen_runs_the_larger_tests_again(self):
        self.fails(ReplacedHeadTest.current_head_gets_its_required_checks, {
            "ci-full.yaml": [("types: [opened, ready_for_review, labeled]", "types: [opened, reopened, ready_for_review, labeled]")],
        })

    def test_a_marker_line_anywhere_in_the_message_lets_copied_text_replace_the_waiting_urgent_run(self):
        self.fails(ReplacedHeadTest.pull_request_text_takes_no_urgent_slot, {
            "release.yaml": [("endsWith(github.event.head_commit.message, fromJSON('\"\\nRelease-Lane: urgent\"'))",
                              "contains(github.event.head_commit.message, fromJSON('\"\\nRelease-Lane: urgent\\n\"'))")],
        })

    def test_a_ci_job_that_reads_the_event_alone_leaves_a_late_draft_run_without_ci(self):
        self.fails(ReplacedHeadTest.late_draft_run_tests_the_ready_head, {
            "ci.yaml": [("(!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true')",
                         "!github.event.pull_request.draft")],
        })

    def test_a_plan_job_that_skips_drafts_reads_nothing_for_ci(self):
        self.fails(ReplacedHeadTest.late_draft_run_tests_the_ready_head, {
            "ci.yaml": [("(github.event.pull_request.draft || ", "(")],
        })

    def test_a_draft_run_in_a_group_of_its_own_leaves_the_hidden_ready_run_going(self):
        self.fails(ReplacedHeadTest.late_draft_run_tests_the_ready_head, {"ci.yaml": PRE_READY_READ["ci.yaml"][2:]})

    def test_a_draft_run_in_a_group_of_its_own_is_not_replaced_by_the_ready_run(self):
        self.fails(ReplacedHeadTest.ready_run_replaces_the_draft_run_of_its_head, {"ci.yaml": PRE_READY_READ["ci.yaml"][2:]})

    def test_a_ci_job_that_runs_after_any_plan_tests_a_draft(self):
        self.fails(ReplacedHeadTest.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, {
            "ci.yaml": [("needs.prepare-packages.outputs.ready == 'true'", "needs.prepare-packages.result == 'success'")],
        })

    def test_a_static_ci_name_posts_a_passing_skipped_check_on_a_draft(self):
        doc = load("ci.yaml")
        self.fails(ReplacedHeadTest.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, {
            "ci.yaml": [(doc["jobs"]["ci"]["name"], "ci")],
        })

    def test_a_read_that_never_runs_leaves_a_late_draft_run_without_ci(self):
        self.fails(ReplacedHeadTest.late_draft_run_tests_the_ready_head, {
            "ci.yaml": [("id: draft\n        if: github.event.pull_request.draft", "id: draft\n        if: false")],
        })

    def test_a_read_that_skips_the_draft_flag_tests_a_draft(self):
        self.fails(ReplacedHeadTest.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, {
            "ci.yaml": [(" && $draft == false", "")],
        })

    def test_a_read_that_skips_the_head_tests_a_replaced_head(self):
        self.fails(ReplacedHeadTest.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, {
            "ci.yaml": [(' && $head == "$PR_HEAD"', "")],
        })

    def test_a_read_that_skips_the_state_tests_a_closed_pull_request(self):
        self.fails(ReplacedHeadTest.draft_run_posts_no_ci_while_the_pull_request_is_a_draft, {
            "ci.yaml": [("$state == open && ", "")],
        })

    def test_a_read_that_is_not_tried_again_fails_on_one_error(self):
        self.fails(ReplacedHeadTest.read_is_tried_again_and_a_failed_read_posts_no_ci, {
            "ci.yaml": [("for attempt in 1 2 3 4 5; do", "for attempt in 1; do"), ("((attempt == 5))", "((attempt == 1))")],
        })

    def test_a_read_that_takes_any_answer_tests_on_a_bad_one(self):
        self.fails(ReplacedHeadTest.read_is_tried_again_and_a_failed_read_posts_no_ci, {
            "ci.yaml": [("[[ $now =~ ^(open|closed)\\ (true|false)\\ [0-9a-f]{40}$ ]]", "true")],
        })

    def test_planning_that_starts_without_a_ready_answer_plans_a_draft(self):
        self.fails(ReplacedHeadTest.plan_starts_only_when_the_read_says_ready, {
            "ci.yaml": [("&planning steps.draft.outputs.ready == 'true' || !github.event.pull_request.draft",
                         "&planning steps.draft.outputs.ready != 'false'")],
        })


class QueueHopTest(unittest.TestCase):
    """A ready pull request's ci run waits for a GitHub-hosted runner once when ci needs no planning job."""

    REPOSITORY = "cybermonklabs/legion"

    def context(self, head, author, *, event="pull_request", draft=False, selection=None):
        pull_request = {"draft": draft, "head": {"repo": {"full_name": head}}, "user": {"login": author}}
        return {"github": {"event_name": event, "repository": self.REPOSITORY, "event": {"pull_request": pull_request}},
                "inputs": {"selection": selection} if selection else {},
                "vars": {}}

    def test_a_pull_request_from_this_repository_starts_ci_with_the_run(self):
        jobs = load("ci.yaml")["jobs"]
        prepare, ci = jobs["prepare-packages"], jobs["ci"]
        self.assertEqual(["prepare-packages", "package-part"], ci["needs"])
        # (context, prepare-packages runs, ci runs all required tests itself)
        cases = {
            "a branch of this repository": (self.context(self.REPOSITORY, "agent"), False, True),
            "a fork": (self.context("someone/legion", "someone"), True, False),
            "Dependabot, which gets no build service secret": (self.context(self.REPOSITORY, "dependabot[bot]"), True, False),
            "a draft, whose plan job reads whether it is ready now": (
                self.context(self.REPOSITORY, "agent", draft=True), True, False),
            "Full CI's larger tests": (self.context(self.REPOSITORY, "agent", selection="larger"), False, False),
            "a merge bot staging push": (self.context(self.REPOSITORY, "agent", event="push"), False, False),
        }
        for name, (context, planned, one_job) in cases.items():
            with self.subTest(name):
                self.assertEqual(planned, truthy(Expression(prepare["if"], context).evaluate()))
                context["needs"] = {"prepare-packages": {"result": "success" if planned else "skipped"}}
                self.assertIs(one_job, interpolate(ci["env"].get("LEGION_ONE_JOB"), context))


class FullCiQueueHopTest(unittest.TestCase):
    """Full CI's larger tests wait for a GitHub-hosted runner once unless the full-ci label asks for the finder job."""

    def context(self, action, *, labels=(), label=None, draft=False, finder=None, run=None, cancelled=False):
        event = {"action": action, "pull_request": {"draft": draft, "labels": [{"name": name} for name in labels]}}
        if label is not None:
            event["label"] = {"name": label}
        needs = {"earlier-run": {"result": finder or "skipped", "outputs": {"run": run} if run is not None else {}}}
        return {"github": {"event_name": "pull_request", "event": event}, "needs": needs,
                "status": {"needs": [finder or "skipped"], "cancelled": cancelled}}

    def test_only_a_pull_request_with_the_full_ci_label_waits_for_the_finder_job(self):
        jobs = load("ci-full.yaml")["jobs"]
        finder, larger = jobs["earlier-run"], jobs["larger"]
        self.assertEqual("earlier-run", larger["needs"])
        # (finder's context, finder runs, larger's context after the finder, larger runs)
        cases = {
            "opened without the label": (self.context("opened"), False, self.context("opened"), True),
            "marked ready without the label": (self.context("ready_for_review"), False, self.context("ready_for_review"), True),
            "opened with the label": (self.context("opened", labels=["full-ci"]), True,
                                      self.context("opened", labels=["full-ci"], finder="success", run="true"), True),
            "label added, no earlier run": (self.context("labeled", labels=["full-ci"], label="full-ci"), True,
                                            self.context("labeled", labels=["full-ci"], label="full-ci", finder="success", run="true"), True),
            "label added, an earlier run covers the merge": (
                self.context("labeled", labels=["full-ci"], label="full-ci"), True,
                self.context("labeled", labels=["full-ci"], label="full-ci", finder="success", run="false"), False),
            "label added, the finder failed, so the tests run": (
                self.context("labeled", labels=["full-ci"], label="full-ci"), True,
                self.context("labeled", labels=["full-ci"], label="full-ci", finder="failure"), True),
            "another label added": (self.context("labeled", labels=["full-ci", "docs"], label="docs"), False,
                                    self.context("labeled", labels=["full-ci", "docs"], label="docs"), False),
            "a draft": (self.context("opened", draft=True), False, self.context("opened", draft=True), False),
            "a draft with the label": (self.context("labeled", labels=["full-ci"], label="full-ci", draft=True), False,
                                       self.context("labeled", labels=["full-ci"], label="full-ci", draft=True), False),
            "the run was cancelled before the larger tests": (self.context("opened"), False,
                                                              self.context("opened", finder="cancelled", cancelled=True), False),
        }

        def runs(job, context):
            condition = job["if"].strip().removeprefix("${{").removesuffix("}}")
            if not any(f"{name}(" in condition for name in STATUS_FUNCTIONS):
                condition = f"success() && ({condition})"  # GitHub adds success() to an `if` with no status function
            return truthy(Expression(condition, context).evaluate())

        for name, (before, finds, after, tests) in cases.items():
            with self.subTest(name):
                self.assertIs(finds, runs(finder, dict(before, status={"needs": [], "cancelled": False})))  # it needs no job
                self.assertIs(tests, runs(larger, after))


if __name__ == "__main__":
    unittest.main()
