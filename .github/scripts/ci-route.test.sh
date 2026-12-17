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
from workflow_expressions import (Evaluator, Skipped, evaluated_env, expression_of, interpolate,  # noqa: E402
                                  resolved_matrix, runs, truthy)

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
                   "CAPTURE": str(capture), "RUNNER_TEMP": str(directory)}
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
                    # The failed-target upload runs only when the leg's writer wrote a file, which it
                    # never does for an empty part; every other step of the leg's own runs.
                    kept = [step for step in steps if "steps.attribute.outputs.written" in str(step.get("if", ""))]
                    self.assertEqual([step.get("name") for step in kept], ["Keep this leg's failed targets for the merge bot"])
                    self.assertEqual([step.get("name") for step in kept if step in ran], [])
                    owed = [step for step in steps
                            if leg_own(step) and step not in kept
                            and "github.event_name == 'schedule'" not in str(step.get("if", ""))]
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


# The merge bot's cause reader reads, for each failed leg whose one failed step is its verdict
# (mergebot.FailedTargetsStep), the artifact cievidence.FailedTargetsArtifactPrefix plus the job's
# check run id, which holds cievidence.FailedTargetsName alone (packages/envoy/cievidence). That
# the writer step's own command writes the file this upload keeps is ci-leg.test.sh's case, which
# runs the step as ci.yaml writes it.
FAILED_TARGETS_ARTIFACT = "bazel-failed-${{ job.check_run_id }}"
FAILED_TARGETS_FILE = "failed-targets.json"
FAILED_TARGETS_STEP = "Judge this leg"
ORDINARY_STEP = "Run this leg's ordinary bazel test"
WRITTEN = re.compile(r"steps\.([A-Za-z0-9_-]+)\.outputs\.written")


def failed_target_faults(document, case):
    """What keeps a failed leg of case's run from leaving the merge bot its failed-target file, as
    text lines. Each test job uploads the file alone under the bot's name where the step whose
    written output the upload's condition reads said it wrote one, and that step runs after the
    ordinary run fails, both before the verdict and neither able to fail the leg."""
    faults = []
    for job in TEST_JOBS:
        steps = document["jobs"][job]["steps"]
        names = [step.get("name") for step in steps]
        uploads = [index for index, step in enumerate(steps)
                   if str(step.get("uses", "")).split("@")[0] == "actions/upload-artifact"
                   and str((step.get("with") or {}).get("path", "")).endswith("/" + FAILED_TARGETS_FILE)]
        if len(uploads) != 1:
            faults.append(f"{job}: {len(uploads)} uploads of {FAILED_TARGETS_FILE}, where the bot needs one")
            continue
        upload = steps[uploads[0]]
        read = WRITTEN.findall(str(upload.get("if", "")))
        writers = [index for index, step in enumerate(steps) if read and step.get("id") == read[0]]
        if len(writers) != 1:
            faults.append(f"{job}: the upload's condition reads the written output of no step")
            continue
        writer = steps[writers[0]]
        if not names.index(ORDINARY_STEP) < writers[0] < uploads[0] < names.index(FAILED_TARGETS_STEP):
            faults.append(f"{job}: the writer and its upload are not between '{ORDINARY_STEP}' and "
                          f"'{FAILED_TARGETS_STEP}', in that order")
        name = (upload.get("with") or {}).get("name")
        if name != FAILED_TARGETS_ARTIFACT:
            faults.append(f"{job}: the upload is named {name!r}, where the bot reads {FAILED_TARGETS_ARTIFACT!r}")
        for step in (writer, upload):
            if step.get("continue-on-error") is not True:
                faults.append(f"{job}: '{step.get('name')}' can fail the leg, whose verdict is '{FAILED_TARGETS_STEP}''s")
        # The ordinary run failed: the job's status is failure from there on. A writer that wrote
        # nothing leaves no output, and the upload, whose file it would miss, does not run.
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": 1},
                               "steps": {writer["id"]: {"outcome": "success", "outputs": {}}}}, failure=True)
        if not runs(writer, evaluator, f"{job} writer"):
            faults.append(f"{job}: the writer does not run after a failed ordinary run")
        if runs(upload, evaluator, f"{job} upload"):
            faults.append(f"{job}: the upload runs where the writer did not write the file")
    return faults


