#!/usr/bin/env bash
# Holds .github/scripts/ci-route.sh and the job conditions of .github/workflows/ci.yaml to each
# other. One case per route and per refusal, each an event fixture (event, ref, actor, inputs):
# the case runs the real ci-route.sh, and evaluates every job's `if:` in the real ci.yaml over the
# same fixture with the shared evaluator, .github/scripts/workflow_expressions.py, following each
# job's needs (a job that needs `targets` starts only where `targets` succeeded, unless its `if:`
# says otherwise) and each called workflow's own jobs. It asserts that the jobs the conditions
# start are exactly the route's jobs, and that a refusal fails the script and starts no work job.
# The fixture's context holds the event fields and the run attempt alone, so a job condition that
# read anything else (a job's output among them) would be unresolved here and fail. Broken copies of ci.yaml are the
# negative controls. The verdict step of ci-ok is run over fixtures of its needs, too, ci-ok's
# refusal of a merge group's re-run attempt (the queue's or the merge bot's) is evaluated over
# every case, and every job of ci.yaml is in ci-ok's needs or exempt by name, with why. The same
# fixtures prove exactly one graph-check invocation per admitted route with targets: test-arm64
# leg 1 on pull_request, group, full and named test-arm64, and targets on release and other named
# jobs. Drafts and refused routes invoke none. Each test job's matrix is the legs targets writes
# (its `legs` output, read by strategy.matrix alone), and the jobs each route starts with every test
# job at its most legs (ci-targets/targets.py's JOBS) are held to recorded numbers, so a change that
# starts more jobs is seen. A leg whose part is empty (ci-leg.sh restores' empty=true) runs only
# the leg's own steps, and leg 1 of test-arm64 the graph checks' setup and the checks too. The merge
# bot's dispatch, on its two refs, takes the group route, posts private-names (dispatch) on its
# first attempt, carries its intent in the run's title, and is never cancelled.
# Pull-request fixtures also hold the quality producer and its setup, wait and artifact to
# pr-title, independently of the text check's draft eligibility and verdict.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import yaml

