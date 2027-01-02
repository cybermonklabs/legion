"""Check workflow and action pins, workflow file sizes, and safe use of background steps."""

import json
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

from release_workflows_test import eval_expr, expression_text, parsed_expression, workflow_on

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW_BYTES = 64_000
PINNED = re.compile(r"\./\.github/(?!.*\.\.).+|docker://.+@sha256:[0-9a-f]{64}|[^@:]+@[0-9a-f]{40}")
# A shell write to a file the runner reads after the step: GitHub applies a background step's
# writes to these only at the wait that names it.
RUNNER_FILE = r"GITHUB_(?:ENV|PATH|OUTPUT)"
RUNNER_FILE_WRITE = re.compile(r'(?:>|\btee\b[^\n]*)[ \t]*"?\$(?:' + RUNNER_FILE + r'\b|\{' + RUNNER_FILE + r'[}:?])')
BEP_DIR_WRITE = re.compile(r'\bBEP_DIR=.*(?:>|\btee\b[^\n]*)[ \t]*"?\$(?:GITHUB_ENV\b|\{GITHUB_ENV[}:?])')
RULES = f"""
Pin each action and reusable workflow to a full commit (owner/name@<40 hex characters>) and each
image to its digest (docker://name@sha256:<64 hex characters>). A local path starts with ./.github/
and has no .., since this test reads the action files under .github alone.
A workflow file holds at most {WORKFLOW_BYTES} bytes."""


def workflows(root):
    return sorted(root.glob(".github/workflows/*.y*ml"))


def actions(root):
    return sorted(root.glob(".github/**/action.y*ml"))


def uses_of(node):
    if isinstance(node, yaml.SequenceNode):
        for item in node.value:
            yield from uses_of(item)
    elif isinstance(node, yaml.MappingNode):
        for key, value in node.value:
            if key.value == "uses" and isinstance(value, yaml.ScalarNode):
                yield key.start_mark.line + 1, value.value
            yield from uses_of(value)


def findings(root):
    found = []
    for path in workflows(root):
        content = path.read_bytes()
        if len(content) > WORKFLOW_BYTES:
            line = content[:WORKFLOW_BYTES].count(b"\n") + 1
            found.append((f"{path.relative_to(root)}:{line}", f"{len(content)} bytes"))
    for path in workflows(root) + actions(root):
        for line, value in uses_of(yaml.compose(path.read_bytes())):
            if not PINNED.fullmatch(value):
                found.append((f"{path.relative_to(root)}:{line}", value))
    return found


COMMIT = "3d3c42e5aac5ba805825da76410c181273ba90b1"
DIGEST = "sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1"
STEP = "jobs:\n  a:\n    steps:\n      - name: a\n        uses: {}\n"
PLACES = (
    (".github/workflows/a.yaml", STEP, 5),
    (".github/workflows/a.yml", "jobs:\n  a:\n    uses: {}\n", 3),
    (".github/actions/a/action.yml", "runs:\n  steps:\n    - uses: {}\n", 3),
    (".github/a/b/action.yaml", "runs:\n  steps:\n    - uses: {}\n", 3),
)