class FailedTargets(unittest.TestCase):
    def group_cases(self):
        cases = [case for case in CASES if case.route == "group" and case.refusal is None]
        self.assertTrue(any(case.event == "merge_group" for case in cases))
        self.assertTrue(any(case.bot for case in cases))
        return cases

    def test_each_failed_leg_of_a_group_run_uploads_its_failed_targets_for_the_merge_bot(self):
        document = load(CI_TEXT)
        for case in self.group_cases():
            with self.subTest(case=case.name):
                self.assertEqual(failed_target_faults(document, case), [])

    def test_a_missing_misnamed_misplaced_or_ungated_upload_is_caught(self):
        case = next(case for case in self.group_cases() if case.event == "merge_group")
        missing = load(CI_TEXT)
        steps = missing["jobs"]["test-browser"]["steps"]
        steps[:] = [step for step in steps if not str((step.get("with") or {}).get("path", "")).endswith(FAILED_TARGETS_FILE)]
        late = load(CI_TEXT)
        steps = late["jobs"]["test-x86_64"]["steps"]
        writer = next(step for step in steps if step.get("id") == "attribute")
        steps.remove(writer)
        steps.append(writer)
        for document, fault in (
                (missing, "test-browser: 0 uploads of failed-targets.json"),
                (mutate((FAILED_TARGETS_ARTIFACT, "bazel-failed-${{ github.job }}-${{ matrix.leg }}")),
                 "the upload is named 'bazel-failed-${{ github.job }}-${{ matrix.leg }}'"),
                (mutate((f"merge-bot/{FAILED_TARGETS_FILE}", "merge-bot/failed.json")), "0 uploads of failed-targets.json"),
                (late, "test-x86_64: the writer and its upload are not between"),
                (mutate(("id: attribute\n", "id: attribute-renamed\n")), "reads the written output of no step"),
                (mutate((" && steps.attribute.outputs.written == 'true'", " || steps.attribute.outputs.written == 'true'")),
                 "the upload runs where the writer did not write")):
            with self.subTest(fault=fault):
                self.assertIn(fault, "\n".join(failed_target_faults(document, case)))


# The native envoy-go legs (ci-job-envoy-go.yaml, ci-job-envoy-go-race-docs.yaml) run go test in a
# test step of their own, so the bot reads a native leg's file where that step is its one failed
# step (mergebot.FailedTargetsStepOf). After a failed test step each leg decides
# (native-attribute.sh decide, over the run's selection, whose route the targets job recorded),
# then sets up Bazel, writes and uploads the file: no step of that can fail the leg, the writer
# runs on the group route alone, and the upload keeps the file alone under the bot's name where
# the writer said it wrote one. native-attribute.test.sh runs the steps' own commands.
NATIVE_TEST_STEPS = {"ci-job-envoy-go.yaml": "Unit test envoy Go package",
                     "ci-job-envoy-go-race-docs.yaml": "Race-test the document service"}


def native_documents():
    return {name: load((REPO / ".github/workflows" / name).read_text()) for name in NATIVE_TEST_STEPS}


def mutate_native(name, *replacements):
    text = (REPO / ".github/workflows" / name).read_text()
    for old, new in replacements:
        if text.count(old) != 1:
            raise AssertionError(f"{name} holds {old!r} {text.count(old)} times, where the broken copy needs one")
        text = text.replace(old, new)
    documents = native_documents()
    documents[name] = load(text)
    return documents