SCRIPTS = Path(sys.argv[1])
sys.path.insert(0, str(SCRIPTS))
from workflow_expressions import (Evaluator, Refused, evaluated_env, expression_of, interpolate,  # noqa: E402
                                  resolved_matrix, runs, truthy, workflow_inputs)

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser", "envoy-go-legs", "envoy-go-race-docs"}
EVERY_JOB = WORK_JOBS | {"targets", "pr-title", "ci-ok"}
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB, "full": EVERY_JOB,
              "release": {"targets", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
TEST_JOBS = ("test-arm64", "test-x86_64", "test-browser")


def targets_module():
    spec = importlib.util.spec_from_file_location("ci_targets", SCRIPTS / "ci-targets/targets.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# Each test job's most legs, read from targets.py, the one place they are written.
MOST = {job: most for job, (_, most) in targets_module().JOBS.items()}
MERGE_BOT_PREFIXES = ("refs/heads/automation/merge-bot/", "refs/heads/gh-readonly-queue/main/")
INTENT = "0193b6c4-1111-7000-8000-000000000001"
RUN_ID = "46000000001"
GRAPH_COMMAND = '.github/scripts/graph-checks.sh --execution "$RUNNER_TEMP/ci-targets/ci-executed.json"'
# ALL's clauses for the train and for the merge bot's dispatch, as each job of ci.yaml writes them,
# and private-names' arm for the bot's first attempt, which the broken copies take out.
TRAIN_CLAUSE = ("(startsWith(github.ref, 'refs/heads/force-march/') && (github.triggering_actor == 'sjawhar' "
                "|| github.triggering_actor == 'sjawhar-agent[bot]'))")
BOT_CLAUSE = ("((inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == '' && "
              "inputs.two-builds-previous == '' && (startsWith(github.ref, 'refs/heads/automation/merge-bot/') || "
              "startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/')))")
PRIVATE_NAMES_BOT = ("(github.event_name == 'workflow_dispatch' && github.run_attempt == '1' && "
                     "(inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == '' && "
                     "inputs.two-builds-previous == '' && (startsWith(github.ref, 'refs/heads/automation/merge-bot/') || "
                     "startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/')))")


def legs_needs(counts):
    """The needs context of a test job: targets succeeded and wrote each job's legs, 1 to its count."""
    legs = {job: list(range(1, count + 1)) for job, count in counts.items()}
    return {"targets": {"result": "success", "outputs": {"legs": json.dumps(legs)}}}


def load(text):
    return yaml.safe_load(text)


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


class Case:
    def __init__(self, name, event, ref, *, actor="someone", inputs=None, draft=False, attempt="1",
                 route=None, job=None, refusal=None):
        self.name, self.event, self.ref, self.actor = name, event, ref, actor
        self.inputs, self.draft, self.attempt = inputs or {}, draft, attempt
        self.route, self.job, self.refusal = route, job, refusal

    @property
    def bot(self):
        """The merge bot's dispatch that ci-route.sh admits: its group route on one of its refs."""
        return self.event == "workflow_dispatch" and self.route == "group" and self.ref.startswith(MERGE_BOT_PREFIXES)

    def context(self, document):
        # The event fields alone: a job `if:` that reads any other context is unresolved.
        return {"github": {"event_name": self.event, "ref": self.ref, "triggering_actor": self.actor,
                           "run_attempt": self.attempt, "run_id": RUN_ID, "sha": "c" * 40,
                           "event": {"pull_request": {"draft": self.draft if self.event == "pull_request" else None,
                                                      "number": 42 if self.event == "pull_request" else None}}},
                "inputs": dispatch_inputs(document, self.event, self.inputs)}

    def environment(self):
        return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
                "GITHUB_REF": self.ref, "GITHUB_TRIGGERING_ACTOR": self.actor, "GITHUB_RUN_ATTEMPT": self.attempt}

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


def started(document, case, refused):
    """Each job's result as the run would leave it: a job starts where its needs and its `if:` let
    it, and `targets` fails on a refused route; every other job that starts succeeds."""
    results, inner = {}, {}
    context = case.context(document)
    for name, job in document["jobs"].items():
        need_results = [results[need] for need in needs_of(job)]
        text = job.get("if")
        expression = expression_of(text) if isinstance(text, str) else None
        condition = expression if expression is not None else (text if isinstance(text, str) else "")
        if text is None or not STATUS.search(condition):
            go = all(result == "success" for result in need_results) and runs(job, Evaluator(context), name)
        else:
            evaluator = Evaluator(context, failure=any(result == "failure" for result in need_results))
            evaluator.status["success"] = all(result == "success" for result in need_results)
            go = runs(job, evaluator, name)
        results[name] = "skipped" if not go else ("failure" if name == "targets" and refused else "success")
        called = str(job.get("uses", ""))
        if go and called.startswith("./.github/workflows/"):
            body = load((REPO / called[2:]).read_text())
            inner[name] = {inner_name: runs(inner_job, Evaluator(context), f"{called} {inner_name}")
                           for inner_name, inner_job in body["jobs"].items()}
    return results, inner


def job_rows(job, context, where):
    """A job's matrix rows over the context; a job with no matrix is one row."""
    rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
    if unresolved:
        raise AssertionError(f"{where}: the matrix reads what the fixture does not hold: {unresolved}")
    return rows


def started_jobs(document, case, counts):
    """How many jobs the run starts, with each test job at counts' legs: one for each matrix row of
    each job that starts, and a called workflow's jobs counted by their own rows."""
    results, inner = started(document, case, case.refusal is not None)
    context = {**case.context(document), "needs": legs_needs(counts)}
    total = 0
    for name, job in document["jobs"].items():
        if results[name] == "skipped":
            continue
        called = str(job.get("uses", ""))
        if called.startswith("./.github/workflows/"):
            body = load((REPO / called[2:]).read_text())
            total += sum(len(job_rows(inner_job, context, f"{called} {inner_name}"))
                         for inner_name, inner_job in body["jobs"].items() if inner[name][inner_name])
        else:
            total += len(job_rows(job, context, name))
    return total


CASES = [
    Case("pull request", "pull_request", "refs/pull/42/merge", route="pull_request"),
    Case("draft pull request", "pull_request", "refs/pull/42/merge", draft=True, route="pull_request"),
    Case("merge group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", route="group"),
    Case("merge group re-run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", attempt="2",
         route="group"),
    Case("train by sjawhar", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar", route="group"),
    Case("train re-run by sjawhar-agent[bot]", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="sjawhar-agent[bot]", attempt="2", route="group"),
    Case("schedule", "schedule", "refs/heads/main", route="full"),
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
    Case("force-march by another actor naming nothing", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", refusal="who does not drive the train, must name a job"),
    Case("force-march by another actor with a release", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", inputs={"two-builds-previous": "legion-envoy-v1.2.2"},
         refusal="who does not drive the train, must name a job"),
    Case("main spelled in another case", "workflow_dispatch", "refs/heads/Main", refusal="which is not refs/heads/main"),
    Case("train prefix in another case", "workflow_dispatch", "refs/heads/Force-March/t", actor="sjawhar",
         refusal="which is not refs/heads/main"),
    Case("an event ci.yaml does not run on", "push", "refs/heads/main", refusal="not on push"),
    # The merge bot's dispatch (#9216): merge-bot-staging true, migration-base and the intent, a
    # UUID, on its staging ref and on a merge group's ref, naming no job.
    *[Case(f"merge bot staging on {where}", "workflow_dispatch", ref, actor="merge-bot[bot]",
           inputs={"merge-bot-staging": True, "migration-base": "3" * 40, "merge-bot-intent": INTENT},
           route="group")
      for where, ref in (("its staging ref", f"refs/heads/automation/merge-bot/{INTENT}/1"),
                         ("a merge group's ref", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}"))],
    # #9216's contract: the intent only beside merge-bot-staging true, and a UUID; a staging only
    # with migration-base, the main commit it was built on.
    Case("merge bot intent without staging", "workflow_dispatch", f"refs/heads/automation/merge-bot/{INTENT}/1",
         actor="merge-bot[bot]", inputs={"migration-base": "3" * 40, "merge-bot-intent": INTENT},
         refusal="merge-bot-intent needs merge-bot-staging true"),
    Case("merge bot intent that is no UUID", "workflow_dispatch", f"refs/heads/automation/merge-bot/{INTENT}/1",
         actor="merge-bot[bot]",
         inputs={"merge-bot-staging": True, "migration-base": "3" * 40, "merge-bot-intent": "not-a-uuid"},
         refusal="merge-bot-intent 'not-a-uuid' is not a UUID"),
    Case("merge bot staging without migration-base", "workflow_dispatch",
         f"refs/heads/automation/merge-bot/{INTENT}/1", actor="merge-bot[bot]",
         inputs={"merge-bot-staging": True, "merge-bot-intent": INTENT},
         refusal="merge-bot-staging needs migration-base"),
    Case("merge bot staging re-run", "workflow_dispatch", f"refs/heads/automation/merge-bot/{INTENT}/1",
         actor="merge-bot[bot]", attempt="2",
         inputs={"merge-bot-staging": True, "migration-base": "3" * 40, "merge-bot-intent": INTENT}, route="group"),
    Case("merge bot staging on another ref", "workflow_dispatch", "refs/heads/feature",
         inputs={"merge-bot-staging": True, "merge-bot-intent": INTENT},
         refusal="merge-bot-staging is the merge bot's, which dispatches only refs under"),
    Case("merge bot intent on main", "workflow_dispatch", "refs/heads/main", inputs={"merge-bot-intent": INTENT},
         refusal="merge-bot-intent is the merge bot's, which dispatches only refs under"),
    Case("merge bot staging on the train's ref", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="sjawhar", inputs={"merge-bot-staging": True},
         refusal="merge-bot-staging is the merge bot's, which dispatches only refs under"),
    Case("merge bot staging beside a job", "workflow_dispatch", f"refs/heads/automation/merge-bot/{INTENT}/1",
         inputs={"merge-bot-staging": True, "job": "test-arm64"},
         refusal="merge-bot-staging is the merge bot's group route, which starts every job; dispatch it without job 'test-arm64'"),
    Case("merge bot staging beside two-builds-previous", "workflow_dispatch",
         f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}",
         inputs={"merge-bot-staging": True, "two-builds-previous": "legion-envoy-v1.2.2"},
         refusal="merge-bot-staging is the merge bot's group route; dispatch it without two-builds-previous"),
]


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
    results, inner = started(document, case, refused)
    begun = {name for name, outcome in results.items() if outcome != "skipped"}
    if refused:
        if begun & WORK_JOBS:
            faults.append(f"a refused route starts work jobs {sorted(begun & WORK_JOBS)}")
        return faults
    want = set(ROUTE_JOBS.get(case.route) or {"targets", case.job}) - {"pr-title"}
    if case.event == "pull_request" and case.draft:
        want = {"ci-ok"}
    # pr-title runs on every event but a dispatch, where none of its steps checks anything, so a
    # release or named dispatch starts only its route's jobs. It admits drafts for their quality
    # report; its text check has its own step condition.
    if case.event != "workflow_dispatch":
        want.add("pr-title")
    # private-names keeps its own condition too: a merge group's first attempt, the scheduled run
    # and the merge bot's dispatch's first attempt.
    if (case.event == "merge_group" and case.attempt == "1") or case.event == "schedule" or \
            (case.bot and case.attempt == "1"):
        want.add("private-names")
    if begun != want:
        faults.append(f"the conditions start {sorted(begun)}, the route {case.route} starts {sorted(want)}")
    if "envoy-go-race-docs" in begun:
        legs = inner.get("envoy-go-race-docs", {})
        expected = {"envoy-go-race-docs-leg-3": True, "envoy-go-race-docs-legs": case.event != "pull_request"}
        if legs != expected:
            faults.append(f"the race-docs call starts {legs}, not {expected}")
    if "envoy-go-legs" in begun and inner.get("envoy-go-legs") != {"envoy-go-legs": True}:
        faults.append(f"the envoy-go call starts {inner.get('envoy-go-legs')}")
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

    def graph_check_invocations(self, document, case, counts=MOST):
        """Evaluate admitted jobs and matrix rows, using the real validator step's outputs.

        Other steps succeed; only the validator runs, so the proof invokes no graph check.
        """
        results, _ = started(document, case, case.refusal is not None)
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
        steps = {validator["id"]: {"outputs": outputs}}
        invocations = []
        for name, job in document["jobs"].items():
            if results[name] == "skipped":
                continue
            rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
            self.assertEqual(unresolved, {}, name)
            for row in rows:
                evaluator = Evaluator({**context, "matrix": row, "steps": steps if name == "targets" else {}},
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
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                if case.refusal or (case.event == "pull_request" and case.draft):
                    expected = []
                elif case.route == "release" or (case.route == "named" and case.job != "test-arm64"):
                    expected = [("targets", None, GRAPH_COMMAND)]
                else:
                    expected = [("test-arm64", 1, GRAPH_COMMAND)]
                self.assertEqual(self.graph_check_invocations(document, case), expected)

    def test_missing_and_duplicate_graph_check_placements_are_caught(self):
        for job, leg, case_name in (("test-arm64", 1, "pull request"), ("targets", None, "release at a tag")):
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
        targets = ("targets", None, GRAPH_COMMAND)
        for label, replacements, case_name, expected, broken in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64' }}", "}}")],
             "named test-arm64 on a branch", [arm], []),
            ("the leg gate omits only merge groups",
             [("${{ !cancelled() && matrix.leg == 1 }}",
               "${{ !cancelled() && matrix.leg == 1 && github.event_name != 'merge_group' }}")],
             "merge group", [arm], []),
            ("the leg gate is removed",
             [("${{ !cancelled() && matrix.leg == 1 }}", "${{ !cancelled() }}")],
             "pull request", [arm], [("test-arm64", leg, GRAPH_COMMAND) for leg in range(1, MOST["test-arm64"] + 1)]),
            ("the targets gate is removed",
             [("        if: ${{ !cancelled() && (steps.route.outputs.route == 'release' || "
               "(steps.route.outputs.route == 'named' && inputs.job != 'test-arm64')) }}\n", "")],
             "pull request", [arm], [targets, arm]),
            ("a second targets gate duplicates only release",
             [('      - name: Check test placement tags\n',
               '      - name: Duplicate the graph checks on release\n'
               "        if: ${{ steps.route.outputs.route == 'release' }}\n"
               f'        run: {GRAPH_COMMAND}\n'
               '      - name: Check test placement tags\n')],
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
             [("|| inputs.job == 'test-arm64' }}", "}}")], "named test-arm64 on a branch"),
            ("test-x86_64 forgets the release",
             [("|| inputs.job == 'test-x86_64' || (inputs.two-builds-previous != '' && inputs.job == '') }}",
               "|| inputs.job == 'test-x86_64' }}")], "release at a tag"),
            ("ci-ok without the train",
             [(f"|| {TRAIN_CLAUSE} || {BOT_CLAUSE}) }}", f"|| {BOT_CLAUSE}) }}")], "train by sjawhar"),
            ("ci-ok without the merge bot's dispatch",
             [(f"|| {TRAIN_CLAUSE} || {BOT_CLAUSE}) }}", f"|| {TRAIN_CLAUSE}) }}")],
             "merge bot staging on its staging ref"),
            ("test-browser without the merge bot's dispatch",
             [(f"|| {BOT_CLAUSE} || inputs.job == 'test-browser' }}", "|| inputs.job == 'test-browser' }}")],
             "merge bot staging on a merge group's ref"),
            ("private-names on every merge-group attempt",
             [("    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'",
               "    if: github.event_name == 'merge_group' || github.event_name == 'schedule'")], "merge group re-run"),
            ("private-names off the scheduled run",
             [("    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'",
               "    if: github.event_name == 'merge_group' && github.run_attempt == '1'")], "schedule"),
            ("private-names off the merge bot's dispatch",
             [(f" || {PRIVATE_NAMES_BOT}\n", "\n")], "merge bot staging on its staging ref"),
            ("private-names on the merge bot's re-run",
             [(f" || {PRIVATE_NAMES_BOT}\n",
               f" || {PRIVATE_NAMES_BOT.replace(' && github.run_attempt == ' + repr('1'), '', 1)}\n")],
             "merge bot staging re-run"),
            ("the route step drops the merge bot's intent",
             [("          MERGE_BOT_INTENT: ${{ inputs.merge-bot-intent }}\n", "")], "merge bot intent that is no UUID"),
            ("the route step drops migration-base",
             [("          MERGE_BOT_INTENT: ${{ inputs.merge-bot-intent }}\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n",
               "          MERGE_BOT_INTENT: ${{ inputs.merge-bot-intent }}\n")], "merge bot staging on its staging ref"),
            ("a test job that reads a job's output",
             [("|| inputs.job == 'test-arm64' }}", "|| inputs.job == 'test-arm64' || needs.targets.outputs.timeouts != '' }}")],
             "pull request"),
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
        # A pull request whose arm64 class takes one leg still runs the graph checks, on leg 1; a
        # gate on leg 3, as when every run took twelve legs, would run them nowhere.
        case = next(case for case in CASES if case.name == "pull request")
        tiny = {job: 1 for job in TEST_JOBS}
        self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case, tiny), [("test-arm64", 1, GRAPH_COMMAND)])
        broken = mutate(("${{ !cancelled() && matrix.leg == 1 }}", "${{ !cancelled() && matrix.leg == 3 }}"))
        self.assertEqual(self.graph_check_invocations(broken, case, tiny), [])

    def test_browser_widened_to_every_dispatch_is_caught(self):
        # Every test job needs targets alone, so on an x86 dispatch the browser job's own
        # condition decides whether it starts.
        case = next(case for case in CASES if case.name == "named test-x86_64 on a branch")
        document = load(CI_TEXT)
        self.assertEqual(mismatches(document, case), [])
        self.assertEqual(started(document, case, False)[0]["test-browser"], "skipped")
        browser = document["jobs"]["test-browser"]
        old = "inputs.job == 'test-browser'"
        self.assertEqual(browser["if"].count(old), 1)
        browser["if"] = browser["if"].replace(old, "github.event_name == 'workflow_dispatch'")
        self.assertEqual(started(document, case, False)[0]["test-browser"], "success")
        self.assertNotEqual(mismatches(document, case), [])

    def test_draft_targets_gate_is_required_without_excluding_other_routes(self):
        document = load(CI_TEXT)
        document["jobs"]["targets"].pop("if", None)
        draft = next(case for case in CASES if case.name == "draft pull request")
        self.assertNotEqual(mismatches(document, draft), [])
        for name in ("pull request", "merge group", "schedule"):
            case = next(case for case in CASES if case.name == name)
            self.assertEqual(mismatches(document, case), [])

    def test_browser_accounting_skips_drafts_but_runs_on_ready_group_and_schedule(self):
        document = load(CI_TEXT)
        step = next(step for step in document["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Account for every browser target's rows")
        for name, expected in (("draft pull request", False), ("pull request", True),
                               ("merge group", True), ("schedule", True)):
            case = next(case for case in CASES if case.name == name)
            with self.subTest(case=name):
                self.assertEqual(runs(step, Evaluator(case.context(document)), name), expected)


class NativeStormRoute(unittest.TestCase):
    STORM = "TestACalloutStormAfterAServerRestartAdmitsEveryConnection"

    def skip_pattern(self, case):
        workflow = load((REPO / ".github/workflows/ci-job-envoy-go.yaml").read_text())
        steps = workflow["jobs"]["envoy-go-legs"]["steps"]
        step = next(step for step in steps if step.get("name") == "Unit test envoy Go package")
        command = step["run"].replace("${{ matrix.leg }}", "1").replace("${{ strategy.job-total }}", "5")
        self.assertNotIn("${{", command)
        with tempfile.TemporaryDirectory(prefix="ci-route-native-") as directory:
            directory = Path(directory)
            enumerator = directory / "python3"
            enumerator.write_text("#!/bin/sh\nprintf '%s\\n' example/package\n")
            enumerator.chmod(0o755)
            xargs = directory / "xargs"
            xargs.write_text("#!/bin/sh\ncat > /dev/null\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n")
            xargs.chmod(0o755)
            capture = directory / "arguments"
            env = {**case.environment(), "PATH": str(directory) + os.pathsep + os.environ.get("PATH", "/usr/bin:/bin"),
                   "CAPTURE": str(capture)}
            env.update(evaluated_env(step, Evaluator(case.context(load(CI_TEXT)))))
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", command], cwd=directory,
                                 env=env, capture_output=True, text=True)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            arguments = capture.read_text().splitlines()
        self.assertEqual(arguments.count("--skip"), 1)
        self.assertIn("--count-table", arguments)
        pattern = arguments[arguments.index("--skip") + 1]
        self.assertRegex(pattern, r"^\^\(Test[A-Za-z0-9_]+(?:\|Test[A-Za-z0-9_]+)*\)\$$")
        return pattern, set(pattern[2:-2].split("|"))

    def test_only_pull_requests_skip_the_storm_and_other_skips_remain(self):
        cases = {case.name: case for case in CASES}
        baseline, old_names = self.skip_pattern(cases["merge group"])
        self.assertNotIn(self.STORM, old_names)
        self.assertGreater(len(old_names), 1)
        for name in ("schedule", "bypass check's dispatch of main", "train by sjawhar",
                     "named envoy-go-legs on a branch"):
            with self.subTest(case=name):
                self.assertEqual(self.skip_pattern(cases[name]), (baseline, old_names))
        pr_pattern, pr_names = self.skip_pattern(cases["pull request"])
        self.assertEqual(pr_names, old_names | {self.STORM})
        self.assertIsNone(re.search(baseline, self.STORM))
        self.assertIsNotNone(re.search(pr_pattern, self.STORM))
        self.assertIsNone(re.search(pr_pattern, self.STORM + "Extra"))
        for old_name in old_names:
            self.assertIsNotNone(re.search(pr_pattern, old_name), old_name)


def quality_kind(job, step):
    command = str(step.get("run", ""))
    action = str(step.get("uses", "")).split("@")[0]
    if "pr-title-check.sh" in command:
        return "title"
    if "quality/quality report" in command:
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
        if "edited-migrations-base.sh" in command:
            return "base"
        if action == "actions/setup-go":
            return "setup-go"
    return None


def walked_steps(document, case, name, *, failed=(), cancelled=False):
    """Evaluate the real step conditions in order; only the named external operations fail."""
    results, _ = started(document, case, case.refusal is not None)
    if results[name] == "skipped":
        return [], False
    history, active, failure = {}, [], False
    for index, step in enumerate(document["jobs"][name].get("steps") or []):
        evaluator = Evaluator({**case.context(document), "steps": history},
                              failure=failure, cancelled=cancelled)
        condition = str(step.get("if", ""))
        admitted = (evaluator.status["success"] or STATUS.search(condition)) and runs(
            step, evaluator, f"{name} step {index}")
        kind = quality_kind(name, step)
        if admitted:
            active.append((index, kind, step))
            refused = step.get("name") == "Refuse a re-run attempt of a merge-group run"
            outcome = "failure" if kind in failed or refused else "success"
            failure |= outcome == "failure" and step.get("continue-on-error") is not True
        else:
            outcome = "skipped"
        if "id" in step:
            history[step["id"]] = {"outcome": outcome, "outputs": {}}
    return active, failure


class QualityReport(unittest.TestCase):
    REPORT = ["base", "setup-go", "restore", "setup-bun", "dependencies",
              "producer", "wait", "provenance", "upload"]

    def trace(self, document, case, **kwargs):
        return [kind for _, kind, _ in walked_steps(document, case, "pr-title", **kwargs)[0] if kind]

    def assert_placement(self, document, case):
        for name, job in document["jobs"].items():
            if name == "pr-title":
                continue
            self.assertEqual([quality_kind(name, step) for step in job.get("steps") or []
                              if quality_kind(name, step)], [], name)
        if case.event == "pull_request":
            expected = self.REPORT if case.draft else ["title", *self.REPORT]
        elif case.event in {"merge_group", "push"} and case.attempt == "1":
            expected = ["title"]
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
        self.assertEqual(self.trace(document, case, failed={"title"}), ["title", *self.REPORT])
        self.assertTrue(walked_steps(document, case, "pr-title", failed={"title"})[1])

    def test_report_and_setup_failures_do_not_fail_a_valid_title(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        for kind in self.REPORT:
            with self.subTest(failed=kind):
                active, failure = walked_steps(document, case, "pr-title", failed={kind})
                self.assertFalse(failure)
                self.assertEqual([k for _, k, _ in active if k in {"title", "wait", "provenance", "upload"}],
                                 ["title", "wait", "provenance", "upload"])
                if kind in {"base", "setup-go", "dependencies"}:
                    self.assertNotIn("producer", [k for _, k, _ in active])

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


class QualityGoCache(unittest.TestCase):
    def assert_restore_before_quality_go(self, document, case):
        producers = [(name, job) for name, job in document["jobs"].items()
                     if any(quality_kind(name, step) == "producer" for step in job.get("steps") or [])]
        self.assertEqual(len(producers), 1)
        name, job = producers[0]
        self.assertEqual(name, "pr-title")
        steps = job["steps"]
        active = []
        for index, _, step in walked_steps(document, case, name)[0]:
            action = str(step.get("uses", "")).split("@")[0]
            if action == "actions/cache/restore":
                active.append(("restore", index, step))
            elif re.search(r"(?m)^\s*go\s", str(step.get("run", ""))):
                active.append(("go", index, step))
        self.assertEqual([kind for kind, _, _ in active],
                         ["restore", "go"] if case.event == "pull_request" else [], case.name)
        if case.event == "pull_request":
            _, restore_index, _ = active[0]
            _, go_index, build = active[1]
            setup_index = next(index for index, step in enumerate(steps)
                               if str(step.get("uses", "")).startswith("actions/setup-go@"))
            self.assertIn(setup_index, [index for index, _, _ in walked_steps(document, case, name)[0]])
            self.assertEqual(restore_index, setup_index + 1)
            self.assertLess(restore_index, go_index)
            self.assertIn("go -C tools/quality/cmd/quality build .", build["run"])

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
                                       if "go -C tools/quality/cmd/quality build ." in str(step.get("run", "")))
                    steps.insert(build_index + 1, restore)
                elif mutation == "disabled on PR":
                    restore["if"] = "github.event_name != 'pull_request'"
                else:
                    restore.pop("if")
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_restore_before_quality_go(document, case)



class Shape(unittest.TestCase):
    def conditions(self):
        documents = {"ci.yaml": load(CI_TEXT)}
        for name in ("ci-job-envoy-go.yaml", "ci-job-envoy-go-race-docs.yaml"):
            documents[name] = load((REPO / ".github/workflows" / name).read_text())
        for file, document in documents.items():
            for job_name, job in document["jobs"].items():
                yield f"{file} job {job_name}", job.get("if")
                for index, step in enumerate(job.get("steps") or []):
                    yield f"{file} job {job_name} step {index}", step.get("if")

    def test_no_condition_reads_a_job_output(self):
        for where, condition in self.conditions():
            self.assertNotRegex(str(condition or ""), r"needs\.[A-Za-z0-9_-]+\.outputs", where)

    def test_job_outputs_are_read_by_timeout_minutes_and_the_leg_matrix_alone(self):
        document = load(CI_TEXT)
        readers = set()
        for name, job in document["jobs"].items():
            for key, value in job.items():
                if "needs.targets.outputs" in json.dumps(value):
                    self.assertIn(key, ("timeout-minutes", "strategy"), f"job {name}'s {key} reads targets' outputs")
                    readers.add((name, key))
        self.assertEqual(readers, {(job, key) for job in TEST_JOBS for key in ("timeout-minutes", "strategy")})
        self.assertEqual(set(document["jobs"]["targets"]["outputs"]), {"legs", "timeouts"})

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
            self.assertEqual(needs_of(document["jobs"][name]), ["targets"], name)
        # The controls: the layout this replaced, its job, a need on it and its download, each named.
        document["jobs"]["smoke-image"] = {"needs": "targets", "runs-on": "ubuntu-24.04",
                                           "steps": [{"run": "bash .github/scripts/ci-smoke-image.sh produce"}]}
        document["jobs"]["test-browser"]["needs"] = ["targets", "smoke-image"]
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

    # The jobs each route starts with every test job at its most legs (targets.py's JOBS), held here
    # so that a change that starts more jobs on a route is seen.
    STARTED = {
        "pull request": 43, "draft pull request": 2, "merge group": 46, "merge group re-run": 45,
        "train by sjawhar": 44, "train re-run by sjawhar-agent[bot]": 44, "schedule": 46,
        "bypass check's dispatch of main": 44, "release at a tag": 16, "release on a branch": 16,
        "named envoy-go-legs on a branch": 6, "named envoy-go-race-docs on a branch": 4,
        "named test-arm64 on a branch": 13, "named test-browser on a branch": 8,
        "named test-x86_64 on a branch": 16, "named job on main": 8,
        "named job on a force-march ref by another actor": 16,
        "merge bot staging on its staging ref": 45, "merge bot staging on a merge group's ref": 45,
        "merge bot staging re-run": 44,
    }

    def test_each_route_starts_the_jobs_it_did(self):
        document = load(CI_TEXT)
        admitted = [case for case in CASES if not case.refusal]
        self.assertEqual({case.name for case in admitted}, set(self.STARTED))
        for case in admitted:
            with self.subTest(case=case.name):
                self.assertEqual(started_jobs(document, case, MOST), self.STARTED[case.name])
        # The controls: a job added beside pr-title, and a test job's maximum raised by one, each
        # start one more job on a pull request.
        case = next(case for case in CASES if case.name == "pull request")
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(started_jobs(added, case, MOST), self.STARTED["pull request"] + 1)
        self.assertEqual(started_jobs(document, case, {**MOST, "test-x86_64": MOST["test-x86_64"] + 1}),
                         self.STARTED["pull request"] + 1)
        # A tiny pull request: one leg a class, two of them empty.
        self.assertEqual(started_jobs(document, case, {job: 1 for job in TEST_JOBS}), 12)

    def test_browser_container_allows_sandbox_namespaces(self):
        options = load(CI_TEXT)["jobs"]["test-browser"]["container"]["options"]
        for option in ("--security-opt seccomp=unconfined", "--security-opt apparmor=linux-sandbox",
                       "--security-opt systempaths=unconfined"):
            self.assertIn(option, options)

    def test_the_browser_producer_reads_the_containers_own_image_and_options(self):
        # ci-leg.sh's service step runs `runtime-inputs browser <lane>` with BROWSER_IMAGE and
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

    def test_each_test_job_builds_its_matrix_from_the_selection(self):
        document = load(CI_TEXT)
        self.assertEqual(set(MOST), set(TEST_JOBS))
        for job in TEST_JOBS:
            self.assertEqual(document["jobs"][job]["strategy"]["matrix"],
                             {"leg": f"${{{{ fromJSON(needs.targets.outputs.legs)['{job}'] }}}}"}, job)
        envoy = load((REPO / ".github/workflows/ci-job-envoy-go.yaml").read_text())
        self.assertEqual(list(envoy["jobs"]), ["envoy-go-legs"])
        self.assertEqual(envoy["jobs"]["envoy-go-legs"]["strategy"]["matrix"], {"leg": [1, 2, 3, 4, 5]})
        docs = load((REPO / ".github/workflows/ci-job-envoy-go-race-docs.yaml").read_text())
        self.assertEqual(docs["jobs"]["envoy-go-race-docs-leg-3"]["strategy"]["matrix"], {"leg": [3]})
        self.assertNotIn("if", docs["jobs"]["envoy-go-race-docs-leg-3"])
        self.assertEqual(docs["jobs"]["envoy-go-race-docs-legs"]["strategy"]["matrix"], {"leg": [1, 2]})

    def test_ci_ok_needs_every_other_job_and_no_job_writes_checks(self):
        # private-names is needed too: the merge bot reads ci-ok alone, so its staging dispatch's
        # verdict requires the public scan (rule 13); every other run's verdict reads none of it.
        document = load(CI_TEXT)
        self.assertEqual(set(document["jobs"]) - EVERY_JOB, {"private-names"})
        self.assertEqual(set(document["jobs"]["ci-ok"]["needs"]), EVERY_JOB - {"ci-ok"} | {"private-names"})
        for name, job in document["jobs"].items():
            self.assertNotIn("checks", job.get("permissions") or {}, name)
        self.assertNotIn("checks", document.get("permissions") or {})

    # The jobs of ci.yaml that ci-ok does not need, each with why. The old catalog harness's
    # every-job-has-a-class, whose lasting duty is this: a job either decides the verdict or says
    # here why it does not, so a job added to ci.yaml cannot fall outside the verdict unseen.
    VERDICT_EXEMPT = {
        "ci-ok": "the verdict itself",
    }

    def verdict_faults(self, document):
        jobs = document["jobs"]
        needs = jobs["ci-ok"].get("needs") or []
        needs = [needs] if isinstance(needs, str) else needs
        faults = [f"{name} is neither in ci-ok's needs nor exempt" for name in jobs
                  if name not in needs and name not in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and in ci-ok's needs" for name in needs if name in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and no job of ci.yaml" for name in self.VERDICT_EXEMPT if name not in jobs]
        return faults

    def test_every_job_is_in_ci_ok_needs_or_exempt(self):
        self.assertEqual(self.verdict_faults(load(CI_TEXT)), [])
        # A job added to ci.yaml outside ci-ok's needs is named.
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(self.verdict_faults(added), ["extra is neither in ci-ok's needs nor exempt"])
        for name in ("test-browser", "pr-title"):
            with self.subTest(dropped=name):
                dropped = load(CI_TEXT)
                dropped["jobs"]["ci-ok"]["needs"].remove(name)
                self.assertEqual(self.verdict_faults(dropped), [f"{name} is neither in ci-ok's needs nor exempt"])


def leg_own(step):
    """A step a leg whose part is empty still runs: its checkout, its selection's download, its
    evidence's upload, and ci-leg.sh's subcommands, which decide an empty part themselves."""
    action = str(step.get("uses", "")).split("@")[0]
    return "ci-leg.sh" in str(step.get("run", "")) or action in (
        "actions/checkout", "actions/download-artifact", "actions/upload-artifact")


def graph_step(step):
    """The graph checks and the two steps that set up their Go and Bazel on an empty test-arm64 leg 1."""
    return "graph-checks.sh" in str(step.get("run", "")) or str(step.get("name", "")).endswith("for the graph checks")


class EmptyLegs(unittest.TestCase):
    """A class that selected nothing takes one leg with an empty part (targets.py); ci-leg.sh
    restores writes empty=true for it, and every restore, install and setup step skips on that
    step output of the leg's own job."""

    def ran(self, document, job, leg, empty):
        """The steps of a leg of job that run on a pull request, where restores wrote empty."""
        case = next(case for case in CASES if case.name == "pull request")
        steps = document["jobs"][job]["steps"]
        outputs = {step["id"]: {"outcome": "success", "outputs": {}} for step in steps if "id" in step}
        outputs["restores"]["outputs"] = {"empty": empty, "go-envoy-infra": "false", "dispatch-build-cache": "false"}
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": leg}, "steps": outputs})
        return [step for index, step in enumerate(steps) if runs(step, evaluator, f"{job} step {index}")]

    def test_an_empty_leg_runs_only_its_own_steps(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for leg in (1, 2):
                with self.subTest(job=job, leg=leg):
                    steps = document["jobs"][job]["steps"]
                    ran = self.ran(document, job, leg, "true")
                    graph = job == "test-arm64" and leg == 1
                    self.assertEqual([step.get("name") or step.get("uses") for step in ran
                                      if not leg_own(step) and not (graph and graph_step(step))], [])
                    owed = [step for step in steps
                            if leg_own(step) and "github.event_name == 'schedule'" not in str(step.get("if", ""))]
                    self.assertEqual([step.get("name") or step.get("uses") for step in owed if step not in ran], [])
                    self.assertEqual(sum(1 for step in ran if graph_step(step)), 3 if graph else 0)

    def test_a_leg_with_tests_runs_its_setup(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            with self.subTest(job=job):
                steps = document["jobs"][job]["steps"]
                ran = self.ran(document, job, 1, "false")
                setup = [step for step in steps if "steps.restores.outputs.empty != 'true'" in str(step.get("if", ""))]
                self.assertTrue(setup)
                self.assertEqual([step.get("name") or step.get("uses") for step in setup if step not in ran], [])
                self.assertIn("Set up Bazel", [step.get("name") for step in ran])
                # The graph checks' own setup runs only on an empty leg 1: a leg with tests set up already.
                self.assertEqual([step["name"] for step in ran if str(step.get("name", "")).endswith("for the graph checks")], [])

    def test_a_setup_step_without_the_empty_condition_is_caught(self):
        document = load(CI_TEXT)
        install = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/install-pulumi")
        install.pop("if")
        ran = self.ran(document, "test-x86_64", 2, "true")
        self.assertEqual([step.get("uses") for step in ran if not leg_own(step)], ["./.github/actions/install-pulumi"])


class MergeBotDispatch(unittest.TestCase):
    def test_the_run_title_carries_the_intent_alone(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                title = interpolate(document["run-name"], Evaluator(case.context(document)))
                intent = case.inputs.get("merge-bot-intent")
                self.assertEqual(title, f"merge-bot check {intent}" if intent else "")

    def concurrency(self, document, case):
        evaluator = Evaluator(case.context(document))
        return (interpolate(document["concurrency"]["group"], evaluator),
                truthy(interpolate(document["concurrency"]["cancel-in-progress"], evaluator)))

    def test_the_merge_bots_dispatch_is_never_cancelled(self):
        # A run of its own group, never cancelled: the bot binds the lowest run carrying its intent,
        # and a later copy on the same ref must not cancel it.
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
        # The controls: without its group, or with the cancel the branch dispatches have, a later
        # dispatch of the same ref would cancel the bot's run.
        case = next(case for case in CASES if case.name == "merge bot staging on its staging ref")
        self.assertEqual(self.concurrency(mutate(
            ("(inputs.merge-bot-staging || inputs.merge-bot-intent) && format('merge-bot-{0}', github.run_id) || ", "")),
            case), (f"ci-{case.ref}", False))
        self.assertEqual(self.concurrency(mutate(
            (" && !inputs.merge-bot-staging && !inputs.merge-bot-intent", "")), case), (f"ci-merge-bot-{RUN_ID}", True))


class Verdict(unittest.TestCase):
    def verdict(self, results, document=None, event="pull_request", staging=""):
        step = next(step for step in (document or load(CI_TEXT))["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        return subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]],
                              env={**os.environ, "NEEDS": json.dumps(needs), "GITHUB_EVENT_NAME": event,
                                   "MERGE_BOT_STAGING": staging},
                              capture_output=True, text=True)

    def test_a_staging_dispatch_requires_private_names_and_no_other_run_reads_it(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}} | {"private-names": "success"}
        self.assertEqual(self.verdict(every, event="workflow_dispatch", staging="true").returncode, 0)
        for result in ("failure", "skipped", "cancelled"):
            with self.subTest(result=result):
                ran = self.verdict({**every, "private-names": result}, event="workflow_dispatch", staging="true")
                self.assertEqual(ran.returncode, 1)
                self.assertIn(f"private-names ended {result}; a merge-bot staging dispatch requires its public scan",
                              ran.stdout)
                # Off the staging dispatch the verdict reads none of it, whatever it ended.
                for event, staging in (("merge_group", ""), ("pull_request", ""), ("workflow_dispatch", "false"),
                                       ("schedule", "")):
                    self.assertEqual(self.verdict({**every, "private-names": result}, event=event,
                                                  staging=staging).returncode, 0, (event, staging))
        # The control: a copy whose step drops the staging rule passes a staging run whose scan failed.
        broken = load(CI_TEXT)
        step = next(step for step in broken["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertIn('[ "$staging" = false ] ||', step["run"])
        step["run"] = step["run"].replace('[ "$staging" = false ] ||', "true ||")
        self.assertEqual(self.verdict({**every, "private-names": "failure"}, broken, event="workflow_dispatch",
                                      staging="true").returncode, 0)

    def test_every_job_passed_or_skipped_by_its_own_condition(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict(every).returncode, 0)
        skipped = {**every, "test-browser": "skipped"}
        self.assertEqual(self.verdict(skipped).returncode, 0)

    def test_a_failure_or_a_skip_after_targets_failed_fails(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for job, result in (("pr-title", "failure"), ("test-x86_64", "failure"),
                            ("test-browser", "cancelled"), ("envoy-go-race-docs", "failure")):
            ran = self.verdict({**every, job: result})
            self.assertEqual(ran.returncode, 1, job)
            self.assertIn(f"{job} did not succeed", ran.stdout + ran.stderr)
        refused = {name: "skipped" for name in WORK_JOBS} | {"targets": "failure", "pr-title": "success"}
        ran = self.verdict(refused)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("targets", ran.stdout)
        self.assertRegex(ran.stdout, r"::error::ci-ok fails: (\S+,)*test-arm64")

    def test_skipped_targets_never_passes_even_if_every_other_job_succeeded(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for results in ({**every, "targets": "skipped"},
                        {**every, **{name: "skipped" for name in WORK_JOBS}, "targets": "skipped"}):
            ran = self.verdict(results)
            self.assertEqual(ran.returncode, 1)
            self.assertIn("targets", ran.stdout)
        broken = load(CI_TEXT)
        step = next(step for step in broken["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertIn(' or $targets != "success"', step["run"])
        step["run"] = step["run"].replace(' or $targets != "success"', "")
        self.assertEqual(self.verdict({**every, "targets": "skipped"}, broken).returncode, 0)

    def test_ci_ok_refuses_a_merge_groups_re_run_attempt(self):
        # A failed-only re-run keeps the jobs attempt 1 passed, so ci-ok itself fails any attempt but
        # the first of a merge group, the queue's or the merge bot's, before it judges anything.
        document = load(CI_TEXT)
        steps = document["jobs"]["ci-ok"]["steps"]
        step = next(step for step in steps if step.get("name") == "Refuse a re-run attempt of a merge-group run")
        self.assertEqual(steps.index(step), 0)
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                want = case.attempt != "1" and (case.event == "merge_group" or case.bot)
                self.assertEqual(runs(step, Evaluator(case.context(document)), case.name), want)
        ran = subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], env={**os.environ, "RUN_ATTEMPT": "2"},
                             capture_output=True, text=True)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("::error::ci-ok is failure on attempt 2 of this merge-group run", ran.stdout)
        # The control: the condition without the bot's dispatch lets the bot's re-run pass.
        bot = next(case for case in CASES if case.name == "merge bot staging re-run")
        broken = mutate(("(github.event_name == 'merge_group' || github.event_name == 'workflow_dispatch' && "
                         "(inputs.merge-bot-staging || inputs.merge-bot-intent != '')) && github.run_attempt != '1'",
                         "github.event_name == 'merge_group' && github.run_attempt != '1'"))
        step = next(step for step in broken["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Refuse a re-run attempt of a merge-group run")
        self.assertFalse(runs(step, Evaluator(bot.context(broken)), bot.name))


def step_conditions(document, case, overrides=None):
    """What the case's attempt 1 runs below the jobs: each job's key with whether it starts, and in
    each job it starts, in ci.yaml and in each workflow ci.yaml calls, each step of each matrix row,
    and each step of a local composite action such a step uses, keyed by where it is, with whether
    it runs (True or False) or the refusal its `if:` met, a value the fixture does not hold, which
    two events meet alike unless the condition reads the event. overrides replaces a file's text."""
    overrides = overrides or {}

    def read(path):
        return load(overrides[path] if path in overrides else (REPO / path).read_text())

    results, inner = started(document, case, False)
    base = {**case.context(document), "needs": legs_needs(MOST)}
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
        if not found[f"ci.yaml {name}"]:
            continue
        called = str(job.get("uses", ""))
        if called.startswith("./.github/workflows/"):
            body = read(called[2:])
            call = {**base, "inputs": workflow_inputs(body, job.get("with") or {}, base)}
            for inner_name, inner_job in body["jobs"].items():
                key = f"{called[2:]} {inner_name}"
                found[key] = bool(inner[name].get(inner_name))
                if found[key]:
                    walk_job(key, inner_job, call)
        else:
            walk_job(f"ci.yaml {name}", job, base)
    return found


class StagingRunsWhatAMergeGroupRuns(unittest.TestCase):
    """The merge bot's attempt-1 dispatch, on its staging ref and on a merge group's ref, runs every
    job, matrix row, step and composite-action step a merge group's attempt 1 runs, in ci.yaml and
    every workflow it calls, but MERGE_GROUP_ONLY, each with why the dispatch does without it.
    Routes holds which jobs each route starts; this holds what runs inside them."""

    MERGE_GROUP_ONLY = {
        "ci.yaml pr-title": "pr-title checks a pull request's text; the bot requires pr-title at each member's "
                            "head (workflow_paths.BOT_READINESS_CHECKS), and a dispatch tests a tree",
        "ci.yaml targets[1] / Cancel the merge-group runs the queue replaced":
            "queue housekeeping: it cancels the runs GitHub's merge queue replaced, and a dispatch is no queue run",
    }
    GROUP = "merge group"
    BOT = ("merge bot staging on its staging ref", "merge bot staging on a merge group's ref")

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

    def test_the_bots_dispatch_runs_what_a_merge_group_runs(self):
        group, missing = self.gaps(load(CI_TEXT))
        # An instrument that read nothing proves nothing: the walk reaches the steps of ci.yaml's
        # jobs, of the workflows it calls and of the composite actions they use.
        steps = [key for key in group if " / " in key]
        self.assertGreater(len(steps), 100, len(steps))
        self.assertTrue(any(key.startswith(".github/workflows/ci-job-envoy-go.yaml ") and " / " in key for key in group))
        self.assertTrue(any("(.github/actions/" in key for key in group))
        for name, keys in missing.items():
            with self.subTest(dispatch=name):
                self.assertEqual(self.unexcused(keys), [])
                for owner in self.MERGE_GROUP_ONLY:
                    self.assertIn(owner, keys, f"{owner} is excused but the dispatch runs it")

    def test_a_planted_merge_group_only_gate_is_named(self):
        # A step of ci.yaml's test legs, and a step of a workflow ci.yaml calls, each gated to merge
        # groups: the walk names each for both of the bot's dispatches.
        ci_plant = mutate(("name: Keep the ordinary run's evidence\n        if: always()",
                           "name: Keep the ordinary run's evidence\n        if: always() && github.event_name == 'merge_group'"))
        _, missing = self.gaps(ci_plant)
        for name, keys in missing.items():
            self.assertIn("ci.yaml test-arm64[1] / Keep the ordinary run's evidence", self.unexcused(keys), name)
        called = ".github/workflows/ci-job-envoy-go.yaml"
        text = (REPO / called).read_text()
        old = "      - name: Unit test envoy Go package\n"
        self.assertEqual(text.count(old), 1)
        _, missing = self.gaps(load(CI_TEXT), {called: text.replace(old, old + "        if: github.event_name == 'merge_group'\n")})
        for name, keys in missing.items():
            self.assertTrue(any(key.startswith(f"{called} ") and key.endswith("/ Unit test envoy Go package")
                                for key in self.unexcused(keys)), (name, self.unexcused(keys)))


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


def dispatched_steps(document, case):
    """The step names GitHub lists in the jobs the case's attempt 1 starts, in ci.yaml and in each
    workflow it calls: each step that runs on some matrix row, or whose `if:` reads what the
    fixture does not hold, such as an earlier step's output. GitHub adds Set up job to every job,
    and Initialize containers to a job with services or a container."""
    results, inner = started(document, case, False)
    base = {**case.context(document), "needs": legs_needs(MOST)}
    names = set()

    def walk(where, job, context):
        names.add("Set up job")
        if job.get("services") or job.get("container"):
            names.add("Initialize containers")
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

    for name, job in document["jobs"].items():
        if results[name] == "skipped":
            continue
        called = str(job.get("uses", ""))
        if called.startswith("./.github/workflows/"):
            body = load((REPO / called[2:]).read_text())
            call = {**base, "inputs": workflow_inputs(body, job.get("with") or {}, base)}
            for inner_name, inner_job in body["jobs"].items():
                if inner[name].get(inner_name):
                    walk(f"{called[2:]} {inner_name}", inner_job, call)
        else:
            walk(f"ci.yaml {name}", job, base)
    return names


class StagingSetupSteps(unittest.TestCase):
    """recoveryOf runs a staging again when its jobs failed only in setup steps (staging_recovery.go's
    stagingSetupSteps), and a job that failed in any other step is the group's own failure. Every
    step the merge bot's dispatch runs is placed in exactly one of the two: in stagingSetupSteps
    when it prepares the runner, its tools, caches, images or service, or reads what the run
    already selected, so its failure comes from outside the members' change; else in WORK. A step
    added to ci.yaml or to a workflow it calls fails here until it is placed, and a list entry
    that names no step the dispatch runs fails too."""

    WORK = {
        # targets: the route, the base, the priority check and the selection.
        "Refuse a run no route admits", "Find the commit this run's change is measured against",
        "Check this change against every approved or queued priority pull request",
        "Select each leg's tests from the graph", "Keep the selection for the legs and ci-ok",
        "Check test placement tags",
        "Check the graph, its inputs, the image triggers and the Go test name lists",
        # private-names.
        "Check no file names the private deployment repository, company, internal host or tailnet host",
        # The graph route's test legs, from the leg's own selection check to its verdict.
        "Validate this leg's selection", "Prepare this leg's tests", "Write and freeze this leg's runtime.bazelrc",
        "Run this leg's ordinary bazel test", "Keep the ordinary run's evidence", "Keep this leg's evidence",
        "Judge this leg",
        # envoy-go's legs and the document service's race legs.
        "Unit test envoy Go package", "Report the round trips", "Report the service's peak connections",
        "Report the CPU time of each test binary", "Check the job kept go test events", "Upload the go test events",
        "Race-test the document service",
        # ci-ok. Its refusal of a merge group's re-run attempt never runs on attempt 1.
        "Account for every browser target's rows", "Judge every job of this run",
    }
    BOT = ("merge bot staging on its staging ref", "merge bot staging on a merge group's ref")
    maxDiff = None

    def placement(self, document, setup):
        ran = set()
        for name in self.BOT:
            ran |= dispatched_steps(document, next(case for case in CASES if case.name == name))
        setup = set(setup)
        return {"unplaced": sorted(ran - setup - self.WORK), "in both": sorted(setup & self.WORK),
                "setup the dispatch never runs": sorted(setup - ran), "work the dispatch never runs": sorted(self.WORK - ran)}

    def test_every_dispatched_step_is_setup_or_work(self):
        setup = setup_steps(RECOVERY.read_text())
        # An instrument that read nothing proves nothing: the list parsed, and the walk reached
        # the test legs, a called workflow's steps and GitHub's service start.
        self.assertGreater(len(setup), 20, setup)
        self.assertEqual(len(setup), len(set(setup)), "stagingSetupSteps repeats an entry")
        ran = dispatched_steps(load(CI_TEXT), next(case for case in CASES if case.name == self.BOT[0]))
        self.assertTrue({"Validate this leg's selection", "Unit test envoy Go package", "Initialize containers"} <= ran, ran)
        self.assertEqual(self.placement(load(CI_TEXT), setup),
                         {"unplaced": [], "in both": [], "setup the dispatch never runs": [], "work the dispatch never runs": []})

    def test_a_new_step_a_dead_entry_and_a_doubly_placed_step_are_named(self):
        setup = setup_steps(RECOVERY.read_text())
        planted = mutate(("      - &validate\n",
                          "      - name: Install the planted tool\n        run: \"true\"\n      - &validate\n"))
        self.assertEqual(self.placement(planted, setup)["unplaced"], ["Install the planted tool"])
        faults = self.placement(load(CI_TEXT), [*setup, "Install Playwright Chromium", "Judge this leg"])
        self.assertEqual(faults["setup the dispatch never runs"], ["Install Playwright Chromium"])
        self.assertEqual(faults["in both"], ["Judge this leg"])


class BotDispatchRequest(unittest.TestCase):
    """The merge bot starts all its CI with githubapp.DispatchStagingWorkflow, whose request
    TestDispatchStagingWorkflowReturnsStartedRun holds equal to REQUEST: on a staging ref for a
    staging, and on a merge group's ref for a final tree no staging tested. Its exact inputs, typed
    as ci.yaml declares them (GitHub reads the string "true" of a boolean input as true), take the
    group route on both refs, start the group route's jobs, and title the run `merge-bot check
    <intent>`, which merge-bot-check's stagingTitle matches; the same inputs without
    merge-bot-staging, the tree check's old dispatch, are refused."""

    REQUEST = REPO / "packages/envoy/internal/dispatch/githubapp/testdata/staging-dispatch-request.json"
    CHECKER = REPO / "packages/envoy/cmd/merge-bot-check/staging.go"
    MERGE_GROUP_REF = f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}"

    def request(self, document):
        request = json.loads(self.REQUEST.read_text())
        triggers = document.get("on", document.get(True)) or {}
        declared = (triggers.get("workflow_dispatch") or {}).get("inputs") or {}
        inputs = {}
        for name, value in request["inputs"].items():
            kind = (declared.get(name) or {}).get("type")
            self.assertIsNotNone(kind, f"ci.yaml declares no input {name}")
            if kind == "boolean":
                self.assertIn(value, ("true", "false"), name)
                value = value == "true"
            inputs[name] = value
        ref = request["ref"]
        return inputs, ref if ref.startswith("refs/") else f"refs/heads/{ref}"

    def test_the_bots_request_takes_the_group_route_with_its_title(self):
        document = load(CI_TEXT)
        inputs, staging_ref = self.request(document)
        self.assertTrue(staging_ref.startswith("refs/heads/automation/merge-bot/"), staging_ref)
        found = re.search(r"var stagingTitle = regexp\.MustCompile\(`([^`]+)`\)", self.CHECKER.read_text())
        self.assertIsNotNone(found, f"{self.CHECKER} declares no stagingTitle")
        title = re.compile(found.group(1))
        for ref in (staging_ref, self.MERGE_GROUP_REF):
            with self.subTest(ref=ref):
                case = Case("the bot's request", "workflow_dispatch", ref, actor="merge-bot[bot]", inputs=inputs, route="group")
                self.assertTrue(case.bot)
                self.assertEqual(mismatches(document, case), [])
                named = interpolate(document["run-name"], Evaluator(case.context(document)))
                self.assertEqual(named, f"merge-bot check {inputs['merge-bot-intent']}")
                self.assertIsNotNone(title.fullmatch(named), named)

    def test_the_request_without_merge_bot_staging_is_refused(self):
        # The tree check's old dispatch sent the intent and the base without merge-bot-staging.
        document = load(CI_TEXT)
        inputs, _ = self.request(document)
        del inputs["merge-bot-staging"]
        case = Case("the old tree dispatch", "workflow_dispatch", self.MERGE_GROUP_REF, actor="merge-bot[bot]",
                    inputs=inputs, refusal="merge-bot-intent needs merge-bot-staging true")
        self.assertEqual(mismatches(document, case), [])
        self.assertNotEqual(case.run_route(document).returncode, 0)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