class WorkflowFilesTest(unittest.TestCase):
    maxDiff = None

    def findings_of(self, path, text):
        with tempfile.TemporaryDirectory() as root:
            file = Path(root, path)
            file.parent.mkdir(parents=True)
            file.write_text(text, encoding="utf-8")
            return findings(Path(root))

    def test_this_repository_follows_the_rules(self):
        self.assertTrue(workflows(ROOT))
        self.assertTrue(actions(ROOT))
        self.assertEqual([], findings(ROOT), RULES)

    def test_build_service_steps_receive_only_a_presence_flag(self):
        flag = "LEGION_BUILD_SERVICE"
        local = r"secrets\.BUILD_SERVICE\s*!=\s*''"
        planned = r"env\.LEGION_RUN_BUILD_SERVICE\s*==\s*'true'\s*\|\|\s*env\.LEGION_RUN_BUILD_SERVICE\s*==\s*''\s*&&\s*"
        # A step that reads the comparison base may also require that the base can sign in.
        base = r"\s*&&\s*env\.LEGION_BASE_SIGNS_IN\s*!=\s*'false'"
        gated_planned = (r"\(\s*env\.LEGION_RUN_BUILD_SERVICE\s*==\s*'true'\s*\|\|\s*"
                         r"\(\s*env\.LEGION_RUN_BUILD_SERVICE\s*==\s*''\s*&&\s*" + local + r"\s*\)\s*\)")
        presence = re.compile(r"\$\{\{\s*" + local + r"\s*\}\}")
        selection = re.compile(r"\$\{\{\s*" + planned + local + r"\s*\}\}")
        gated_presence = re.compile(r"\$\{\{\s*" + local + base + r"\s*\}\}")
        gated_selection = re.compile(r"\$\{\{\s*" + gated_planned + base + r"\s*\}\}")
        checked = 0
        for path in workflows(ROOT):
            workflow = yaml.safe_load(path.read_text())
            for job, settings in workflow["jobs"].items():
                for index, step in enumerate(settings.get("steps", []), 1):
                    if not re.search(rf"\b{flag}\b", str(step)):
                        continue
                    checked += 1
                    with self.subTest(workflow=path.name, job=job, step=index):
                        value = (step.get("env") or {}).get(flag)
                        allowed = [presence]
                        if step.get("id") in ("inventory", "affected"):
                            allowed.append(gated_presence)
                        if step.get("id") == "affected":
                            allowed += [selection, gated_selection]
                        self.assertTrue(
                            isinstance(value, str) and any(pattern.fullmatch(value) for pattern in allowed),
                            f"{flag} must receive the Boolean build-service presence flag",
                        )
        self.assertGreater(checked, 0, f"no workflow steps use {flag}")

    def test_every_job_of_a_run_selects_with_the_plans_build_service_switch(self):
        def workflow_value(expression, context):
            return eval_expr(expression, context)[1]

        workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())
        jobs = workflow["jobs"]
        prepare, worker, ci = (jobs[name] for name in ("prepare-packages", "package-part", "ci"))
        select, = [step for step in ci["steps"] if step.get("id") == "affected"]
        switch = select["env"]["LEGION_BUILD_SERVICE"]
        for job in (worker, ci):
            self.assertEqual("write", job.get("permissions", workflow["permissions"]).get("id-token"))
        secrets = ("secret", "")
        # Both jobs check out the same comparison base, so both read the same LEGION_BASE_SIGNS_IN. A base
        # that cannot sign in sends every job of the run to its runner.
        bases = ("", "false")
        for planned, at_worker, at_ci, base in [(p, w, c, b) for p in secrets for w in secrets for c in secrets
                                                for b in bases]:
            with self.subTest(planned=planned, worker=at_worker, ci=at_ci, base=base):
                decided = workflow_value(prepare["outputs"].get("build-service", "''"),
                                         {"secrets": {"BUILD_SERVICE": planned}})
                needs = {"needs": {"prepare-packages": {"outputs": {"build-service": str(decided).lower()}}}}
                selected = []
                for job, secret in ((worker, at_worker), (ci, at_ci)):
                    env = {name: workflow_value(value, needs) for name, value in job["env"].items()
                           if name == "LEGION_RUN_BUILD_SERVICE"}
                    if base:
                        env["LEGION_BASE_SIGNS_IN"] = base
                    token = job.get("permissions", workflow["permissions"]).get("id-token") == "write"
                    selected.append(workflow_value(switch, {"env": env, "secrets": {"BUILD_SERVICE": secret}}) and token)
                self.assertEqual([bool(planned) and not base] * 2, selected, switch)
        for secret, base in [(s, b) for s in secrets for b in bases]:
            # Without a plan (a merge bot push, or Main cache), the job's own secret and its base decide.
            env = {"LEGION_BASE_SIGNS_IN": base} if base else {}
            self.assertIs(bool(secret) and not base,
                          workflow_value(switch, {"env": env, "secrets": {"BUILD_SERVICE": secret}}))
        # The base check reads no secret and runs in both jobs on a pull request, so every job of a run gets
        # the same answer for the same base.
        base_check, = [step for step in ci["steps"] if "LEGION_BASE_SIGNS_IN=" in step.get("run", "")]
        self.assertNotIn("secrets.", repr(base_check))
        for name, job, matrix in (("package-part", worker, {"part": "tools"}), ("ci", ci, {})):
            self.assertIn(base_check, job["steps"], name)
            context = {"github": {"event_name": "pull_request", "job": name}, "matrix": matrix, "env": {}}
            self.assertTrue(workflow_value(base_check.get("if", "true"), context), name)
        self.assertEqual({"name": "build-service", "deployment": False}, prepare["environment"])
        # No OIDC token: the job runs the pull request's ci-merge.py. It reads whether a draft is ready now.
        self.assertEqual({"contents": "read", "pull-requests": "read"}, prepare["permissions"])
        for job in (worker, ci):
            self.assertEqual("${{ needs.prepare-packages.outputs.build-service }}", job["env"]["LEGION_RUN_BUILD_SERVICE"])
        signs_in = []
        for job in (worker, ci):
            for step in job["steps"]:
                if "LEGION_RUN_BUILD_SERVICE" in repr(step):
                    self.assertIn(step.get("id"), ("package-check", "affected"), step.get("name"))
                if "BUILD_SERVICE" in step.get("env", {}):
                    self.assertIn("secrets.BUILD_SERVICE", step["env"]["BUILD_SERVICE"])
                    signs_in.append(step.get("id"))
        self.assertIn("tailnet", signs_in)

    def test_a_workflow_that_calls_ci_grants_every_permission_ci_asks_for(self):
        """A called workflow gets at most its caller's permissions, and GitHub refuses the whole run when
        one of its jobs asks for more, even a job that would skip."""
        level = {"none": 0, "read": 1, "write": 2}
        called = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())
        asked = {}
        for permissions in [called.get("permissions") or {}] + [job.get("permissions") or {} for job in called["jobs"].values()]:
            for scope, value in permissions.items():
                asked[scope] = max(asked.get(scope, "none"), value, key=level.__getitem__)
        self.assertEqual("read", asked.get("pull-requests"))
        callers = 0
        for path in workflows(ROOT):
            workflow = yaml.safe_load(path.read_text())
            for name, job in workflow["jobs"].items():
                if job.get("uses") != "./.github/workflows/ci.yaml":
                    continue
                callers += 1
                granted = job.get("permissions", workflow.get("permissions"))
                with self.subTest(workflow=path.name, job=name):
                    self.assertIsInstance(granted, dict, "the caller must name its permissions")
                    for scope, value in asked.items():
                        self.assertGreaterEqual(level[granted.get(scope, "none")], level[value], scope)
        self.assertGreater(callers, 0, "no workflow calls ci.yaml")

    def test_prepare_packages_checkouts_do_not_keep_credentials(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())
        steps = workflow["jobs"]["prepare-packages"]["steps"]
        checkouts = [step["with"] for step in steps if step.get("uses", "").startswith("actions/checkout@")]
        self.assertTrue(checkouts, "prepare-packages has no checkout steps")
        for settings in checkouts:
            with self.subTest(path=settings.get("path")):
                self.assertTrue(settings.get("persist-credentials") is False, "checkout must disable credential persistence")

    def test_stalled_checkouts_return_to_the_action_for_retry(self):
        for filename in ("ci.yaml", "main-cache.yaml"):
            workflow = yaml.safe_load((ROOT / ".github/workflows" / filename).read_text())
            for job, settings in workflow["jobs"].items():
                for step in settings["steps"]:
                    if step.get("uses", "").startswith("actions/checkout@"):
                        with self.subTest(filename=filename, job=job, path=step["with"].get("path")):
                            self.assertEqual("1048576", step.get("env", {}).get("GIT_HTTP_LOW_SPEED_LIMIT"))
                            self.assertEqual("120", step.get("env", {}).get("GIT_HTTP_LOW_SPEED_TIME"))

    def test_the_merge_checkout_keeps_the_stall_limits(self):
        # The merge checkout fetches with git, not actions/checkout; ci_trusted_helpers_test runs its retry.
        for filename in ("ci.yaml", "main-cache.yaml"):
            workflow = yaml.safe_load((ROOT / ".github/workflows" / filename).read_text())
            steps = [step for settings in workflow["jobs"].values() for step in settings["steps"]
                     if step.get("name") == "Check out the pull request merge commit"]
            with self.subTest(filename=filename):
                self.assertTrue(steps, "no merge checkout step")
                for step in steps:
                    self.assertEqual("1048576", step.get("env", {}).get("GIT_HTTP_LOW_SPEED_LIMIT"))
                    self.assertEqual("120", step.get("env", {}).get("GIT_HTTP_LOW_SPEED_TIME"))

    def test_an_unpinned_use_is_refused(self):
        for uses in (
            "docker/login-action@master",
            "docker/login-action@v4",
            "docker/login-action@3d3c42e",
            f"docker/login-action@{COMMIT[:-1]}",
            f"docker/login-action@{COMMIT}0",
            "docker/login-action",
            "a/b/.github/workflows/c.yaml@main",
            "docker://alpine:3.22",
            "docker://alpine",
            f"docker://alpine@{COMMIT}",
            f"docker://alpine@{DIGEST[:-1]}",
            "./packages/a/b",
            "./source/.github/actions/a",
            "./.github/../packages/a/b",
            "../.github/actions/a",
        ):
            for path, text, line in PLACES:
                with self.subTest(uses=uses, path=path):
                    self.assertEqual([(f"{path}:{line}", uses)], self.findings_of(path, text.format(uses)))

    def test_a_pinned_or_local_use_passes(self):
        for uses in (
            f"docker/login-action@{COMMIT} # v4",
            f"a/b/.github/workflows/c.yaml@{COMMIT}",
            "./.github/actions/a",
            "./.github/workflows/c.yaml",
            f"docker://alpine@{DIGEST}",
            f"docker://ghcr.io/a/b:3.22@{DIGEST}",
        ):
            for path, text, _ in PLACES:
                with self.subTest(uses=uses, path=path):
                    self.assertEqual([], self.findings_of(path, text.format(uses)))

    def test_an_alias_of_an_unpinned_use_is_refused_at_each_step(self):
        path, text, _ = PLACES[0]
        self.assertEqual(
            [(f"{path}:5", "a/b@v4"), (f"{path}:6", "a/b@v4")],
            self.findings_of(path, text.format("&login a/b@v4") + "      - uses: *login\n"),
        )

    def test_a_workflow_file_holds_at_most_64000_bytes(self):
        path = ".github/workflows/a.yaml"
        self.assertEqual([], self.findings_of(path, "##" + "é" * 31_999))
        self.assertEqual([(f"{path}:2", "64001 bytes")], self.findings_of(path, "#\n#" + "é" * 31_999))