def decided(step, route):
    """The outputs the decision step's own run: writes, in the checkout, over a RUNNER_TEMP whose
    selection records route and whose test step kept its events."""
    with tempfile.TemporaryDirectory() as temp:
        temp = Path(temp)
        (temp / "ci-targets").mkdir()
        (temp / "ci-targets/selection.json").write_text(json.dumps({"route": route, "legs": {"test-arm64": {"1": {"labels": ["//a:a_test"]}}}}))
        (temp / "go-test-events").mkdir()
        for name in ("database-skips-a.jsonl", "race-memory-a.jsonl"):
            (temp / "go-test-events" / name).write_text('{"Action":"fail","Package":"example.com/a"}\n')
        result = subprocess.run(["bash", "-c", interpolate(step["run"], Evaluator({}))], cwd=REPO, capture_output=True, text=True,
                                env={"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "RUNNER_TEMP": str(temp),
                                     "GITHUB_OUTPUT": str(temp / "output")})
        if result.returncode != 0:
            raise AssertionError(f"the decision exited {result.returncode}: {result.stderr}")
        lines = (temp / "output").read_text().splitlines() if (temp / "output").exists() else []
        return dict(line.partition("=")[::2] for line in lines)


def native_failed_target_faults(documents, case):
    """What keeps a failed native leg of case's run from leaving the bot its file, or lets the
    writer run where the bot reads no cause, as text lines."""
    faults = []
    ci = load(CI_TEXT)
    route = case.run_route(ci).stdout.strip()
    for name, test_name in NATIVE_TEST_STEPS.items():
        for job_name, job in documents[name]["jobs"].items():
            where = f"{name} {job_name}"
            steps = job["steps"]
            tests = [index for index, step in enumerate(steps) if step.get("name") == test_name and step.get("id")]
            uploads = [index for index, step in enumerate(steps)
                       if str(step.get("uses", "")).split("@")[0] == "actions/upload-artifact"
                       and str((step.get("with") or {}).get("path", "")).endswith("/" + FAILED_TARGETS_FILE)]
            if len(tests) != 1 or len(uploads) != 1:
                faults.append(f"{where}: {len(tests)} test steps named {test_name!r} with an id and {len(uploads)} uploads "
                              f"of {FAILED_TARGETS_FILE}, where the bot needs one of each")
                continue
            test, upload = steps[tests[0]], steps[uploads[0]]
            read = WRITTEN.findall(str(upload.get("if", "")))
            writers = [index for index, step in enumerate(steps) if read and step.get("id") == read[0]]
            if len(writers) != 1:
                faults.append(f"{where}: the upload's condition reads the written output of no step")
                continue
            writer = steps[writers[0]]
            if not tests[0] < writers[0] < uploads[0]:
                faults.append(f"{where}: the writer and its upload are not after '{test_name}', in that order")
            if upload["with"].get("name") != FAILED_TARGETS_ARTIFACT:
                faults.append(f"{where}: the upload is named {upload['with'].get('name')!r}, where the bot reads {FAILED_TARGETS_ARTIFACT!r}")
            ours = [step for step in steps[tests[0] + 1:] if "steps." in str(step.get("if", ""))]
            for step in ours:
                if step.get("continue-on-error") is not True:
                    faults.append(f"{where}: '{step.get('name')}' can fail the leg, whose failure is its test step's")
            for failed, wrote in ((True, True), (True, False), (False, True)):
                context = {**case.context(ci), "matrix": {"leg": 1}, "job": {}, "runner": {"temp": "/tmp/runner"},
                           "steps": {step["id"]: Skipped() for step in steps if step.get("id")}}
                context["steps"][test["id"]] = {"outcome": "failure" if failed else "success", "outputs": {}}
                ran = set()
                for step in ours:
                    if not runs(step, Evaluator(context, failure=failed), f"{where} {step.get('name')}"):
                        if step.get("id"):
                            context["steps"][step["id"]] = Skipped()
                        continue
                    ran.add(step.get("name"))
                    outputs = {}
                    if "native-attribute.sh decide" in str(step.get("run", "")):
                        outputs = decided(step, route)
                    elif step is writer and wrote:
                        outputs = {"written": "true"}
                    if step.get("id"):
                        context["steps"][step["id"]] = {"outcome": "success", "outputs": outputs}
                if not failed and ran:
                    faults.append(f"{where}: {sorted(ran)} run after a passing test step")
                if failed and (writer.get("name") in ran) != (route == "group"):
                    faults.append(f"{where}: the writer {'runs' if writer.get('name') in ran else 'does not run'} "
                                  f"after a failed test step on the {route} route")
                if failed and (upload.get("name") in ran) != (wrote and route == "group"):
                    faults.append(f"{where}: the upload {'runs' if upload.get('name') in ran else 'does not run'} "
                                  f"on the {route} route where the writer {'wrote' if wrote else 'did not write'} the file")
    return faults


