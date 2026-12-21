#!/usr/bin/env bash
# Holds .github/scripts/ci-route.sh and the job conditions of .github/workflows/ci.yaml to each
# other. One case per route and per refusal, each an event fixture (event, ref, actor, inputs):
# the case runs the real ci-route.sh, and evaluates every job's `if:` in the real ci.yaml over the
# same fixture with the shared evaluator, .github/scripts/workflow_expressions.py, following each
# job's needs (a job that needs `targets` starts only where `targets` succeeded, unless its `if:`
# says otherwise). It asserts that the jobs the conditions start are exactly the route's jobs, and
# that a refusal fails the script and starts no work job. selection-report sends targets' selection
# snapshot to Dispatch on a merge bot staging push or a pull request whose gate decided check.
# The fixture's context holds the event fields, the run attempt and the gate's outputs as the
# case's decision writes them (none off a pull request, where the gate is skipped), so a job
# condition that read anything else (targets' outputs among them) would be unresolved here and
# fail. Broken copies of ci.yaml are the
# negative controls. The verdict step of ci-ok is run over fixtures of its needs, too, a merge
# group's re-run attempt is held to run its checks as attempt 1 does, ci-ok's refusal of the merge
# bot's re-run attempt is evaluated over
# every case, ci-ok's own `if:` and each leg's evidence, upload and verdict steps run after a
# failure and on no cancelled run, every job of ci.yaml is in ci-ok's needs or exempt by name,
# with why, and no job of any workflow but ci.yaml's ci-ok has a plain name `ci-ok` or `ci-ok (…`,
# the job id `ci-ok` with no name, or a name expression that holds `ci-ok`. A pull request's run
# whose gate decides check starts the cheap checks: gate, targets, pr-title, build, every test job,
# selection-report and ci-ok; one whose gate decides held or stale starts no build, no test job and
# no selection-report, and the judge
# fails its plain ci-ok, or a hold over no pass posts the gate's name of its own for it; a draft's
# starts gate, pr-title and ci-ok alone. A merge group, the train and the merge bot's staging push
# start every test job and no build. A planning fault, targets planted failed or skipped on each
# route whose ci-ok judges the run (merge groups, the merge bot's staging push, a pull request
# whose gate decides check, the scheduled run, a full dispatch of main and the train, and their
# re-run, daily and pull-request event variants), starts no build and no test job and starts a
# ci-ok whose verdict fails naming targets; on a named or release dispatch, which starts no ci-ok,
# it starts no build or test job, a failed targets fails the run, and targets' own `if:` starts it,
# so no run there has every job skipped, a pass. The same fixtures prove exactly one graph-check
# invocation per admitted route with a test job or a release: build leg 1 on a checked pull
# request, which also fetches the history and sets up the Go and Bazel they read; test-arm64 leg 1
# on group, full and named test-arm64; and targets on release and other named jobs. Drafts, held
# and stale pull requests' runs and refused routes invoke none.
# Each test job's matrix is the legs targets writes (its `legs` output), and the build job's its
# build legs (`build-legs`), each read by strategy.matrix alone; each build leg builds the part
# targets packed for it. The jobs each route starts with every test job and build at its most legs
# (ci-targets/targets.py's JOBS and BUILD_MAX_LEGS) are held to recorded numbers, so a change that
# starts more jobs is seen. A leg that ci-leg.sh restores marks empty=true (an empty part whose
# entry says no docker) runs only the leg's own steps, and off a pull request leg 1 of test-arm64
# the graph checks' setup and the checks too, whatever restores' docker says; a leg with
# empty=false runs its setup, and the check of the test Docker's contract exactly where docker is
# true, in test-arm64 and test-x86_64 alone. The merge bot's staging push, a push of its
# automation/merge-bot/ branch, takes the group route, posts private-names on its first attempt,
# and is never cancelled; a push
# of any other branch is refused. On every route that writes a manifest, the test jobs the
# conditions start are exactly the jobs the readers of a run's evidence owe artifacts by: the
# manifest's `started` jobs (ci-targets/targets.py's started_jobs), and none on a pull request
# whose gate decided anything but check (leg_selection.py's GATE_TESTED).
# Pull-request fixtures also hold the quality producer and its setup, wait and artifact to
# pr-title, independently of the text check's draft eligibility and verdict.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" <<'PY'
import functools
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