ADMITTED_EVENTS = frozenset({"pull_request", "push", "workflow_dispatch"})
UNKNOWN = object()


def event_value(node, event):
    """The value of a parsed `if:` expression when the run's github.event_name is `event`, with every
    other value, and each status function, unknown (UNKNOWN), so a result other than UNKNOWN holds
    whatever the run's other values are."""
    op = node[0]
    if op == "literal":
        return node[1]
    if op == "property":
        if node[1] == ("context", "github") and node[2] == "event_name":
            return event
        return UNKNOWN
    if op in ("context", "call"):
        return UNKNOWN
    if op == "not":
        value = event_value(node[1], event)
        return UNKNOWN if value is UNKNOWN else not value
    if op in ("&&", "||"):
        left, right = event_value(node[1], event), event_value(node[2], event)
        decided = [value for value in (left, right) if value is not UNKNOWN and bool(value) == (op == "||")]
        if decided:
            return decided[0]
        if UNKNOWN in (left, right):
            return UNKNOWN
        return right
    left, right = event_value(node[1], event), event_value(node[2], event)
    if UNKNOWN in (left, right):
        return UNKNOWN
    same = left.lower() == right.lower() if isinstance(left, str) and isinstance(right, str) else left == right
    return same if op == "==" else not same


def may_run(job, event):
    """Whether the job's own `if:` can hold on an event: it holds, or it reads a value, or uses an
    expression, that this check cannot know."""
    if "if" not in job:
        return True
    try:
        value = event_value(parsed_expression(expression_text(job["if"])), event)
    except ValueError:
        return True
    return value is UNKNOWN or bool(value)