class NativeFailedTargets(unittest.TestCase):
    def admitted(self):
        cases = [case for case in CASES if case.refusal is None]
        self.assertTrue(any(case.route == "group" and case.bot for case in cases))
        self.assertTrue(any(case.route == "pull_request" for case in cases))
        return cases

    def test_each_failed_native_leg_writes_its_failed_targets_on_the_group_route_alone(self):
        documents = native_documents()
        for case in self.admitted():
            with self.subTest(case=case.name):
                self.assertEqual(native_failed_target_faults(documents, case), [])

    def test_a_missing_misnamed_misplaced_ungated_or_failing_step_is_caught(self):
        cases = {case.route: case for case in self.admitted() if case.event in ("merge_group", "pull_request")}
        missing = native_documents()
        steps = missing["ci-job-envoy-go-race-docs.yaml"]["jobs"]["envoy-go-race-docs-legs"]["steps"]
        steps[:] = [step for step in steps if not str((step.get("with") or {}).get("path", "")).endswith(FAILED_TARGETS_FILE)]
        early = native_documents()
        steps = early["ci-job-envoy-go.yaml"]["jobs"]["envoy-go-legs"]["steps"]
        writer = next(step for step in steps if step.get("id") == "attribute")
        steps.remove(writer)
        steps.insert(0, writer)
        ungated = native_documents()
        writer = next(step for step in ungated["ci-job-envoy-go.yaml"]["jobs"]["envoy-go-legs"]["steps"] if step.get("id") == "attribute")
        writer["if"] = "${{ !cancelled() && steps.unit.outcome == 'failure' }}"
        failing = native_documents()
        writer = next(step for step in failing["ci-job-envoy-go.yaml"]["jobs"]["envoy-go-legs"]["steps"] if step.get("id") == "attribute")
        del writer["continue-on-error"]
        for documents, route, fault in (
                (missing, "group", "envoy-go-race-docs-legs: 1 test steps named 'Race-test the document service' with an id and 0 uploads"),
                (mutate_native("ci-job-envoy-go.yaml", (FAILED_TARGETS_ARTIFACT, "bazel-failed-${{ github.job }}-${{ matrix.leg }}")), "group",
                 "the upload is named 'bazel-failed-${{ github.job }}-${{ matrix.leg }}'"),
                (early, "group", "envoy-go-legs: the writer and its upload are not after 'Unit test envoy Go package'"),
                (ungated, "pull_request", "envoy-go-legs: the writer runs after a failed test step on the pull_request route"),
                (failing, "group", "'Write this leg's failed targets for the merge bot' can fail the leg"),
                (mutate_native("ci-job-envoy-go.yaml", (" && steps.attribute.outputs.written == 'true'", " || steps.attribute.outputs.written == 'true'")),
                 "group", "envoy-go-legs: the upload runs on the group route where the writer did not write the file"),
                (mutate_native("ci-job-envoy-go-race-docs.yaml", ("native-attribute.sh decide envoy-go-race-docs", "native-attribute.sh decide envoy-go-race")),
                 "group", "envoy-go-race-docs-leg-3: the writer does not run after a failed test step on the group route")):
            with self.subTest(fault=fault):
                self.assertIn(fault, "\n".join(native_failed_target_faults(documents, cases[route])))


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


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