SCRIPTS = Path(sys.argv[1])
sys.path.insert(0, str(SCRIPTS))
from workflow_expressions import (Evaluator, Refused, Unknown, evaluated_env, expression_of,  # noqa: E402
                                  interpolate, resolved_matrix, runs, truthy, workflow_inputs)

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser"}
# Every job of ci.yaml but private-names and daily-report, which keep conditions of their own.
# selection-report sends the selection on a checked pull request or an opted-in staging push.
EVERY_JOB = WORK_JOBS | {"gate", "targets", "pr-title", "build", "selection-report", "ci-ok"}
# The jobs of EVERY_JOB that ci-ok needs: all but itself and selection-report, which the verdict
# exempts (Shape.VERDICT_EXEMPT).
CI_OK_NEEDS = EVERY_JOB - {"ci-ok", "selection-report"}
# build starts on a pull request alone. An opted-in staging push adds selection-report.
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB - {"build", "selection-report"},
              "full": EVERY_JOB - {"build", "selection-report"}, "release": {"targets", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
TEST_JOBS = ("test-arm64", "test-x86_64", "test-browser")
# The jobs whose `if:` opens with the gate's decision (Shape.GATE), so that a pull request's run its
# gate did not decide check starts none of them: the test jobs, and selection-report, which reads no
# other job output.
GATED_JOBS = (*TEST_JOBS, "selection-report")


def targets_module():
    spec = importlib.util.spec_from_file_location("ci_targets", SCRIPTS / "ci-targets/targets.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def gate_module():
    spec = importlib.util.spec_from_file_location("ci_gate", SCRIPTS / "ci-targets/gate.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


GATE = gate_module()
# The gate's decisions on which a run started its selection's test jobs, as the readers of a run's
# evidence read them (.github/scripts/leg_selection.py).
from leg_selection import GATE_TESTED  # noqa: E402


# Each matrix job's most legs, read from targets.py, the one place they are written: each test
# job's (JOBS) and the build job's (BUILD_MAX_LEGS).
TARGETS = targets_module()
MOST = {**{job: most for job, (_, most) in TARGETS.JOBS.items()}, "build": TARGETS.BUILD_MAX_LEGS}
MERGE_BOT_PREFIX = "refs/heads/automation/merge-bot/"
STAGING_REF = f"{MERGE_BOT_PREFIX}0193b6c4-1111-7000-8000-000000000001/1"
RUN_ID = "46000000001"
GRAPH_COMMAND = '.github/scripts/graph-checks.sh --execution "$RUNNER_TEMP/ci-targets/ci-executed.json"'
# The `if:` of the graph checks' step in test-arm64 (leg 1, off a pull request) and in build (leg 1),
# which the broken copies move and widen.
ARM_GRAPH_HELD = "steps.held.outcome != 'failure' && steps.held-test.outcome != 'failure'"
ARM_GRAPH_IF = f"${{{{ !cancelled() && github.event_name != 'pull_request' && matrix.leg == 1 && {ARM_GRAPH_HELD} }}}}"
BUILD_GRAPH_IF = "${{ !cancelled() && matrix.leg == 1 }}"
# ALL's clause for the train, as each job of ci.yaml writes it, which the broken copies take out.
TRAIN_CLAUSE = ("(startsWith(github.ref, 'refs/heads/force-march/') && (github.triggering_actor == 'sjawhar' "
                "|| github.triggering_actor == 'sjawhar-agent[bot]'))")
# private-names' condition, which the broken copies narrow and widen.
PRIVATE_NAMES_IF = ("    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && "
                    "github.run_attempt == '1')) || github.event_name == 'schedule'")
# The gate's clause of each test job's `if:`, which on a pull request starts the job only where the
# gate decided check, and the end of build's, which starts it there alone; the broken copies take
# them out.
DECIDED = "(github.event_name != 'pull_request' || needs.gate.outputs.decision == 'check') && "
BUILD_DECIDED = "github.event_name == 'pull_request' && needs.gate.outputs.decision == 'check' }}"
SELECTION_DECIDED = DECIDED
SELECTION_EVENT = "(github.event_name == 'pull_request' || (github.event_name == 'push' && vars.DISPATCH_STAGING_MEMBERS == 'true'))"
SELECTION_TAIL = SELECTION_DECIDED + SELECTION_EVENT + " }}"


def job_head(job):
    """A test job of ci.yaml from its key to its `if:`'s dispatch clause, which the file holds once."""
    return f"  {job}:\n    needs: [gate, targets]\n    if: ${{{{ !cancelled() && needs.targets.result == 'success' && {DECIDED}("


def legs_needs(counts):
    """The needs context of a job after targets: targets succeeded and wrote each test job's legs
    (`legs`) and the build job's (`build-legs`), each 1 to its count in counts; one build leg where
    counts names none, as for a change that reaches few targets."""
    legs = {job: list(range(1, count + 1)) for job, count in counts.items() if job != "build"}
    build = list(range(1, counts.get("build", 1) + 1))
    return {"targets": {"result": "success", "outputs": {"legs": json.dumps(legs), "build-legs": json.dumps(build)}}}


def load(text):
    # libyaml's safe loader where the host's PyYAML has it: the suite parses ci.yaml about 170 times,
    # and libyaml parses it about ten times as fast as the pure-Python loader, into the same objects.
    return yaml.load(text, Loader=getattr(yaml, "CSafeLoader", yaml.SafeLoader))


def mutate(*replacements):
    text = CI_TEXT
    for old, new in replacements:
        if text.count(old) != 1:
            raise AssertionError(f"expected one match for {old!r}, found {text.count(old)}")
        text = text.replace(old, new, 1)
    return load(text)


def dispatch_inputs(document, event, given):
    triggers = document.get("on", document.get(True)) or {}
    declared = (triggers.get("workflow_dispatch") or {}).get("inputs") or {}
    if event != "workflow_dispatch":
        return {str(name): None for name in declared}
    defaults = {"boolean": False, "string": "", "choice": ""}
    values = {str(name): spec.get("default", defaults.get(spec.get("type"), "")) for name, spec in declared.items()}
    unknown = set(given or {}) - set(values)
    if unknown:
        raise AssertionError(f"a fixture gives inputs ci.yaml does not declare: {sorted(unknown)}")
    values.update(given or {})
    return values


HELD = "merge-window:held"
HEAD_SHA = "d" * 40


class Case:
    def __init__(self, name, event, ref, *, actor="someone", inputs=None, draft=False, attempt="1",
                 route=None, job=None, refusal=None, action=None, label=None, decision=None, group_members=False):
        self.name, self.event, self.ref, self.actor = name, event, ref, actor
        self.inputs, self.draft, self.attempt = inputs or {}, draft, attempt
        self.route, self.job, self.refusal = route, job, refusal
        self.group_members = "true" if group_members else ""
        # A pull request's event action, synchronize where a case names none, and the label of a
        # labeled or unlabeled event.
        self.action = action or ("synchronize" if event == "pull_request" else None)
        self.label = label
        # The gate's decision on a pull request (gate.py's decide_run): a draft's is draft, and
        # every other case's check unless it names held or stale. Off a pull request the gate is
        # skipped and decides nothing.
        self.decision = (decision or ("draft" if draft else "check")) if event == "pull_request" else None

    def gate_outputs(self):
        """The gate job's outputs as this case's decision writes them, the check named as gate.py
        names it (a hold's as over a standing pass); none off a pull request, where the gate is
        skipped and GitHub reads each output as empty."""
        if self.decision is None:
            return {}
        check = GATE.NOT_TESTED["draft"] if self.decision == "draft" else GATE.CHECK
        return {"decision": self.decision, "check": check, "why": f"the gate decided {self.decision}"}

    @property
    def bot(self):
        """The merge bot's staging push that ci-route.sh admits: the group route on its branch."""
        return self.event == "push" and self.route == "group" and self.ref.startswith(MERGE_BOT_PREFIX)

    def context(self, document):
        # The event fields alone: a job `if:` that reads any other context is unresolved.
        pull = self.event == "pull_request"
        return {"github": {"event_name": self.event, "ref": self.ref, "triggering_actor": self.actor,
                           "run_attempt": self.attempt, "run_id": RUN_ID, "sha": "c" * 40,
                           "event": {"action": self.action,
                                     "label": {"name": self.label},
                                     "pull_request": {"draft": self.draft if pull else None,
                                                      "number": 42 if pull else None,
                                                      "head": {"sha": HEAD_SHA if pull else None}}}},
                "vars": {"DISPATCH_STAGING_MEMBERS": self.group_members},
                "inputs": dispatch_inputs(document, self.event, self.inputs)}

    def environment(self):
        return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
                "GITHUB_REF": self.ref, "GITHUB_TRIGGERING_ACTOR": self.actor, "GITHUB_RUN_ATTEMPT": self.attempt,
                "DISPATCH_STAGING_MEMBERS": self.group_members}

    def run_route(self, document):
        """The real ci-route.sh, with the env ci.yaml's route step gives it over this fixture, so a
        copy whose step drops an input it needs routes the run wrongly here too."""
        validator = next(step for step in document["jobs"]["targets"]["steps"]
                         if "ci-route.sh" in str(step.get("run", "")))
        env = {**self.environment(), **evaluated_env(validator, Evaluator(self.context(document)))}
        return subprocess.run(["bash", str(ROUTE)], env=env, capture_output=True, text=True)


def needs_of(job):
    needs = job.get("needs") or []
    return [needs] if isinstance(needs, str) else list(needs)


def targets_outputs(document):
    """targets' outputs as a job that needs it reads them: every one unresolved, so a condition
    that read one fails here."""
    return {name: Unknown(f"needs.targets.outputs.{name} is no event field") for name in document["jobs"]["targets"]["outputs"]}


def run_needs(case, counts):
    """The needs context of a job after gate and targets: targets' legs at counts (legs_needs), and
    the gate's outputs as the case's decision writes them, none where the gate is skipped."""
    needs = legs_needs(counts)
    outputs = case.gate_outputs()
    needs["gate"] = {"result": "success" if outputs else "skipped", "outputs": outputs}
    return needs


def started(document, case, refused, gate=None, planted=None):
    """Each job's result as the run would leave it: a job starts where its needs and its `if:` let
    it, and `targets` fails on a refused route; every other job that starts succeeds. gate is the
    gate job's outputs as the run's gate wrote them, the case's decision's where none is given; a
    skipped gate wrote none. planted maps a job to the result it ends with whatever its `if:` says:
    a planning fault, targets failed or skipped. As GitHub does, a job with no status function in
    its `if:` reads success() over every job up its needs chain, not its direct needs alone, so a
    job skipped anywhere up the chain skips it too."""
    planted = planted or {}
    results, ancestors = {}, {}
    for name, job in document["jobs"].items():
        ancestors[name] = set(needs_of(job)).union(*(ancestors[need] for need in needs_of(job)))
        chain = [results[ancestor] for ancestor in ancestors[name]]
        written = case.gate_outputs() if gate is None else gate
        needs = {need: {"result": results[need],
                        "outputs": ({} if results[need] == "skipped" else written) if need == "gate"
                        else targets_outputs(document) if need == "targets" else {}}
                 for need in needs_of(job)}
        context = {**case.context(document), "needs": needs}
        text = job.get("if")
        expression = expression_of(text) if isinstance(text, str) else None
        condition = expression if expression is not None else (text if isinstance(text, str) else "")
        if text is None or not STATUS.search(condition):
            go = all(result == "success" for result in chain) and runs(job, Evaluator(context), name)
        else:
            evaluator = Evaluator(context, failure=any(result == "failure" for result in chain))
            evaluator.status["success"] = all(result == "success" for result in chain)
            go = runs(job, evaluator, name)
        results[name] = planted.get(name) or (
            "skipped" if not go else ("failure" if name == "targets" and refused else "success"))
    return results


def job_rows(job, context, where):
    """A job's matrix rows over the context; a job with no matrix is one row."""
    rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
    if unresolved:
        raise AssertionError(f"{where}: the matrix reads what the fixture does not hold: {unresolved}")
    return rows


def started_jobs(document, case, counts):
    """How many jobs the run starts, with each test job at counts' legs: one for each matrix row of
    each job that starts."""
    results = started(document, case, case.refusal is not None)
    context = {**case.context(document), "needs": legs_needs(counts)}
    total = 0
    for name, job in document["jobs"].items():
        if results[name] == "skipped":
            continue
        total += len(job_rows(job, context, name))
    return total


CASES = [
    Case("pull request", "pull_request", "refs/pull/42/merge", route="pull_request"),
    Case("draft pull request", "pull_request", "refs/pull/42/merge", draft=True, route="pull_request"),
    Case("pull request opened", "pull_request", "refs/pull/42/merge", action="opened", route="pull_request"),
    Case("pull request ready for review", "pull_request", "refs/pull/42/merge", action="ready_for_review",
         route="pull_request"),
    # The merge window's label holds the pull request (dispatch://INFRA-7964/spec#b-r-ci-gate): a
    # run of its labeled event, where the gate decides held, starts gate, targets, pr-title and
    # ci-ok, and no build and no test job; a run of its unlabeled event, and of any other label's
    # event, checks the head again, as a push run does; a draft's starts no targets.
    Case(f"pull request labeled {HELD}", "pull_request", "refs/pull/42/merge", action="labeled", label=HELD,
         route="pull_request", decision="held"),
    Case(f"pull request unlabeled {HELD}", "pull_request", "refs/pull/42/merge", action="unlabeled", label=HELD,
         route="pull_request"),
    *[Case(f"pull request {action} another label", "pull_request", "refs/pull/42/merge", action=action,
           label="ci-refresh", route="pull_request") for action in ("labeled", "unlabeled")],
    Case("draft pull request labeled another label", "pull_request", "refs/pull/42/merge", draft=True,
         action="labeled", label="ci-refresh", route="pull_request"),
    # A run of an older head, where the gate decides stale: no build and no test job either.
    Case("pull request of an older head", "pull_request", "refs/pull/42/merge", route="pull_request",
         decision="stale"),
    Case("merge group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", route="group"),
    Case("merge group re-run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", attempt="2",
         route="group"),
    Case("train by sjawhar", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar", route="group"),
    Case("train re-run by sjawhar-agent[bot]", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="sjawhar-agent[bot]", attempt="2", route="group"),
    Case("schedule", "schedule", "refs/heads/main", route="full"),
    Case("train with daily-comparison", "workflow_dispatch", "refs/heads/force-march/daily-1",
         actor="sjawhar-agent[bot]", inputs={"daily-comparison": True}, route="group"),
    Case("named test-arm64 with daily-comparison", "workflow_dispatch", "refs/heads/feature",
         inputs={"job": "test-arm64", "daily-comparison": True}, route="named", job="test-arm64"),
    Case("bypass check's dispatch of main", "workflow_dispatch", "refs/heads/main",
         inputs={"migration-base": "1" * 40}, route="full"),
    Case("release at a tag", "workflow_dispatch", "refs/tags/legion-envoy-v1.2.3",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, route="release"),
    Case("release on a branch", "workflow_dispatch", "refs/heads/feature",
         inputs={"two-builds-previous": "2" * 40}, route="release"),
    *[Case(f"named {job} on a branch", "workflow_dispatch", "refs/heads/feature",
           inputs={"job": job, "fresh": True}, route="named", job=job) for job in sorted(WORK_JOBS)],
    Case("named job on main", "workflow_dispatch", "refs/heads/main", inputs={"job": "test-browser"},
         route="named", job="test-browser"),
    Case("named job on a force-march ref by another actor", "workflow_dispatch", "refs/heads/force-march/x",
         actor="someone", inputs={"job": "test-x86_64"}, route="named", job="test-x86_64"),
    Case("dispatch off main naming nothing", "workflow_dispatch", "refs/heads/feature",
         refusal="must name a job (one of"),
    Case("unknown job off main", "workflow_dispatch", "refs/heads/feature", inputs={"job": "lint"},
         refusal="job 'lint' is no job a dispatch can name"),
    Case("unknown job on main", "workflow_dispatch", "refs/heads/main", inputs={"job": "ci-ok"},
         refusal="job 'ci-ok' is no job a dispatch can name"),
    Case("two-builds-previous on main", "workflow_dispatch", "refs/heads/main",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, refusal="not on refs/heads/main"),
    Case("two-builds-previous beside a job", "workflow_dispatch", "refs/heads/feature",
         inputs={"job": "test-x86_64", "two-builds-previous": "legion-envoy-v1.2.2"}, refusal="without job 'test-x86_64'"),
    Case("two-builds-previous on the train", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, refusal="cannot ride the train"),
    Case("a job on the train", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar",
         inputs={"job": "test-arm64"}, refusal="is the train, which starts every job"),
    Case("test-browser on the train", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar",
         inputs={"job": "test-browser"}, refusal="is the train, which starts every job"),
    Case("force-march by another actor naming nothing", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", refusal="who does not drive the train, must name a job"),
    Case("force-march by another actor with a release", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", inputs={"two-builds-previous": "legion-envoy-v1.2.2"},
         refusal="who does not drive the train, must name a job"),
    Case("main spelled in another case", "workflow_dispatch", "refs/heads/Main", refusal="which is not refs/heads/main"),
    Case("train prefix in another case", "workflow_dispatch", "refs/heads/Force-March/t", actor="sjawhar",
         refusal="which is not refs/heads/main"),
    Case("an event ci.yaml does not run on", "workflow_run", "refs/heads/main", refusal="not on workflow_run"),
    # The merge bot's staging push: its numbered branch, which ci.yaml's push trigger names alone.
    Case("merge bot staging push", "push", STAGING_REF, actor="legion-implementer[bot]", route="group"),
    Case("merge bot staging push with member reports", "push", STAGING_REF, actor="legion-implementer[bot]",
         route="group", group_members=True),
    Case("merge bot staging push re-run", "push", STAGING_REF, actor="legion-implementer[bot]", attempt="2",
         route="group"),
    # ci-route.sh and every job's condition read the bot's prefix alone: a push with an id in upper
    # case after it, or with no id, is the bot's staging push too.
    Case("merge bot staging push of an upper-case id", "push",
         MERGE_BOT_PREFIX + STAGING_REF.removeprefix(MERGE_BOT_PREFIX).upper(), actor="legion-implementer[bot]",
         route="group"),
    Case("merge bot staging push with no id", "push", f"{MERGE_BOT_PREFIX}1", actor="legion-implementer[bot]",
         route="group"),
    # A push of any other branch, which the trigger does not name: ci-route.sh refuses it as well.
    Case("a push of main", "push", "refs/heads/main", refusal="not of refs/heads/main"),
    Case("a push of a merge group's branch", "push", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}",
         refusal="alone, not of refs/heads/gh-readonly-queue/main/"),
]

# The planning faults, targets failed or skipped, on each route whose ci-ok starts and judges the
# run, and so whose build and test jobs must not start: a merge group, the merge bot's staging
# push, a pull request whose gate decides check, the scheduled run, a full dispatch of main and the
# train (a force-march dispatch that names no job), each the fixture of a case above. A named or
# release dispatch starts no ci-ok.
PLANNING_FAULTS = [(name, targets) for name in ("merge group", "merge bot staging push", "pull request", "schedule",
                                                "bypass check's dispatch of main", "train by sjawhar")
                   for targets in ("failure", "skipped")]

# The variants of PLANNING_FAULTS' fixtures, which reach the build and test jobs and ci-ok through
# the same branch of each `if:`: a merge group's and the merge bot's re-run attempts, the bot's
# pushes of an upper-case id or of none, the train's re-run and its run with daily-comparison, and
# a pull request's other push and label events whose gate decides check. A run whose gate decides
# held or stale is planted nowhere: it starts no build and no test job whatever targets did, and
# ci-ok judges the decision before any job.
PLANNING_FAULT_VARIANTS = [(name, targets) for name in (
    "merge group re-run", "merge bot staging push re-run", "merge bot staging push of an upper-case id",
    "merge bot staging push with member reports", "merge bot staging push with no id",
    "train re-run by sjawhar-agent[bot]",
    "train with daily-comparison", "pull request opened", "pull request ready for review",
    f"pull request unlabeled {HELD}", "pull request labeled another label", "pull request unlabeled another label")
    for targets in ("failure", "skipped")]
# The admitted routes whose ci-ok does not start, each the fixture of a case above: every named
# dispatch and both releases. After a planning fault no build or test job may start. A failed
# targets fails the run; a run whose every job skipped concludes skipped, which GitHub counts as a
# pass, so targets' own `if:` must start it on each of them, and only a planted skip reaches that
# run.
UNJUDGED_FAULTS = [(name, targets) for name in (
    "named test-arm64 on a branch", "named test-browser on a branch", "named test-x86_64 on a branch",
    "named job on main", "named job on a force-march ref by another actor", "named test-arm64 with daily-comparison",
    "release at a tag", "release on a branch")
    for targets in ("failure", "skipped")]


def unguarded(job, branch):
    """ci.yaml with one branch of `job`'s `if:` (` || <condition>`, one way the job starts) outside
    the job's `needs.targets.result == 'success'`, which still guards every other branch: so the
    job starts on that branch whatever targets did."""
    document = load(CI_TEXT)
    condition = document["jobs"][job]["if"]
    guard, routes = "needs.targets.result == 'success' && ", "needs.gate.outputs.decision == 'check') && ("
    for part in (guard, routes, branch):
        if condition.count(part) != 1:
            raise AssertionError(f"{job}'s if: holds {part!r} {condition.count(part)} times, not once")
    condition = condition.replace(guard, "").replace(branch, "").replace(routes, routes + guard + "(")
    document["jobs"][job]["if"] = condition.removesuffix(") }}") + ")" + branch + ") }}"
    return document


def mismatches(document, case):
    """What the run would start that the route does not admit, or the reverse, as text lines."""
    faults = []
    result = case.run_route(document)
    refused = case.refusal is not None
    if refused:
        if result.returncode == 0:
            faults.append(f"ci-route.sh admitted it as {result.stdout.strip()!r}")
        elif f"::error::" not in result.stderr or case.refusal not in result.stderr:
            faults.append(f"ci-route.sh's refusal does not say {case.refusal!r}: {result.stderr.strip()}")
    elif result.returncode != 0 or result.stdout != f"{case.route}\n":
        faults.append(f"ci-route.sh printed {result.stdout!r}, exit {result.returncode}, not {case.route!r}: "
                      f"{result.stderr.strip()}")
    results = started(document, case, refused)
    begun = {name for name, outcome in results.items() if outcome != "skipped"}
    if refused:
        if begun & WORK_JOBS:
            faults.append(f"a refused route starts work jobs {sorted(begun & WORK_JOBS)}")
        return faults
    want = set(ROUTE_JOBS.get(case.route) or {"targets", case.job}) - {"pr-title"}
    # The gate starts on every pull_request run, a draft's too, and on no other event.
    if case.event != "pull_request":
        want.discard("gate")
    if case.bot and case.group_members == "true":
        want.add("selection-report")
    # On a pull request the gate's check alone starts build, the test jobs and selection-report:
    # held and stale start none of them, and a draft starts no targets either.
    if case.event == "pull_request" and case.decision != "check":
        want -= WORK_JOBS | {"build", "selection-report"}
    if case.event == "pull_request" and case.draft:
        want = {"gate", "ci-ok"}
    # pr-title runs on every event but a dispatch, where none of its steps checks anything, and the
    # merge bot's staging push, which no pull request's text is the change of, so a release or named
    # dispatch starts only its route's jobs. It admits drafts for their quality report; its text
    # check has its own step condition.
    if case.event not in ("workflow_dispatch", "push"):
        want.add("pr-title")
    # private-names keeps its own condition too: every attempt of a merge group, the merge bot's
    # staging push's first attempt, and the scheduled run.
    if case.event == "merge_group" or (case.event == "push" and case.attempt == "1") or case.event == "schedule":
        want.add("private-names")
    if case.event == "schedule" or case.inputs.get("daily-comparison"):
        want.add("daily-report")
    if begun != want:
        faults.append(f"the conditions start {sorted(begun)}, the route {case.route} starts {sorted(want)}")
    return faults


class Routes(unittest.TestCase):
    def test_every_case_agrees(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assertEqual(mismatches(document, case), [])

    def test_every_route_and_refusal_has_a_case(self):
        self.assertEqual({case.route for case in CASES if case.route}, {"pull_request", "group", "full", "release", "named"})
        self.assertEqual({case.job for case in CASES if case.route == "named"}, WORK_JOBS)
        self.assertGreaterEqual(sum(1 for case in CASES if case.refusal), 8)

    def test_ci_route_admits_only_the_jobs_the_cases_name(self):
        # The jobs ci-route.sh lets a dispatch name, read from its own refusal of one that names
        # none: exactly the jobs the named cases above run through ci.yaml, so a job ci.yaml no
        # longer has is refused, not admitted.
        case = next(case for case in CASES if case.name == "dispatch off main naming nothing")
        ran = case.run_route(load(CI_TEXT))
        named = re.search(r"must name a job \(one of ([^)]*)\)", ran.stderr)
        self.assertIsNotNone(named, ran.stderr)
        self.assertEqual(set(named.group(1).split()), WORK_JOBS)

    def manifest_faults(self, document, case, manifest_started):
        """Where the test jobs this case's `if:` conditions start and the jobs the readers of a
        run's evidence owe an artifact by differ, as text lines: the jobs the manifest says the
        route started (manifest_started, targets.py's started_jobs or a planted copy of it), and on a
        pull request whose gate decided anything but check none (.github/scripts/leg_selection.py)."""
        results = started(document, case, False)
        begun = sorted(job for job in TEST_JOBS if results[job] != "skipped")
        written = manifest_started(case.route, case.job or "") if case.decision in (None, *GATE_TESTED) else []
        return [] if begun == written else [f"the conditions start {begun}, the readers owe {written}"]

    def test_the_manifest_names_the_test_jobs_the_conditions_start(self):
        # A draft starts no targets job, so it writes no manifest; a refused route starts nothing.
        module = targets_module()
        document = load(CI_TEXT)
        written = [case for case in CASES if not case.refusal and not case.draft]
        self.assertEqual({case.route for case in written}, set(module.ROUTES))
        self.assertEqual({case.decision for case in written if case.event == "pull_request"}, {"check", "held", "stale"})
        for case in written:
            with self.subTest(case=case.name):
                self.assertEqual(self.manifest_faults(document, case, module.started_jobs), [])

    @staticmethod
    def targets_steps(document, case):
        """The names of the targets job's steps that run on this case, every step before succeeding."""
        context = {**case.context(document), "steps": {"route": {"outputs": {"route": case.route}},
                                                       "held": {"outcome": "success"}}}
        return [step.get("name") or step.get("uses") for step in document["jobs"]["targets"]["steps"]
                if runs(step, Evaluator(context), case.name)]

    @staticmethod
    def bazel_diff(document, case):
        """Whether targets' Set up Bazel installs bazel-diff on this case: WITH_BAZEL_DIFF as the
        composite action's setup step reads it, from the input ci.yaml passes it."""
        step = next(step for step in document["jobs"]["targets"]["steps"] if step.get("name") == "Set up Bazel")
        given = interpolate(step["with"].get("bazel-diff", ""), Evaluator(case.context(document)))
        action = load((REPO / step["uses"][2:] / "action.yml").read_text())
        inputs = {str(name): (spec or {}).get("default", "") for name, spec in action["inputs"].items()}
        setup = next(part for part in action["runs"]["steps"] if "WITH_BAZEL_DIFF" in (part.get("env") or {}))
        return evaluated_env({"env": {"WITH_BAZEL_DIFF": setup["env"]["WITH_BAZEL_DIFF"]}},
                             Evaluator({"inputs": {**inputs, "bazel-diff": given}}))["WITH_BAZEL_DIFF"] == "true"

    SELECT = SCRIPTS / "ci-targets/select.sh"

    @classmethod
    def selection_calls(cls, document, case, *, select=None, live=False):
        """The commands targets' select step runs on this case's route, each with its arguments
        (printf %q): the step's own run, which runs select.sh (select: a planted copy of its text),
        with stand-ins for bazel, impacted.sh, live-times.sh and targets.py that record their
        arguments, over a base of b's; live: the live-times.sh stand-in writes a table, as a fetch
        that found one does. $RUNNER_TEMP and $GITHUB_WORKSPACE stand for their directories."""
        step = next(step for step in document["jobs"]["targets"]["steps"]
                    if step.get("name") == "Select each leg's tests from the graph")
        with tempfile.TemporaryDirectory(prefix="ci-route-select-") as directory:
            root = Path(directory)
            runner, workspace = root / "runner", root / "workspace"
            (runner / "ci-targets").mkdir(parents=True)
            (runner / "route").write_text(f"{case.route}\n")
            (runner / "ci-targets/base.txt").write_text("b" * 40 + "\n")
            record = '#!/usr/bin/env bash\n{ printf %s "${0##*/}"; printf " %q" "$@"; echo; } >> "$CALLS"\n'
            for stand_in, text in (("bin/bazel", record), ("workspace/.github/scripts/ci-targets/impacted.sh", record),
                                   ("workspace/.github/scripts/ci-targets/targets.py", record),
                                   ("workspace/.github/scripts/ci-targets/live-times.sh",
                                    record + ('echo "{\\"targets\\": {}}" > "$2"\n' if live else "")),
                                   ("workspace/.github/scripts/ci-targets/select.sh",
                                    cls.SELECT.read_text() if select is None else select)):
                path = root / stand_in
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(text)
                path.chmod(0o755)
            # Check the real step before substituting fields the evaluator does not model.
            runner_bindings = {"GH_TOKEN": "${{ github.token }}", "CHECK_RUN_ID": "${{ job.check_run_id }}"}
            step_env = step.get("env") or {}
            for name, expression in runner_bindings.items():
                if step_env.get(name) != expression:
                    raise AssertionError(f"select step must bind {name} to {expression}, got {step_env.get(name)!r}")
            own = {**step, "env": {name: value for name, value in step_env.items() if name not in runner_bindings}}
            env = {**case.environment(), **evaluated_env(own, Evaluator(case.context(document))),
                   "GH_TOKEN": "fixture-token", "CHECK_RUN_ID": "97",
                   "PATH": f"{root / 'bin'}:{os.environ['PATH']}", "CALLS": str(root / "calls"),
                   "RUNNER_TEMP": str(runner), "GITHUB_WORKSPACE": str(workspace)}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], cwd=workspace, env=env,
                                 capture_output=True, text=True)
            if ran.returncode != 0:
                raise AssertionError(f"the select step failed: {ran.stdout}{ran.stderr}")
            calls = (root / "calls").read_text() if (root / "calls").exists() else ""
            return calls.replace(str(runner), "$RUNNER_TEMP").replace(str(workspace), "$GITHUB_WORKSPACE").splitlines()

    def test_a_pull_requests_targets_selects_the_impacted_tests(self):
        # On a pull request that is no draft, whatever its gate decides, targets checks the route,
        # warns about changelog fragments, sets up Bazel with its Go SDK as the host go and with
        # bazel-diff, lists the targets the change impacts against the base with impacted.sh,
        # fetches the live test times, selects from that list (the reached fast tests and the
        # targets build builds) and keeps the selection. A merge group's sets up Bazel without
        # bazel-diff and selects with no impacted list. Where the fetch found a live table, the
        # selection reads it (--times); where it found none, the checked-in table alone.
        document = load(CI_TEXT)
        selection = ["Set up Bazel", "Select each leg's tests from the graph", "Keep the selection for the legs and ci-ok"]
        bazel = next(step for step in document["jobs"]["targets"]["steps"] if step.get("name") == "Set up Bazel")
        self.assertEqual(bazel["with"].get("host-go"), "true")
        base, out = "b" * 40, "$RUNNER_TEMP/ci-targets"
        fetch = f"live-times.sh fetch {out}/live-times.json"
        impacted = [f"impacted.sh {base} {out}/impacted.txt",
                    "bazel run //tools/bazelci/cmd/ci-executed -- --workspace $GITHUB_WORKSPACE", fetch,
                    f"targets.py select --route pull_request --job '' --execution {out}/ci-executed.json "
                    f"--impacted {out}/impacted.txt --base {base} --out {out}"]
        pulls = [case for case in CASES if case.event == "pull_request" and not case.draft]
        self.assertEqual({case.decision for case in pulls}, {"check", "held", "stale"})
        for case in pulls:
            with self.subTest(case=case.name):
                ran = self.targets_steps(document, case)
                self.assertIn("Refuse a run no route admits", ran)
                self.assertIn("Warn about added changelog fragments", ran)
                self.assertEqual([part for part in selection if not any(step.startswith(part) for step in ran)], [])
                self.assertTrue(self.bazel_diff(document, case))
                self.assertEqual(self.selection_calls(document, case), impacted)
        group = next(case for case in CASES if case.name == "merge group")
        ran = self.targets_steps(document, group)
        self.assertEqual([part for part in selection if not any(step.startswith(part) for step in ran)], [])
        self.assertNotIn("Warn about added changelog fragments", ran)
        self.assertFalse(self.bazel_diff(document, group))
        group_select = f"targets.py select --route group --job '' --execution {out}/ci-executed.json"
        self.assertEqual(self.selection_calls(document, group), [impacted[1], fetch, f"{group_select} --out {out}"])
        self.assertEqual(self.selection_calls(document, group, live=True),
                         [impacted[1], fetch, f"{group_select} --times {out}/live-times.json --out {out}"])
        staging_off = next(case for case in CASES if case.name == "merge bot staging push")
        self.assertEqual(self.selection_calls(document, staging_off), [impacted[1], fetch, f"{group_select} --out {out}"])
        staging = next(case for case in CASES if case.name == "merge bot staging push with member reports")
        self.assertFalse(self.bazel_diff(document, staging))
        self.assertEqual(self.selection_calls(document, staging),
                         [impacted[1], fetch, f"{group_select} --base {base} --out {out}"])
        self.assertEqual(self.selection_calls(document, staging, live=True),
                         [impacted[1], fetch, f"{group_select} --base {base} --times {out}/live-times.json --out {out}"])
        # The controls: Set up Bazel without bazel-diff, a select step that lists no impacted
        # targets on a pull request, and one that passes no live table it fetched, are each named.
        pull = next(case for case in CASES if case.name == "pull request")
        self.assertFalse(self.bazel_diff(mutate(("bazel-diff: ${{ github.event_name == 'pull_request' }}",
                                                 "bazel-diff: ${{ github.event_name == 'merge_group' }}")), pull))
        text = self.SELECT.read_text()
        for planted in ('if [ "$route" = pull_request ]; then', 'times=(--times "$out/live-times.json")'):
            self.assertEqual(text.count(planted), 1, planted)
        skipped = text.replace('if [ "$route" = pull_request ]; then', 'if [ "$route" = group ]; then')
        self.assertEqual(self.selection_calls(document, pull, select=skipped),
                         [impacted[1], fetch, f"targets.py select --route pull_request --job '' --execution {out}/ci-executed.json "
                                              f"--out {out}"])
        unread = text.replace('times=(--times "$out/live-times.json")', 'times=()')
        self.assertNotIn("--times", " ".join(self.selection_calls(document, group, select=unread, live=True)))
        # The shell stand-ins must not hide a missing or misbound runner input.
        for name, expression in (("GH_TOKEN", "${{ github.token }}"), ("CHECK_RUN_ID", "${{ job.check_run_id }}")):
            for value in (None, "${{ github.event_name }}"):
                with self.subTest(runner_input=name, workflow_value=value):
                    changed = load(CI_TEXT)
                    select_step = next(step for step in changed["jobs"]["targets"]["steps"]
                                       if step.get("name") == "Select each leg's tests from the graph")
                    self.assertEqual(select_step["env"][name], expression)
                    if value is None:
                        del select_step["env"][name]
                    else:
                        select_step["env"][name] = value
                    with self.assertRaisesRegex(AssertionError, f"select step must bind {name} to"):
                        self.selection_calls(changed, pull)

    def test_a_manifest_or_a_condition_that_disagrees_is_caught(self):
        module = targets_module()
        cases = {case.name: case for case in CASES}
        # The controls: the real file and the real started_jobs agree on each case planted here.
        for name in ("named test-browser on a branch", "release at a tag", f"pull request labeled {HELD}"):
            self.assertEqual(self.manifest_faults(load(CI_TEXT), cases[name], module.started_jobs), [], name)
        # test-browser's condition forgets its named dispatch: the manifest still says it started.
        document = mutate(("|| inputs.job == 'test-browser') }}", ") }}"))
        self.assertEqual(self.manifest_faults(document, cases["named test-browser on a branch"], module.started_jobs),
                         ["the conditions start [], the readers owe ['test-browser']"])
        # started_jobs forgets that the release route starts test-x86_64 alone.
        self.assertEqual(self.manifest_faults(load(CI_TEXT), cases["release at a tag"],
                                              lambda route, named: sorted(module.JOBS)),
                         ["the conditions start ['test-x86_64'], the readers owe "
                          "['test-arm64', 'test-browser', 'test-x86_64']"])
        # test-x86_64 forgets the gate's decision: it starts on a held run, whose readers owe nothing.
        document = mutate((job_head("test-x86_64"), job_head("test-x86_64").replace(DECIDED, "")))
        self.assertEqual(self.manifest_faults(document, cases[f"pull request labeled {HELD}"], module.started_jobs),
                         ["the conditions start ['test-x86_64'], the readers owe []"])

    def graph_check_invocations(self, document, case, counts=MOST):
        """Evaluate admitted jobs and matrix rows, using the real validator step's outputs.

        Other steps succeed; only the validator runs, so the proof invokes no graph check.
        """
        results = started(document, case, case.refusal is not None)
        # Each test job's matrix is the legs targets wrote; by default every job at its most legs.
        context = {**case.context(document), "needs": legs_needs(counts)}
        validator = next(step for step in document["jobs"]["targets"]["steps"]
                         if "ci-route.sh" in str(step.get("run", "")))
        with tempfile.TemporaryDirectory(prefix="ci-route-graph-") as directory:
            output = Path(directory) / "outputs"
            env = {**case.environment(), **evaluated_env(validator, Evaluator(context)),
                   "RUNNER_TEMP": directory, "GITHUB_OUTPUT": str(output)}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", validator["run"]],
                                 cwd=REPO, env=env, capture_output=True, text=True)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines()) if output.exists() else {}
        # The run's checks that the queue still holds its group succeed, as every step but the
        # validator does here.
        held = {step: {"outcome": "success", "outputs": {}} for step in ("held", "held-test")}
        steps = {validator["id"]: {"outputs": outputs}, "held": held["held"]}
        invocations = []
        for name, job in document["jobs"].items():
            if results[name] == "skipped":
                continue
            rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
            self.assertEqual(unresolved, {}, name)
            for row in rows:
                evaluator = Evaluator({**context, "matrix": row, "steps": steps if name == "targets" else held},
                                      failure=name == "targets" and ran.returncode != 0)
                for step in job.get("steps") or []:
                    commands = [line.strip() for line in str(step.get("run", "")).splitlines()
                                if "graph-checks.sh" in line]
                    if not commands:
                        continue
                    condition = str(step.get("if", ""))
                    if not evaluator.status["success"] and not STATUS.search(condition):
                        continue
                    if runs(step, evaluator, f"{name} {row} graph checks"):
                        invocations.extend((name, row.get("leg"), command) for command in commands)
        return invocations

    def test_exactly_one_graph_check_runs_on_every_admitted_route(self):
        # build's leg 1 on a pull request the gate checks, off the test legs' path; test-arm64's
        # leg 1 on the group and full routes and a named test-arm64; targets on the release route
        # and the other named jobs. A draft's, a held and an older head's runs and refused routes
        # run none.
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                if case.refusal or case.event == "pull_request" and case.decision != "check":
                    expected = []
                elif case.event == "pull_request":
                    expected = [("build", 1, GRAPH_COMMAND)]
                elif case.route == "release" or (case.route == "named" and case.job != "test-arm64"):
                    expected = [("targets", None, GRAPH_COMMAND)]
                else:
                    expected = [("test-arm64", 1, GRAPH_COMMAND)]
                self.assertEqual(self.graph_check_invocations(document, case), expected)

    def test_a_checked_pull_request_starts_build_and_every_test_job(self):
        # A pull request whose gate decides check runs the cheap checks: gate, targets, pr-title,
        # build, whose leg 1 runs the graph checks, each test job at the legs its selection needs
        # (the reached fast tests), selection-report, and ci-ok. One whose gate decides held or
        # stale starts gate, targets, pr-title and ci-ok alone: no build, no leg, no Postgres or
        # NATS service, no graph check and no selection-report (dispatch://INFRA-6469/spec, R4).
        document = load(CI_TEXT)
        tiny = {job: 1 for job in TEST_JOBS}
        pulls = [case for case in CASES if case.event == "pull_request" and not case.draft]
        self.assertEqual(sorted(case.decision for case in pulls), ["check"] * 6 + ["held", "stale"])
        for case in pulls:
            with self.subTest(case=case.name):
                begun = {name for name, result in started(document, case, False).items() if result != "skipped"}
                if case.decision == "check":
                    self.assertEqual(begun, EVERY_JOB)
                    self.assertEqual(started_jobs(document, case, tiny), len(EVERY_JOB))
                    self.assertEqual(self.graph_check_invocations(document, case, tiny), [("build", 1, GRAPH_COMMAND)])
                else:
                    self.assertEqual(begun, {"gate", "targets", "pr-title", "ci-ok"})
                    self.assertEqual(started_jobs(document, case, MOST), 4)
                    self.assertEqual(self.graph_check_invocations(document, case, tiny), [])
        # The controls: test-arm64 without the gate's decision, as it was while a pull request's run
        # tested whatever the gate decided, starts its legs on a held run; build without it builds a
        # held head and runs the graph checks there; selection-report without it sends a held run's
        # selection; and test-arm64 and build that read the gate's earlier decision `test` start on
        # no checked run.
        held = next(case for case in CASES if case.name == f"pull request labeled {HELD}")
        pull = next(case for case in CASES if case.name == "pull request")
        broken = mutate((job_head("test-arm64"), job_head("test-arm64").replace(DECIDED, "")))
        self.assertEqual(started(broken, held, False)["test-arm64"], "success")
        broken = mutate((BUILD_DECIDED, "github.event_name == 'pull_request' }}"))
        self.assertEqual(started(broken, held, False)["build"], "success")
        self.assertEqual(self.graph_check_invocations(broken, held, tiny), [("build", 1, GRAPH_COMMAND)])
        ungated = mutate((SELECTION_TAIL, SELECTION_TAIL.removeprefix(SELECTION_DECIDED)))
        self.assertEqual(started(ungated, held, False)["selection-report"], "success")
        broken = mutate((job_head("test-arm64"), job_head("test-arm64").replace("'check'", "'test'")),
                        (BUILD_DECIDED, BUILD_DECIDED.replace("'check'", "'test'")))
        self.assertEqual({job: result for job, result in started(broken, pull, False).items() if job in ("build", "test-arm64")},
                         {"build": "skipped", "test-arm64": "skipped"})

    def test_a_merge_group_and_a_train_start_every_test_job(self):
        # The group route, a merge group, the train and the merge bot's staging push, tests the head
        # once, with every test job at the legs its selection needs, and no build: its legs build
        # what they test.
        document = load(CI_TEXT)
        groups = [case for case in CASES if case.route == "group" and not case.refusal]
        self.assertEqual({case.event for case in groups}, {"merge_group", "push", "workflow_dispatch"})
        for case in groups:
            with self.subTest(case=case.name):
                results = started(document, case, False)
                self.assertEqual({job for job in WORK_JOBS if results[job] == "success"}, WORK_JOBS)
                self.assertEqual(results["build"], "skipped")
                self.assertEqual(targets_module().started_jobs(case.route, ""), sorted(WORK_JOBS))
        # The control: test-arm64 without the clause that admits every run but a dispatch starts on
        # no merge group.
        group = next(case for case in CASES if case.name == "merge group")
        prefix = job_head("test-arm64")
        broken = mutate((prefix + "github.event_name != 'workflow_dispatch' || ", prefix))
        self.assertEqual(started(broken, group, False)["test-arm64"], "skipped")

    def test_missing_and_duplicate_graph_check_placements_are_caught(self):
        for job, leg, case_name in (("build", 1, "pull request"), ("test-arm64", 1, "merge group"),
                                    ("targets", None, "release at a tag")):
            case = next(case for case in CASES if case.name == case_name)
            invocation = (job, leg, GRAPH_COMMAND)
            self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case), [invocation])
            for mutation, expected in (("remove", []), ("duplicate", [invocation, invocation])):
                with self.subTest(job=job, mutation=mutation):
                    document = load(CI_TEXT)
                    steps = document["jobs"][job]["steps"]
                    step = next(step for step in steps if "graph-checks.sh" in str(step.get("run", "")))
                    if mutation == "remove":
                        steps.remove(step)
                    else:
                        steps.insert(steps.index(step) + 1, dict(step))
                    actual = self.graph_check_invocations(document, case)
                    self.assertEqual(actual, expected)
                    self.assertNotEqual(actual, [invocation])

    def test_broken_graph_check_gates_change_observable_invocations(self):
        arm = ("test-arm64", 1, GRAPH_COMMAND)
        build = ("build", 1, GRAPH_COMMAND)
        targets = ("targets", None, GRAPH_COMMAND)
        for label, replacements, case_name, expected, broken in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64') }}", ") }}")],
             "named test-arm64 on a branch", [arm], []),
            ("the leg gate omits only merge groups",
             [(ARM_GRAPH_IF, ARM_GRAPH_IF.replace(" }}", " && github.event_name != 'merge_group' }}"))],
             "merge group", [arm], []),
            ("the leg gate is removed",
             [(ARM_GRAPH_IF, f"${{{{ !cancelled() && {ARM_GRAPH_HELD} }}}}")],
             "merge group", [arm], [("test-arm64", leg, GRAPH_COMMAND) for leg in range(1, MOST["test-arm64"] + 1)]),
            ("test-arm64's leg 1 runs them on a pull request too, as before build ran them",
             [(ARM_GRAPH_IF, ARM_GRAPH_IF.replace("github.event_name != 'pull_request' && ", ""))],
             "pull request", [build], [build, arm]),
            ("build runs them on every leg",
             [(BUILD_GRAPH_IF, "${{ !cancelled() }}")],
             "pull request", [build], [("build", leg, GRAPH_COMMAND) for leg in range(1, MOST["build"] + 1)]),
            ("build runs them on no leg",
             [(BUILD_GRAPH_IF, "${{ !cancelled() && matrix.leg == 0 }}")],
             "pull request", [build], []),
            ("the targets gate is removed",
             [("        if: ${{ !cancelled() && steps.held.outcome != 'failure' && (steps.route.outputs.route == 'release' || "
               "(steps.route.outputs.route == 'named' && inputs.job != 'test-arm64')) }}\n", "")],
             "merge group", [arm], [targets, arm]),
            ("a second targets gate duplicates only release",
             [("      # Routes with no arm64 leg run the graph checks here; no job condition reads this step.\n",
               '      - name: Duplicate the graph checks on release\n'
               "        if: ${{ steps.route.outputs.route == 'release' }}\n"
               f'        run: {GRAPH_COMMAND}\n'
               "      # Routes with no arm64 leg run the graph checks here; no job condition reads this step.\n")],
             "release at a tag", [targets], [targets, targets]),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case), expected)
                actual = self.graph_check_invocations(mutate(*replacements), case)
                self.assertEqual(actual, broken)
                self.assertNotEqual(actual, expected)

    def test_broken_copies_are_caught(self):
        for label, replacements, case_name in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64') }}", ") }}")], "named test-arm64 on a branch"),
            ("test-x86_64 forgets the release",
             [("|| inputs.job == 'test-x86_64' || (inputs.two-builds-previous != '' && inputs.job == '')) }}",
               "|| inputs.job == 'test-x86_64') }}")], "release at a tag"),
            ("ci-ok without the train",
             [(f"|| {TRAIN_CLAUSE}) }}", ") }}")], "train by sjawhar"),
            ("pr-title on the merge bot's staging push",
             [("    if: github.event_name != 'workflow_dispatch' && github.event_name != 'push'\n",
               "    if: github.event_name != 'workflow_dispatch'\n")], "merge bot staging push"),
            ("private-names on a merge group's first attempt alone",
             [(PRIVATE_NAMES_IF, "    if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'")],
             "merge group re-run"),
            ("private-names on every attempt of the merge bot's push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' || github.event_name == 'push') || github.event_name == 'schedule'")],
             "merge bot staging push re-run"),
            ("private-names off the scheduled run",
             [(PRIVATE_NAMES_IF, "    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1'))")],
             "schedule"),
            ("private-names off the merge bot's staging push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group') || github.event_name == 'schedule'")],
             "merge bot staging push"),
            ("a test job that reads a job's output",
             [("|| inputs.job == 'test-arm64') }}", "|| inputs.job == 'test-arm64' || needs.targets.outputs.timeouts != '') }}")],
             "pull request"),
            ("build on a held head",
             [(BUILD_DECIDED, "github.event_name == 'pull_request' }}")], f"pull request labeled {HELD}"),
            ("test-browser on an older head",
             [(job_head("test-browser"), job_head("test-browser").replace(DECIDED, ""))], "pull request of an older head"),
            ("build on the gate's earlier decision",
             [(BUILD_DECIDED, BUILD_DECIDED.replace("'check'", "'test'"))], "pull request"),
            ("test-x86_64 on the gate's earlier decision",
             [(job_head("test-x86_64"), job_head("test-x86_64").replace("'check'", "'test'"))], "pull request opened"),
            ("selection-report on a merge group",
             [(SELECTION_TAIL, f"({SELECTION_DECIDED}{SELECTION_EVENT}) || github.event_name == 'merge_group' }}}}")],
             "merge group"),
            ("selection-report on a held head",
             [(SELECTION_TAIL, SELECTION_TAIL.removeprefix(SELECTION_DECIDED))],
             f"pull request labeled {HELD}"),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                # The control: the real file agrees on this case. A replacement that matches no
                # text fails here, in mutate, never as a fault the copy did not cause.
                self.assertEqual(mismatches(load(CI_TEXT), case), [], label)
                document = mutate(*replacements)
                try:
                    faults = mismatches(document, case)
                except Exception as error:  # an unresolved context is caught too
                    faults = [str(error)]
                self.assertNotEqual(faults, [], label)

    def test_the_graph_checks_run_on_a_leg_every_selection_starts(self):
        # A merge group whose arm64 class takes one leg still runs the graph checks, on leg 1, and
        # so does a pull request whose change fills one build leg, on build's leg 1 (targets writes
        # build-legs [1] at least); a gate on leg 3, as when every run took twelve legs, or on build
        # leg 2, would run them nowhere.
        tiny = {job: 1 for job in TEST_JOBS}
        for name, job, gate, broken_gate in (
                ("merge group", "test-arm64", ARM_GRAPH_IF, ARM_GRAPH_IF.replace("matrix.leg == 1", "matrix.leg == 3")),
                ("pull request", "build", BUILD_GRAPH_IF, BUILD_GRAPH_IF.replace("matrix.leg == 1", "matrix.leg == 2"))):
            case = next(case for case in CASES if case.name == name)
            with self.subTest(case=name):
                self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case, tiny), [(job, 1, GRAPH_COMMAND)])
                self.assertEqual(self.graph_check_invocations(mutate((gate, broken_gate)), case, tiny), [])

    def build_steps(self, document, leg):
        """The names of the steps build's leg runs on a checked pull request, every step before
        succeeding: an action step by its action, without its pin."""
        case = next(case for case in CASES if case.name == "pull request")
        evaluator = Evaluator({**case.context(document), "needs": run_needs(case, MOST), "matrix": {"leg": leg}})
        return [step.get("name") or str(step.get("uses", "")).split("@")[0] for step in document["jobs"]["build"]["steps"]
                if runs(step, evaluator, f"build leg {leg}")]

    def test_build_leg_1_sets_up_what_the_graph_checks_read(self):
        # The graph checks read HEAD's and main's history, the selection's ci-executed.json, the
        # host go (go list), which setup-bazel's host-go makes Bazel's Go SDK, and Bazel with its Go
        # environment, so build's leg 1 fetches the history, and every leg downloads the selection
        # and sets up Bazel before its build; only leg 1 fetches history and runs the checks.
        document = load(CI_TEXT)
        graph = "Check the graph, its inputs, the image triggers and the Go test name lists"
        history = "Fetch HEAD's and main's history, without their files"
        setup = ["Download this run's selection", "Set up Bazel"]
        leg1, leg2 = self.build_steps(document, 1), self.build_steps(document, 2)
        self.assertEqual([name for name in [history, *setup, graph] if name in leg1], [history, *setup, graph])
        self.assertLess(max(leg1.index(name) for name in [history, *setup]), leg1.index(graph))
        self.assertEqual([name for name in [history, graph] if name in leg2], [])
        self.assertEqual([name for name in setup if name in leg2], setup)
        bazel = next(step for step in document["jobs"]["build"]["steps"] if step.get("name") == "Set up Bazel")
        self.assertEqual(bazel["with"].get("export-go-env"), "true")
        self.assertEqual(bazel["with"].get("host-go"), "true")
        # The control: the history fetched on leg 2 leaves leg 1's checks with no history.
        broken = mutate(("      - name: " + history + "\n        if: matrix.leg == 1\n",
                         "      - name: " + history + "\n        if: matrix.leg == 2\n"))
        self.assertNotIn(history, self.build_steps(broken, 1))

    def test_browser_widened_to_every_dispatch_is_caught(self):
        # Each test job needs gate and targets alone, so on an x86 dispatch the browser job's own
        # condition decides whether it starts.
        case = next(case for case in CASES if case.name == "named test-x86_64 on a branch")
        document = load(CI_TEXT)
        self.assertEqual(mismatches(document, case), [])
        self.assertEqual(started(document, case, False)["test-browser"], "skipped")
        browser = document["jobs"]["test-browser"]
        old = "inputs.job == 'test-browser'"
        self.assertEqual(browser["if"].count(old), 1)
        browser["if"] = browser["if"].replace(old, "github.event_name == 'workflow_dispatch'")
        self.assertEqual(started(document, case, False)["test-browser"], "success")
        self.assertNotEqual(mismatches(document, case), [])

    def test_draft_targets_gate_is_required_without_excluding_other_routes(self):
        document = load(CI_TEXT)
        document["jobs"]["targets"].pop("if", None)
        draft = next(case for case in CASES if case.name == "draft pull request")
        self.assertNotEqual(mismatches(document, draft), [])
        for name in ("pull request", "merge group", "schedule"):
            case = next(case for case in CASES if case.name == name)
            self.assertEqual(mismatches(document, case), [])

    BROWSER_ROWS = ("./.github/actions/setup-bun", "Account for every browser target's rows")

    def browser_rows_faults(self, document):
        """Each admitted case whose ci-ok accounts for the browser rows (its setup-bun step and its
        rows step) where no browser leg ran, or does not where one ran, as (case, step, runs)."""
        faults = []
        for case in CASES:
            if case.refusal:
                continue
            results = started(document, case, False)
            if results["ci-ok"] == "skipped":
                continue
            evaluator = Evaluator({**case.context(document), "needs": run_needs(case, MOST)})
            leg = results["test-browser"] != "skipped"
            for step in document["jobs"]["ci-ok"]["steps"]:
                name = step.get("name") or step.get("uses", "").split("@")[0]
                if name in self.BROWSER_ROWS and runs(step, evaluator, name) != leg:
                    faults.append((case.name, name, not leg))
        return faults

    def test_browser_accounting_runs_where_a_browser_leg_ran(self):
        # ci-ok accounts for every browser target's rows on each run whose test-browser started: a
        # pull request whose gate decided check, a merge group, the train and the schedule. A draft's
        # run, and a held or stale head's, runs no browser leg, so it owes no row.
        document = load(CI_TEXT)
        self.assertEqual(self.browser_rows_faults(document), [])
        covered = {case.name for case in CASES if not case.refusal and started(document, case, False)["ci-ok"] != "skipped"}
        self.assertLessEqual({"pull request", "draft pull request", f"pull request labeled {HELD}", "pull request of an older head",
                              "merge group", "schedule"}, covered)
        # The controls: the rows step with no condition runs on a held head's run, which ran no
        # browser leg; under the old condition, no pull request's, it runs on no checked one.
        decided = "github.event_name != 'pull_request' || needs.gate.outputs.decision == 'check'"
        broken = load(CI_TEXT)
        rows = next(step for step in broken["jobs"]["ci-ok"]["steps"] if step.get("name") == self.BROWSER_ROWS[1])
        self.assertEqual(rows["if"], decided)
        rows.pop("if")
        self.assertIn((f"pull request labeled {HELD}", self.BROWSER_ROWS[1], True), self.browser_rows_faults(broken))
        rows["if"] = "github.event_name != 'pull_request'"
        self.assertIn(("pull request", self.BROWSER_ROWS[1], False), self.browser_rows_faults(broken))