def unadmitted_build_service_jobs(root):
    """Each (workflow, job, event) where a job that names the build-service environment can run on an
    event that the build service's identity provider does not admit. Its attribute condition, in
    theorem-labs/agent-infra bootstrap/internal/formalmodels/legionci.go (LegionCICondition), admits
    a GitHub-hosted job of this owner on a pull_request, push or workflow_dispatch event alone, and
    build-service.sh cannot sign in from any other: such a job fails at its sign-in. A job of a
    workflow another workflow calls runs on its caller's event, so each caller's events count, where
    the calling job can run on them."""
    documents = {path.name: yaml.safe_load(path.read_text()) for path in workflows(root)}

    def events(name, seen=()):
        for event in workflow_on(documents[name]) or ():
            if event != "workflow_call":
                yield event, (name,)
                continue
            for caller, document in documents.items():
                if caller in seen:
                    continue
                for job in (document.get("jobs") or {}).values():
                    if job.get("uses") == f"./.github/workflows/{name}":
                        for outer, chain in events(caller, seen + (name,)):
                            if may_run(job, outer):
                                yield outer, chain + (name,)

    found = []
    for name, document in documents.items():
        for job_id, job in (document.get("jobs") or {}).items():
            environment = job.get("environment")
            if (environment.get("name") if isinstance(environment, dict) else environment) != "build-service":
                continue
            for event, chain in events(name):
                if event not in ADMITTED_EVENTS and may_run(job, event):
                    found.append((" > ".join(chain), job_id, event))
    return sorted(set(found))


class BuildServiceEventsTest(unittest.TestCase):
    maxDiff = None

    def found_in(self, files):
        with tempfile.TemporaryDirectory() as root:
            for path, text in files.items():
                file = Path(root, ".github/workflows", path)
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_text(text, encoding="utf-8")
            return unadmitted_build_service_jobs(Path(root))

    def test_each_build_service_job_runs_only_on_an_admitted_event(self):
        self.assertTrue(any("build-service" in path.read_text() for path in workflows(ROOT)))
        self.assertEqual([], unadmitted_build_service_jobs(ROOT))

    def test_a_build_service_job_on_another_event_is_refused(self):
        job = "jobs:\n  pair:\n    environment:\n      name: build-service\n{}    runs-on: ubuntu-24.04\n"
        on = "on:\n  repository_dispatch:\n  schedule:\n    - cron: '7 * * * *'\n  workflow_dispatch:\n"
        self.assertEqual([("a.yaml", "pair", "repository_dispatch"), ("a.yaml", "pair", "schedule")],
                         self.found_in({"a.yaml": on + job.format("")}))
        self.assertEqual([("a.yaml", "pair", "schedule")],
                         self.found_in({"a.yaml": on + job.format("    if: github.event_name != 'repository_dispatch'\n")}))
        self.assertEqual([("a.yaml", "pair", "repository_dispatch"), ("a.yaml", "pair", "schedule")],
                         self.found_in({"a.yaml": on + job.format("    if: always() && needs.window.result == 'success'\n")}))
        self.assertEqual([], self.found_in({"a.yaml": on + job.format("    if: github.event_name == 'workflow_dispatch'\n")}))
        self.assertEqual([], self.found_in({"a.yaml": on + job.format("    if: always() && github.event_name == 'workflow_dispatch'\n")}))
        self.assertEqual([], self.found_in({"a.yaml": "on:\n  pull_request:\n  push:\n" + job.format("")}))

    def test_a_called_build_service_job_takes_its_callers_events(self):
        called = "on:\n  workflow_call:\n  push:\njobs:\n  ci:\n    environment: build-service\n    runs-on: ubuntu-24.04\n"
        caller = "on:\n  schedule:\n    - cron: '7 * * * *'\n  pull_request:\njobs:\n  call:\n{}    uses: ./.github/workflows/ci.yaml\n"
        self.assertEqual([("caller.yaml > ci.yaml", "ci", "schedule")], self.found_in({"ci.yaml": called, "caller.yaml": caller.format("")}))
        self.assertEqual([], self.found_in({"ci.yaml": called, "caller.yaml": caller.format("    if: github.event_name == 'pull_request'\n")}))


# A step that runs a step script (workflow-lint.sh) is read as the script it runs.
STEP_SCRIPT = re.compile(r"exec bash -e (\.github/scripts/ci-steps/[\w.-]+\.sh)")


def shell_run(step):
    run = step.get("run", "")
    if called := STEP_SCRIPT.fullmatch(run.strip()):
        run = (ROOT / called[1]).read_text()
    return run.replace("\\\n", "")


STOP_RECORD = "Record why the job stopped"
NOTE_RECORD = "Note the cancellation"
UPLOADS = (
    (".github/workflows/test-target-run.yaml", "test-target", "Upload commit-bound evidence"),
    (".github/workflows/test-target.yaml", "trust", "Upload the request and the decision"),
)