def quality_kind(job, step):
    command = str(step.get("run", ""))
    action = str(step.get("uses", "")).split("@")[0]
    if "pr-title-check.sh" in command:
        return "title"
    if "quality-report-start.sh" in command:
        return "producer"
    if "harness-pool/quality" in command and " wait " in command:
        return "wait"
    if "provenance.json" in command:
        return "provenance"
    if action == "actions/upload-artifact" and (step.get("with") or {}).get("name") == "quality-report":
        return "upload"
    # The report's own native Go cache; the test legs restore go-envoy-test for their host-go tests.
    if job in {"targets", "pr-title"} and action == "actions/cache/restore" and \
            str((step.get("with") or {}).get("key", "")).startswith("go-envoy-"):
        return "restore"
    if job in {"targets", "pr-title"} and "bun install" in command:
        return "dependencies"
    if job in {"targets", "pr-title"} and action == "./.github/actions/setup-bun":
        return "setup-bun"
    if job == "pr-title":
        if "fetch-main-history.sh" in command:
            return "history"
        if "edited-migrations-base.sh" in command:
            return "base"
        if action == "actions/setup-go":
            return "setup-go"
        # The lint step that decides on a ready pull request.
        if "check-biome-tree.sh" in command:
            return "biome"
    return None


def walked_steps(document, case, name, *, failed=(), cancelled=False, variables=None):
    """Evaluate the real step conditions in order; only the named external operations fail.
    variables are the repository variables (vars) the run reads; None reads every one as unset."""
    results = started(document, case, case.refusal is not None)
    if results[name] == "skipped":
        return [], False
    history, active, failure = {}, [], False
    for index, step in enumerate(document["jobs"][name].get("steps") or []):
        evaluator = Evaluator({**case.context(document), "steps": history,
                               **({"vars": variables} if variables is not None else {})},
                              failure=failure, cancelled=cancelled)
        condition = str(step.get("if", ""))
        admitted = (evaluator.status["success"] or STATUS.search(condition)) and runs(
            step, evaluator, f"{name} step {index}")
        kind = quality_kind(name, step)
        if admitted:
            active.append((index, kind, step))
            refused = step.get("name") == "Refuse a re-run attempt of a merge-bot staging run"
            outcome = "failure" if kind in failed or refused else "success"
            # continue-on-error is a boolean or an expression, as GitHub reads it.
            spared = step.get("continue-on-error", False)
            if isinstance(spared, str):
                spared = truthy(interpolate(spared, evaluator))
            failure |= outcome == "failure" and spared is not True
        else:
            outcome = "skipped"
        if "id" in step:
            history[step["id"]] = {"outcome": outcome, "outputs": {}}
    return active, failure