class StopRecordTest(unittest.TestCase):
    """A cancelled exact-target job must leave a record, so the run says why it stopped."""

    def steps_of(self, path, job):
        return yaml.safe_load((ROOT / path).read_bytes())["jobs"][job]["steps"]

    def test_each_exact_target_job_records_a_cancellation_before_it_uploads(self):
        for path, job, upload_name in UPLOADS:
            with self.subTest(path=path, job=job):
                steps = self.steps_of(path, job)
                names = [step.get("name") for step in steps]
                self.assertEqual(1, names.count(STOP_RECORD), f"expected one step named {STOP_RECORD!r}")
                record = steps[names.index(STOP_RECORD)]
                upload = steps[names.index(upload_name)]
                self.assertLess(names.index(STOP_RECORD), names.index(upload_name),
                                "the record must be written before the upload reads the directory")
                self.assertEqual("cancelled()", record.get("if"),
                                 "the record step runs on cancellation alone")
                self.assertEqual("always()", upload.get("if"))
                self.assertEqual("error", upload["with"]["if-no-files-found"],
                                 "the upload still refuses a run that reached no evidence at all")
                directory = record["env"]["STOP_DIR"]
                self.assertEqual(upload["with"]["path"].rstrip("/"), directory,
                                 "the record must land in the directory the upload takes")
                self.assertEqual("${{ toJSON(steps) }}", record["env"]["STOP_STEPS"],
                                 "the record needs the outcome of each step that ran")

    def test_the_cancellation_record_needs_nothing_the_job_may_not_have_reached(self):
        for path, job, _ in UPLOADS:
            with self.subTest(path=path, job=job):
                steps = self.steps_of(path, job)
                names = [step.get("name") for step in steps]
                script = shell_run(steps[names.index(STOP_RECORD)])
                first, guard = script.index("stop-reason.txt"), script.index('[[ ! -f "$runner" ]]')
                self.assertLess(first, guard,
                                "a file must reach the directory before the step tests the checkout")
                self.assertLess(script.index("mkdir -p"), first, "the directory may not exist yet")
                self.assertIn("stop-steps.json", script[guard:],
                              "the record keeps the step outcomes when the checkout is missing")
                self.assertNotIn("$GITHUB_WORKSPACE", script,
                                 "the tested checkout may never have happened")
                self.assertIn('runner="$RUNNER_TEMP/test-target-runner/.github/scripts/test-target.py"', script)
                self.assertIn('python3 "$runner" stopped --reason=cancelled --steps-env=STOP_STEPS', script,
                              "the step must call the collector's stopped command by its own name")
                self.assertIn('--output "$STOP_DIR"', script,
                              "the record must be written where the upload reads")

    def test_a_cancellation_is_noted_before_teardown_can_use_up_the_cancellation_window(self):
        path, job = UPLOADS[0][0], UPLOADS[0][1]
        steps = self.steps_of(path, job)
        names = [step.get("name") for step in steps]
        self.assertEqual(1, names.count(NOTE_RECORD), f"expected one step named {NOTE_RECORD!r}")
        note = steps[names.index(NOTE_RECORD)]
        self.assertEqual("cancelled()", note.get("if"))
        self.assertEqual(1, note.get("timeout-minutes"), "the note must not take time the record needs")
        self.assertLess(names.index(NOTE_RECORD), names.index("Stop isolated test Docker"),
                        "Docker teardown and evidence collection can use the whole cancellation window")
        self.assertLess(names.index("Test exact labels"), names.index(NOTE_RECORD))
        script = shell_run(note)
        self.assertIn("stop-reason.txt", script)
        self.assertNotIn("python3", script, "the note may not need the workflow checkout")
        self.assertEqual(
            steps[names.index(STOP_RECORD)]["env"]["STOP_DIR"], note["env"]["STOP_DIR"],
            "the note and the record must land in the same directory",
        )
        for name in ("Stop isolated test Docker", "Collect and verify test evidence"):
            self.assertTrue(steps[names.index(name)].get("id"),
                            f"{name} needs an id so the record can name its outcome")

    def run_step(self, step, runner_temp):
        bash = shutil.which("bash")
        self.assertIsNotNone(bash, "the recorder runs under bash")
        stop_dir = runner_temp / "bazel-bep"
        self.assertEqual("${{ runner.temp }}/bazel-bep", step["env"]["STOP_DIR"])
        environment = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"), "RUNNER_TEMP": str(runner_temp),
            "STOP_DIR": str(stop_dir), "GITHUB_RUN_ID": "52571754081", "GITHUB_RUN_ATTEMPT": "2",
            "STOP_STEPS": json.dumps({"checkout-runner": {"outcome": "cancelled", "conclusion": "cancelled"}}),
            "WORKFLOW_SHA": "a" * 40, "TESTED_SHA": "b" * 40, "BASE_SHA": "",
            "REQUESTED_LABELS": "//example:proof_test", "REQUEST_ID": "r", "EVIDENCE": "target-exit",
        }
        done = subprocess.run([bash, "-c", step["run"]], env=environment, capture_output=True, text=True,
                              timeout=30)
        self.assertEqual(0, done.returncode, done.stdout + done.stderr)
        return stop_dir

    def test_a_job_cancelled_before_its_workflow_checkout_leaves_a_whole_record(self):
        for path, job, _ in UPLOADS:
            with self.subTest(path=path, job=job), tempfile.TemporaryDirectory() as temp:
                steps = self.steps_of(path, job)
                names = [step.get("name") for step in steps]
                stop_dir = self.run_step(steps[names.index(STOP_RECORD)], Path(temp))
                self.assertEqual(["stop-reason.txt", "stop-steps.json"], sorted(p.name for p in stop_dir.iterdir()))
                text = (stop_dir / "stop-reason.txt").read_text()
                self.assertRegex(text, r"^cancel[^\n]* at 20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z in run 52571754081 attempt 2\n$")
                self.assertEqual("cancelled", json.loads((stop_dir / "stop-steps.json").read_text())
                                 ["checkout-runner"]["outcome"])
                self.assertEqual([], [p.name for p in Path(temp).glob("*.part")])

    def test_the_early_note_names_the_cancellation_and_the_record_adds_to_it(self):
        path, job = UPLOADS[0][0], UPLOADS[0][1]
        steps = self.steps_of(path, job)
        names = [step.get("name") for step in steps]
        with tempfile.TemporaryDirectory() as temp:
            stop_dir = self.run_step(steps[names.index(NOTE_RECORD)], Path(temp))
            self.run_step(steps[names.index(STOP_RECORD)], Path(temp))
            lines = (stop_dir / "stop-reason.txt").read_text().splitlines()
        self.assertEqual(2, len(lines), lines)
        self.assertTrue(lines[0].startswith("cancellation seen at "), lines[0])
        self.assertTrue(lines[1].startswith("cancellation record written at "), lines[1])


class BackgroundStepsTest(unittest.TestCase):
    def test_exact_targets_wait_for_background_disk_cleanup_before_testing(self):
        path = ROOT / ".github/workflows/test-target-run.yaml"
        steps = yaml.safe_load(path.read_bytes())["jobs"]["test-target"]["steps"]
        cleanup = [
            i for i, step in enumerate(steps)
            if step.get("id") == "free-disk" and step.get("background") is True
        ]
        self.assertEqual(1, len(cleanup), "expected one background step with id free-disk")
        self.assertNotIn("if", steps[cleanup[0]], "free-disk must run in every job")
        deleting = [i for i, step in enumerate(steps) if re.search(r"\bsudo rm\b", shell_run(step))]
        self.assertEqual(cleanup, deleting, "the disk clean's sudo rm must run in free-disk alone")
        waits = [i for i, step in enumerate(steps) if step.get("wait") == "free-disk"]
        self.assertEqual(1, len(waits), "expected one wait for free-disk")
        names = [step.get("name") for step in steps]
        self.assertLess(cleanup[0], waits[0], "wait must follow free-disk")
        self.assertLess(cleanup[0], names.index("Check out workflow runner"), "free-disk must start before checkout")
        self.assertLess(names.index("Set up tested tools and configuration"), waits[0])
        self.assertLess(names.index("Start isolated test Docker"), waits[0], "wait must follow Docker startup")
        self.assertLess(waits[0], names.index("Test exact labels"))
        self.assertTrue(
            any(
                "if" not in step and step.get("background") is not True and BEP_DIR_WRITE.search(shell_run(step))
                for step in steps[:names.index("Validate exact request")]
            ),
            "a foreground step with no if: must write BEP_DIR to $GITHUB_ENV before request validation",
        )

    def test_background_steps_have_ids_and_later_waits_and_write_no_runner_file(self):
        for path in workflows(ROOT):
            jobs = yaml.safe_load(path.read_bytes())["jobs"]
            for job_id, job in jobs.items():
                steps = job.get("steps", [])
                for i, step in enumerate(steps):
                    if step.get("background") is not True:
                        continue
                    with self.subTest(path=path.name, job=job_id, step=step.get("name", i + 1)):
                        step_id = step.get("id")
                        self.assertTrue(step_id, "background step needs an id")
                        later_steps = steps[i + 1:]
                        waits = [later.get("wait") for later in later_steps]
                        self.assertTrue(
                            any(
                                wait == step_id or (isinstance(wait, list) and step_id in wait)
                                for wait in waits
                            )
                            or any("wait-all" in later and (later["wait-all"] is None or later["wait-all"] is True)
                                   for later in later_steps),
                            f"background step {step_id} needs a later wait",
                        )
                        self.assertNotRegex(
                            shell_run(step), RUNNER_FILE_WRITE,
                            "background step must not write to $GITHUB_ENV, $GITHUB_PATH or $GITHUB_OUTPUT",
                        )

    def test_the_guards_read_the_script_a_step_runs(self):
        # The selection step writes $GITHUB_ENV in its script, so the guard above refuses it as a background step.
        step = {"run": "exec bash -e .github/scripts/ci-steps/select-affected-targets.sh\n"}
        self.assertRegex(shell_run(step), RUNNER_FILE_WRITE)