class QualityReport(unittest.TestCase):
    REPORT = ["base", "setup-go", "restore", "setup-bun", "dependencies",
              "producer", "wait", "provenance", "upload"]
    # The lint step, which runs among the report's steps on a ready pull request alone, and alone of
    # them fails the job. ShellCheck decides in the legs (//.github/scripts:shellcheck_tree).
    LINT = ["biome"]
    READY = ["base", "setup-go", "restore", "setup-bun", "dependencies", *LINT,
             "producer", "wait", "provenance", "upload"]

    def trace(self, document, case, **kwargs):
        return [kind for _, kind, _ in walked_steps(document, case, "pr-title", **kwargs)[0] if kind]

    def test_report_off_uploads_no_artifact_and_unset_keeps_the_upload(self):
        # QUALITY_REPORT=off runs no report, so pr-title uploads no artifact, and
        # quality-report-post.yaml starts no posting job (QualityReportPost below).
        document = load(CI_TEXT)
        for name in ("pull request", "draft pull request"):
            case = next(case for case in CASES if case.name == name)
            text, report = ([], self.REPORT) if case.draft else (["title"], self.READY)
            with self.subTest(case=name, variables="off"):
                self.assertEqual(self.trace(document, case, variables={"QUALITY_REPORT": "off"}),
                                 ["history", *text, *[kind for kind in report if kind != "upload"]])
            for variables in (None, {}, {"QUALITY_REPORT": "on"}):
                with self.subTest(case=name, variables=variables):
                    self.assertEqual(self.trace(document, case, variables=variables),
                                     ["history", *text, *report])

    def assert_placement(self, document, case):
        for name, job in document["jobs"].items():
            if name == "pr-title":
                continue
            self.assertEqual([quality_kind(name, step) for step in job.get("steps") or []
                              if quality_kind(name, step)], [], name)
        # The one fetch of history comes first wherever pr-title reads history: a pull request's
        # report reads its base, and a merge group's text check, on every attempt, reads the
        # group's range.
        if case.event == "pull_request":
            expected = ["history", *self.REPORT] if case.draft else ["history", "title", *self.READY]
        elif case.event == "merge_group" or (case.event == "workflow_run" and case.attempt == "1"):
            # A merge group checks its entries' text, on every attempt; the refused event's pr-title
            # job starts as every job's does there (its route is refused in targets). The merge
            # bot's staging push starts no pr-title.
            expected = ["history", "title"]
        else:
            expected = []
        self.assertEqual(self.trace(document, case), expected, case.name)
        self.assertEqual(needs_of(document["jobs"]["pr-title"]), [])

    def test_ready_title_precedes_one_report_and_draft_gets_only_one_report(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assert_placement(document, case)

    def test_failed_title_does_not_suppress_report(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        self.assertEqual(self.trace(document, case, failed={"title"}), ["history", "title", *self.READY])
        self.assertTrue(walked_steps(document, case, "pr-title", failed={"title"})[1])

    def test_a_failed_history_fetch_fails_a_merge_group_and_spares_a_pull_request(self):
        # On a pull request the fetch feeds the report alone, which never fails the job; on a
        # merge group the text check reads the group's range from it, so a failed fetch fails the
        # job before the check runs on a history it could not read.
        document = load(CI_TEXT)
        pull = next(case for case in CASES if case.name == "pull request")
        active, failure = walked_steps(document, pull, "pr-title", failed={"history"})
        self.assertFalse(failure)
        self.assertIn("title", [kind for _, kind, _ in active])
        group = next(case for case in CASES if case.event == "merge_group" and case.attempt == "1")
        active, failure = walked_steps(document, group, "pr-title", failed={"history"})
        self.assertTrue(failure)
        self.assertNotIn("title", [kind for _, kind, _ in active])
        # The control: without its continue-on-error a pull request's failed fetch would fail it.
        step = next(step for step in document["jobs"]["pr-title"]["steps"]
                    if quality_kind("pr-title", step) == "history")
        step.pop("continue-on-error")
        self.assertTrue(walked_steps(document, pull, "pr-title", failed={"history"})[1])

    def test_report_and_setup_failures_do_not_fail_a_valid_title(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        for kind in self.REPORT:
            with self.subTest(failed=kind):
                active, failure = walked_steps(document, case, "pr-title", failed={kind})
                self.assertFalse(failure)
                self.assertEqual([k for _, k, _ in active if k in {"title", *self.LINT, "wait", "provenance", "upload"}],
                                 ["title", *self.LINT, "wait", "provenance", "upload"])
                if kind in {"base", "setup-go", "dependencies"}:
                    self.assertNotIn("producer", [k for _, k, _ in active])

    def deciding(self, document, case):
        """The kinds of the pr-title steps after the text check whose failure alone fails the job
        on this case, in their order."""
        steps = document["jobs"]["pr-title"]["steps"]
        title = next(index for index, step in enumerate(steps) if quality_kind("pr-title", step) == "title")
        kinds = [quality_kind("pr-title", step) for step in steps[title + 1:]]
        self.assertNotIn(None, kinds, "a pr-title step after the text check that quality_kind does not name")
        return [kind for kind in kinds if walked_steps(document, case, "pr-title", failed={kind})[1]]

    def test_the_lint_step_alone_decides_after_the_text_check(self):
        # Every pr-title step after the text check is the quality report's, which decides nothing,
        # but Biome over the whole tree: on a ready pull request it fails the job, after a failed
        # text check too, and a draft's run does not start it.
        document = load(CI_TEXT)
        pull = next(case for case in CASES if case.name == "pull request")
        draft = next(case for case in CASES if case.name == "draft pull request")
        self.assertEqual(self.deciding(document, pull), self.LINT)
        self.assertEqual(self.deciding(document, draft), [])
        self.assertEqual([kind for kind in self.trace(document, draft) if kind in self.LINT], [])
        self.assertEqual([kind for kind in self.trace(document, pull, failed={"title"}) if kind in self.LINT], self.LINT)

        def planted(kind, change):
            broken = load(CI_TEXT)
            change(next(step for step in broken["jobs"]["pr-title"]["steps"] if quality_kind("pr-title", step) == kind))
            return broken
        # The controls: Biome under continue-on-error decides nothing; Biome without its draft
        # clause decides a draft's run; Biome without !cancelled() skips after a failed text check.
        self.assertEqual(self.deciding(planted("biome", lambda step: step.update({"continue-on-error": True})), pull),
                         [])
        undrafted = planted("biome", lambda step: step.update(
            {"if": step["if"].replace(" && !github.event.pull_request.draft", "")}))
        self.assertEqual(self.deciding(undrafted, draft), ["biome"])
        uncancelled = planted("biome", lambda step: step.update({"if": step["if"].replace("!cancelled() && ", "")}))
        self.assertNotIn("biome", self.trace(uncancelled, pull, failed={"title"}))

    def test_cancellation_starts_no_report_step(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assertEqual(self.trace(document, case, cancelled=True), [])

    def test_moved_skipped_draft_and_duplicate_producers_are_caught(self):
        for mutation, case_name in (("back to targets", "pull request"),
                                    ("skip draft", "draft pull request"), ("duplicate producer", "pull request")):
            with self.subTest(mutation=mutation):
                document = load(CI_TEXT)
                job = document["jobs"]["pr-title"]
                if mutation == "back to targets":
                    report = [step for step in job["steps"] if quality_kind("pr-title", step) in self.REPORT]
                    job["steps"] = [step for step in job["steps"] if step not in report]
                    document["jobs"]["targets"]["steps"].extend(report)
                elif mutation == "skip draft":
                    job["if"] = "${{ !github.event.pull_request.draft }}"
                else:
                    producer = next(step for step in job["steps"] if quality_kind("pr-title", step) == "producer")
                    job["steps"].insert(job["steps"].index(producer) + 1, dict(producer))
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_placement(document, case)

    def test_implicit_success_and_blocking_report_controls_are_caught(self):
        case = next(case for case in CASES if case.name == "pull request")
        document = load(CI_TEXT)
        producer = next(step for step in document["jobs"]["pr-title"]["steps"]
                        if quality_kind("pr-title", step) == "producer")
        producer["if"] = producer["if"].replace("!cancelled() && ", "")
        self.assertNotIn("producer", self.trace(document, case, failed={"title"}))
        document = load(CI_TEXT)
        producer = next(step for step in document["jobs"]["pr-title"]["steps"]
                        if quality_kind("pr-title", step) == "producer")
        producer.pop("continue-on-error")
        self.assertTrue(walked_steps(document, case, "pr-title", failed={"producer"})[1])

    def test_report_artifact_keeps_pr_head_provenance_and_upload_contract(self):
        steps = load(CI_TEXT)["jobs"]["pr-title"]["steps"]
        provenance = next(step for step in steps if quality_kind("pr-title", step) == "provenance")
        self.assertEqual(provenance["env"], {"HEAD_SHA": "${{ github.event.pull_request.head.sha }}"})
        with tempfile.TemporaryDirectory(prefix="ci-route-quality-") as directory:
            env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "RUNNER_TEMP": directory,
                   "GITHUB_RUN_ID": "41", "GITHUB_RUN_ATTEMPT": "2", "HEAD_SHA": "a" * 40}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", provenance["run"]],
                                 env=env, capture_output=True, text=True)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            self.assertEqual(json.loads((Path(directory) / "quality/provenance.json").read_text()),
                             {"run_id": "41", "run_attempt": "2", "head_sha": "a" * 40})
        upload = next(step for step in steps if quality_kind("pr-title", step) == "upload")
        self.assertEqual(upload["with"], {"name": "quality-report", "path": "${{ runner.temp }}/quality",
                                        "retention-days": 30, "if-no-files-found": "error", "overwrite": True})
        checkout = next(step for step in steps if str(step.get("uses", "")).startswith("actions/checkout@"))
        for event, sparse in (("pull_request", ""), ("merge_group", ".github")):
            case = next(case for case in CASES if case.event == event)
            self.assertEqual(interpolate(checkout["with"].get("sparse-checkout", ""),
                                         Evaluator(case.context(load(CI_TEXT)))), sparse)
        self.assertNotIn("ref", checkout["with"])
        self.assertIs(checkout["with"]["persist-credentials"], False)


class QualityReportPost(unittest.TestCase):
    @staticmethod
    def context(event="pull_request", conclusion="success", repository="cybermonklabs/legion", variables=None):
        context = {"github": {"repository": "cybermonklabs/legion", "event": {"workflow_run": {
            "event": event, "conclusion": conclusion, "head_repository": {"full_name": repository},
        }}}}
        if variables is not None:
            context["vars"] = variables
        return context

    @staticmethod
    def job():
        path = REPO / ".github/workflows/quality-report-post.yaml"
        return load(path.read_text())["jobs"]["post"]

    def test_only_non_skipped_same_repository_pull_request_runs_post(self):
        job = self.job()
        for conclusion in ("success", "failure", "timed_out", "action_required", "cancelled"):
            with self.subTest(conclusion=conclusion):
                self.assertTrue(runs(job, Evaluator(self.context(conclusion=conclusion)), "post"))
        for context in (self.context(conclusion="skipped"),
                        self.context(event="push"), self.context(repository="other/legion")):
            with self.subTest(context=context):
                self.assertFalse(runs(job, Evaluator(context), "post"))

    def test_no_job_starts_while_the_report_is_off(self):
        # QUALITY_REPORT=off uploads no artifact (QualityReport above), so a job would find none.
        job = self.job()
        self.assertFalse(runs(job, Evaluator(self.context(variables={"QUALITY_REPORT": "off"})), "post"))
        for variables in (None, {}, {"QUALITY_REPORT": "on"}):
            with self.subTest(variables=variables):
                self.assertTrue(runs(job, Evaluator(self.context(variables=variables)), "post"))


class QualityGoCache(unittest.TestCase):
    def assert_restore_before_quality_go(self, document, case):
        producers = [(name, job) for name, job in document["jobs"].items()
                     if any(quality_kind(name, step) == "producer" for step in job.get("steps") or [])]
        self.assertEqual(len(producers), 1)
        name, job = producers[0]
        self.assertEqual(name, "pr-title")
        steps = job["steps"]
        active = []
        for index, kind, step in walked_steps(document, case, name)[0]:
            action = str(step.get("uses", "")).split("@")[0]
            if action == "actions/cache/restore":
                active.append(("restore", index, step))
            elif kind == "producer" or re.search(r"(?m)^\s*go\s", str(step.get("run", ""))):
                active.append(("go", index, step))
        report = case.event == "pull_request"
        self.assertEqual([kind for kind, _, _ in active], ["restore", "go"] if report else [], case.name)
        if report:
            _, restore_index, _ = active[0]
            _, go_index, build = active[1]
            setup_index = next(index for index, step in enumerate(steps)
                               if str(step.get("uses", "")).startswith("actions/setup-go@"))
            self.assertIn(setup_index, [index for index, _, _ in walked_steps(document, case, name)[0]])
            self.assertEqual(restore_index, setup_index + 1)
            self.assertLess(restore_index, go_index)
            self.assertIn("go -C tools/quality/cmd/quality build .", (REPO / shlex.split(build["run"])[1]).read_text())

    def test_only_pull_requests_restore_before_the_first_quality_go_build(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assert_restore_before_quality_go(document, case)

    def test_quality_go_restore_reads_the_existing_producer(self):
        steps = load(CI_TEXT)["jobs"]["pr-title"]["steps"]
        setup = next(step for step in steps if str(step.get("uses", "")).startswith("actions/setup-go@"))
        self.assertEqual(setup["id"], "setup-go")
        self.assertIs(setup["with"]["cache"], False)
        restore = next(step for step in steps if str(step.get("uses", "")).startswith("actions/cache/restore@"))
        key = "go-envoy-${{ runner.os }}-${{ runner.arch }}-go${{ steps.setup-go.outputs.go-version }}"
        self.assertEqual(restore["with"], {
            "path": "~/go/pkg/mod\n~/.cache/go-build\n",
            "key": key,
            "restore-keys": key + "-",
        })
        producer = load((REPO / ".github/workflows/ci-caches.yaml").read_text())["jobs"]["envoy"]["steps"]
        saved = next(step for step in producer if str(step.get("uses", "")).startswith("actions/cache/save@"))
        self.assertEqual(saved["with"]["path"], restore["with"]["path"])
        self.assertEqual(saved["with"]["key"], key + "-${{ github.sha }}")

    def test_late_disabled_and_widened_quality_go_restores_are_caught(self):
        for mutation, case_name in (("after build", "pull request"), ("disabled on PR", "pull request"),
                                    ("also on merge groups", "merge group")):
            with self.subTest(mutation=mutation):
                document = load(CI_TEXT)
                steps = document["jobs"]["pr-title"]["steps"]
                restore = next(step for step in steps
                               if str(step.get("uses", "")).startswith("actions/cache/restore@"))
                if mutation == "after build":
                    steps.remove(restore)
                    build_index = next(index for index, step in enumerate(steps)
                                       if quality_kind("pr-title", step) == "producer")
                    steps.insert(build_index + 1, restore)
                elif mutation == "disabled on PR":
                    restore["if"] = "github.event_name != 'pull_request'"
                else:
                    restore.pop("if")
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_restore_before_quality_go(document, case)



class Shape(unittest.TestCase):
    def conditions(self, document):
        for job_name, job in document["jobs"].items():
            yield f"ci.yaml job {job_name}", job.get("if"), True
            for index, step in enumerate(job.get("steps") or []):
                yield f"ci.yaml job {job_name} step {index}", step.get("if"), False

    GATE = "!cancelled() && needs.targets.result == 'success' && " + DECIDED + "("

    def test_the_test_jobs_start_off_a_pull_request_where_the_gate_is_skipped(self):
        # Off a pull request the gate job is skipped, and GitHub's implicit success() reads every
        # job up the needs chain, so a test job starts after targets only through its own status
        # function: !cancelled() and targets' own success.
        document = load(CI_TEXT)
        cases = [case for case in CASES if case.name in ("merge group", "schedule", "merge bot staging push",
                                                         "bypass check's dispatch of main")]
        self.assertEqual(len(cases), 4)
        for case in cases:
            with self.subTest(case=case.name):
                results = started(document, case, False)
                self.assertEqual(results["gate"], "skipped")
                self.assertEqual({job for job in WORK_JOBS if results[job] == "success"}, WORK_JOBS)
                # A refused route fails targets, which starts no test job.
                self.assertEqual({job for job in WORK_JOBS if started(document, case, True)[job] != "skipped"}, set())
        # The control: test-x86_64's condition without its status function starts it on no such run.
        broken = load(CI_TEXT)
        broken["jobs"]["test-x86_64"]["if"] = broken["jobs"]["test-x86_64"]["if"].replace(
            "!cancelled() && needs.targets.result == 'success' && ", "")
        for case in cases:
            with self.subTest(control=case.name):
                self.assertEqual(started(broken, case, False)["test-x86_64"], "skipped")

    BUILD_IF = "!cancelled() && needs.targets.result == 'success' && " + BUILD_DECIDED
    SELECTION_GATE = "!cancelled() && needs.targets.result == 'success' && " + SELECTION_DECIDED

    def condition_faults(self, document):
        """Each `if:` of the document that reads a job output it may not, by where it is: a gated
        job's (GATED_JOBS) opens with the gate's decision, GATE, and reads no other output; build's
        is BUILD_IF; ci-ok's steps may read the gate's decision; every other reads none."""
        faults = []
        for where, condition, is_job in self.conditions(document):
            text = str(condition or "")
            job = where.split()[2]
            if is_job and job in TEST_JOBS:
                if not (text.startswith("${{ " + self.GATE) and text.endswith(") }}")):
                    faults.append(f"{where} does not open with the gate's decision")
                text = text.replace(self.GATE, "(", 1)
            if is_job and job == "selection-report":
                if text.startswith("${{ " + self.SELECTION_GATE):
                    text = text.replace(self.SELECTION_GATE, "", 1)
                else:
                    faults.append(f"{where} does not open with the gate's decision")
            if is_job and job == "build":
                if text != "${{ " + self.BUILD_IF:
                    faults.append(f"{where} is not a checked pull request's alone")
                text = text.replace(" && needs.gate.outputs.decision == 'check'", "", 1)
            if not is_job and job == "ci-ok":
                text = text.replace("needs.gate.outputs.decision == 'check'", "")
            if re.search(r"needs\.[A-Za-z0-9_-]+\.outputs", text):
                faults.append(f"{where} reads a job output")
        return faults

    def test_no_condition_reads_a_job_output_but_the_gates_decision(self):
        # A job's `if:` reads the event alone, since ci-ok counts a job its own `if:` skipped as
        # passed; the test jobs', selection-report's and build's also read the gate's decision,
        # first, as a whole, so on a pull request a run the gate decided check alone starts them and
        # sends a selection, and ci-ok judges the gate's decision for every other. ci-ok's
        # browser-rows steps read it too: a run of no browser leg owes no row.
        document = load(CI_TEXT)
        self.assertLessEqual({*GATED_JOBS, "build"}, set(document["jobs"]))
        self.assertEqual(self.condition_faults(document), [])
        # The controls: selection-report that reads targets' legs, selection-report without its
        # gate's decision first, and pr-title that reads the gate's decision, are each named.
        selection = "${{ " + self.SELECTION_GATE + SELECTION_EVENT + " }}"
        for replacement, fault in (
                (selection.replace(" }}", " && needs.targets.outputs.legs != '{}' }}"),
                 ["ci.yaml job selection-report reads a job output"]),
                (selection.replace(self.SELECTION_GATE, SELECTION_DECIDED + self.SELECTION_GATE.removesuffix(SELECTION_DECIDED)),
                 ["ci.yaml job selection-report does not open with the gate's decision",
                  "ci.yaml job selection-report reads a job output"])):
            with self.subTest(replacement=replacement):
                self.assertEqual(self.condition_faults(mutate((selection, replacement))), fault)
        titled = load(CI_TEXT)
        titled["jobs"]["pr-title"]["if"] = f"${{{{ {self.GATE}{titled['jobs']['pr-title']['if']}) }}}}"
        self.assertEqual(self.condition_faults(titled), ["ci.yaml job pr-title reads a job output"])

    def test_job_outputs_are_read_by_the_test_jobs_build_and_ci_ok_alone(self):
        document = load(CI_TEXT)
        readers = {"targets": set(), "gate": set()}
        for name, job in document["jobs"].items():
            for key, value in job.items():
                for producer in readers:
                    if f"needs.{producer}.outputs" in json.dumps(value):
                        self.assertIn(key, ("timeout-minutes", "strategy", "if", "name", "steps", "outputs"),
                                      f"job {name}'s {key} reads {producer}' outputs")
                        readers[producer].add((name, key))
                if key == "steps":
                    for step in value:
                        for step_key, step_value in step.items():
                            if "needs.targets.outputs" in json.dumps(step_value):
                                self.assertEqual(step_key, "timeout-minutes", f"job {name}'s step {step.get('name')}")
                                readers["targets"].add((name, f"step {step.get('name')}"))
        self.assertEqual(readers["targets"], {(job, key) for job in TEST_JOBS for key in
                                              ("timeout-minutes", "strategy", "steps",
                                               "step Run this leg's ordinary bazel test",
                                               "step Run the daily pair from nothing and compare it")}
                         | {("build", "strategy")})
        self.assertEqual(readers["gate"], {(job, "if") for job in (*GATED_JOBS, "build")} | {("ci-ok", "name"), ("ci-ok", "steps")})
        self.assertEqual(set(document["jobs"]["targets"]["outputs"]),
                         {"legs", "timeouts", "ordinary-timeouts", "daily-timeouts", "build-legs"})

    def test_each_test_step_reads_its_own_legs_limit(self):
        # The test step's timeout-minutes is the ordinary-timeouts value of its own job and leg, and
        # the daily step's the daily-timeouts value, each a number below the job's own limit, so a
        # stalled run ends `failure` before the job is cut.
        document = load(CI_TEXT)
        limits = {f"{job}-{leg}": 40 + leg for job in TEST_JOBS for leg in (1, 2)}
        steps = {key: value - 20 for key, value in limits.items()}
        dailies = {key: value - 30 for key, value in limits.items()}
        needs = {"targets": {"result": "success", "outputs": {
            "legs": json.dumps({job: [1, 2] for job in TEST_JOBS}), "timeouts": json.dumps(limits),
            "ordinary-timeouts": json.dumps(steps), "daily-timeouts": json.dumps(dailies)}}}
        for job in TEST_JOBS:
            for leg in (1, 2):
                evaluator = Evaluator({"github": {"job": job}, "matrix": {"leg": leg}, "needs": needs})
                own = interpolate(document["jobs"][job]["timeout-minutes"], evaluator)
                named = {step.get("name"): step for step in document["jobs"][job]["steps"]}
                step = named["Run this leg's ordinary bazel test"]
                daily = named["Run the daily pair from nothing and compare it"]
                with self.subTest(job=job, leg=leg):
                    self.assertEqual((own, interpolate(step["timeout-minutes"], evaluator),
                                      interpolate(daily["timeout-minutes"], evaluator)),
                                     (limits[f"{job}-{leg}"], steps[f"{job}-{leg}"], dailies[f"{job}-{leg}"]))

    def image_faults(self, document):
        """What builds, ships or waits for the listener image outside the image leg's prepare step
        (ci-leg.sh, in the one test-x86_64 leg whose part holds the image's readers): a job of its
        own, a need on one, or a step that names its producer, its artifact or its image target."""
        faults = set()
        for name, job in document["jobs"].items():
            if name == "smoke-image":
                faults.add("a smoke-image job")
            if "smoke-image" in needs_of(job):
                faults.add(f"{name} needs smoke-image")
            for step in job.get("steps") or []:
                text = json.dumps(step)
                if "ci-smoke-image" in text or "//packages/envoy:smoke_image" in text:
                    faults.add(f"a step of {name} builds or ships the listener image")
        return faults

    def test_no_job_builds_ships_or_waits_for_the_listener_image(self):
        document = load(CI_TEXT)
        self.assertEqual(self.image_faults(document), set())
        for name in ("test-arm64", "test-x86_64", "test-browser"):
            self.assertEqual(needs_of(document["jobs"][name]), ["gate", "targets"], name)
        # The controls: the layout this replaced, its job, a need on it and its download, each named.
        document["jobs"]["smoke-image"] = {"needs": "targets", "runs-on": "ubuntu-24.04",
                                           "steps": [{"run": "bash .github/scripts/ci-smoke-image.sh produce"}]}
        document["jobs"]["test-browser"]["needs"] = ["gate", "targets", "smoke-image"]
        document["jobs"]["test-x86_64"]["steps"].insert(2, {"uses": "actions/download-artifact@v8",
                                                            "with": {"name": "ci-smoke-image"}})
        self.assertEqual(self.image_faults(document), {
            "a smoke-image job", "test-browser needs smoke-image",
            "a step of smoke-image builds or ships the listener image",
            "a step of test-x86_64 builds or ships the listener image"})
        # A step of a test job that runs the image target, outside ci-leg.sh's prepare, is named too.
        document = load(CI_TEXT)
        document["jobs"]["test-arm64"]["steps"].append(
            {"run": "bazel test --config=ci --nocache_test_results //packages/envoy:smoke_image"})
        self.assertEqual(self.image_faults(document), {"a step of test-arm64 builds or ships the listener image"})

    # The jobs each route starts with every test job and build at its most legs (targets.py's JOBS
    # and BUILD_MAX_LEGS), held here so that a change that starts more jobs on a route is seen.
    STARTED = {
        "pull request": 45, "draft pull request": 3, "merge group": 38, "merge group re-run": 38,
        "pull request opened": 45, "pull request ready for review": 45,
        f"pull request labeled {HELD}": 4, f"pull request unlabeled {HELD}": 45,
        "pull request labeled another label": 45, "pull request unlabeled another label": 45,
        "draft pull request labeled another label": 3, "pull request of an older head": 4,
        "train by sjawhar": 36, "train re-run by sjawhar-agent[bot]": 36, "schedule": 39,
        "train with daily-comparison": 37, "named test-arm64 with daily-comparison": 14,
        "bypass check's dispatch of main": 36, "release at a tag": 16, "release on a branch": 16,
        "named test-arm64 on a branch": 13, "named test-browser on a branch": 8,
        "named test-x86_64 on a branch": 16, "named job on main": 8,
        "named job on a force-march ref by another actor": 16,
        "merge bot staging push": 37, "merge bot staging push re-run": 36,
        "merge bot staging push with member reports": 38,
        "merge bot staging push of an upper-case id": 37, "merge bot staging push with no id": 37,
    }

    def test_each_route_starts_the_jobs_it_did(self):
        document = load(CI_TEXT)
        admitted = [case for case in CASES if not case.refusal]
        self.assertEqual({case.name for case in admitted}, set(self.STARTED))
        for case in admitted:
            with self.subTest(case=case.name):
                self.assertEqual(started_jobs(document, case, MOST), self.STARTED[case.name])
        # The controls: a job added beside pr-title, a test job's maximum raised by one, and the
        # build legs' maximum raised by one, each start one more job on a pull request; the build
        # legs' start none on a merge group, which runs no build.
        case = next(case for case in CASES if case.name == "pull request")
        group = next(case for case in CASES if case.name == "merge group")
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(started_jobs(added, case, MOST), self.STARTED["pull request"] + 1)
        for job in ("test-x86_64", "build"):
            with self.subTest(raised=job):
                self.assertEqual(started_jobs(document, case, {**MOST, job: MOST[job] + 1}), self.STARTED["pull request"] + 1)
        self.assertEqual(started_jobs(document, group, {**MOST, "build": MOST["build"] + 1}), self.STARTED["merge group"])
        # A tiny pull request: one build leg and one leg a class, two of them empty, and
        # selection-report; a tiny merge group one leg a class and no build; a held head four jobs
        # whatever its selection.
        held = next(case for case in CASES if case.name == f"pull request labeled {HELD}")
        self.assertEqual(started_jobs(document, case, {job: 1 for job in TEST_JOBS}), 9)
        self.assertEqual(started_jobs(document, group, {job: 1 for job in TEST_JOBS}), 7)
        self.assertEqual(started_jobs(document, held, {job: 1 for job in TEST_JOBS}), 4)

    def test_browser_container_allows_sandbox_namespaces(self):
        options = load(CI_TEXT)["jobs"]["test-browser"]["container"]["options"]
        for option in ("--security-opt seccomp=unconfined", "--security-opt apparmor=linux-sandbox",
                       "--security-opt systempaths=unconfined"):
            self.assertIn(option, options)

    def test_the_browser_producer_reads_the_containers_own_image_and_options(self):
        # ci-leg.sh's service step runs `runtime-inputs browser` with BROWSER_IMAGE and
        # BROWSER_CONTAINER_OPTIONS, whose identities key the cacheable shards. Each is an alias of
        # the container's own value, so a change to a container option reaches the shards' keys,
        # and a change elsewhere in the workflow leaves both as they were.
        def browser_inputs(text):
            job = load(text)["jobs"]["test-browser"]
            return job["env"]["BROWSER_IMAGE"], job["env"]["BROWSER_CONTAINER_OPTIONS"], job["container"]
        image, options, container = browser_inputs(CI_TEXT)
        self.assertEqual((image, options), (container["image"], container["options"]))
        anchor = "options: &browser-options "
        self.assertEqual(CI_TEXT.count(anchor), 1)
        changed = CI_TEXT.replace(anchor, anchor + "--cap-add=SYS_PTRACE ", 1)
        _, changed_options, changed_container = browser_inputs(changed)
        self.assertEqual(changed_options, "--cap-add=SYS_PTRACE " + options)
        self.assertEqual(changed_options, changed_container["options"])
        unrelated = CI_TEXT.replace("timeout-minutes: 5\n", "timeout-minutes: 6\n", 1)
        self.assertNotEqual(unrelated, CI_TEXT)
        self.assertEqual(browser_inputs(unrelated)[:2], (image, options))

    def test_each_matrix_job_builds_its_matrix_from_the_selection(self):
        # Each test job's legs and the build job's are the numbers targets writes, `legs` and
        # `build-legs`, which strategy.matrix alone reads; no leg cancels another.
        document = load(CI_TEXT)
        self.assertEqual(set(MOST), {*TEST_JOBS, "build"})
        for job in TEST_JOBS:
            self.assertEqual(document["jobs"][job]["strategy"]["matrix"],
                             {"leg": f"${{{{ fromJSON(needs.targets.outputs.legs)['{job}'] }}}}"}, job)
        self.assertEqual(document["jobs"]["build"]["strategy"],
                         {"fail-fast": False, "matrix": {"leg": "${{ fromJSON(needs.targets.outputs.build-legs) }}"}})

    @staticmethod
    def build_calls(document, legs, parts):
        """Each build leg's run of the build job's last step, over the matrix rows the build-legs
        output `legs` gives, where targets wrote the build-parts files `parts` ({leg: labels}):
        (leg, exit status, Bazel's arguments with $RUNNER_TEMP for its directory or None where the
        step ran no Bazel, the step's output)."""
        job = document["jobs"]["build"]
        step = next(step for step in job["steps"] if "ci-targets/build-part.sh" in str(step.get("run", "")))
        context = {"needs": {"targets": {"result": "success", "outputs": {"build-legs": json.dumps(legs)}}}}
        calls = []
        for row in job_rows(job, context, "build"):
            with tempfile.TemporaryDirectory(prefix="ci-route-build-") as directory:
                root = Path(directory)
                (root / "ci-targets/build-parts").mkdir(parents=True)
                for leg, labels in parts.items():
                    (root / f"ci-targets/build-parts/{leg}.txt").write_text("".join(f"{label}\n" for label in labels))
                (root / "bin").mkdir()
                (root / "bin/bazel").write_text('#!/usr/bin/env bash\nprintf "%s\\n" "$*" >> "$CALLS"\n')
                (root / "bin/bazel").chmod(0o755)
                ran = subprocess.run(["bash", "-eo", "pipefail", "-c", interpolate(step["run"], Evaluator({"matrix": row}))],
                                     env={"PATH": f"{root / 'bin'}:{os.environ['PATH']}", "RUNNER_TEMP": str(root),
                                          "CALLS": str(root / "calls")}, cwd=REPO, capture_output=True, text=True)
                bazel = (root / "calls").read_text().strip().replace(str(root), "$RUNNER_TEMP") if (root / "calls").exists() else None
                calls.append((row["leg"], ran.returncode, bazel, ran.stdout + ran.stderr))
        return calls

    def test_each_build_leg_builds_its_own_part(self):
        # Leg n of a pull request's build job builds build-parts/n.txt alone, the part targets
        # packed for it; a leg whose part is empty builds nothing and passes; a leg whose part is
        # missing fails, since what the change reaches is then unknown.
        document = load(CI_TEXT)
        parts = {1: ["//a:a", "//a:b"], 2: ["//b:b"], 3: []}
        flags = "build --config=ci --keep_going --skip_incompatible_explicit_targets --target_pattern_file="
        built = self.build_calls(document, [1, 2, 3, 4], parts)
        self.assertEqual([(leg, status, bazel) for leg, status, bazel, _ in built], [
            (1, 0, f"{flags}$RUNNER_TEMP/ci-targets/build-parts/1.txt"),
            (2, 0, f"{flags}$RUNNER_TEMP/ci-targets/build-parts/2.txt"),
            (3, 0, None), (4, 1, None)])
        self.assertIn("::error::the selection holds no", built[3][3])
        # The control: a step that reads one part for every leg builds leg 1's part on each.
        broken = mutate(('run: bash .github/scripts/ci-targets/build-part.sh "${{ matrix.leg }}"',
                         'run: bash .github/scripts/ci-targets/build-part.sh 1'))
        self.assertEqual({bazel for _, _, bazel, _ in self.build_calls(broken, [1, 2], parts)},
                         {f"{flags}$RUNNER_TEMP/ci-targets/build-parts/1.txt"})

    def test_the_leg_limits_hold_the_results_step(self):
        """targets.py adds the results step's own timeout-minutes to the limit of each leg of a job
        that ends with that step, so the jobs and minutes it names are the step's in ci.yaml."""
        module = targets_module()
        document = load(CI_TEXT)
        steps = {job: [step for step in document["jobs"][job]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/dispatch-results"] for job in TEST_JOBS}
        self.assertEqual({job for job, found in steps.items() if found}, set(module.RESULTS_JOBS))
        for job in module.RESULTS_JOBS:
            self.assertEqual([step.get("timeout-minutes") for step in steps[job]], [module.RESULTS_STEP_MINUTES], job)

    def test_ci_ok_needs_every_job_not_exempt_and_no_job_writes_checks(self):
        # private-names is needed too: the verdict judges it wherever it ran, ci-ok posts only once the
        # scan ended, and the merge bot reads ci-ok alone, so its staging push's verdict requires the
        # public scan (rule 13).
        document = load(CI_TEXT)
        self.assertEqual(set(document["jobs"]) - EVERY_JOB, {"private-names", "daily-report"})
        self.assertEqual(set(document["jobs"]["ci-ok"]["needs"]), CI_OK_NEEDS | {"private-names", "daily-report"})
        # The test legs read their own check run for their results step (checks: read); no job
        # writes one.
        for name, job in document["jobs"].items():
            self.assertNotEqual((job.get("permissions") or {}).get("checks"), "write", name)
        self.assertNotEqual((document.get("permissions") or {}).get("checks"), "write")

    @staticmethod
    def workflow_documents():
        return {path.name: load(path.read_text()) or {} for path in sorted((REPO / ".github/workflows").iterdir())
                if path.suffix in (".yaml", ".yml")}

    @staticmethod
    def verdict_name_carriers(documents):
        """Each (file, job) whose name's text can carry the verdict's name: a plain name, the job's id where it
        names none, that is `ci-ok` or starts `ci-ok (`, or a name expression that holds `ci-ok`. It reads every
        workflow file on purpose, those that run only when another calls them too, though GitHub prefixes their
        checks with the caller's job. A name built another way, by format() or from a matrix value, is not read."""
        found = set()
        for file, document in documents.items():
            for job_id, job in (document.get("jobs") or {}).items():
                name = str((job or {}).get("name", job_id))
                if ("${{" in name and "ci-ok" in name) or name == "ci-ok" or name.startswith("ci-ok ("):
                    found.add((file, job_id))
        return found

    def test_no_job_but_ci_yamls_verdict_can_carry_its_name(self):
        # main's ruleset and the merge bot read the check run named ci-ok: a second job that can carry
        # the name posts a verdict that judged nothing, and under always() posts one on a cancelled run
        # too.
        documents = self.workflow_documents()
        self.assertIn("pr-title.yaml", documents)
        self.assertEqual(self.verdict_name_carriers(documents), {("ci.yaml", "ci-ok")})

        # The controls: an added job named ci-ok (plainly, by its id, or with a suffix), an added job whose
        # name expression yields ci-ok, and an existing job's name expression changed to yield it.
        def added(file, job_id, job):
            changed = {name: dict(document) for name, document in documents.items()}
            changed[file]["jobs"] = {**changed[file]["jobs"], job_id: job}
            return changed
        controls = {
            "plain name": (added("pr-title.yaml", "verdict", {"name": "ci-ok", "runs-on": "x"}),
                           ("pr-title.yaml", "verdict")),
            "job id, no name": (added("pr-title.yaml", "ci-ok", {"runs-on": "x"}), ("pr-title.yaml", "ci-ok")),
            "plain name with a suffix": (added("ci.yaml", "verdict", {"name": "ci-ok (merge)", "runs-on": "x"}),
                                         ("ci.yaml", "verdict")),
            "added name expression": (added("ci.yaml", "verdict", {
                "name": "${{ github.event_name == 'push' && 'ci-ok' || 'verdict' }}", "runs-on": "x"}),
                ("ci.yaml", "verdict")),
            "changed name expression": ({**documents, "ci.yaml": mutate(("'private-names (not run)'", "'ci-ok'"))},
                                        ("ci.yaml", "private-names")),
        }
        for label, (changed, carrier) in controls.items():
            with self.subTest(control=label):
                self.assertEqual(self.verdict_name_carriers(changed), {("ci.yaml", "ci-ok"), carrier})

    @staticmethod
    def ci_ok_names_on_dispatch(document):
        """For each admitted dispatch on which ci-ok starts: its ref, and the name ci-ok posts there."""
        names = []
        for case in CASES:
            if case.event != "workflow_dispatch" or case.refusal is not None:
                continue
            if started(document, case, False)["ci-ok"] == "skipped":
                continue
            context = {**case.context(document), "needs": gate_needs("", "")}
            names.append((case.name, case.ref, interpolate(document["jobs"]["ci-ok"]["name"], Evaluator(context))))
        return names

    def test_only_a_dispatch_of_main_posts_a_plain_ci_ok(self):
        # main's ruleset reads the plain name ci-ok: a dispatch of main posts it as the bypass verdict on
        # main's tip, and every other dispatch, the train's among them, posts ci-ok (dispatch), so its
        # branch-tree result is never read as a pull request's.
        names = self.ci_ok_names_on_dispatch(load(CI_TEXT))
        self.assertLessEqual({"refs/heads/main", "refs/heads/force-march/train-1", "refs/heads/force-march/daily-1"},
                             {ref for _, ref, _ in names})
        for case, ref, name in names:
            with self.subTest(case=case):
                self.assertEqual(name, "ci-ok" if ref == "refs/heads/main" else "ci-ok (dispatch)", ref)
        # The control: a name with no dispatch arm posts a plain ci-ok on the train's dispatch.
        broken = mutate(("github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || ",
                         ""))
        self.assertIn(("refs/heads/force-march/train-1", "ci-ok"),
                      {(ref, name) for _, ref, name in self.ci_ok_names_on_dispatch(broken)})

    # The jobs of ci.yaml that ci-ok does not need, each with why. The old catalog harness's
    # every-job-has-a-class, whose lasting duty is this: a job either decides the verdict or says
    # here why it does not, so a job added to ci.yaml cannot fall outside the verdict unseen.
    VERDICT_EXEMPT = {
        "ci-ok": "the verdict itself",
        "selection-report": "The relay publishes evidence and does not decide the test verdict.",
    }

    def verdict_faults(self, document):
        jobs = document["jobs"]
        needs = jobs["ci-ok"].get("needs") or []
        needs = [needs] if isinstance(needs, str) else needs
        faults = [f"{name} is neither in ci-ok's needs nor exempt" for name in jobs
                  if name not in needs and name not in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and in ci-ok's needs" for name in needs if name in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and no job of ci.yaml" for name in self.VERDICT_EXEMPT if name not in jobs]
        if jobs.get("selection-report", {}).get("continue-on-error") is not True:
            faults.append("selection-report may fail the workflow run")
        return faults

    def test_every_job_is_in_ci_ok_needs_or_exempt(self):
        self.assertEqual(self.verdict_faults(load(CI_TEXT)), [])
        # A job added to ci.yaml outside ci-ok's needs is named.
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(self.verdict_faults(added), ["extra is neither in ci-ok's needs nor exempt"])
        for name in ("test-browser", "pr-title", "build"):
            with self.subTest(dropped=name):
                dropped = load(CI_TEXT)
                dropped["jobs"]["ci-ok"]["needs"].remove(name)
                self.assertEqual(self.verdict_faults(dropped), [f"{name} is neither in ci-ok's needs nor exempt"])
        # An exempt job that ci-ok needs again is named.
        needed = load(CI_TEXT)
        needed["jobs"]["ci-ok"]["needs"].append("selection-report")
        self.assertEqual(self.verdict_faults(needed), ["selection-report is exempt and in ci-ok's needs"])
        unguarded = load(CI_TEXT)
        unguarded["jobs"]["selection-report"].pop("continue-on-error", None)
        self.assertEqual(self.verdict_faults(unguarded), ["selection-report may fail the workflow run"])

    # ci-ok needs private-names, and private-names runs on a merge group's first attempt and on the
    # merge bot's staging push, so on both ci-ok starts only once the scan has ended: no verdict
    # posts while the scan still runs.
    PRIVATE_NAMES_WAIT = {"ci-ok needs private-names": True, "private-names runs": True, "ci-ok runs": True}

    def private_names_wait(self, document, name):
        case = next(case for case in CASES if case.name == name)
        results = started(document, case, False)
        return {"ci-ok needs private-names": "private-names" in needs_of(document["jobs"]["ci-ok"]),
                "private-names runs": results["private-names"] == "success",
                "ci-ok runs": results["ci-ok"] == "success"}

    def assert_ci_ok_waits_for_private_names(self, name):
        self.assertEqual(self.private_names_wait(load(CI_TEXT), name), self.PRIVATE_NAMES_WAIT)
        # The control: ci-ok without the need is named.
        dropped = load(CI_TEXT)
        dropped["jobs"]["ci-ok"]["needs"].remove("private-names")
        self.assertEqual(self.private_names_wait(dropped, name),
                         {**self.PRIVATE_NAMES_WAIT, "ci-ok needs private-names": False})

    def test_ci_ok_waits_for_private_names_on_a_merge_group(self):
        self.assert_ci_ok_waits_for_private_names("merge group")

    def test_ci_ok_waits_for_private_names_on_the_merge_bots_staging_push(self):
        self.assert_ci_ok_waits_for_private_names("merge bot staging push")


def leg_own(step):
    """A step a leg whose part is empty still runs: its checkout, its one fetch of history, which
    validate reads the change base in, its selection's download, its evidence's upload,
    ci-leg.sh's subcommands, which decide an empty part themselves, group-held.sh's checks that
    the queue still holds the run's group, and its results step, which finds no spec report and
    writes nothing."""
    action = str(step.get("uses", "")).split("@")[0]
    if step.get("id") == "docker-canary":
        return False
    run = str(step.get("run", ""))
    return "ci-leg.sh" in run or "group-held.sh" in run or run == ".github/scripts/fetch-main-history.sh" or action in (
        "actions/checkout", "actions/download-artifact", "actions/upload-artifact", "./.github/actions/dispatch-results")


def graph_step(step):
    """The graph checks and the step that sets up their Bazel and host go on an empty test-arm64
    leg 1, which run off a pull request alone (a pull request runs them in build's leg 1)."""
    return "graph-checks.sh" in str(step.get("run", "")) or str(step.get("name", "")).endswith("for the graph checks")


class EmptyLegs(unittest.TestCase):
    """A class that selected nothing takes one leg with an empty part (targets.py); ci-leg.sh
    restores writes empty=true for it, and every restore, install and setup step skips on that
    step output of the leg's own job. restores' docker says the leg starts the test Docker, and
    the step that checks that Docker's contract runs only where the leg sets up and docker is
    true: a test-arm64 or test-x86_64 leg, never a test-browser one, whose container has no
    dockerd (targets.py refuses a browser test tagged requires-docker). An empty part whose entry
    says docker gets empty=false, so a leg with docker=true sets up whether or not its part holds
    a label."""

    CANARY = "Check the test Docker's contract"
    CANARIES = {"test-arm64": 1, "test-x86_64": 1, "test-browser": 0}

    def test_results_offer_only_invocations_that_started_even_after_setup_fails(self):
        document = load(CI_TEXT)
        for job, outputs, expected in (
                ("test-arm64", {"docker-canary": {"invoked": "true"}}, ["docker-canary"]),
                ("test-arm64", {"prepare": {"smoke-image": "true", "held-port-image": "true"}}, []),
                ("test-x86_64", {"docker-canary": {"invoked": "true"}, "prepare": {"smoke-image": "true"}},
                 ["docker-canary", "smoke-image"]),
                ("test-x86_64", {"prepare": {"smoke-image": "true", "held-port-image": "true"}},
                 ["smoke-image", "held-port-image"]),
                ("test-browser", {"ordinary": {"invoked": "true"}, "daily": {"invoked": "true"}},
                 ["ordinary", "fresh"]),
                *((job, {}, []) for job in TEST_JOBS)):
            with self.subTest(job=job, outputs=outputs):
                step = next(step for step in document["jobs"][job]["steps"]
                            if step.get("uses") == "./.github/actions/dispatch-results")
                defaults = {name: {"invoked": ""} for name in ("ordinary", "daily", "docker-canary")}
                defaults["prepare"] = {"smoke-image": "", "held-port-image": ""}
                evaluator = Evaluator({"github": {"job": job}, "runner": {"temp": "/test/runner"},
                                       "steps": {name: {"outputs": {**values, **outputs.get(name, {})}}
                                                 for name, values in defaults.items()}},
                                      failure=True)
                self.assertTrue(runs(step, evaluator, job))
                self.assertEqual(interpolate(step["with"]["bazel-results"], evaluator).split(),
                                 ["/test/runner/leg/" + run for run in expected])
                override = step["with"].get("bazel-results-check-run-unit")
                if job == "test-browser":
                    self.assertIsNone(override)
                else:
                    self.assertEqual(interpolate(override or "", evaluator),
                                     "/test/runner/leg/docker-canary" if "docker-canary" in expected else "")
                self.assertEqual(step["with"].get("use-bazel-build"), None if job == "test-browser" else "true")

    def test_the_host_leg_builds_its_tools_before_the_canary_and_checks_postgres_before_testing(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            with self.subTest(job=job):
                ran = self.ran(document, job, 1, "false", "true")
                commands = [step.get("run", "") for step in ran]
                setup = next(i for i, step in enumerate(ran) if step.get("name") == "Set up Bazel")
                enabled = interpolate(ran[setup]["with"].get("prepare-leg-tools", False),
                                      Evaluator({"github": {"job": job}}))
                postgres = [i for i, cmd in enumerate(commands) if "pg-connection-ceiling.sh" in cmd]
                if job == "test-browser":
                    self.assertEqual((enabled, postgres), (False, []))
                    continue
                self.assertEqual((enabled, len(postgres)), (True, 1))
                self.assertEqual(shlex.split(commands[postgres[0]])[-1], "$CI_LEG_TOOLS/connections")
                canary = next(i for i, cmd in enumerate(commands) if "ci-leg.sh docker-canary" in cmd)
                ordinary = next(i for i, cmd in enumerate(commands) if "ci-leg.sh ordinary" in cmd)
                self.assertLess(setup, canary)
                self.assertLess(postgres[0], ordinary)

    def ran(self, document, job, leg, empty, docker="false", case_name="pull request", tar_cache_match="", **tools):
        """The steps of a leg of job that run on the case (a pull request unless named), where
        restores wrote empty, docker and, for each variable tool named (uv, docker_plugin), its
        output."""
        case = next(case for case in CASES if case.name == case_name)
        steps = document["jobs"][job]["steps"]
        outputs = {step["id"]: {"outcome": "success", "outputs": {}} for step in steps if "id" in step}
        outputs["restores"]["outputs"] = {"empty": empty, "go-envoy-infra": "false", "dispatch-build-cache": "false",
                                          "docker": docker,
                                          **{tool.replace("_", "-"): value for tool, value in tools.items()}}
        if "worker-tar-cache" in outputs:
            outputs["worker-tar-cache"]["outputs"]["cache-matched-key"] = tar_cache_match
        context = case.context(document)
        pair_env = evaluated_env({"env": {"CI_DAILY_PAIR": document["env"]["CI_DAILY_PAIR"]}}, Evaluator(context))
        evaluator = Evaluator({**context, "env": pair_env, "matrix": {"leg": leg}, "steps": outputs})
        return [step for index, step in enumerate(steps) if runs(step, evaluator, f"{job} step {index}")]

    def test_an_empty_leg_runs_only_its_own_steps(self):
        # On a merge group an empty test-arm64 leg 1 also sets up Go and Bazel and runs the graph
        # checks; on a pull request build's leg 1 runs them, so no test leg does.
        document = load(CI_TEXT)
        for case_name in ("pull request", "merge group"):
            for job in TEST_JOBS:
                for leg in (1, 2):
                    for docker in ("false", "true"):
                        with self.subTest(case=case_name, job=job, leg=leg, docker=docker):
                            steps = document["jobs"][job]["steps"]
                            ran = self.ran(document, job, leg, "true", docker, case_name)
                            graph = job == "test-arm64" and leg == 1 and case_name != "pull request"
                            self.assertEqual([step.get("name") or step.get("uses") for step in ran
                                              if not leg_own(step) and not (graph and graph_step(step))], [])
                            owed = [step for step in steps
                                    if leg_own(step) and "github.event_name == 'schedule'" not in str(step.get("if", ""))
                                    and "inputs.daily-comparison" not in str(step.get("if", ""))]
                            self.assertEqual([step.get("name") or step.get("uses") for step in owed if step not in ran], [])
                            self.assertEqual(sum(1 for step in ran if graph_step(step)), 2 if graph else 0)

    def test_a_leg_with_tests_runs_its_setup(self):
        document = load(CI_TEXT)
        for case_name in ("pull request", "merge group"):
            for job in TEST_JOBS:
                for docker in ("false", "true"):
                    with self.subTest(case=case_name, job=job, docker=docker):
                        steps = document["jobs"][job]["steps"]
                        ran = self.ran(document, job, 1, "false", docker, case_name)
                        setup = [step for step in steps if "steps.restores.outputs.empty != 'true'" in str(step.get("if", ""))]
                        self.assertTrue(setup)
                        # The canary is set-up work too, which runs exactly where docker is true.
                        canaries = [step for step in setup if step.get("name") == self.CANARY]
                        self.assertEqual(len(canaries), self.CANARIES[job])
                        self.assertEqual([step["name"] for step in canaries if (step in ran) != (docker == "true")], [])
                        self.assertEqual([step.get("name") or step.get("uses") for step in setup
                                          if step not in ran and step not in canaries], [])
                        self.assertIn("Set up Bazel", [step.get("name") for step in ran])
                        # The graph checks' own setup runs only on an empty leg 1: a leg with tests
                        # set up already.
                        self.assertEqual([step["name"] for step in ran
                                          if str(step.get("name", "")).endswith("for the graph checks")], [])

    def test_worker_tar_cache_is_restored_only_for_ordinary_image_builds(self):
        document = load(CI_TEXT)
        for route, wanted, matched, restore in (
            ("merge group", "true", "archive-key", True),
            ("merge group", "true", "", True),
            ("merge group", "false", "", False),
            ("schedule", "true", "", False),
            ("train with daily-comparison", "true", "", False),
            ("named test-x86_64 on a branch", "true", "", False),
        ):
            with self.subTest(route=route, wanted=wanted, matched=matched):
                ran = self.ran(document, "test-x86_64", 1, "false", case_name=route,
                               worker_tar_cache=wanted, tar_cache_match=matched)
                self.assertEqual(any(step.get("id") == "worker-tar-cache" for step in ran), restore)
                self.assertEqual(any(step.get("name") == "Give the worker image build its restored tar cache"
                                     for step in ran), bool(matched))
        step = next(step for step in document["jobs"]["test-x86_64"]["steps"] if step.get("id") == "worker-tar-cache")
        step["if"] = step["if"].replace("env.CI_DAILY_PAIR", "env.UNMODELLED")
        with self.assertRaisesRegex(Refused, "env.UNMODELLED is outside the modelled contexts"):
            self.ran(document, "test-x86_64", 1, "false", case_name="merge group", worker_tar_cache="true")

    def graph_runs(self, document, job, variables):
        steps = document["jobs"][job]["steps"]
        reader = next(step for step in steps
                      if step.get("name") == "Read whether this leg runs a test that reads the build graph")
        writer = next(step for step in steps
                      if step.get("name") == "Write the build graph for this leg's tests that read it")
        case = next(case for case in CASES if case.name == "pull request")
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            selection = root / "ci-targets"
            selection.mkdir()
            (selection / "selection.json").write_text(json.dumps({
                "legs": {job: {"2": {"labels": ["//fixture:graph_test"], "env_inherit": variables}}}}))
            output = root / "output"
            output.touch()
            text = interpolate(str(reader["run"]), Evaluator({"matrix": {"leg": 2}}))
            result = subprocess.run(["bash", "-e", "-c", text], cwd=work, capture_output=True, text=True,
                                    env={**os.environ, "GITHUB_JOB": job, "RUNNER_TEMP": work,
                                         "GITHUB_OUTPUT": str(output)})
            self.assertEqual(result.returncode, 0, result.stderr)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        context = {**case.context(document), "matrix": {"leg": 2},
                   "steps": {"restores": {"outcome": "success", "outputs": {"empty": "false"}},
                             reader["id"]: {"outcome": "success", "outputs": outputs}}}
        self.assertTrue(runs(reader, Evaluator(context), f"{job} graph read"))
        self.assertLess(steps.index(reader), steps.index(writer))
        return runs(writer, Evaluator(context), f"{job} graph write")

    def test_a_leg_writes_a_graph_only_when_its_selection_names_the_graph_variable(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for variables, wanted in ((["CI_SIZE_GRAPH", "GITHUB_EVENT_NAME"], True),
                                      (["CI_SIZE_GRAPH_X"], False), ([], False)):
                with self.subTest(job=job, variables=variables):
                    self.assertEqual(self.graph_runs(document, job, variables), wanted)

    def test_graph_writing_gated_on_empty_alone_is_caught(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            writer = next(step for step in document["jobs"][job]["steps"]
                          if step.get("name") == "Write the build graph for this leg's tests that read it")
            writer["if"] = "steps.restores.outputs.empty != 'true'"
            with self.subTest(job=job):
                self.assertTrue(self.graph_runs(document, job, []))

    def test_a_setup_step_without_the_empty_condition_is_caught(self):
        document = load(CI_TEXT)
        install = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/install-pulumi")
        install.pop("if")
        ran = self.ran(document, "test-x86_64", 2, "true")
        self.assertEqual([step.get("uses") for step in ran if not leg_own(step)], ["./.github/actions/install-pulumi"])

    def test_a_variable_tool_installs_only_where_restores_says_a_test_declares_it(self):
        # ci-leg.sh restores writes <tool>=true where a test of the part declares the tool's
        # variable in env_inherit; each install of such a tool runs on that output alone.
        document = load(CI_TEXT)
        installs = {
            "test-x86_64": {"uv": ["./.github/actions/install-uv"],
                            "docker_plugin": ["./.github/actions/install-docker-plugin",
                                              "Hand the live tests the docker provider plugin"]},
        }
        tools = ("uv", "docker_plugin")
        for job, gated in installs.items():
            for tool, names in gated.items():
                with self.subTest(job=job, tool=tool):
                    wanted = self.ran(document, job, 1, "false", **{name: "true" if name == tool else "false" for name in tools})
                    unwanted = self.ran(document, job, 1, "false", **{name: "false" for name in tools})
                    def named(steps):
                        return [step.get("name") or step.get("uses") for step in steps]
                    self.assertEqual([name for name in names if name not in named(wanted)], [])
                    self.assertEqual([name for name in names if name in named(unwanted)], [])
        # No test leg installs Oh My Pi (prepare lays it out from Bazel's repository), Claude Code or
        # Codex (declared tools of the tests that run them, bazel/tools/defs.bzl).
        for job in TEST_JOBS:
            for action in ("install-omp", "install-claude-code", "install-codex"):
                with self.subTest(job=job, action=action):
                    self.assertNotIn(f"./.github/actions/{action}",
                                     [str(step.get("uses", "")) for step in document["jobs"][job]["steps"]])

    def test_a_variable_tool_install_gated_on_empty_alone_is_caught(self):
        document = load(CI_TEXT)
        install = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/install-uv")
        install["if"] = "steps.restores.outputs.empty != 'true'"
        ran = self.ran(document, "test-x86_64", 1, "false", uv="false")
        self.assertIn("./.github/actions/install-uv", [step.get("uses") for step in ran])

    # The host Go caches, with the chmod before each restore that follows another, and the families
    # each test job restores on restores' host-go alone (ci-leg.sh writes false on a pull request).
    HOST_GO = {"test-arm64": ["go-daemon-", "go-envoy-test-", "go-envoy-race-"],
               "test-x86_64": ["go-daemon-", "go-envoy-test-"]}
    HOST_GO_CHMODS = {"test-arm64": 2, "test-x86_64": 1}

    def host_go_steps(self, steps, job):
        restores = [step for step in steps if str(step.get("with", {}).get("key", "")).startswith(tuple(self.HOST_GO[job]))]
        chmods = [step for step in steps if str(step.get("name", "")).startswith("Make the module cache writable for the go-envoy-")
                  and "infra" not in str(step.get("name"))]
        return restores, chmods

    def host_go_problems(self, document):
        """Each way the host Go caches' steps of document fail to run on restores' host-go alone:
        a family or chmod missing, one that does not run where host-go is true on a pull request or
        a merge group, or one that runs where it is false."""
        problems = []
        for job, families in self.HOST_GO.items():
            restores, chmods = self.host_go_steps(document["jobs"][job]["steps"], job)
            found = sorted(next(f for f in families if str(step["with"]["key"]).startswith(f)) for step in restores)
            if found != sorted(families):
                problems.append(f"{job} restores {found}, not {sorted(families)}")
            if len(chmods) != self.HOST_GO_CHMODS[job]:
                problems.append(f"{job} holds {len(chmods)} chmod(s), not {self.HOST_GO_CHMODS[job]}")
            for case_name in ("pull request", "merge group"):
                wanted = self.ran(document, job, 1, "false", case_name=case_name, host_go="true")
                unwanted = self.ran(document, job, 1, "false", case_name=case_name, host_go="false")
                for step in restores + chmods:
                    what = step.get("name") or step["with"]["key"]
                    if step not in wanted:
                        problems.append(f"{job} on a {case_name}: {what} does not run where host-go is true")
                    if step in unwanted:
                        problems.append(f"{job} on a {case_name}: {what} runs where host-go is false")
        return problems

    def test_the_host_go_caches_restore_only_where_restores_says_host_go(self):
        self.assertEqual(self.host_go_problems(load(CI_TEXT)), [])

    def test_a_host_go_restore_gated_on_empty_alone_is_caught(self):
        document = load(CI_TEXT)
        restores, _ = self.host_go_steps(document["jobs"]["test-x86_64"]["steps"], "test-x86_64")
        restores[0]["if"] = "steps.restores.outputs.empty != 'true'"
        self.assertIn("test-x86_64 on a pull request: go-daemon-${{ runner.os }}-${{ runner.arch }}-go${{ steps.setup-go.outputs.go-version }} "
                      "runs where host-go is false", self.host_go_problems(document))

    def test_a_host_go_restore_dropped_on_the_group_route_is_caught(self):
        for planted in ("steps.restores.outputs.host-go == 'true' && github.event_name == 'pull_request'", None):
            with self.subTest(planted=planted):
                document = load(CI_TEXT)
                steps = document["jobs"]["test-arm64"]["steps"]
                restores, _ = self.host_go_steps(steps, "test-arm64")
                race = next(step for step in restores if str(step["with"]["key"]).startswith("go-envoy-race-"))
                if planted:
                    race["if"] = planted
                else:
                    steps.remove(race)
                self.assertTrue([problem for problem in self.host_go_problems(document)
                                 if problem.startswith("test-arm64") and ("merge group" in problem or "restores [" in problem)])

    def buildx_problems(self, document):
        """Each way test-x86_64's buildx setup fails to run on restores' buildx alone, on a pull
        request and on a merge group (ci-leg.sh writes false on a pull request)."""
        steps = [step for step in document["jobs"]["test-x86_64"]["steps"]
                 if str(step.get("uses", "")).startswith("docker/setup-buildx-action@")]
        if len(steps) != 1:
            return [f"test-x86_64 holds {len(steps)} buildx setup step(s), not 1"]
        problems = []
        for case_name in ("pull request", "merge group"):
            if steps[0] not in self.ran(document, "test-x86_64", 1, "false", case_name=case_name, buildx="true"):
                problems.append(f"on a {case_name} it does not run where buildx is true")
            if steps[0] in self.ran(document, "test-x86_64", 1, "false", case_name=case_name, buildx="false"):
                problems.append(f"on a {case_name} it runs where buildx is false")
        return problems

    def test_the_buildx_builder_starts_only_where_restores_says_buildx(self):
        self.assertEqual(self.buildx_problems(load(CI_TEXT)), [])

    def test_a_buildx_setup_dropped_on_the_group_route_or_gated_on_empty_is_caught(self):
        for planted in ("steps.restores.outputs.buildx == 'true' && github.event_name == 'pull_request'",
                        "steps.restores.outputs.empty != 'true'"):
            with self.subTest(planted=planted):
                document = load(CI_TEXT)
                step = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                            if str(step.get("uses", "")).startswith("docker/setup-buildx-action@"))
                step["if"] = planted
                self.assertTrue(self.buildx_problems(document))


class FreshPacking(unittest.TestCase):
    def test_selector_receives_the_same_fresh_input_as_the_test_step(self):
        document = load(CI_TEXT)
        selector = next(step for step in document["jobs"]["targets"]["steps"] if step.get("id") == "select")
        ordinary = next(step for step in document["jobs"]["test-arm64"]["steps"]
                        if "ci-leg.sh ordinary" in str(step.get("run", "")))
        self.assertEqual(selector.get("env", {}).get("CI_LEG_FRESH"),
                         ordinary["env"]["CI_LEG_FRESH"])
        self.assertEqual(selector["env"]["CI_LEG_FRESH"], "${{ inputs.fresh }}")
        del selector["env"]["CI_LEG_FRESH"]
        self.assertNotEqual(selector["env"].get("CI_LEG_FRESH"), ordinary["env"]["CI_LEG_FRESH"])


class DailyPair(unittest.TestCase):
    def spellings(self, document, case):
        evaluator = Evaluator(case.context(document))
        daily = next(step for step in document["jobs"]["test-arm64"]["steps"]
                     if "ci-leg.sh daily" in str(step.get("run", "")))
        return {"CI_DAILY_PAIR": evaluated_env(document, evaluator)["CI_DAILY_PAIR"] == "true",
                "the daily step": runs(daily, evaluator, "the daily step"),
                "daily-report": runs(document["jobs"]["daily-report"], evaluator, "daily-report")}

    def test_the_three_agree_on_every_case(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                want = case.event == "schedule" or bool(case.inputs.get("daily-comparison"))
                self.assertEqual(self.spellings(document, case), dict.fromkeys(
                    ("CI_DAILY_PAIR", "the daily step", "daily-report"), want))
        broken = mutate(("        if: ${{ !cancelled() && (github.event_name == 'schedule' && github.ref == 'refs/heads/main' "
                         "|| inputs.daily-comparison == true) }}",
                         "        if: ${{ !cancelled() && github.event_name == 'schedule' && github.ref == 'refs/heads/main' }}"))
        case = next(case for case in CASES if case.name == "train with daily-comparison")
        self.assertEqual(self.spellings(broken, case),
                         {"CI_DAILY_PAIR": True, "the daily step": False, "daily-report": True})


class MergeBotPush(unittest.TestCase):
    def concurrency(self, document, case):
        evaluator = Evaluator(case.context(document))
        return (interpolate(document["concurrency"]["group"], evaluator),
                truthy(interpolate(document["concurrency"]["cancel-in-progress"], evaluator)))

    def test_the_merge_bots_staging_push_is_never_cancelled(self):
        # A run of its own group, never cancelled: the bot binds the lowest push run of its branch,
        # and nothing else may cancel it.
        document = load(CI_TEXT)
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                group, cancel = self.concurrency(document, case)
                if case.bot:
                    self.assertEqual((group, cancel), (f"ci-merge-bot-{RUN_ID}", False))
                else:
                    self.assertNotIn("merge-bot", group)
        # The control: without its group, two pushes at one commit would share the commit's group.
        case = next(case for case in CASES if case.name == "merge bot staging push")
        self.assertEqual(self.concurrency(mutate(
            ("github.event_name == 'push' && format('merge-bot-{0}', github.run_id) || ", "")), case), (f"ci-{'c' * 40}", False))

    def test_ci_yaml_runs_on_a_push_of_the_bots_branches_alone(self):
        triggers = load(CI_TEXT).get("on", load(CI_TEXT).get(True)) or {}
        self.assertEqual(triggers.get("push"), {"branches": ["automation/merge-bot/**"]})
        self.assertNotIn("merge-bot", load(CI_TEXT)["run-name"])
        self.assertNotIn("merge-bot-staging", (triggers.get("workflow_dispatch") or {}).get("inputs") or {})


class EventFields(unittest.TestCase):
    """targets' "Record dispatch inputs" step, the producer of the event-fields artifact: the proof
    reader binds reports to its event name, commit, ref and pull request number, and the main bypass
    check reads `.inputs` of a force-march dispatch's run (main-bypass-check.yaml). It and its upload
    run on every pull request and every dispatch, and on no other event."""

    RECORD_IF = ("- name: Record dispatch inputs\n"
                 "        if: github.event_name == 'pull_request' || github.event_name == 'workflow_dispatch'\n")
    FIELDS = ("'{event_name: $event, sha: $sha, ref: $ref, "
              "pull_request: (.pull_request | if . then {number} else null end), inputs: .inputs}'")

    def produce(self, document, payload, event, ref):
        step = next(step for step in document["jobs"]["targets"]["steps"] if step.get("name") == "Record dispatch inputs")
        with tempfile.TemporaryDirectory(prefix="ci-route-event-fields-") as directory:
            files = Path(directory)
            (files / "event.json").write_text(json.dumps(payload))
            subprocess.run(["bash", "-e", "-c", step["run"]], check=True, capture_output=True, text=True,
                           env={**os.environ, "GITHUB_EVENT_PATH": str(files / "event.json"), "RUNNER_TEMP": str(files),
                                "GITHUB_EVENT_NAME": event, "GITHUB_SHA": "2" * 40, "GITHUB_REF": ref})
            return json.loads((files / "event-fields/event-fields.json").read_text())

    @staticmethod
    def recording(document):
        """The admitted cases on which the step and its upload run, by name: (record, keep)."""
        steps = {step.get("name"): step for step in document["jobs"]["targets"]["steps"]}
        return {case.name: (runs(steps["Record dispatch inputs"], Evaluator(case.context(document)), case.name),
                            runs(steps["Keep dispatch inputs"], Evaluator(case.context(document)), case.name))
                for case in CASES if not case.refusal}

    def test_every_pull_request_and_dispatch_records_its_event_fields(self):
        document = load(CI_TEXT)
        want = {case.name: (case.event in ("pull_request", "workflow_dispatch"),) * 2
                for case in CASES if not case.refusal}
        self.assertIn((True, True), want.values())
        self.assertIn((False, False), want.values())
        self.assertEqual(self.recording(document), want)
        inputs = {"migration-base": "1" * 40, "job": "", "two-builds-previous": "", "fresh": "false"}
        train = "refs/heads/force-march/train-1"
        payload = {"inputs": inputs, "ref": train, "sender": {"login": "sjawhar"}}
        self.assertEqual(self.produce(document, payload, "workflow_dispatch", train),
                         {"event_name": "workflow_dispatch", "sha": "2" * 40, "ref": train, "pull_request": None,
                          "inputs": inputs})
        pull = {"pull_request": {"number": 10768, "title": "a title"}, "sender": {"login": "sjawhar"}}
        self.assertEqual(self.produce(document, pull, "pull_request", "refs/pull/10768/merge"),
                         {"event_name": "pull_request", "sha": "2" * 40, "ref": "refs/pull/10768/merge",
                          "pull_request": {"number": 10768}, "inputs": None})
        # The controls: the producer narrowed to dispatches records no pull request; one that writes
        # the whole event keeps the sender beside the fields.
        narrowed = mutate((self.RECORD_IF, self.RECORD_IF.replace("github.event_name == 'pull_request' || ", "")))
        self.assertEqual(self.recording(narrowed)["pull request"], (False, True))
        whole = mutate((self.FIELDS, "."))
        self.assertEqual(self.produce(whole, payload, "workflow_dispatch", train), payload)


class Verdict(unittest.TestCase):
    # Once per test, not once per verdict: a test runs the judge dozens of times, and each parse of
    # ci.yaml costs more than the judge's own run. A control passes its changed document to script.
    @functools.cache
    def default_document(self):
        return load(CI_TEXT)

    def script(self, document=None):
        step = next(step for step in (document or self.default_document())["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertEqual(step["run"], ".github/scripts/ci-ok-judge.sh")
        self.assertEqual(step["env"]["NEEDS"], "${{ toJSON(needs) }}")
        self.assertEqual(step["env"]["UNTOUCHED"], "${{ steps.untouched.outputs.verdict }}")
        self.assertEqual(step["env"]["DECISION"], "${{ needs.gate.outputs.decision }}")
        self.assertEqual(step["env"]["CHECK"], "${{ needs.gate.outputs.check }}")
        self.assertEqual(step["env"]["WHY"], "${{ needs.gate.outputs.why }}")
        return (REPO / step["run"]).read_text()

    def verdict(self, results, text=None, event="pull_request", untouched="", decision="", why="", check="", ref=""):
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        return self.judged(json.dumps(needs), text, event=event, untouched=untouched, decision=decision, why=why,
                           check=check, ref=ref)

    def judged(self, needs, text=None, event="pull_request", untouched="", decision="", why="", check="", ref=""):
        """The judge run with NEEDS exactly as given; None leaves it unset."""
        with tempfile.TemporaryDirectory(prefix="ci-route-verdict-") as directory:
            script = Path(directory) / "ci-ok-judge.sh"
            script.write_text(self.script() if text is None else text)
            env = {**os.environ, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "UNTOUCHED": untouched,
                   "DECISION": decision, "CHECK": check, "WHY": why,
                   "GITHUB_STEP_SUMMARY": str(Path(directory) / "summary")}
            env.pop("NEEDS", None)
            if needs is not None:
                env["NEEDS"] = needs
            return subprocess.run(["bash", str(script)], env=env, capture_output=True, text=True)

    def broken(self, old, new):
        text = self.script()
        self.assertIn(old, text)
        return text.replace(old, new)

    @staticmethod
    def verdict_starts(document, case, **status):
        """Whether ci-ok's own `if:` starts it on a run in that status: failure=True, a job it needs
        failed; cancelled=True, the run was cancelled."""
        return runs(document["jobs"]["ci-ok"], Evaluator(case.context(document), **status), f"ci-ok {case.name}")

    @staticmethod
    def judge_starts(document, case, **status):
        """Whether ci-ok's step "Judge every job of this run" runs after earlier steps in that status."""
        step = next(step for step in document["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        return runs(step, Evaluator(case.context(document), **status), f"ci-ok judge {case.name}")

    JOB_IF = "${{ (github.event_name == 'merge_group' && always() || !cancelled()) && (github.event_name != 'workflow_dispatch'"
    JUDGE_IF = "- name: Judge every job of this run\n        if: ${{ github.event_name == 'merge_group' && always() || !cancelled() }}\n"

    def test_a_cancelled_run_starts_no_verdict_and_a_failed_one_does(self):
        # A cancelled run starts no ci-ok on a runner, which held the next run of its group until it
        # ended; a run whose job failed or was skipped still starts it, so a failed router or test
        # fails the verdict. A merge group is the exception: main's queue builds one entry at a time
        # and waits up to 180 minutes for ci-ok, so a merge group cancelled by hand still starts
        # ci-ok and its judge step, which fail it within minutes.
        document = load(CI_TEXT)
        admitted = [case for case in CASES if started(document, case, case.refusal is not None)["ci-ok"] != "skipped"]
        self.assertTrue(any(case.event == "pull_request" for case in admitted))
        self.assertTrue(any(case.event == "merge_group" for case in admitted))
        for case in admitted:
            with self.subTest(case=case.name):
                self.assertTrue(self.verdict_starts(document, case, failure=True))
                self.assertTrue(self.judge_starts(document, case, failure=True))
                merge_group = case.event == "merge_group"
                self.assertEqual(self.verdict_starts(document, case, cancelled=True), merge_group)
                self.assertEqual(self.judge_starts(document, case, cancelled=True), merge_group)
        merge_groups = [case for case in admitted if case.event == "merge_group"]
        others = [case for case in admitted if case.event != "merge_group"]
        # Every other admitted route is held to no start on a cancelled run above, the merge bot's
        # staging push among them: the bot pushes a cancelled staging again.
        self.assertLessEqual({"merge bot staging push", "pull request", "train by sjawhar", "schedule"},
                             {case.name for case in others})
        # The controls. The job under always(), as #9174 left it, starts on every cancelled run.
        broken = mutate((self.JOB_IF, "${{ always() && (github.event_name != 'workflow_dispatch'"))
        self.assertTrue(all(self.verdict_starts(broken, case, cancelled=True) for case in others))
        # The job without its merge_group term starts on no cancelled merge group.
        broken = mutate((self.JOB_IF, "${{ !cancelled() && (github.event_name != 'workflow_dispatch'"))
        self.assertFalse(any(self.verdict_starts(broken, case, cancelled=True) for case in merge_groups))
        # The judge step: without its merge_group term it skips on a cancelled merge group; under
        # success() it skips after a failed job; under always() it runs on every cancelled run.
        for replacement, status, cases, expect in (
                ("${{ !cancelled() }}", {"cancelled": True}, merge_groups, False),
                ("success()", {"failure": True}, admitted, False),
                ("always()", {"cancelled": True}, others, True)):
            with self.subTest(judge=replacement):
                broken = mutate((self.JUDGE_IF, self.JUDGE_IF.replace(
                    "${{ github.event_name == 'merge_group' && always() || !cancelled() }}", replacement)))
                self.assertTrue(all(self.judge_starts(broken, case, **status) == expect for case in cases))

    LEG_STEPS = ("Keep the ordinary run's evidence", "Keep this leg's evidence", "Judge this leg",
                 "Warn that this leg's evidence was not kept")
    # The warning step is the host legs' alone; test-browser's upload fails its leg, so it needs none.
    WARNING = "Warn that this leg's evidence was not kept"
    WARNING_JOBS = ("test-arm64", "test-x86_64")

    @staticmethod
    def leg_steps_run(document, upload="failure", **status):
        """Whether each test job's evidence, upload, verdict and warning steps run in a pull
        request's leg after earlier steps in that status, by (job, step); the warning reads the
        upload step's outcome, `upload`."""
        case = next(case for case in CASES if case.name == "pull request")
        context = case.context(document)
        evaluator = Evaluator({**context, "steps": {**context.get("steps", {}), "upload": {"outcome": upload}}},
                              **status)
        return {(job, step["name"]): runs(step, evaluator, f"{job} {step['name']}")
                for job in TEST_JOBS for step in document["jobs"][job]["steps"]
                if step.get("name") in Verdict.LEG_STEPS}

    def test_a_cancelled_leg_keeps_no_evidence_and_a_failed_one_does(self):
        # They keep a failed test's evidence and verdict, but a cancelled leg runs none of them: each
        # would hold the newer run of the group until it ended.
        document = load(CI_TEXT)
        after_failure = self.leg_steps_run(document, failure=True)
        self.assertEqual(len(after_failure),
                         len(TEST_JOBS) * (len(self.LEG_STEPS) - 1) + len(self.WARNING_JOBS), after_failure)
        self.assertTrue(all(after_failure.values()), after_failure)
        self.assertFalse(any(self.leg_steps_run(document, cancelled=True).values()))
        # The warning is the host legs' alone, and it names no artifact that the upload kept.
        self.assertEqual({job for (job, name) in after_failure if name == self.WARNING}, set(self.WARNING_JOBS))
        after_upload = self.leg_steps_run(document, upload="success")
        self.assertEqual({key for key, go in after_upload.items() if not go},
                         {(job, self.WARNING) for job in self.WARNING_JOBS})
        # The controls: each step back under always() runs on a cancelled run, in every test job.
        # The upload carries `id: upload` on the host legs, and test-browser has an upload step of
        # its own, so both of its places go back.
        cancelled_if, always_if = "        if: ${{ !cancelled() }}\n", "        if: always()\n"
        places = {name: [(f"        name: {name}\n", cancelled_if, always_if)] for name in self.LEG_STEPS}
        places["Keep this leg's evidence"] = [
            ("        name: Keep this leg's evidence\n        id: upload\n", cancelled_if, always_if),
            ("      - name: Keep this leg's evidence\n", cancelled_if, always_if)]
        places[self.WARNING] = [(f"        name: {self.WARNING}\n",
                                 "        if: ${{ !cancelled() && steps.upload.outcome != 'success' }}\n",
                                 "        if: always() && steps.upload.outcome != 'success'\n")]
        for name in self.LEG_STEPS:
            with self.subTest(step=name):
                broken = mutate(*[(head + old, head + new) for head, old, new in places[name]])
                ran = self.leg_steps_run(broken, cancelled=True)
                jobs = self.WARNING_JOBS if name == self.WARNING else TEST_JOBS
                self.assertEqual({key for key, go in ran.items() if go}, {(job, name) for job in jobs})

    NEEDS_REFUSED = "::error::ci-ok fails: NEEDS, the results of the jobs ci-ok needs, is not a non-empty JSON object"

    def test_a_needs_that_is_no_non_empty_object_fails_before_any_job_is_judged(self):
        # An empty NEEDS or an empty object would judge no job and pass, so a step whose NEEDS evaluated to
        # nothing would pass every run; every other NEEDS that is not one non-empty object gets the same error.
        for needs in ("", "{}", "null", "[]", None, '{} {"targets": {"result": "success"}}'):
            with self.subTest(needs=needs):
                ran = self.judged(needs)
                self.assertNotEqual(ran.returncode, 0)
                self.assertIn(self.NEEDS_REFUSED, ran.stdout)
        # The control: the judge without its refusal passes an empty NEEDS and an empty object.
        broken = self.broken("""if ! jq -se 'length == 1""", "if false && ! jq -se '.")
        for needs in ("", "{}"):
            with self.subTest(control=needs):
                self.assertEqual(self.judged(needs, broken).returncode, 0)

    def test_the_judge_step_hands_it_every_needed_jobs_result(self):
        self.script()
        # The control: a copy of ci.yaml whose step hands the judge anything but toJSON(needs) is refused.
        for changed in ("${{ toJSON(needs.targets) }}", "${{ toJSON(steps) }}", "''"):
            with self.subTest(needs=changed):
                document = mutate(("NEEDS: ${{ toJSON(needs) }}", f"NEEDS: {changed}"))
                with self.assertRaises(AssertionError):
                    self.script(document)

    # The refs each event's run carries, off the merge bot's staging push.
    OTHER_REFS = (("merge_group", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}"), ("pull_request", "refs/pull/42/merge"),
                  ("workflow_dispatch", "refs/heads/main"), ("schedule", "refs/heads/main"))

    def test_a_scan_its_own_condition_skipped_fails_nothing_off_the_staging_push(self):
        every = {name: "success" for name in CI_OK_NEEDS}
        for event, ref in self.OTHER_REFS:
            with self.subTest(event=event):
                self.assertEqual(self.verdict({**every, "private-names": "skipped"}, event=event, ref=ref).returncode, 0)

    # The runs off the staging push where the scan runs: a merge group's first attempt and the
    # scheduled run.
    SCANNED_REFS = (OTHER_REFS[0], OTHER_REFS[3])

    def failed_scan_faults(self, text=None):
        """Each run where the scan ran and ended failed or cancelled that the judge (text, or the real
        one) does not fail by naming private-names."""
        every = {name: "success" for name in CI_OK_NEEDS}
        faults = []
        for event, ref in self.SCANNED_REFS:
            for result in ("failure", "cancelled"):
                ran = self.verdict({**every, "private-names": result}, text, event=event, ref=ref)
                if ran.returncode != 1 or "::error::ci-ok fails: private-names did not succeed" not in ran.stdout:
                    faults.append((event, result))
        return faults

    def test_a_failed_scan_fails_the_verdict_wherever_it_ran(self):
        self.assertEqual(self.failed_scan_faults(), [])

    def test_the_failed_scan_row_holds_on_a_judge_that_reads_private_names(self):
        # The control for the row above: a judge without the exclusion meets its check, and one that
        # leaves private-names out of the jobs it judges is named on every run.
        exclusion = ' | select(.key != "private-names")'
        anchor = ".targets.result as $targets | to_entries[]"
        reads = self.script().replace(exclusion, "")
        self.assertIn(anchor, reads)
        self.assertEqual(self.failed_scan_faults(reads), [])
        self.assertEqual(self.failed_scan_faults(reads.replace(anchor, anchor + exclusion, 1)),
                         [(event, result) for event, _ in self.SCANNED_REFS for result in ("failure", "cancelled")])

    def test_a_failed_private_names_fails_the_verdict_wherever_it_ran(self):
        # main's ruleset requires ci-ok, not the scan's own check run, so ci-ok fails wherever the scan
        # ran and failed, whatever the event: a merge group's first attempt, the scheduled run and the
        # merge bot's staging push.
        every = {name: "success" for name in CI_OK_NEEDS} | {"private-names": "success"}
        ran_on = (*self.SCANNED_REFS, ("push", STAGING_REF))
        for event, ref in ran_on:
            self.assertEqual(self.verdict(every, event=event, ref=ref).returncode, 0, event)
            for result in ("failure", "cancelled"):
                with self.subTest(event=event, result=result):
                    ran = self.verdict({**every, "private-names": result}, event=event, ref=ref)
                    self.assertEqual(ran.returncode, 1)
                    self.assertIn("::error::ci-ok fails: private-names did not succeed", ran.stdout)
        # A pull request's run, where the scan skipped by its own condition, still passes.
        self.assertEqual(self.verdict({**every, "private-names": "skipped"}, event="pull_request").returncode, 0)
        # The control: a copy that leaves private-names out of the jobs it judges passes each run
        # whose scan failed but the staging push's.
        broken = self.broken("'.targets.result as $targets | to_entries[]\n",
                             "'.targets.result as $targets | to_entries[] | select(.key != \"private-names\")\n")
        for event, ref in self.SCANNED_REFS:
            self.assertEqual(self.verdict({**every, "private-names": "failure"}, broken, event=event,
                                          ref=ref).returncode, 0, event)

    def test_the_staging_push_requires_private_names_to_have_run_and_passed(self):
        # The merge bot reads ci-ok alone, so on its staging push ci-ok fails unless the scan ran and
        # succeeded: absent, skipped, failed or cancelled. A scan that ran and did not succeed fails as
        # every other job does, and one that did not run fails by the staging rule.
        every = {name: "success" for name in CI_OK_NEEDS}
        self.assertEqual(self.verdict({**every, "private-names": "success"}, event="push", ref=STAGING_REF).returncode, 0)
        for scan in ("skipped", None, "failure", "cancelled"):
            with self.subTest(scan=scan):
                results = every if scan is None else {**every, "private-names": scan}
                ran = self.verdict(results, event="push", ref=STAGING_REF)
                self.assertEqual(ran.returncode, 1)
                self.assertIn("::error::ci-ok fails: private-names did not succeed" if scan in ("failure", "cancelled")
                              else f"private-names ended {scan or 'absent'}; a merge-bot staging push requires its public scan",
                              ran.stdout)
        # The control: a copy whose judge drops the staging rule passes a staging push whose scan skipped.
        broken = self.broken('[ "$staging" = false ] ||', "true ||")
        self.assertEqual(self.verdict({**every, "private-names": "skipped"}, broken, event="push",
                                      ref=STAGING_REF).returncode, 0)

    def test_a_re_run_attempt_of_the_staging_push_reads_the_scan_attempt_1_left(self):
        # GitHub re-runs failed jobs and the jobs that need them, and a job it leaves keeps attempt 1's
        # result, which the re-run jobs read (docs.github.com, "Re-running workflows and jobs"). The
        # scan runs on attempt 1 alone, so a re-run attempt's ci-ok reads one of two things.
        document = load(CI_TEXT)
        rerun = next(case for case in CASES if case.name == "merge bot staging push re-run")
        self.assertFalse(runs(document["jobs"]["private-names"], Evaluator(rerun.context(document)), rerun.name))
        every = {name: "success" for name in CI_OK_NEEDS}
        # A failed-jobs re-run after attempt 1's scan passed leaves the scan, whose kept success the
        # rule passes.
        self.assertEqual(self.verdict({**every, "private-names": "success"}, event="push", ref=STAGING_REF).returncode, 0)
        # A failed-jobs re-run after attempt 1's scan failed re-runs it, and so does a re-run of every
        # job: on attempt 2 it skips, and the rule fails the unscanned run.
        ran = self.verdict({**every, "private-names": "skipped"}, event="push", ref=STAGING_REF)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("private-names ended skipped; a merge-bot staging push requires its public scan", ran.stdout)
        # Either way ci-ok's first step fails every re-run attempt of the push
        # (test_ci_ok_refuses_a_merge_groups_re_run_attempt), so no reading of attempt 2 lands a group.

    def test_every_job_passed_or_skipped_by_its_own_condition(self):
        every = {name: "success" for name in CI_OK_NEEDS}
        self.assertEqual(self.verdict(every).returncode, 0)
        skipped = {**every, "test-browser": "skipped"}
        self.assertEqual(self.verdict(skipped).returncode, 0)
        # Off a pull request build skips by its own condition, as a test job does on a route that
        # does not start it.
        for job in ("build", "test-browser"):
            with self.subTest(skipped=job):
                self.assertEqual(self.verdict({**every, job: "skipped"}, event="merge_group").returncode, 0)

    def checked(self, results, text=None):
        """The judge (text, or the real one) over a pull request's run whose gate decided check and
        named the plain ci-ok."""
        return self.verdict(results, text, decision="check", check="ci-ok", why="the gate decided check")

    def test_a_checked_pull_request_fails_a_skipped_build_or_test_job(self):
        # On a pull request whose gate decided check, the own `if:` of build and of each test job
        # starts it, so a skip there means a cheap check did not run, and ci-ok fails though
        # targets succeeded. private-names and daily-report skip there by conditions of their own.
        run = {name: "success" for name in CI_OK_NEEDS} | {"private-names": "skipped", "daily-report": "skipped"}
        self.assertEqual(self.checked(run).returncode, 0)
        for job in ("build", *TEST_JOBS):
            with self.subTest(skipped=job):
                ran = self.checked({**run, job: "skipped"})
                self.assertEqual(ran.returncode, 1, ran.stdout + ran.stderr)
                self.assertIn(f"::error::ci-ok fails: {job} skipped on a pull request whose gate decided check, "
                              "so its cheap checks did not run", ran.stdout)
        ran = self.checked({**run, "build": "skipped", "test-browser": "skipped"})
        self.assertRegex(ran.stdout, r"::error::ci-ok fails: (build,test-browser|test-browser,build) skipped")
        # A merge group's skipped build is its own condition's, and so is a pull request's whose
        # gate gave no decision, which posts no plain ci-ok.
        self.assertEqual(self.verdict({**run, "build": "skipped"}, event="merge_group").returncode, 0)
        self.assertEqual(self.verdict({**run, "build": "skipped"}).returncode, 0)
        # The control: a judge without the rule passes a checked run whose build skipped.
        broken = self.broken('if [ "${GITHUB_EVENT_NAME:-}" = pull_request ] && [ "${DECISION:-}" = check ]; then',
                             "if false; then")
        self.assertEqual(self.checked({**run, "build": "skipped"}, broken).returncode, 0)

    def test_a_failure_or_a_skip_after_targets_failed_fails(self):
        every = {name: "success" for name in CI_OK_NEEDS}
        for job, result in (("pr-title", "failure"), ("test-x86_64", "failure"),
                            ("test-browser", "cancelled"), ("test-arm64", "failure")):
            ran = self.verdict({**every, job: result})
            self.assertEqual(ran.returncode, 1, job)
            self.assertIn(f"{job} did not succeed", ran.stdout + ran.stderr)
        refused = {name: "skipped" for name in WORK_JOBS} | {"targets": "failure", "pr-title": "success"}
        ran = self.verdict(refused)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("targets", ran.stdout)
        self.assertRegex(ran.stdout, r"::error::ci-ok fails: (\S+,)*test-arm64")

    def test_skipped_targets_never_passes_even_if_every_other_job_succeeded(self):
        every = {name: "success" for name in CI_OK_NEEDS}
        for results in ({**every, "targets": "skipped"},
                        {**every, **{name: "skipped" for name in WORK_JOBS}, "targets": "skipped"}):
            ran = self.verdict(results)
            self.assertEqual(ran.returncode, 1)
            self.assertIn("targets", ran.stdout)
        broken = self.broken(' or $targets != "success"', "")
        self.assertEqual(self.verdict({**every, "targets": "skipped"}, broken).returncode, 0)

    def planning_fault_faults(self, document, case, targets, judge=None):
        """After targets fails or skips, no build, test, or selection relay should start.
        The ci-ok verdict must start on a judged route, fail, and name targets.
        `judge` can replace the real verdict for a fault control.
        On a pull request the gate decided check, the one decision whose run starts build and test
        jobs."""
        results = started(document, case, False, planted={"targets": targets})
        faults = [f"{job} starts after targets ended {targets}" for job in ("build", *TEST_JOBS, "selection-report")
                  if results[job] != "skipped"]
        if faults:
            return faults
        if results["ci-ok"] == "skipped":
            return [f"ci-ok does not start after targets ended {targets}"]
        pull = case.event == "pull_request"
        ran = self.verdict({need: results[need] for need in needs_of(document["jobs"]["ci-ok"])}, judge,
                           event=case.event, ref=case.ref, decision="check" if pull else "",
                           check=GATE.CHECK if pull else "")
        if ran.returncode != 1 or not re.search(r"::error::ci-ok fails: (\S+,)*targets[, ]", ran.stdout):
            faults.append(f"ci-ok's verdict after targets ended {targets} exits {ran.returncode}: {ran.stdout.strip()}")
        return faults

    def test_a_planning_fault_starts_no_test_job_and_fails_ci_ok(self):
        document = load(CI_TEXT)
        cases = {case.name: case for case in CASES}
        for name, targets in PLANNING_FAULTS:
            with self.subTest(case=name, targets=targets):
                self.assertEqual(self.planning_fault_faults(document, cases[name], targets), [])
        # The controls. A build or test job whose `if:` drops targets' success starts after each
        # planted fault on a route its other conditions admit, and is named: build on the pull
        # request alone, since it starts on no other route.
        for job in ("build", *TEST_JOBS):
            head = f"  {job}:\n    needs: [gate, targets]\n    if: ${{{{ !cancelled() && "
            broken = mutate((head + "needs.targets.result == 'success' && ", head))
            for name, targets in PLANNING_FAULTS:
                admitted = job != "build" or cases[name].event == "pull_request"
                with self.subTest(control=job, case=name, targets=targets):
                    self.assertEqual(self.planning_fault_faults(broken, cases[name], targets),
                                     [f"{job} starts after targets ended {targets}"] if admitted else [])
        # ci-ok without its status function reads success() up its needs and skips after a failed
        # targets, so no verdict posts; a judge that passes every skipped job passes a skipped
        # targets; a judge that leaves targets out fails without naming it.
        broken = mutate((self.JOB_IF, "${{ !(github.event.label.name"))
        lenient = self.broken(' or $targets != "success"', "")
        blind = self.broken("'.targets.result as $targets | to_entries[]\n",
                            "'.targets.result as $targets | to_entries[] | select(.key != \"targets\")\n")
        for name in sorted({name for name, _ in PLANNING_FAULTS}):
            with self.subTest(control="ci-ok", case=name):
                self.assertEqual(self.planning_fault_faults(broken, cases[name], "failure"),
                                 ["ci-ok does not start after targets ended failure"])
                faults = self.planning_fault_faults(document, cases[name], "skipped", lenient)
                self.assertEqual(len(faults), 1, faults)
                self.assertTrue(faults[0].startswith("ci-ok's verdict after targets ended skipped exits 0"), faults)
                for targets in ("failure", "skipped"):
                    faults = self.planning_fault_faults(document, cases[name], targets, blind)
                    self.assertEqual(len(faults), 1, faults)
                    self.assertTrue(faults[0].startswith(f"ci-ok's verdict after targets ended {targets} exits 1"), faults)

    def test_a_planning_fault_on_a_variant_starts_no_test_job_and_fails_ci_ok(self):
        document = load(CI_TEXT)
        cases = {case.name: case for case in CASES}
        for name, targets in PLANNING_FAULT_VARIANTS:
            with self.subTest(case=name, targets=targets):
                self.assertEqual(self.planning_fault_faults(document, cases[name], targets), [])
        # The controls of PLANNING_FAULTS, on each variant: a build or test job whose `if:` drops
        # targets' success starts and is named, build on a pull request alone; ci-ok without its
        # status function does not start; a judge that passes a skipped job whatever targets did
        # passes a skipped targets, but on the merge bot's re-run, whose private-names skipped; a
        # judge that leaves targets out fails without naming it.
        for job in ("build", *TEST_JOBS):
            head = f"  {job}:\n    needs: [gate, targets]\n    if: ${{{{ !cancelled() && "
            broken = mutate((head + "needs.targets.result == 'success' && ", head))
            for name, targets in PLANNING_FAULT_VARIANTS:
                admitted = job != "build" or cases[name].event == "pull_request"
                with self.subTest(control=job, case=name, targets=targets):
                    self.assertEqual(self.planning_fault_faults(broken, cases[name], targets),
                                     [f"{job} starts after targets ended {targets}"] if admitted else [])
        broken = mutate((self.JOB_IF, "${{ !(github.event.label.name"))
        lenient = self.broken(' or $targets != "success"', "")
        blind = self.broken("'.targets.result as $targets | to_entries[]\n",
                            "'.targets.result as $targets | to_entries[] | select(.key != \"targets\")\n")
        for name, targets in PLANNING_FAULT_VARIANTS:
            with self.subTest(control="ci-ok", case=name, targets=targets):
                self.assertEqual(self.planning_fault_faults(broken, cases[name], targets),
                                 [f"ci-ok does not start after targets ended {targets}"])
                if targets == "skipped":
                    faults = self.planning_fault_faults(document, cases[name], targets, lenient)
                    self.assertEqual(len(faults), 1, faults)
                    exits = 1 if cases[name].bot and cases[name].attempt != "1" else 0
                    self.assertTrue(faults[0].startswith(f"ci-ok's verdict after targets ended skipped exits {exits}"), faults)
                faults = self.planning_fault_faults(document, cases[name], targets, blind)
                self.assertEqual(len(faults), 1, faults)
                self.assertTrue(faults[0].startswith(f"ci-ok's verdict after targets ended {targets} exits 1"), faults)

    def test_failed_selection_never_starts_the_opted_in_relay(self):
        case = next(case for case in CASES if case.name == "merge bot staging push with member reports")
        head = "  selection-report:\n    needs: [gate, targets]\n    if: ${{ !cancelled() && "
        broken = mutate((head + "needs.targets.result == 'success' && ", head))
        for targets in ("failure", "skipped"):
            self.assertEqual(self.planning_fault_faults(load(CI_TEXT), case, targets), [])
            self.assertEqual(self.planning_fault_faults(broken, case, targets),
                             [f"selection-report starts after targets ended {targets}"])

    def unjudged_fault_faults(self, document, case, targets):
        """What a run of a route whose ci-ok does not start does wrong after targets ended `targets`,
        as text lines: each build or test job its `if:` starts, else a ci-ok that starts, else after
        a failed targets a run that does not fail, with no failed job that fails it (a job with
        continue-on-error fails no run), and after a skipped targets a targets whose own `if:` skips
        it on this route. A run whose every job skipped concludes skipped, which GitHub counts as a
        pass, so on these routes a skipped targets must be one only a test plants."""
        results = started(document, case, False, planted={"targets": targets})
        faults = [f"{job} starts after targets ended {targets}" for job in ("build", *TEST_JOBS)
                  if results[job] != "skipped"]
        if faults:
            return faults
        if results["ci-ok"] != "skipped":
            return [f"ci-ok starts after targets ended {targets}, on a route listed as starting none"]
        if targets == "failure":
            failing = [name for name, result in results.items()
                       if result == "failure" and document["jobs"][name].get("continue-on-error") is not True]
            return [] if failing else ["the run does not fail after targets ended failure: no failed job fails it"]
        if not runs(document["jobs"]["targets"], Evaluator(case.context(document)), case.name):
            return ["targets' own if: skips it here, so the run's every job skips and the run concludes skipped"]
        return []

    def test_a_planning_fault_on_a_route_without_ci_ok_starts_no_test_job_and_fails_the_run(self):
        document = load(CI_TEXT)
        cases = {case.name: case for case in CASES}
        for name, targets in UNJUDGED_FAULTS:
            with self.subTest(case=name, targets=targets):
                self.assertEqual(self.unjudged_fault_faults(document, cases[name], targets), [])
        # The controls. One branch of a test job's `if:` outside targets' success: the job's named
        # dispatch, and test-x86_64's release. The job then starts on each case of that branch, and
        # is named; the other cases, and PLANNING_FAULTS, which name no job, still pass.
        controls = [(job, f" || inputs.job == '{job}'", {name for name, _ in UNJUDGED_FAULTS if cases[name].job == job})
                    for job in TEST_JOBS]
        controls.append(("test-x86_64", " || (inputs.two-builds-previous != '' && inputs.job == '')",
                         {name for name, _ in UNJUDGED_FAULTS if cases[name].route == "release"}))
        for job, branch, hit in controls:
            self.assertTrue(hit, branch)
            broken = unguarded(job, branch)
            for name, targets in UNJUDGED_FAULTS:
                with self.subTest(control=job + branch, case=name, targets=targets):
                    self.assertEqual(self.unjudged_fault_faults(broken, cases[name], targets),
                                     [f"{job} starts after targets ended {targets}"] if name in hit else [])
            for name, targets in PLANNING_FAULTS:
                with self.subTest(control=job + branch, kept=name, targets=targets):
                    self.assertEqual(self.planning_fault_faults(broken, cases[name], targets), [])
        # A refused dispatch that names test-browser starts it once its named branch is outside the
        # guard, since a refusal fails targets.
        refused = cases["test-browser on the train"]
        self.assertEqual(mismatches(document, refused), [])
        self.assertIn("a refused route starts work jobs ['test-browser']",
                      mismatches(unguarded("test-browser", " || inputs.job == 'test-browser'"), refused))
        # A ci-ok that starts on every dispatch, a targets whose failure fails no run, and a targets
        # that skips itself on a dispatch are each named on every case they reach.
        judged, continuing, skipping = load(CI_TEXT), load(CI_TEXT), load(CI_TEXT)
        judged["jobs"]["ci-ok"]["if"] = "${{ !cancelled() }}"
        continuing["jobs"]["targets"]["continue-on-error"] = True
        skipping["jobs"]["targets"]["if"] = f"github.event_name != 'workflow_dispatch' && ({skipping['jobs']['targets']['if']})"
        for name, targets in UNJUDGED_FAULTS:
            with self.subTest(control="ci-ok, targets", case=name, targets=targets):
                self.assertEqual(self.unjudged_fault_faults(judged, cases[name], targets),
                                 [f"ci-ok starts after targets ended {targets}, on a route listed as starting none"])
                self.assertEqual(self.unjudged_fault_faults(continuing, cases[name], targets), [] if targets == "skipped" else
                                 ["the run does not fail after targets ended failure: no failed job fails it"])
                self.assertEqual(self.unjudged_fault_faults(skipping, cases[name], targets), [] if targets == "failure" else
                                 ["targets' own if: skips it here, so the run's every job skips and the run concludes skipped"])

    def test_every_admitted_case_has_its_planning_faults(self):
        # Every admitted case but a draft's run, whose targets skips itself by its own `if:`, and a
        # pull request's run whose gate decides held or stale, which starts no build and no test job
        # whatever targets did, is planted failed and skipped in exactly one of the three lists, so
        # a new admitted case is planted too.
        lists = (PLANNING_FAULTS, PLANNING_FAULT_VARIANTS, UNJUDGED_FAULTS)
        planted = [(name, targets) for faults in lists for name, targets in faults]
        self.assertEqual(len(planted), len(set(planted)))
        admitted = {case.name for case in CASES
                    if not case.refusal and not case.draft and case.decision in (None, "check")}
        self.assertEqual(set(planted), {(name, targets) for name in admitted for targets in ("failure", "skipped")})

    def test_only_a_pass_of_the_untouched_step_admits_a_failed_test_job(self):
        every = {name: "success" for name in CI_OK_NEEDS}
        for job in ("test-arm64", "test-x86_64", "test-browser"):
            ran = self.verdict({**every, job: "failure"}, event="merge_group", untouched="pass")
            self.assertEqual(ran.returncode, 0, (job, ran.stdout, ran.stderr))
            self.assertIn(f"ci-ok passes with {job} failed", ran.stdout)
            for untouched in ("", "fail", "unknown", "PASS"):
                self.assertEqual(self.verdict({**every, job: "failure"}, event="merge_group",
                                              untouched=untouched).returncode, 1, (job, untouched))
            self.assertEqual(self.verdict({**every, job: "cancelled"}, event="merge_group",
                                          untouched="pass").returncode, 1, job)
        for job in ("pr-title", "envoy-go-legs", "envoy-go-race-docs", "targets"):
            self.assertEqual(self.verdict({**every, "test-arm64": "failure", job: "failure"}, event="merge_group",
                                          untouched="pass").returncode, 1, job)
        # The control: a copy that admits whatever the step said passes a failure it did not read.
        broken = self.broken('if [ "${UNTOUCHED:-}" = pass ]; then', "if true; then")
        self.assertEqual(self.verdict({**every, "test-arm64": "failure"}, broken, event="merge_group").returncode, 0)

    def test_the_untouched_step_runs_only_on_a_groups_first_attempt_after_a_failed_test_job(self):
        document = load(CI_TEXT)
        step = next(step for step in document["jobs"]["ci-ok"]["steps"] if step.get("id") == "untouched")
        for case in CASES:
            if case.refusal:
                continue
            context = case.context(document)
            group = case.attempt == "1" and (case.event == "merge_group" or case.bot)
            for results, failed in (({"test-arm64": "failure"}, True), ({"test-browser": "failure"}, True),
                                    ({"test-arm64": "cancelled"}, False), ({"pr-title": "failure"}, False)):
                context["needs"] = {job: {"result": "success", "outputs": {}} for job in CI_OK_NEEDS}
                for job, result in results.items():
                    context["needs"][job]["result"] = result
                with self.subTest(case=case.name, results=results):
                    self.assertEqual(runs(step, Evaluator(context), case.name), group and failed)

    def test_a_merge_groups_re_run_attempt_is_checked_and_the_bots_is_refused(self):
        # A merge group's failed jobs may be re-run on the same commit, GitHub's standard retry: no
        # step of pr-title or ci-ok that reads the attempt runs on a merge group's attempt 2. The
        # merge bot reads attempt 1 of its staging run alone, so ci-ok's first step refuses its
        # re-run attempts (.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict).
        refusal = "Refuse a re-run attempt of a merge-bot staging run"

        def attempt_steps(document, case):
            context = case.context(document)
            context["needs"] = {job: {"result": "success", "outputs": {}} for job in CI_OK_NEEDS}
            return [f"{job}: {step.get('name') or step.get('id')}" for job in ("pr-title", "ci-ok")
                    for step in document["jobs"][job]["steps"]
                    if "github.run_attempt" in str(step.get("if", "")) and runs(step, Evaluator(context), case.name)]

        document = load(CI_TEXT)
        group = next(case for case in CASES if case.name == "merge group re-run")
        bot = next(case for case in CASES if case.name == "merge bot staging push re-run")
        self.assertEqual(attempt_steps(document, group), [])
        self.assertEqual(attempt_steps(document, bot), [f"ci-ok: {refusal}"])
        steps = document["jobs"]["ci-ok"]["steps"]
        step = next(step for step in steps if step.get("name") == refusal)
        self.assertEqual(steps.index(step), 0)
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                self.assertEqual(runs(step, Evaluator(case.context(document)), case.name), case.attempt != "1" and case.bot)
        ran = subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], env={**os.environ, "RUN_ATTEMPT": "2"},
                             capture_output=True, text=True)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("::error::ci-ok is failure on attempt 2 of this merge-bot staging run", ran.stdout)
        # The controls: the refusal of every merge-group attempt, as before, fails the group's
        # re-run; and the condition without the bot's push lets the bot's re-run pass.
        bot_only = "github.event_name == 'push' && github.run_attempt != '1'"
        broken = mutate((bot_only, "(github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt != '1'"))
        self.assertEqual(attempt_steps(broken, group), [f"ci-ok: {refusal}"])
        broken = mutate((bot_only, "github.event_name == 'merge_group' && github.run_attempt != '1'"))
        self.assertEqual(attempt_steps(broken, bot), [])
        # And pr-title's refusal of a group's re-run attempt, as main held it, is seen.
        broken = load(CI_TEXT)
        broken["jobs"]["pr-title"]["steps"].insert(0, {
            "name": "Refuse a re-run attempt of a merge-group run", "run": "exit 1",
            "if": "${{ github.event_name == 'merge_group' && github.run_attempt != '1' }}"})
        self.assertEqual(attempt_steps(broken, group), ["pr-title: Refuse a re-run attempt of a merge-group run"])


def step_conditions(document, case, overrides=None):
    """What the case's attempt 1 runs below the jobs: each job's key with whether it starts, and in
    each job it starts, each step of each matrix row, and each step of a local composite action such
    a step uses, keyed by where it is, with whether it runs (True or False) or the refusal its `if:`
    met, a value the fixture does not hold, which two events meet alike unless the condition reads
    the event. overrides replaces a file's text."""
    overrides = overrides or {}

    def read(path):
        return load(overrides[path] if path in overrides else (REPO / path).read_text())

    results = started(document, case, False)
    base = {**case.context(document), "needs": run_needs(case, MOST)}
    found = {}

    def walk_steps(prefix, steps, context):
        seen = {}
        for index, step in enumerate(steps or []):
            label = step.get("name") or step.get("id") or str(step.get("uses", "")).split("@")[0] or f"step {index + 1}"
            seen[label] = seen.get(label, 0) + 1
            key = f"{prefix} / {label}" + (f" #{seen[label]}" if seen[label] > 1 else "")
            try:
                found[key] = runs(step, Evaluator(context), key)
            except Refused as refused:
                found[key] = f"refused: {refused}"
            uses = str(step.get("uses", ""))
            if found[key] is True and uses.startswith("./.github/actions/"):
                path = next(p for p in (f"{uses[2:]}/action.yml", f"{uses[2:]}/action.yaml")
                            if p in overrides or (REPO / p).exists())
                action = read(path)
                given = {}
                for name, value in (step.get("with") or {}).items():
                    try:
                        given[str(name)] = interpolate(value, Evaluator(context))
                    except Refused as refused:
                        # A value no event decides, such as a secret: both events read the same mark.
                        given[str(name)] = f"<{refused}>"
                defaults = {str(name): (spec or {}).get("default", "") for name, spec in (action.get("inputs") or {}).items()}
                walk_steps(f"{key} ({uses[2:]})", (action.get("runs") or {}).get("steps"),
                           {**context, "inputs": {**defaults, **given}})

    def walk_job(prefix, job, context):
        try:
            rows = job_rows(job, context, prefix)
        except AssertionError:
            rows = [{}]
        for number, row in enumerate(rows, 1):
            walk_steps(f"{prefix}[{number}]", job.get("steps"), {**context, "matrix": row})

    for name, job in document["jobs"].items():
        found[f"ci.yaml {name}"] = results[name] != "skipped"
        if found[f"ci.yaml {name}"]:
            walk_job(f"ci.yaml {name}", job, base)
    return found


class StagingRunsWhatAMergeGroupRuns(unittest.TestCase):
    """The merge bot's attempt-1 staging push runs every job, matrix row, step and composite-action
    step a merge group's attempt 1 runs, but MERGE_GROUP_ONLY, each with why the staging push does
    without it.
    Routes holds which jobs each route starts; this holds what runs inside them."""

    MERGE_GROUP_ONLY = {
        "ci.yaml pr-title": "pr-title checks a pull request's text; a staging push is no pull request's, and "
                            "the window holds pr-title at each member's head (main's ruleset requires it)",
    }
    GROUP = "merge group"
    BOT = ("merge bot staging push",)

    def gaps(self, document, overrides=None):
        group = step_conditions(document, next(case for case in CASES if case.name == self.GROUP), overrides)
        missing = {}
        for name in self.BOT:
            bot = step_conditions(document, next(case for case in CASES if case.name == name), overrides)
            missing[name] = sorted(key for key, value in group.items() if value is True and bot.get(key) is not True)
        return group, missing

    def unexcused(self, keys):
        return [key for key in keys
                if not any(key == owner or key.startswith((owner + " ", owner + "[")) for owner in self.MERGE_GROUP_ONLY)]

    def test_the_bots_push_runs_what_a_merge_group_runs(self):
        group, missing = self.gaps(load(CI_TEXT))
        # An instrument that read nothing proves nothing: the walk reaches the steps of ci.yaml's
        # jobs and of the composite actions they use.
        steps = [key for key in group if " / " in key]
        self.assertGreater(len(steps), 100, len(steps))
        self.assertTrue(any("(.github/actions/" in key for key in group))
        for name, keys in missing.items():
            with self.subTest(push=name):
                self.assertEqual(self.unexcused(keys), [])
                for owner in self.MERGE_GROUP_ONLY:
                    self.assertIn(owner, keys, f"{owner} is excused but the push runs it")

    def test_a_planted_merge_group_only_gate_is_named(self):
        # A step of ci.yaml's test legs gated to merge groups: the walk names it for the bot's push.
        ci_plant = mutate(("name: Keep the ordinary run's evidence\n        if: ${{ !cancelled() }}",
                           "name: Keep the ordinary run's evidence\n        if: ${{ !cancelled() && github.event_name == 'merge_group' }}"))
        _, missing = self.gaps(ci_plant)
        for name, keys in missing.items():
            self.assertIn("ci.yaml test-arm64[1] / Keep the ordinary run's evidence", self.unexcused(keys), name)


RECOVERY = REPO / "packages/envoy/internal/dispatch/mergebot/staging_recovery.go"


def setup_steps(text):
    """staging_recovery.go's stagingSetupSteps: the steps whose failure alone runs a staging again."""
    block = re.search(r"^var stagingSetupSteps = \[\.\.\.\]string\{\n(.*?)^\}", text, re.S | re.M)
    if block is None:
        raise AssertionError("staging_recovery.go holds no stagingSetupSteps list")
    return re.findall(r'^\t"([^"\\]*)",$', block.group(1), re.M)


def listed_name(step, context):
    """A step's name in GitHub's jobs listing: its own name, else `Run ` and its action without the
    pinned ref (StagingSetupStep drops the ref too), else `Run ` and its script's first line."""
    if "name" in step:
        return str(interpolate(step["name"], Evaluator(context)))
    if "uses" in step:
        return "Run " + str(step["uses"]).split("@")[0]
    return "Run " + str(step.get("run", "")).strip().splitlines()[0]


def started_steps(document, case):
    """The step names GitHub lists in the jobs the case's attempt 1 starts: each step that runs on
    some matrix row, or whose `if:` reads what the fixture does not hold, such as an earlier step's
    output. The runner adds its own steps no workflow names: Set up job and Complete job to every
    job, Initialize containers and Stop containers to a job with services or a container, and
    `Post <step>` after a step whose action has a post hook. The action's own file says which do,
    so every step that uses an action gets its Post step here; placement places it where its step
    is, as StagingSetupStep reads it."""
    results = started(document, case, False)
    base = {**case.context(document), "needs": run_needs(case, MOST)}
    names = set()

    def walk(where, job, context):
        names.update(("Set up job", "Complete job"))
        if job.get("services") or job.get("container"):
            names.update(("Initialize containers", "Stop containers"))
        try:
            rows = job_rows(job, context, where)
        except AssertionError:
            rows = [{}]
        for row in rows:
            row_context = {**context, "matrix": row}
            for step in job.get("steps") or []:
                try:
                    ran = runs(step, Evaluator(row_context), where)
                except Refused:
                    ran = True
                if ran:
                    names.add(listed_name(step, row_context))
                    if "uses" in step:
                        names.add("Post " + listed_name(step, row_context))

    for name, job in document["jobs"].items():
        if results[name] != "skipped":
            walk(f"ci.yaml {name}", job, base)
    return names


class StagingSetupSteps(unittest.TestCase):
    """recoveryOf runs a staging again when its jobs failed only in setup steps (staging_recovery.go's
    stagingSetupSteps), and a job that failed in any other step is the group's own failure. Every
    step the merge bot's staging push runs, the runner's own included, is placed in exactly one of
    the two: in stagingSetupSteps when it prepares the runner, its tools, caches, images or service,
    reads what the run already selected, or uploads evidence earlier steps wrote, so its failure
    comes from outside the members' change; else in WORK. A `Post <step>` is placed where its step
    is. A step added to ci.yaml fails here until it is placed, and a list entry that names no step
    the push runs fails too."""

    WORK = {
        # targets: the route, the base and the selection.
        "Refuse a run no route admits", "Find the commit this run's change is measured against",
        "Select each leg's tests from the graph", "Keep the selection for the legs and ci-ok",
        "Check the graph, its inputs, the image triggers and the Go test name lists",
        # selection-report sends the staging snapshot to Dispatch.
        "Report the selection to Dispatch",
        # private-names.
        "Check no file names the private deployment repository, company or internal host",
        # The graph route's test legs, from the leg's own selection check to its verdict.
        "Validate this leg's selection", "Prepare this leg's tests", "Write and freeze this leg's runtime.bazelrc",
        "Run this leg's ordinary bazel test", "Keep the ordinary run's evidence", "Judge this leg",
        # ci-ok. Its refusal of a merge group's re-run attempt never runs on attempt 1; its reading
        # of failed legs against the group's change is a judgement, as its verdict is.
        "Account for every browser target's rows", "Judge the failed test legs against the group's change",
        "Judge every job of this run",
    }
    BOT = ("merge bot staging push with member reports",)
    maxDiff = None

    def placement(self, document, setup):
        ran = set()
        for name in self.BOT:
            ran |= started_steps(document, next(case for case in CASES if case.name == name))
        # A Post step is the cleanup half of its step, placed with it (StagingSetupStep).
        ran = {name.removeprefix("Post ") for name in ran}
        setup = set(setup)
        return {"unplaced": sorted(ran - setup - self.WORK), "in both": sorted(setup & self.WORK),
                "setup the push never runs": sorted(setup - ran), "work the push never runs": sorted(self.WORK - ran)}

    def test_every_step_of_the_push_is_setup_or_work(self):
        setup = setup_steps(RECOVERY.read_text())
        # An instrument that read nothing proves nothing: the list parsed, and the walk reached
        # the test legs and GitHub's service start.
        self.assertGreater(len(setup), 20, setup)
        self.assertEqual(len(setup), len(set(setup)), "stagingSetupSteps repeats an entry")
        ran = started_steps(load(CI_TEXT), next(case for case in CASES if case.name == self.BOT[0]))
        self.assertTrue({"Validate this leg's selection", "Run this leg's ordinary bazel test", "Initialize containers",
                         "Complete job", "Post Run actions/checkout"} <= ran, ran)
        self.assertEqual(self.placement(load(CI_TEXT), setup),
                         {"unplaced": [], "in both": [], "setup the push never runs": [], "work the push never runs": []})

    def test_a_new_step_a_dead_entry_and_a_doubly_placed_step_are_named(self):
        setup = setup_steps(RECOVERY.read_text())
        planted = mutate(("      - &validate\n",
                          "      - name: Install the planted tool\n        run: \"true\"\n"
                          "      - name: Use the planted action\n        uses: acme/planted@v1\n      - &validate\n"))
        self.assertEqual(self.placement(planted, setup)["unplaced"], ["Install the planted tool", "Use the planted action"])
        faults = self.placement(load(CI_TEXT), [*setup, "Install Playwright Chromium", "Judge this leg"])
        self.assertEqual(faults["setup the push never runs"], ["Install Playwright Chromium"])
        self.assertEqual(faults["in both"], ["Judge this leg"])


def gate_verdicts(gate=GATE):
    """Each (decision, check) the gate's policy gives, from one fixture of each row of its table:
    a run that checks its head, and every other way a run decides."""
    head, other = HEAD_SHA, "e" * 40

    def state(labels=()):
        return {"head": head, "labels": list(labels)}

    passed = {"verdicts": [{"run": 7, "conclusion": "success"}], "runs": []}
    rows = [(head, False, state(), gate.NO_RUNS), (head, True, state(), gate.NO_RUNS),
            (other, False, state(), gate.NO_RUNS), (head, False, state([gate.HELD_LABEL]), passed),
            (head, False, state([gate.HELD_LABEL]), gate.NO_RUNS)]
    return [gate.decide_run(event_head, draft, read, runs)[:2] for event_head, draft, read, runs in rows]


def gate_needs(decision, check):
    """The needs of ci-ok on a pull request whose gate decided `decision` and named `check`: every
    job succeeded."""
    needs = {job: {"result": "success", "outputs": {}} for job in CI_OK_NEEDS | {"private-names"}}
    needs["gate"]["outputs"] = {"decision": decision, "check": check, "why": f"the gate decided {decision}"}
    return needs


class Gate(unittest.TestCase):
    """The pull request's gate (dispatch://INFRA-7964/spec#b-r-ci-gate) as ci.yaml wires it: each
    run's concurrency group, the gate job that reads, decides and cancels first, the names ci-ok
    posts, and the invariants that a run the gate decides check starts build and every test job
    whatever review stands (dispatch://INFRA-6469/spec, R4), that a run of any other decision
    starts neither, and that only a run that checks its head leaves a passing plain ci-ok."""

    def concurrency(self, document, case):
        evaluator = Evaluator(case.context(document))
        return (interpolate(document["concurrency"]["group"], evaluator),
                truthy(interpolate(document["concurrency"]["cancel-in-progress"], evaluator)))

    def groups(self, document):
        cases = {case.name: case for case in CASES}
        return {name: self.concurrency(document, cases[name]) for name in (
            "pull request", "pull request opened", "pull request ready for review", f"pull request labeled {HELD}",
            f"pull request unlabeled {HELD}", "pull request labeled another label", "draft pull request",
            "draft pull request labeled another label", "merge group")}

    def test_each_pull_request_run_is_grouped_by_its_head(self):
        # Every event of a ready head, a label's too, joins one group and cancels its older run
        # there. A draft's run, which tests nothing, has a group of its own, so neither it nor a
        # re-run of it, which reads the same draft event, cancels the head's ready run (#10405: a
        # re-run of the draft's run cancelled the ready run before its gate decided).
        push = (f"ci-42-{HEAD_SHA}", True)
        draft = (f"ci-42-{HEAD_SHA}-draft", True)
        self.assertEqual(self.groups(load(CI_TEXT)), {
            "pull request": push, "pull request opened": push, "pull request ready for review": push,
            f"pull request labeled {HELD}": push, f"pull request unlabeled {HELD}": push,
            "pull request labeled another label": push, "draft pull request": draft,
            "draft pull request labeled another label": draft, "merge group": ("ci-" + "c" * 40, False)})
        # The closed pull request's workflow joins its head's ready group, which it cancels.
        closed = load((REPO / ".github/workflows/tests-closed.yaml").read_text())
        evaluator = Evaluator(next(case for case in CASES if case.name == "pull request").context(load(CI_TEXT)))
        self.assertEqual(interpolate(closed["concurrency"]["group"], evaluator), push[0])
        # The controls: the group of the pull request's number alone puts every head in one group,
        # where a late run of an older head cancels the newer head's run; and a draft's run keyed by
        # its head alone joins the ready run's group, where its re-run cancels the ready run.
        broken = mutate(("format('{0}-{1}', github.event.pull_request.number, github.event.pull_request.draft && "
                         "format('{0}-draft', github.event.pull_request.head.sha) || github.event.pull_request.head.sha)",
                         "github.event.pull_request.number"))
        self.assertEqual(self.groups(broken)["pull request"], ("ci-42", True))
        draftless = mutate(("github.event.pull_request.draft && format('{0}-draft', github.event.pull_request.head.sha) || ", ""))
        self.assertEqual(self.groups(draftless)["draft pull request"], push)

    @staticmethod
    def judged_run(document, case, outputs):
        """The real judge over the run the case's conditions start where the gate wrote outputs:
        each job ci-ok needs with the result started() leaves it (every job that starts succeeds),
        and the gate's decision, check and why as ci-ok's judge step reads them."""
        results = started(document, case, False, outputs)
        return Verdict().verdict({job: results[job] for job in needs_of(document["jobs"]["ci-ok"])},
                                 decision=outputs.get("decision", ""), check=outputs.get("check", ""),
                                 why=outputs.get("why", ""))

    def test_another_labels_run_at_an_unchanged_head_posts_a_plain_ci_ok(self):
        # A label added or removed at a head checks it again: its cheap checks start (gate,
        # targets, pr-title, build, each test job and ci-ok), and the real gate, with no hold
        # standing, names the plain ci-ok, which passes on its jobs. The sweep after this change's
        # merge adds and removes `ci-refresh` for that.
        document = load(CI_TEXT)
        for action in ("labeled", "unlabeled"):
            case = next(case for case in CASES if case.name == f"pull request {action} another label")
            with self.subTest(action=action):
                outputs = self.run_gate((action, "ci-refresh", HEAD_SHA, False, [], "APPROVED", [], [], []))
                self.assertEqual((outputs["decision"], outputs["check"]), ("check", "ci-ok"))
                needs = self.wired(document, outputs)
                self.assertEqual({name for name, outcome in started(document, case, False, needs["gate"]["outputs"]).items()
                                  if outcome != "skipped"}, EVERY_JOB)
                context = {**case.context(document), "needs": needs}
                self.assertEqual(interpolate(document["jobs"]["ci-ok"]["name"], Evaluator(context)), "ci-ok")
                judged = self.judged_run(document, case, needs["gate"]["outputs"])
                self.assertEqual(judged.returncode, 0, judged.stdout + judged.stderr)

    def name_of_ci_ok(self, document, decision, check, case_name="pull request"):
        case = next(case for case in CASES if case.name == case_name)
        return interpolate(document["jobs"]["ci-ok"]["name"],
                           Evaluator({**case.context(document), "needs": gate_needs(decision, check)}))

    def judged(self, decision, check, text=None):
        """The real judge over a pull request's run whose every job succeeded and whose gate
        decided `decision` and named `check`; text, a planted copy of the judge."""
        results = {name: "success" for name in CI_OK_NEEDS}
        return Verdict().verdict(results, text, decision=decision, check=check, why=f"the gate decided {decision}")

    def admitting(self, document, judge=None, verdicts=None):
        """Each (decision, check) of a run that does not check its head on which the run would leave
        a passing check named ci-ok: the head could enter the merge queue on a ci-ok that judged
        nothing, or while the merge window holds it."""
        return [(decision, check) for decision, check in (verdicts or gate_verdicts())
                if decision != "check" and self.name_of_ci_ok(document, decision, check) == "ci-ok"
                and self.judged(decision, check, judge).returncode == 0]

    def test_no_decision_but_check_leaves_a_passing_ci_ok(self):
        document = load(CI_TEXT)
        verdicts = gate_verdicts()
        self.assertEqual(verdicts, [
            ("check", "ci-ok"), ("draft", GATE.NOT_TESTED["draft"]), ("stale", "ci-ok"), ("held", "ci-ok"),
            ("held", GATE.NOT_TESTED["held"])])
        self.assertEqual(self.admitting(document), [])
        # A run that checks its head passes ci-ok on its jobs.
        self.assertEqual((self.name_of_ci_ok(document, *verdicts[0]), self.judged(*verdicts[0]).returncode), ("ci-ok", 0))
        # A run whose gate gave no decision (cancelled before it, or failed) posts no ci-ok either.
        self.assertEqual(self.name_of_ci_ok(document, "", ""), "ci-ok (not decided: the gate gave no decision)")
        self.assertEqual(self.name_of_ci_ok(document, "", "", "merge group"), "ci-ok")
        # The controls: ci-ok's name that ignores the gate's check, and a judge that passes a plain
        # ci-ok the gate failed, each leave a passing ci-ok on a head no check judged or a hold.
        ignoring = mutate(("(needs.gate.outputs.check || 'ci-ok (not decided: the gate gave no decision)')", "'ci-ok'"))
        self.assertEqual([decision for decision, _ in self.admitting(ignoring)], ["draft", "held"])
        judge = Verdict().broken('    if [ "${CHECK:-ci-ok}" = ci-ok ]; then', "    if false; then")
        self.assertEqual([decision for decision, _ in self.admitting(document, judge)], ["stale", "held"])

    def test_a_gate_job_that_was_cancelled_or_failed_leaves_no_passing_plain_ci_ok(self):
        # gate.py's could_pass counts no run with no record whose gate job ended in GATE_JOB_NO_PASS
        # (gate_job_ended_with_no_pass), since ci-ok judges the gate among its needs: whatever the
        # gate wrote before it ended, and whatever ran after it, such a run posts no passing ci-ok.
        self.assertEqual(GATE.GATE_JOB_NO_PASS, ("cancelled", "failure"))
        every = {name: "success" for name in CI_OK_NEEDS}
        for end in GATE.GATE_JOB_NO_PASS:
            for decision, check in (("check", "ci-ok"), ("", "")):
                with self.subTest(gate=end, decision=decision):
                    judged = Verdict().verdict({**every, "gate": end}, decision=decision, check=check)
                    self.assertEqual(judged.returncode, 1, judged.stdout + judged.stderr)
                    self.assertIn("gate did not succeed", judged.stdout)
        # The controls: the same run with a gate that succeeded passes, and a judge that leaves the
        # gate out passes a run whose gate was cancelled.
        self.assertEqual(Verdict().verdict(every, decision="check", check="ci-ok").returncode, 0)
        judge = Verdict().broken("'.targets.result as $targets | to_entries[]\n",
                                 "'.targets.result as $targets | to_entries[] | select(.key != \"gate\")\n")
        self.assertEqual(Verdict().verdict({**every, "gate": "cancelled"}, judge, decision="check", check="ci-ok").returncode, 0)

    def test_a_hold_fails_ci_ok_only_over_a_standing_pass(self):
        # A hold over a head whose ci-ok passed fails the plain ci-ok, so that pass does not admit
        # the head to the queue while held; a hold over a head with no pass posts no ci-ok, so no
        # failure stands for a head that was not tested.
        document = load(CI_TEXT)
        verdicts = dict(enumerate(gate_verdicts()))
        over_pass, no_pass = verdicts[3], verdicts[4]
        self.assertEqual((self.name_of_ci_ok(document, *over_pass), self.judged(*over_pass).returncode), ("ci-ok", 1))
        self.assertEqual((self.name_of_ci_ok(document, *no_pass), self.judged(*no_pass).returncode),
                         (GATE.NOT_TESTED["held"], 0))

    def test_the_judge_reads_each_decision(self):
        for decision, check, status, line in (
                # The title leads the message as well, so the job log, which carries the message
                # alone, and the annotation both hold the text the roles' skill names.
                ("held", "ci-ok", 1, "::error title=Not tested: the merge window holds this pull request::Not tested: the merge "
                                     "window holds this pull request. ci-ok fails, gate decision held: "),
                ("stale", "ci-ok", 1, "::error title=Not tested: a newer head exists::Not tested: a newer head exists. ci-ok "
                                      "fails, gate decision stale: "),
                ("held", GATE.NOT_TESTED["held"], 0, f"::notice title={GATE.NOT_TESTED['held']}::"),
                ("draft", GATE.NOT_TESTED["draft"], 0, f"::notice title={GATE.NOT_TESTED['draft']}::"),
                ("check", "ci-ok", 0, None), ("", "", 0, None),
                # A decision the gate no longer writes is no check of the head.
                ("test", "ci-ok", 1, "::error title=Not tested: the gate decided test::Not tested: the gate decided test. "),
                ("shrugged", "ci-ok", 1, "::error title=Not tested: the gate decided shrugged::Not tested: the gate decided shrugged. "),
                ("shrugged", "", 1, "::error title=Not tested: the gate decided shrugged::Not tested: the gate decided shrugged. ")):
            with self.subTest(decision=decision, check=check):
                ran = self.judged(decision, check)
                self.assertEqual(ran.returncode, status, ran.stdout + ran.stderr)
                if line:
                    self.assertIn(line, ran.stdout)
        # A run that checks its head judges its jobs: a failed pr-title fails it.
        results = {name: "success" for name in CI_OK_NEEDS} | {"pr-title": "failure"}
        self.assertEqual(Verdict().verdict(results, decision="check", check="ci-ok").returncode, 1)
        # The control: the judge's line before the title led its message carries the title only
        # as the annotation's, so the job log a role reads would not name the hold.
        old = Verdict().broken("::$title. ci-ok fails, gate decision", "::ci-ok fails, gate decision")
        held = self.judged("held", "ci-ok", old)
        self.assertEqual(held.returncode, 1)
        self.assertNotIn("::Not tested: the merge window holds this pull request. ci-ok fails", held.stdout)

    def test_the_gate_job_reads_decides_and_cancels_first_and_alone_holds_the_writes(self):
        document = load(CI_TEXT)
        jobs = document["jobs"]
        gate = jobs["gate"]
        self.assertEqual(list(jobs)[0], "gate")
        self.assertEqual(gate["permissions"], {"contents": "read", "pull-requests": "read", "actions": "write"})
        # targets reads Actions only for the live test times (select.sh), and writes nothing.
        self.assertEqual(jobs["targets"]["permissions"], {"contents": "read", "actions": "read"})
        self.assertNotIn("needs", jobs["targets"])
        self.assertEqual({job: jobs[job]["needs"] for job in (*TEST_JOBS, "build")},
                         {job: ["gate", "targets"] for job in (*TEST_JOBS, "build")})
        self.assertEqual([step.get("run") or step.get("uses", "").split("@")[0] for step in gate["steps"]],
                         ["actions/checkout", ".github/scripts/ci-targets/gate.sh", "actions/upload-artifact"])
        self.assertEqual(gate["steps"][2]["with"]["name"], "ci-gate-${{ github.run_attempt }}")
        self.assertNotIn("overwrite", gate["steps"][2]["with"])
        self.assertEqual(set(gate["outputs"]), {"decision", "check", "why"})
        tokened = [(name, step.get("id") or step.get("name")) for name, job in jobs.items()
                   for step in job.get("steps") or [] if "GH_TOKEN" in (step.get("env") or {})]
        self.assertIn(("gate", "gate"), tokened)
        self.assertEqual({step for name, step in tokened if name == "targets"}, {"select"})
        self.assertEqual([step for step in jobs["targets"]["steps"] if "no-tests" in str(step.get("run", ""))], [])
        # The gate starts on every pull_request run, a draft's too, and on no other route.
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                outcome = started(document, case, False)["gate"]
                self.assertEqual(outcome != "skipped", case.event == "pull_request")

    def test_each_pull_request_run_starts_the_jobs_its_decision_owes(self):
        # check: gate, targets, pr-title, each build leg, each test job's legs, selection-report and
        # ci-ok; held and stale: gate, targets, pr-title and ci-ok, whatever the selection; a draft:
        # gate, pr-title and ci-ok.
        owed = {"check": 5 + sum(MOST.values()), "held": 4, "stale": 4, "draft": 3}
        for case in CASES:
            if case.event == "pull_request":
                with self.subTest(case=case.name):
                    self.assertEqual(started_jobs(load(CI_TEXT), case, MOST), owed[case.decision])

    def test_a_cancelled_pull_request_run_starts_no_ci_ok(self):
        # A run that a newer head or a hold cancelled is no verdict of its head, so on a pull
        # request ci-ok starts only while the run is not cancelled; a job always() starts after the
        # cancel reads cancelled() false in its steps, so no step could fail it. A merge group keeps
        # always(), so a cancelled merge group still posts its failed verdict (and no other route
        # starts ci-ok on a cancelled run, test_a_cancelled_run_starts_no_verdict_and_a_failed_one_does).
        prefix = "(github.event_name == 'merge_group' && always() || !cancelled())"

        def starts(document, event, cancelled):
            case = next(case for case in CASES if case.event == event and not case.refusal and not case.draft)
            return runs(document["jobs"]["ci-ok"], Evaluator({**case.context(document), "needs": {}}, cancelled=cancelled), "ci-ok")

        document = load(CI_TEXT)
        self.assertEqual({(event, cancelled): starts(document, event, cancelled)
                          for event in ("pull_request", "merge_group") for cancelled in (False, True)},
                         {("pull_request", False): True, ("pull_request", True): False,
                          ("merge_group", False): True, ("merge_group", True): True})
        # The control: ci-ok on always() alone starts on a cancelled pull request's run.
        self.assertTrue(starts(mutate((prefix, "always()")), "pull_request", True))

    def test_the_trigger_starts_a_run_on_each_event_the_gate_decides(self):
        def types(document):
            return (document.get("on") or document.get(True))["pull_request"]["types"]
        self.assertEqual(types(load(CI_TEXT)), [*GATE.PUSH_ACTIONS, *GATE.LABEL_ACTIONS])
        # The control: without labeled and unlabeled no label run starts, so a hold stops no run.
        broken = mutate(("types: [opened, reopened, synchronize, ready_for_review, labeled, unlabeled]",
                         "types: [opened, reopened, synchronize, ready_for_review]"))
        self.assertNotEqual(types(broken), [*GATE.PUSH_ACTIONS, *GATE.LABEL_ACTIONS])

    ROWS = None
    ME = 900
    # action, label, event head, draft, labels now, review now, other runs (id, status), verdicts
    # (run, conclusion), records (run, decision). The review is in GitHub's answer as GitHub gives
    # it; the gate reads none of it.
    APPROVED_ROW = ("synchronize", None, HEAD_SHA, False, [], "APPROVED", [], [], [])
    GATE_ROWS = [APPROVED_ROW,
                 ("synchronize", None, HEAD_SHA, True, [], "APPROVED", [], [], []),
                 ("synchronize", None, "e" * 40, False, [], "APPROVED", [], [], []),
                 ("synchronize", None, HEAD_SHA, False, [HELD], "APPROVED", [(7, "completed")], [(7, "success")],
                  [(7, "check")]),
                 ("synchronize", None, HEAD_SHA, False, [HELD], "APPROVED", [], [], []),
                 ("unlabeled", HELD, HEAD_SHA, False, [], "APPROVED", [(7, "completed")], [(7, "success")],
                  [(7, "check")]),
                 ("synchronize", None, HEAD_SHA, False, [], "REVIEW_REQUIRED", [], [], [])]

    def run_gate(self, row):
        """One row run through the real gate.sh (pr-state.sh, gate.py decide, cancel-runs.sh) over
        the stand-in GitHub that gate.test.sh uses (ci-targets/fake-gh.py), as the gate step runs:
        the step outputs it appends to GITHUB_OUTPUT. The pull request's head is HEAD_SHA."""
        action, label, event_head, draft, labels, review, others, verdicts, records = row
        with tempfile.TemporaryDirectory(prefix="ci-route-gate-") as directory:
            files = Path(directory)
            fake = files / "fake"
            (files / "bin").mkdir()
            shutil.copy(SCRIPTS / "ci-targets/fake-gh.py", files / "bin/gh")
            (files / "bin/gh").chmod(0o755)
            for run, decision in records:
                (fake / "artifacts" / str(run) / "ci-gate-1").mkdir(parents=True)
                (fake / "artifacts" / str(run) / "ci-gate-1" / "gate.json").write_text(
                    json.dumps({"run_id": str(run), "run_attempt": "1", "decision": decision}))
            fake.mkdir(exist_ok=True)
            (fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": {
                "headRefOid": HEAD_SHA, "isDraft": draft, "state": "OPEN", "reviewDecision": review,
                "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}}}}))
            mine = {"head_repository": {"full_name": "o/r"}, "pull_requests": [{"number": 42}], "run_attempt": 1}
            (fake / "runs.json").write_text(json.dumps({"workflow_runs": [
                {"id": run, "head_sha": HEAD_SHA, "status": status, **mine}
                for run, status in [(self.ME, "in_progress"), *others]]}))
            (fake / "checks.json").write_text(json.dumps({"check_runs": [
                {"app": {"id": 15368}, "status": "completed", "conclusion": conclusion,
                 "details_url": f"https://github.com/o/r/actions/runs/{run}/job/1"} for run, conclusion in verdicts]}))
            payload = {"action": action, "pull_request": {"number": 42, "draft": draft,
                                                          "head": {"sha": event_head, "ref": "feature/x"}}}
            if label:
                payload["label"] = {"name": label}
            (files / "event.json").write_text(json.dumps(payload))
            subprocess.run(["bash", str(SCRIPTS / "ci-targets/gate.sh")], check=True, capture_output=True, text=True,
                           env={**os.environ, "PATH": f"{files / 'bin'}:{os.environ['PATH']}", "FAKE_DIR": str(fake),
                                "FAKE_CALLS": str(files / "calls"), "GH_TOKEN": "t", "GITHUB_REPOSITORY": "o/r",
                                "GH_RETRY_SECONDS": "0", "GITHUB_EVENT_PATH": str(files / "event.json"),
                                "GITHUB_RUN_ID": str(self.ME), "GITHUB_RUN_ATTEMPT": "1", "RUNNER_TEMP": str(files),
                                "GITHUB_OUTPUT": str(files / "output"), "TMPDIR": str(files)})
            return dict(line.split("=", 1) for line in (files / "output").read_text().splitlines())

    def step_outputs(self):
        """Each row's gate step outputs (run_gate), read once for the class."""
        if Gate.ROWS is None:
            Gate.ROWS = [self.run_gate(row) for row in self.GATE_ROWS]
        return Gate.ROWS

    def wired(self, document, step_outputs):
        """The needs of the jobs after the gate, resolved through ci.yaml's own outputs: the gate
        step's outputs through `jobs.gate.outputs`."""
        gate_outputs = {name: interpolate(expression, Evaluator({"steps": {"gate": {"outcome": "success",
                                                                                   "outputs": step_outputs}}}))
                        for name, expression in document["jobs"]["gate"]["outputs"].items()}
        needs = {job: {"result": "success", "outputs": {}} for job in CI_OK_NEEDS | {"private-names"}}
        needs["gate"]["outputs"] = gate_outputs
        return needs

    def pull_request_faults(self, document):
        """Each row's decision, through the wiring, whose run starts no build or no test job where
        the gate decided check or starts one where it decided anything else, posts no passing plain
        ci-ok where the run checks its head, leaves a passing check named ci-ok where it does not,
        or posts a failed check named ci-ok where no earlier pass needs failing (a draft, a hold
        over no pass): only an older head and a hold over a pass may post a plain ci-ok, failed. The
        judge reads the result the run's conditions leave each job ci-ok needs."""
        cases = {draft: next(case for case in CASES if case.name == ("draft pull request" if draft else "pull request"))
                 for draft in (False, True)}
        step = next(step for step in document["jobs"]["ci-ok"]["steps"] if step.get("name") == "Judge every job of this run")
        checks = set(GATED_JOBS) | {"build"}
        faults = []
        for row, outputs in zip(self.GATE_ROWS, self.step_outputs()):
            decision, case = outputs["decision"], cases[row[3]]
            needs = self.wired(document, outputs)
            results = started(document, case, False, needs["gate"]["outputs"])
            begun = {name for name, outcome in results.items() if outcome != "skipped"}
            if decision == "check" and checks - begun:
                faults.append((decision, "starts no", sorted(checks - begun)))
            if decision != "check" and begun & checks:
                faults.append((decision, "starts", sorted(begun & checks)))
            context = {**case.context(document), "needs": needs}
            name = interpolate(document["jobs"]["ci-ok"]["name"], Evaluator(context))
            env = {key: interpolate(value, Evaluator(context)) for key, value in step["env"].items()
                   if key in ("DECISION", "CHECK", "WHY")}
            judged = Verdict().verdict({job: results[job] for job in needs_of(document["jobs"]["ci-ok"])},
                                       decision=env["DECISION"], check=env["CHECK"], why=env["WHY"])
            if decision == "check":
                if name != "ci-ok" or judged.returncode != 0:
                    faults.append((decision, "posts no passing ci-ok"))
            elif name == "ci-ok":
                if judged.returncode == 0:
                    faults.append((decision, "passes ci-ok"))
                elif not (decision == "stale" or decision == "held" and outputs["check"] == "ci-ok"):
                    faults.append((decision, "posts a failed ci-ok"))
        return faults

    def test_a_head_the_gate_checks_starts_its_cheap_checks_whatever_review_stands(self):
        # The run of a head, with an approving review standing on it or none, through the real
        # gate and ci.yaml's wiring, starts its cheap checks: gate, targets, pr-title, build, each
        # test job and ci-ok, and its plain ci-ok judges them and passes.
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        reviewed = {row[5]: outputs for row, outputs in zip(self.GATE_ROWS, self.step_outputs())
                    if row[:5] == self.APPROVED_ROW[:5] and not row[6]}
        self.assertEqual(set(reviewed), {"APPROVED", "REVIEW_REQUIRED"})
        for review, outputs in reviewed.items():
            with self.subTest(review=review):
                self.assertEqual((outputs["decision"], outputs["check"]), ("check", "ci-ok"))
                wired = self.wired(document, outputs)["gate"]["outputs"]
                self.assertEqual({name for name, outcome in started(document, case, False, wired).items()
                                  if outcome != "skipped"}, EVERY_JOB)
                judged = self.judged_run(document, case, wired)
                self.assertEqual(judged.returncode, 0, judged.stdout + judged.stderr)
        # The control: test-arm64 and build that read the gate's earlier decision `test` start on
        # no such run, and ci-ok's judge fails it, since its cheap checks did not run.
        broken = mutate((job_head("test-arm64"), job_head("test-arm64").replace("'check'", "'test'")),
                        (BUILD_DECIDED, BUILD_DECIDED.replace("'check'", "'test'")))
        wired = self.wired(broken, reviewed["APPROVED"])["gate"]["outputs"]
        results = started(broken, case, False, wired)
        self.assertEqual((results["build"], results["test-arm64"]), ("skipped", "skipped"))
        judged = self.judged_run(broken, case, wired)
        self.assertEqual(judged.returncode, 1)
        self.assertIn("::error::ci-ok fails: build,test-arm64 skipped on a pull request whose gate decided check", judged.stdout)

    def test_the_gate_reaches_build_the_test_jobs_and_ci_ok_through_the_wiring(self):
        self.assertEqual([(outputs["decision"], outputs["check"]) for outputs in self.step_outputs()], [
            ("check", "ci-ok"), ("draft", GATE.NOT_TESTED["draft"]), ("stale", "ci-ok"), ("held", "ci-ok"),
            ("held", GATE.NOT_TESTED["held"]), ("check", "ci-ok"), ("check", "ci-ok")])
        self.assertEqual(self.pull_request_faults(load(CI_TEXT)), [])
        # The controls: the gate's decision wired to an output the gate never writes starts no
        # cheap check on a head it checks, and lets a hold and an older head pass ci-ok; test-arm64
        # without the gate's decision, as test jobs were while a pull request's run tested whatever
        # the gate decided, starts on a hold and an older head; and ci-ok named and judged without
        # the gate's check (the draft runs before the gate named it) posts a failed plain ci-ok for
        # a draft and a hold over no pass.
        verdictless = mutate(("decision: ${{ steps.gate.outputs.decision }}", "decision: ${{ steps.gate.outputs.verdict }}"))
        self.assertEqual({fault[:2] for fault in self.pull_request_faults(verdictless)},
                         {("check", "starts no"), ("stale", "passes ci-ok"), ("held", "passes ci-ok")})
        widened = mutate((job_head("test-arm64"), job_head("test-arm64").replace(DECIDED, "")))
        self.assertEqual({fault[0] for fault in self.pull_request_faults(widened) if fault[1] == "starts"},
                         {"stale", "held"})
        checkless = mutate(("(needs.gate.outputs.check || 'ci-ok (not decided: the gate gave no decision)')", "'ci-ok'"),
                           ("CHECK: ${{ needs.gate.outputs.check }}", "CHECK: ''"))
        self.assertEqual(self.pull_request_faults(checkless), [("draft", "posts a failed ci-ok"),
                                                              ("held", "posts a failed ci-ok")])


unittest.main(argv=[sys.argv[0], *sys.argv[2:]], verbosity=2)
PY