INVENTORY_STEP = "Check test inventory against the comparison base"
TESTED_SWITCH = "${{ env.LEGION_BASE_SIGNS_IN != 'false' && secrets.BUILD_SERVICE != '' }}"


class PushInventoryStartupTest(unittest.TestCase):
    """A push's inventory runs in the tested checkout before Build and test. Where Build and test signs in to the
    build service it starts Bazel with an 8 GiB heap, so a command there with other startup options makes Bazel
    restart the server that setup-bazel's host-go.sh started with that heap."""

    def test_a_push_inventory_gives_build_and_tests_heap_in_the_tested_checkout_alone(self):
        for path, job in ((".github/workflows/ci.yaml", "ci"), (".github/workflows/main-cache.yaml", "select")):
            (step,) = (step for step in yaml.safe_load((ROOT / path).read_bytes())["jobs"][job]["steps"]
                       if step.get("name") == INVENTORY_STEP)
            self.assertEqual(TESTED_SWITCH, step["env"].get("LEGION_TESTED_BUILD_SERVICE"))
            for tested, url, token, heap in (("true", "https://token.invalid", "token", True),
                                             ("false", "https://token.invalid", "token", False),
                                             ("true", "", "token", False),
                                             ("true", "https://token.invalid", "", False)):
                with self.subTest(path=path, tested=tested, url=url, token=token), \
                        tempfile.TemporaryDirectory() as temp:
                    temp = Path(temp).resolve()
                    tree, other, tools, runner_temp = (temp / name for name in ("tree", "other", "tools", "runner"))
                    for directory in (tree / "bazel", tree / "pkg", other, tools, runner_temp):
                        directory.mkdir(parents=True)
                    stand_in = tools / "bazel"
                    stand_in.write_text('#!/usr/bin/env bash\nprintf "%s %s\\n" "$(pwd -P)" "$*" >> "$CALLS"\n')
                    stand_in.chmod(0o755)
                    (tree / "bazel/check-inventory.sh").write_text(
                        'bazel=${BAZEL:-bazel}\n"$bazel" query //...\n(cd pkg && "$bazel" info bazel-bin)\n'
                        '(cd "$OTHER" && "$bazel" --batch query //...)\n')
                    calls = temp / "calls"
                    environment = {
                        "PATH": f"{tools}:{os.environ.get('PATH', '/usr/bin:/bin')}", "RUNNER_TEMP": str(runner_temp),
                        "GITHUB_EVENT_NAME": "push", "LEGION_BASE_SHA": "a" * 40, "CALLS": str(calls),
                        "OTHER": str(other), "LEGION_TESTED_BUILD_SERVICE": tested,
                        "ACTIONS_ID_TOKEN_REQUEST_URL": url, "ACTIONS_ID_TOKEN_REQUEST_TOKEN": token,
                    }
                    ran = subprocess.run(["bash", "-c", step["run"]], cwd=tree, env=environment,
                                         capture_output=True, text=True, timeout=30)
                    self.assertEqual(0, ran.returncode, ran.stdout + ran.stderr)
                    option = "--host_jvm_args=-Xmx8g " if heap else ""
                    self.assertEqual([f"{tree} {option}query //...", f"{tree}/pkg {option}info bazel-bin",
                                      f"{other} --batch query //..."], calls.read_text().splitlines())
