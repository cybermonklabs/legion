import contextlib
import importlib.util
import io
import json
import os
import posixpath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import patch

import yaml

SCRIPT = Path(__file__).absolute().with_name("ci-daemon-rollback.py")
WORKFLOWS = SCRIPT.parents[1] / "workflows"
spec = importlib.util.spec_from_file_location("ci_daemon_rollback", SCRIPT)
rollback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rollback)

MIGRATION = "packages/daemon/internal/store/migrations/20261230195906_claims_boot_relaunch_owed.up.sql"
STORE_TEST = "packages/daemon/internal/store/claims_test.go"
TEMPLATE = "packages/daemon/internal/testpg/testdb/template.go"
CHECKER = "packages/daemon/cmd/migration-rollback-check/sql.go"
COPY = ".github/scripts/ci-daemon-rollback.py"
IMAGES = "bazel/images/images.MODULE.bazel"
# The one name of the workflow in this file: a move of the workflow changes it here (WORKFLOW_MOVE).
WORKFLOW_PATH = ".github/workflows/daemon-rollback.yaml"
CI = ".github/workflows/ci.yaml"
WAIT_STEP = "Wait for the daemon rollback check"
# The real workflow and its job names: the wait reads them from the merge's copy.
WORKFLOW_TEXT = (SCRIPT.parents[2] / WORKFLOW_PATH).read_text()
JOB_NAMES = {key: job["name"] for key, job in yaml.safe_load(WORKFLOW_TEXT)["jobs"].items()}
PLAN_JOB, STATIC_JOB, REPLAY_JOB, TEMPLATE_JOB = (JOB_NAMES[key] for key in ("plan", "static", "replay", "template-replay"))
# A ci.yaml whose ci job runs the wait, for the scratch repositories.
CI_TEXT = f"""jobs:
  ci:
    steps:
      - name: Build and test
        run: bazel test //...
      - name: {WAIT_STEP}
        timeout-minutes: 80
        run: exec python3 -I -u .github/scripts/ci-daemon-rollback.py wait
"""
ENV = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_NAME": "test",
       "GIT_AUTHOR_EMAIL": "test@example.com", "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com"}
# A caller's repository-routing variables would point every git command here, the helper's included,
# at the caller's repository instead of the scratch one.
for _name in ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR"):
    os.environ.pop(_name, None)


class Repository:
    def __init__(self, root):
        self.root = root
        self.git("init", "-q", "-b", "main")

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, check=True, stdout=subprocess.PIPE, text=True,
                              env=os.environ | ENV).stdout.strip()

    def commit(self, files, message="change"):
        for path, text in files.items():
            file = Path(self.root, path)
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")


def no_closure(script=None):
    """Set the template replay's Go closure empty. The repositories of InRepository hold no Go tree, so go
    cannot list the closure there, and plan, which lists it for each change, would run the template replay for
    every change. A test of the rollback check's own paths, of ci.yaml or of the wait sets it empty;
    ReplayClosureTest lists real closures."""
    return patch.object(script or rollback, "closure_changes", return_value=[])


class InRepository(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.repo = Repository(scratch.name)
        cwd = os.getcwd()
        os.chdir(scratch.name)
        self.addCleanup(os.chdir, cwd)
        self.base = self.repo.commit({
            "README.md": "readme\n",
            MIGRATION: "alter table claims add column boot_relaunch_owed boolean not null default false;\n",
            STORE_TEST: "package store\n",
            TEMPLATE: "package testdb\n",
            CHECKER: "package main\n",
            WORKFLOW_PATH: WORKFLOW_TEXT,
            CI: CI_TEXT,
        })


class PlanTest(InRepository):
    def plan(self, files, listed=False):
        """Plan the merge that files make, with an empty closure unless listed."""
        merge = self.repo.commit(files)
        with contextlib.nullcontext() if listed else no_closure():
            migrations, templates, _ = rollback.plan(self.base, merge)
        return migrations, templates

    def ci_yaml(self, old, new):
        """The base's ci.yaml with old replaced by new."""
        self.assertIn(old, CI_TEXT)
        return CI_TEXT.replace(old, new)

    def test_an_unrelated_change_needs_no_check(self):
        self.assertEqual((False, False), self.plan({"README.md": "changed\n"}))

    def test_a_new_migration_needs_every_check(self):
        # The template replay runs with the migration jobs: a pull request that adds a migration usually adds
        # a store test of it, which the next release's replay runs over one more migration.
        added = "packages/daemon/internal/store/migrations/20261231000000_x.up.sql"
        self.assertEqual((True, True), self.plan({added: "comment on table claims is 'x';\n"}))

    def test_an_edited_migration_needs_every_check(self):
        edited = "alter table claims add column boot_relaunch_owed boolean not null default false check (boot_relaunch_owed);\n"
        self.assertEqual((True, True), self.plan({MIGRATION: edited}))

    def test_a_change_whose_closure_is_unknown_needs_the_template_replay_alone(self):
        # This repository holds no go.work, go.mod or checker source, so the Go closure of the template
        # replay cannot be listed, and each change runs that replay (ReplayClosureTest): a test can name any
        # path, so plan lists the closure for a change in no Go package too. The migration jobs run only for
        # a migration or the check.
        for files in ({TEMPLATE: "package testdb\n\n// changed\n"},
                      {STORE_TEST: "package store\n\nvar stoppedAt testdb.Template\n"},
                      {"packages/daemon/internal/record/main_test.go": "package record\n\nfunc TestMain(m *testing.M) { testpg.Main(\"record\", m.Run) }\n"},
                      {"packages/daemon/internal/store/store.go": "package store\n\nfunc (s *Store) Migrate() {}\n"},
                      {"packages/daemon/internal/platform/pg/open.go": "package pg\n\nfunc Open() {}\n"},
                      {"README.md": "changed\n"},
                      {"bazel/images/BUILD.bazel": "# next to the images\n"}):
            with self.subTest(files=list(files)):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.assertEqual((False, True), self.plan(files, listed=True))

    def test_a_change_to_the_check_runs_every_job(self):
        for path in (CHECKER, COPY, WORKFLOW_PATH, IMAGES):
            with self.subTest(path=path):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.assertEqual((True, True), self.plan({path: "# changed\n"}))
        self.repo.git("reset", "-q", "--hard", self.base)
        self.assertEqual((False, False), self.plan({"bazel/images/BUILD.bazel": "# next to the images\n"}))

    def test_a_change_to_the_wait_step_runs_every_job(self):
        cases = {
            "the step changed": (self.ci_yaml("timeout-minutes: 80", "timeout-minutes: 90"), (True, True)),
            "the step renamed": (self.ci_yaml(WAIT_STEP, "Wait for the rollback check"), (True, True)),
            "the step removed": (self.ci_yaml(f"      - name: {WAIT_STEP}", "      - name: Other"), (True, True)),
            "the step doubled": (CI_TEXT + f"      - name: {WAIT_STEP}\n        run: true\n", (True, True)),
            "no ci job": ("jobs: {}\n", (True, True)),
            "not yaml": ("jobs: [\n", (True, True)),
            "another step changed": (self.ci_yaml("bazel test //...", "bazel test //... --keep_going"), (False, False)),
        }
        for case, (text, want) in cases.items():
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.assertEqual(want, self.plan({CI: text}))
        self.repo.git("reset", "-q", "--hard", self.base)
        self.repo.git("rm", "-q", CI)
        self.assertEqual((True, True), self.plan({}))
        # The same doubled or missing step at the base and at the merge: equal, but not one step, so it counts as
        # changed and ci's wait, which runs the base's copy, needs the plan job that refuses it.
        other = ("bazel test //...", "bazel test //... --keep_going")
        for case, text in {"doubled at both": CI_TEXT + f"      - name: {WAIT_STEP}\n        run: true\n",
                           "missing at both": self.ci_yaml(f"      - name: {WAIT_STEP}", "      - name: Other")}.items():
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.assertIn(other[0], text)
                base = self.repo.commit({CI: text})
                merge = self.repo.commit({CI: text.replace(*other)})
                self.assertEqual((True, True), rollback.plan(base, merge)[:2])

    def test_a_blob_none_clone_fetches_ci_yaml_at_both_commits_in_one_request(self):
        # The plan job reads a blob:none clone, where git fetches each missing file by itself, about a second
        # each from GitHub.
        base = self.repo.commit({CI: self.ci_yaml("bazel test //...", "bazel test //a")})
        merge = self.repo.commit({CI: self.ci_yaml("bazel test //...", "bazel test //b")})
        self.repo.git("config", "uploadpack.allowFilter", "true")
        self.repo.git("config", "uploadpack.allowAnySHA1InWant", "true")
        with tempfile.TemporaryDirectory() as scratch:
            clone, trace = Path(scratch, "clone"), Path(scratch, "trace.json")
            subprocess.run(["git", "clone", "-q", "--no-checkout", "--filter=blob:none", f"file://{self.repo.root}",
                            str(clone)], check=True, env=os.environ | ENV)
            os.chdir(clone)
            try:
                with patch.dict(os.environ, {"GIT_TRACE2_EVENT": str(trace)}), no_closure():
                    migrations, templates, _ = rollback.plan(base, merge)
            finally:
                os.chdir(self.repo.root)
            events = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual((False, False), (migrations, templates))
        fetches = [event for event in events if event.get("event") == "cmd_name" and event.get("name") == "fetch"]
        self.assertNotEqual(0, len(fetches), "read no fetch: the clone held the files, so the test proves nothing")
        self.assertEqual(1, len(fetches), "fetched the two files one by one")

    def test_a_ci_yaml_that_cannot_be_read_fails_the_plan(self):
        # As in a blob:none or sparse clone whose fetch of the file fails: the tree names it, its bytes are gone.
        merge = self.repo.commit({CI: self.ci_yaml("timeout-minutes: 80", "timeout-minutes: 81")})
        lost = self.repo.git("rev-parse", f"{merge}:{CI}")
        Path(self.repo.root, ".git", "objects", lost[:2], lost[2:]).unlink()
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.plan(self.base, merge)
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.blobs(merge, [CI])

    def test_a_ci_yaml_that_is_not_a_file_fails_the_plan(self):
        # A submodule has no bytes to read: it must not read as a ci.yaml without the wait step.
        self.repo.git("rm", "-q", CI)
        self.repo.git("update-index", "--add", "--cacheinfo", f"160000,{self.base},{CI}")
        self.repo.git("commit", "-q", "-m", "link")
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.plan(self.base, self.repo.git("rev-parse", "HEAD"))


class PlanPathTest(unittest.TestCase):
    def test_an_unrelated_path_with_non_utf8_bytes_needs_no_check(self):
        with patch.object(rollback, "git", return_value=b"notes-\xff.txt\0"), no_closure():
            self.assertEqual((False, False, []), rollback.plan("base", "merge"))


class FixtureTest(InRepository):
    def test_the_version_follows_the_newest_timestamp(self):
        self.assertEqual(20261231000000, rollback.fixture_version(["0056_a.up.sql", "20261230235959_b.up.sql", "BUILD.bazel", ""]))
        self.assertEqual(20261230195907, rollback.fixture_version(["20261230195906_b.up.sql", "20261101000000_c.up.sql"]))

    def test_the_fixture_is_one_new_migration_after_the_merge(self):
        rollback.run_fixture(self.base)
        head = self.repo.git("rev-parse", "HEAD")
        self.assertEqual(self.base, self.repo.git("rev-parse", "HEAD^"))
        added = self.repo.git("diff", "--name-only", "--diff-filter=A", self.base, head)
        path = "packages/daemon/internal/store/migrations/20261230195907_rollback_check_fixture.up.sql"
        self.assertEqual(path, added)
        self.assertEqual("", self.repo.git("diff", "--name-only", "--diff-filter=MDR", self.base, head))
        self.assertIn("comment on table schema_version", Path(self.repo.root, path).read_text())
        self.assertEqual("", self.repo.git("status", "--porcelain"))

    def test_the_workflow_reads_the_outputs_each_step_writes(self):
        # The plan and fixture steps write GITHUB_OUTPUT keys; the workflow reads them as steps.<id>.outputs.<key>.
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        ours = {step["id"]: step["run"].split("ci-daemon-rollback.py ", 1)[1].split()[0]
                for job in workflow["jobs"].values() for step in job["steps"] if "ci-daemon-rollback.py" in step.get("run", "")}
        self.assertEqual({"plan": "plan", "fixture": "fixture"}, ours)
        read = {}
        for source, key in re.findall(r"\bsteps\.([\w-]+)\.outputs\.([\w-]+)", yaml.safe_dump(workflow)):
            read.setdefault(source, set()).add(key)
        written = {}
        for source, step in (("plan", lambda: rollback.run_plan(self.base, self.base)),
                             ("fixture", lambda: rollback.run_fixture(self.base))):
            with tempfile.TemporaryDirectory() as scratch, contextlib.redirect_stdout(io.StringIO()):
                output = Path(scratch, "output")
                with patch.dict(os.environ, {"GITHUB_OUTPUT": str(output)}), \
                        patch.object(rollback, "list_faults", return_value=[]):
                    step()
                written[source] = {line.partition("=")[0] for line in output.read_text().splitlines()}
        self.assertTrue(all(written.values()), f"a step wrote no output: {written}")
        self.assertEqual(written, {source: read.get(source, set()) for source in ours})


def run(conclusion="success", status="completed", number=7):
    return {"id": 99, "run_number": number, "run_attempt": 1, "status": status, "conclusion": conclusion,
            "html_url": f"https://github.test/runs/{number}", "pull_requests": [{"number": 5}]}


def jobs(**conclusions):
    return [{"name": name, "conclusion": conclusion} for name, conclusion in conclusions.items()]


PASSED = {PLAN_JOB: "success", STATIC_JOB: "success", REPLAY_JOB: "success", TEMPLATE_JOB: "success"}


def workflow_jobs():
    """parse_workflow's jobs of the real daemon-rollback.yaml."""
    return rollback.parse_workflow(WORKFLOW_TEXT, WORKFLOW_PATH)[1]


def plan_step_name(merge):
    """The name of the real plan job's step that plans merge: GitHub gives github.sha in it (run 53212329644)."""
    name = next(step["name"] for step in yaml.safe_load(WORKFLOW_TEXT)["jobs"]["plan"]["steps"] if step.get("id") == "plan")
    if name.count("${{ github.sha }}") != 1:
        raise AssertionError(f"the plan step's name names no merge: {name!r}")
    return name.replace("${{ github.sha }}", merge)


class JudgeTest(unittest.TestCase):
    def test_each_needed_job_must_pass(self):
        needed = rollback.needed_jobs(workflow_jobs(), {"migrations": True, "templates": True})
        self.assertEqual([], rollback.judge(run(), jobs(**PASSED), needed))
        for job, conclusion in ((REPLAY_JOB, "failure"), (REPLAY_JOB, "skipped"), (STATIC_JOB, "cancelled"),
                                (TEMPLATE_JOB, "skipped")):
            with self.subTest(job=job, conclusion=conclusion):
                found = jobs(**dict(PASSED, **{job: conclusion}))
                self.assertEqual([f"https://github.test/runs/7: job {job!r}, which this merge needs, concluded {conclusion}"],
                                 rollback.judge(run(), found, needed))

    def test_a_missing_job_or_a_failed_run_fails(self):
        needed = rollback.needed_jobs(workflow_jobs(), {"migrations": False, "templates": True})
        self.assertEqual([f"https://github.test/runs/7 has no job {TEMPLATE_JOB!r}, which this merge needs"],
                         rollback.judge(run(), jobs(**{PLAN_JOB: "success"}), needed))
        found = jobs(**{PLAN_JOB: "success", TEMPLATE_JOB: "success"})
        self.assertEqual(["https://github.test/runs/7 concluded failure"], rollback.judge(run("failure"), found, needed))

    def test_the_jobs_a_merge_needs_come_from_the_plan_outputs_that_gate_them(self):
        for outputs, want in (({"migrations": False, "templates": False}, [PLAN_JOB]),
                              ({"migrations": True, "templates": False}, [PLAN_JOB, STATIC_JOB, REPLAY_JOB]),
                              ({"migrations": False, "templates": True}, [PLAN_JOB, TEMPLATE_JOB]),
                              ({"migrations": True, "templates": True}, [PLAN_JOB, STATIC_JOB, REPLAY_JOB, TEMPLATE_JOB])):
            with self.subTest(outputs=outputs):
                self.assertEqual(want, rollback.needed_jobs(workflow_jobs(), outputs))

    def test_a_job_an_unknown_output_gates_must_pass_where_the_run_ran_it(self):
        outputs = {"migrations": False, "templates": None}
        self.assertEqual([PLAN_JOB], rollback.needed_jobs(workflow_jobs(), outputs))
        self.assertEqual([TEMPLATE_JOB], rollback.ran_jobs(workflow_jobs(), outputs))
        self.assertEqual([], rollback.ran_jobs(workflow_jobs(), {"migrations": False, "templates": False}))
        self.assertEqual([], rollback.ran_jobs(workflow_jobs(), {"migrations": True, "templates": True}))
        ran = [TEMPLATE_JOB]
        # A run that lists no such job has no plan of it (Reviewer19718's R3-M1 of round 3).
        self.assertEqual([f"https://github.test/runs/7 has no job {TEMPLATE_JOB!r}, which this merge needs if the run ran it"],
                         rollback.judge(run(), jobs(**{PLAN_JOB: "success"}), [PLAN_JOB], ran))
        for conclusion in ("skipped", "success", "failure", "cancelled"):
            with self.subTest(conclusion=conclusion):
                found = jobs(**{PLAN_JOB: "success", TEMPLATE_JOB: conclusion})
                want = [] if conclusion in ("skipped", "success") else [
                    f"https://github.test/runs/7: job {TEMPLATE_JOB!r}, which the run ran for this merge, concluded {conclusion}"]
                self.assertEqual(want, rollback.judge(run(), found, [PLAN_JOB], ran))

    def test_the_plan_step_counts_in_the_newest_plan_job_of_the_attempts_up_to_the_judged_one(self):
        # Reviewer19718's n-d of round 4: planned reads the plan job as judge reads each job, the newest of the
        # attempts up to the one the wait judges: a re-run of failed jobs keeps an earlier attempt's job that
        # passed, and a later attempt is not the one judged.
        step, other = plan_step_name("a" * 40), plan_step_name("f" * 40)

        def job(attempt, *steps, name=PLAN_JOB):
            return {"name": name, "run_attempt": attempt, "steps": [{"name": part} for part in steps]}

        for case, found, want in (("the attempt's own job", [job(2, "Set up job", step)], True),
                                  ("an earlier job that no re-run replaced", [job(1, step)], True),
                                  ("an empty step list", [job(2)], False),
                                  ("a job of a later attempt", [job(2, other), job(3, step)], False),
                                  ("an earlier job that a re-run replaced", [job(1, step), job(2, other)], False),
                                  ("another job's step", [job(2, other), job(2, step, name=TEMPLATE_JOB)], False),
                                  ("no plan job", [], False)):
            with self.subTest(case=case):
                self.assertEqual(want, rollback.planned(found, 2, PLAN_JOB, step))
        # A plan step that names no merge once is None (parse_workflow), which no job has.
        self.assertFalse(rollback.planned([job(2, step)], 2, PLAN_JOB, None))


class WaitTest(InRepository):
    def env(self, merge):
        """ci's env on the first attempt, which tests the event's merge commit."""
        return {"LEGION_BASE_SHA": self.base, "TESTED_SHA": merge, "GITHUB_SHA": merge, "GITHUB_REPOSITORY": "o/r",
                "PR_HEAD": "h" * 40, "PR_NUMBER": "5", "GH_TOKEN": "t"}

    def fake(self, answers):
        calls = []

        def call(path):
            calls.append(path)
            return answers.pop(0)

        return call, calls

    def wait_once(self, merge, title, conclusions, plan_steps=None):
        """Run the wait on merge against one completed run of title with conclusions, whose plan job has the
        steps plan_steps (by default the setup step and the step that plans merge); return its result and output."""
        failed = "failure" if "failure" in conclusions.values() else "success"
        found = jobs(**conclusions)
        for job in found:
            if job["name"] == PLAN_JOB:
                steps = ["Set up job", plan_step_name(merge)] if plan_steps is None else plan_steps
                job["steps"] = [{"name": name} for name in steps]
        call, _ = self.fake([
            {"workflow_runs": [dict(run(conclusion=failed), display_title=title)]},
            {"jobs": found},
            dict(run(conclusion=failed), display_title=title),
        ])
        now = [0]

        def sleep(seconds):
            now[0] += seconds

        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            result = rollback.run_wait(self.env(merge), call=call, sleep=sleep, clock=lambda: now[0])
        return result, printed.getvalue()

    def test_an_unrelated_pull_request_waits_for_nothing(self):
        merge = self.repo.commit({"README.md": "changed\n"})

        def refuse(path):
            raise AssertionError(f"read {path}")

        printed = io.StringIO()
        with contextlib.redirect_stdout(printed), no_closure():
            self.assertEqual(0, rollback.run_wait(self.env(merge), call=refuse, sleep=refuse))
        self.assertIn("no daemon migration, rollback check or Go closure of the template replay", printed.getvalue())

    def test_a_migration_waits_for_the_run_and_needs_every_job(self):
        merge = self.repo.commit({"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})
        for job, conclusion, want in ((None, None, 0), (REPLAY_JOB, "failure", 1), (TEMPLATE_JOB, "skipped", 1)):
            with self.subTest(job=job, conclusion=conclusion):
                title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"
                other = dict(run(number=8), display_title=f"Daemon rollback for #6 at {self.env(merge)['PR_HEAD']}")
                # A run whose job was skipped concludes success: only the job's own result can fail the merge.
                failed = "failure" if conclusion == "failure" else "success"
                call, calls = self.fake([
                    {"workflow_runs": [dict(run(status="in_progress", conclusion=None), display_title=title), other]},
                    {"workflow_runs": [dict(run(conclusion=failed), display_title=title), other]},
                    {"jobs": jobs(**(PASSED if job is None else dict(PASSED, **{job: conclusion})))},
                    dict(run(conclusion=failed), display_title=title),
                ])
                slept = []
                self.assertEqual(want, rollback.run_wait(self.env(merge), call=call, sleep=slept.append))
                self.assertEqual([rollback.POLL_SECONDS], slept)
                self.assertEqual(["/repos/o/r/actions/runs/99/jobs?filter=all&per_page=100&page=1",
                                  "/repos/o/r/actions/runs/99"], calls[-2:])
                self.assertIn(f"head_sha={'h' * 40}", calls[0])

    def test_a_skipped_job_the_merge_needs_says_to_push_a_new_head(self):
        # A re-run of ci after the base moved plans the head merged into the newest base (ci-merge.py), not
        # the merge the Daemon rollback run planned, and that merge can need a job the run skipped.
        merge = self.repo.commit({"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})
        title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"
        result, printed = self.wait_once(merge, title, dict(PASSED, **{TEMPLATE_JOB: "skipped"}))
        self.assertEqual(1, result)
        self.assertIn(f"job {TEMPLATE_JOB!r}, which this merge needs, concluded skipped", printed)
        self.assertIn("Push a new head also when the base moved after the Daemon rollback run", printed)

    def test_a_closure_the_wait_cannot_list_needs_the_template_replay_where_the_run_ran_it(self):
        # A cause outside the merge, such as Go's module proxy, can fail the wait's listing of a closure that
        # the run's plan listed. That plan skips the template replay only when its listing found no change.
        merge = self.repo.commit({"README.md": "changed\n"})
        title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"

        def unknown():
            return patch.object(rollback, "closure_changes", side_effect=rollback.ClosureError("the module proxy is down"))

        for conclusion, want in (("skipped", 0), ("success", 0), ("failure", 1)):
            with self.subTest(conclusion=conclusion), unknown():
                result, printed = self.wait_once(merge, title, {PLAN_JOB: "success", TEMPLATE_JOB: conclusion})
                self.assertEqual(want, result, printed)
                self.assertIn("the template replay's Go closure is unknown, so the wait needs the template replay "
                              "where the Daemon rollback run ran it: the module proxy is down", printed)
                self.assertIn(f"this merge needs 'plan', and {TEMPLATE_JOB!r} if the run ran it", printed)
        # Reviewer19718's R3-M1 of round 3: a re-run of ci after the base moved tests another merge than the
        # event's, whose closure no run listed (ci-merge.py), so the wait needs the template replay there.
        tested = self.env(merge)
        with unknown(), patch.object(self, "env", lambda _: dict(tested, GITHUB_SHA="e" * 40)):
            result, printed = self.wait_once(merge, title, {PLAN_JOB: "success", TEMPLATE_JOB: "skipped"})
        self.assertEqual(1, result, printed)
        self.assertIn("the template replay's Go closure is unknown, so it runs: the module proxy is down", printed)
        self.assertIn(f"job {TEMPLATE_JOB!r}, which this merge needs, concluded skipped", printed)
        # Tester19718's Low of round 3: the run's plan listed another merge than the one ci tests, such as a
        # merge on a newer base for a later event at this head, or its plan step names no merge. The wait
        # then needs the template replay. GitHub's jobs API gives the step's name with github.sha in it (run
        # 53212329644).
        for case, steps in (("another merge", [plan_step_name("f" * 40)]), ("no merge", ["Choose the checks this merge needs"]),
                            ("no step", [])):
            with self.subTest(planned=case), unknown():
                result, printed = self.wait_once(merge, title, {PLAN_JOB: "success", TEMPLATE_JOB: "skipped"}, plan_steps=steps)
                self.assertEqual(1, result, printed)
                self.assertIn(f"job {TEMPLATE_JOB!r}, which this merge needs, concluded skipped", printed)
        # Controls: the plan job runs the template replay for an unknown closure, and the wait needs it for a
        # closure it lists that changes, though the run skipped it.
        with unknown():
            self.assertEqual((False, True), rollback.plan(self.base, merge)[:2])
        with patch.object(rollback, "closure_changes", return_value=["README.md"]):
            result, printed = self.wait_once(merge, title, {PLAN_JOB: "success", TEMPLATE_JOB: "skipped"})
        self.assertEqual(1, result, printed)
        self.assertIn(f"job {TEMPLATE_JOB!r}, which this merge needs, concluded skipped", printed)

    def test_the_wait_reads_the_merges_workflow_once(self):
        # Reviewer19718's n-c of round 4: the wait read the merge's daemon-rollback.yaml a second time for the
        # plan step, outside its WorkflowError handling, so a failure of that second read was a traceback.
        merge = self.repo.commit({"README.md": "changed\n"})
        title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"
        git, shown = rollback.git, []

        def once(*args, **kwargs):
            if args[:2] == ("show", f"{merge}:{rollback.WORKFLOW_PATH}"):
                shown.append(args)
                if len(shown) > 1:
                    raise subprocess.CalledProcessError(128, ["git", *args])
            return git(*args, **kwargs)

        with (patch.object(rollback, "git", once),
              patch.object(rollback, "closure_changes", side_effect=rollback.ClosureError("the module proxy is down"))):
            result, printed = self.wait_once(merge, title, {PLAN_JOB: "success", TEMPLATE_JOB: "skipped"})
        self.assertEqual(0, result, printed)
        # Control: the wait read the workflow, and took the plan step from it, in the one read.
        self.assertEqual(1, len(shown))
        self.assertIn(f"this merge needs 'plan', and {TEMPLATE_JOB!r} if the run ran it", printed)

    def test_the_wait_reads_the_job_names_and_the_title_from_the_merges_workflow(self):
        # The run uses the merge's daemon-rollback.yaml: a merge that renames the jobs and the title, in the
        # workflow only, passes the base's wait on a run that passed. The new title holds a quote, which the
        # expression writes as '' and GitHub's format() gives as one.
        renamed = (WORKFLOW_TEXT.replace("Daemon rollback for #{0} at {1}{2}", "Rollback check of #{0}''s head, {1}{2}")
                   .replace(f"name: {STATIC_JOB}", "name: static rollback check")
                   .replace(f"name: {TEMPLATE_JOB}", "name: template replay"))
        self.assertEqual(3, sum(a != b for a, b in zip(WORKFLOW_TEXT.splitlines(), renamed.splitlines())))
        merge = self.repo.commit({WORKFLOW_PATH: renamed,
                                  "packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})
        title = f"Rollback check of #5's head, {'h' * 40}"
        conclusions = {PLAN_JOB: "success", "static rollback check": "success", REPLAY_JOB: "success",
                       "template replay": "success"}
        result, printed = self.wait_once(merge, title, conclusions)
        self.assertEqual(0, result, printed)
        self.assertIn(f"{WORKFLOW_PATH} at the merge names the jobs 'plan', 'static rollback check'", printed)
        result, printed = self.wait_once(merge, title, dict(conclusions, **{"template replay": "failure"}))
        self.assertEqual(1, result, printed)
        self.assertIn("job 'template replay', which this merge needs, concluded failure", printed)

    def test_a_workflow_the_wait_cannot_read_fails_closed(self):
        migration = {"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"}

        def edited(old, new):
            self.assertIn(old, WORKFLOW_TEXT)
            return WORKFLOW_TEXT.replace(old, new)

        template_job = WORKFLOW_TEXT[WORKFLOW_TEXT.index("  template-replay:"):]
        cases = {
            "not yaml": ("jobs: [\n", "cannot parse"),
            "no plan job": (edited("  plan:\n", "  planning:\n"), "has no job plan"),
            "a job with no name": (edited(f"    name: {STATIC_JOB}\n", ""), "job static has no name"),
            "an if: of another form": (edited("if: needs.plan.outputs.migrations == 'true'\n    runs-on: ubuntu-24.04\n    timeout-minutes: 20",
                                              "if: needs.plan.outputs.migrations != 'false'\n    runs-on: ubuntu-24.04\n    timeout-minutes: 20"),
                                       "job static's if: is not"),
            # The gate and more: the whole if: must be the gate, not only its start.
            "the gate with a condition after it": (
                edited("if: needs.plan.outputs.migrations == 'true'\n    runs-on: ubuntu-24.04\n    timeout-minutes: 20",
                       "if: needs.plan.outputs.migrations == 'true' && github.event_name == 'push'\n"
                       "    runs-on: ubuntu-24.04\n    timeout-minutes: 20"),
                "job static's if: is not"),
            "a key the base's plan does not give": (edited("needs.plan.outputs.templates == 'true'",
                                                           "needs.plan.outputs.fixtures == 'true'"),
                                                    "gated by the plan output 'fixtures'"),
            "a new job on a key the base's plan does not give": (
                WORKFLOW_TEXT + "\n  notes:\n    name: notes\n    needs: plan\n    if: needs.plan.outputs.fixtures == 'true'\n"
                "    runs-on: ubuntu-24.04\n    steps:\n      - run: true\n", f"job 'notes' of {WORKFLOW_PATH} "
                "is gated by the plan output 'fixtures'"),
            "a needed key that no job runs on": (WORKFLOW_TEXT.replace(template_job, ""),
                                                 f"no job of {WORKFLOW_PATH} runs on the plan output 'templates'"),
            "a run-name of another form": (edited("github.event.pull_request.number,", "github.run_id,"), "run-name is not"),
            "a draft's title like a ready one": (edited("' (draft)'", "''"), "gives a draft's run the title"),
            "two jobs with one name": (edited(f"name: {TEMPLATE_JOB}", f"name: {STATIC_JOB}"), "two jobs have one name"),
            "a title that names an argument format() is not given": (edited("at {1}{2}", "at {1}{3}"), "must hold {0}, {1} and {2}"),
            # Each of the three fields kept, and a fourth: only the check of the whole set refuses it.
            "a title with a fourth field": (edited("at {1}{2}", "at {1}{2}{3}"), "must hold {0}, {1} and {2}"),
            # Without the number, two pull requests at one head share a title.
            "a title without the number": (edited("for #{0} at", "at"), "must hold {0}, {1} and {2}"),
            "a title with another brace": (edited("at {1}{2}", "at {1}{{x}}{2}"), "and no other brace"),
            "a draft suffix with a brace": (edited("' (draft)'", "' {draft}'"), "and no other brace"),
            "a job name that is an expression": (edited(f"name: {STATIC_JOB}", "name: ${{ 'static check' }}"),
                                                 "job static's name is an expression"),
        }

        def refuse(path):
            raise AssertionError(f"read {path}")

        for case, (text, message) in cases.items():
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = self.repo.commit(dict(migration, **{WORKFLOW_PATH: text}))
                printed = io.StringIO()
                with contextlib.redirect_stdout(printed):
                    result = rollback.run_wait(self.env(merge), call=refuse, sleep=refuse)
                self.assertEqual(1, result, printed.getvalue())
                self.assertIn("::error::", printed.getvalue())
                self.assertIn(message, printed.getvalue())
                self.assertIn(WORKFLOW_PATH, printed.getvalue())
        self.repo.git("reset", "-q", "--hard", self.base)
        self.repo.git("rm", "-q", WORKFLOW_PATH)
        merge = self.repo.commit(migration)
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            self.assertEqual(1, rollback.run_wait(self.env(merge), call=refuse, sleep=refuse))
        self.assertIn(f"::error::cannot read {WORKFLOW_PATH} at {merge}", printed.getvalue())
        self.assertIn("move it in three pull requests", printed.getvalue())

    def test_a_job_with_no_if_is_needed(self):
        # A job that no plan output gates runs on every merge that needs the check, so the wait needs it.
        added = WORKFLOW_TEXT + "\n  notes:\n    name: notes\n    needs: plan\n    runs-on: ubuntu-24.04\n    steps:\n      - run: true\n"
        merge = self.repo.commit({WORKFLOW_PATH: added,
                                  "packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})
        title = f"Daemon rollback for #5 at {'h' * 40}"
        result, printed = self.wait_once(merge, title, PASSED)
        self.assertEqual(1, result, printed)
        self.assertIn("has no job 'notes', which this merge needs", printed)
        self.assertEqual(0, self.wait_once(merge, title, dict(PASSED, notes="success"))[0])


class PlanJobCase(InRepository):
    """A base that holds each path the plan job checks the merge for: the real script at its own path."""

    env, fake, wait_once = WaitTest.env, WaitTest.fake, WaitTest.wait_once

    def setUp(self):
        super().setUp()
        # The paths the base lacks hold a stand-in; the script, which CHECK names too, is the real one.
        held = {}
        for path in (rollback.MIGRATIONS, *rollback.CHECK):
            path = path + "BUILD.bazel" if path.endswith("/") else path
            if not Path(self.repo.root, path).exists():
                held[path] = "# held\n"
        held[COPY] = SCRIPT.read_text()
        self.base = self.repo.commit(held)

    def merge_copy(self, merge):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        source = Path(scratch.name, "merge_copy.py")
        source.write_text(self.repo.git("show", f"{merge}:{COPY}") + "\n")
        loaded = importlib.util.spec_from_file_location("merge_copy", source)
        module = importlib.util.module_from_spec(loaded)
        loaded.loader.exec_module(module)
        return module

    def run_plan(self, merge, script=None):
        """Run the plan job's step, with the merge's copy of the script unless script is given and an empty
        closure (no_closure); return its outputs."""
        script = script or self.merge_copy(merge)
        with tempfile.TemporaryDirectory() as scratch:
            output = Path(scratch, "output")
            with patch.dict(os.environ, {"GITHUB_OUTPUT": str(output)}), contextlib.redirect_stdout(io.StringIO()), \
                    no_closure(script):
                script.run_plan(self.base, merge)
            return output.read_text().split()


class PlanJobListsTest(PlanJobCase):
    """The plan job refuses a merge that lacks a path MIGRATIONS or CHECK names, or ci.yaml's wait step: a
    later change at the place it moved to would need no check. It runs the merge's copy of the script."""

    def test_a_merge_that_holds_each_listed_path_passes(self):
        merge = self.repo.commit({"README.md": "changed\n"})
        self.assertEqual(["migrations=false", "templates=false"], self.run_plan(merge))

    def test_a_listed_directory_that_holds_another_listed_path_is_seen(self):
        # git ls-tree goes through a directory to reach a listed path inside it, and shows the directory only
        # with -t. The lists hold no such pair now; a list that gains one must not refuse every merge.
        self.assertTrue(CHECKER.startswith(rollback.CHECKER) and rollback.CHECKER in rollback.CHECK)
        merge = self.repo.commit({"README.md": "changed\n"})
        with patch.object(rollback, "CHECK", (*rollback.CHECK, CHECKER)):
            self.assertEqual(["migrations=false", "templates=false"], self.run_plan(merge, script=rollback))

    def test_a_listed_path_the_merge_lacks_fails_the_plan(self):
        self.assertIn(IMAGES, rollback.CHECK)
        self.assertIn(WORKFLOW_PATH, rollback.CHECK)
        named = [("MIGRATIONS", rollback.MIGRATIONS), *(("CHECK", path) for path in rollback.CHECK), ("CI", CI)]
        for name, path in named:
            # ci's wait reads the workflow at the merge: a move of it is staged, not named in one step.
            remedy = "ci's wait runs the base's copy .* move it in three pull requests" if path == WORKFLOW_PATH else "name where it moved"
            with self.subTest(path=path):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.repo.git("rm", "-r", "-q", path.rstrip("/"))
                merge = self.repo.commit({})
                with self.assertRaisesRegex(SystemExit, f"{name} in \\S+ names {re.escape(path)}, but the merge has no "
                                            f"\\w+ there: {remedy}"):
                    self.run_plan(merge, script=rollback)

    def test_a_file_where_a_list_names_a_directory_fails_the_plan(self):
        self.repo.git("rm", "-r", "-q", rollback.MIGRATIONS.rstrip("/"))
        merge = self.repo.commit({rollback.MIGRATIONS.rstrip("/"): "not a directory\n"})
        with self.assertRaisesRegex(SystemExit, f"MIGRATIONS in \\S+ names {re.escape(rollback.MIGRATIONS)}, but the "
                                    "merge has no directory there \\(a file is there\\): name where it moved"):
            self.run_plan(merge, script=rollback)

    def test_a_listed_path_of_the_wrong_kind_fails_the_plan(self):
        # A symbolic link or a submodule is not the file that a list names; nor is a directory, however spelled.
        check_file = ".github/scripts/release-plan.sh"

        def symlink(path):
            def make():
                self.repo.git("rm", "-q", path)
                os.symlink(Path(path).name + ".moved", Path(self.repo.root, path))
                return self.repo.commit({path + ".moved": "# moved\n"})
            return make

        def directory():
            self.repo.git("rm", "-q", check_file)
            return self.repo.commit({check_file + "/README.md": "a directory\n"})

        def submodule(path):
            def make():
                self.repo.git("rm", "-q", path)
                self.repo.git("update-index", "--add", "--cacheinfo", f"160000,{self.base},{path}")
                self.repo.git("commit", "-q", "-m", "link")
                return self.repo.git("rev-parse", "HEAD")
            return make

        for make, name, path, found in ((symlink(check_file), "CHECK", check_file, "a symbolic link"),
                                        (directory, "CHECK", check_file, "a directory"),
                                        (submodule(IMAGES), "CHECK", IMAGES, "a submodule"),
                                        (symlink(CI), "CI", CI, "a symbolic link"),
                                        # plan cannot read a ci.yaml held as a submodule: the lists come first.
                                        (submodule(CI), "CI", CI, "a submodule")):
            with self.subTest(path=path, found=found):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = make()
                with self.assertRaisesRegex(SystemExit, f"{name} in \\S+ names {re.escape(path)}, but the merge has no "
                                            f"file there \\({found} is there\\)"):
                    self.run_plan(merge, script=rollback)

    def test_a_ci_yaml_without_one_wait_step_fails_the_plan(self):
        # ci's wait runs the base's copy of the script, which finds its step by name: a merge that renames,
        # removes or doubles the step would leave a later change to it unchecked.
        step = f"      - name: {WAIT_STEP}\n"
        self.assertIn(step, CI_TEXT)
        cases = {"renamed": (CI_TEXT.replace(step, "      - name: Wait for the rollback check\n"), "has 0 steps named"),
                 "doubled": (CI_TEXT + step + "        run: true\n", "has 2 steps named"),
                 "no ci job": ("jobs:\n  build:\n    steps: []\n", "has no job 'ci' with steps"),
                 "not yaml": ("jobs: [\n", "does not parse")}
        for case, (text, problem) in cases.items():
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = self.repo.commit({CI: text})
                with self.assertRaisesRegex(SystemExit, f"(?s){re.escape(CI)} {problem}.*; its job 'ci' must have one "
                                            f"step named {re.escape(repr(WAIT_STEP))}.*WAIT_STEP in \\S+ and "
                                            "OWN_ROLLBACK_WAIT in .github/scripts/check-ci-workflow-steps.sh"):
                    self.run_plan(merge, script=rollback)
        self.repo.git("reset", "-q", "--hard", self.base)
        merge = self.repo.commit({CI: CI_TEXT.replace("bazel test //...", "bazel test //... --keep_going")})
        self.assertEqual(["migrations=false", "templates=false"], self.run_plan(merge, script=rollback))

    def test_a_renamed_wait_step_needs_the_plan_job_at_the_merge(self):
        # ci's wait runs the base's copy, which finds no step of its WAIT_STEP at the merge: it counts the
        # step as changed and needs the run, whose plan job runs the merge's copy. That job refuses the rename
        # alone, and passes a merge that renames WAIT_STEP too.
        renamed = "Wait for the rollback check"
        ci_text = CI_TEXT.replace(WAIT_STEP, renamed)
        alone = self.repo.commit({CI: ci_text})
        with self.assertRaisesRegex(SystemExit, "has 0 steps named .*; its job 'ci' must have one step"):
            self.run_plan(alone)
        title = f"Daemon rollback for #5 at {'h' * 40}"
        result, printed = self.wait_once(alone, title, {PLAN_JOB: "failure"})
        self.assertEqual(1, result, printed)
        self.assertIn(f"job {PLAN_JOB!r}, which this merge needs, concluded failure", printed)
        self.repo.git("reset", "-q", "--hard", self.base)
        script = SCRIPT.read_text()
        both = self.repo.commit({CI: ci_text, COPY: script.replace(f'WAIT_STEP = "{WAIT_STEP}"', f'WAIT_STEP = "{renamed}"')})
        self.assertNotEqual(script, self.repo.git("show", f"{both}:{COPY}") + "\n")
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(both))
        self.assertEqual(0, self.wait_once(both, title, PASSED)[0])
        self.assertEqual(1, self.wait_once(both, title, dict(PASSED, **{TEMPLATE_JOB: "failure"}))[0])

    def test_the_plan_job_reads_ci_yaml_a_blob_none_clone_lacks_in_one_request(self):
        # The plan job reads a blob:none clone, which holds no file the merge does not change; one fetch each
        # would cost about a second per file from GitHub.
        merge = self.repo.commit({"README.md": "changed\n"})
        self.repo.git("config", "uploadpack.allowFilter", "true")
        self.repo.git("config", "uploadpack.allowAnySHA1InWant", "true")
        with tempfile.TemporaryDirectory() as scratch:
            clone, trace = Path(scratch, "clone"), Path(scratch, "trace.json")
            subprocess.run(["git", "clone", "-q", "--no-checkout", "--filter=blob:none", f"file://{self.repo.root}",
                            str(clone)], check=True, env=os.environ | ENV)
            os.chdir(clone)
            try:
                with patch.dict(os.environ, {"GIT_TRACE2_EVENT": str(trace)}):
                    outputs = self.run_plan(merge, script=rollback)
            finally:
                os.chdir(self.repo.root)
            events = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual(["migrations=false", "templates=false"], outputs)
        fetches = [event for event in events if event.get("event") == "cmd_name" and event.get("name") == "fetch"]
        self.assertNotEqual(0, len(fetches), "fetched no file: the plan job did not read ci.yaml")
        self.assertEqual(1, len(fetches), "fetched ci.yaml more than once")


class WorkflowMoveTest(PlanJobCase):
    """ci's wait runs the base's copy, which reads the merge's daemon-rollback.yaml and waits for that file's
    runs: a move of the file passes in three pull requests, each past the wait of the one before."""

    @property
    def new(self):
        """The moved file's name: never WORKFLOW's, whatever WORKFLOW is, so the test holds mid-move too."""
        return f"moved-{rollback.WORKFLOW}"

    @staticmethod
    def group(text):
        """The concurrency group of text's workflow for the first attempt of a run of pull request 5."""
        pull_request = {"number": 5, "draft": False, "head": {"sha": "a" * 40}}
        github = {"run_id": "1", "run_attempt": "1", "event": {"pull_request": pull_request}}
        return expressions().entry(yaml.safe_load(text)["concurrency"], {"github": github, "inputs": {}, "vars": {}})[0]

    def stage(self, files, delete=()):
        """Commit files on the current head, less delete, with one more migration; return the commit."""
        for path in delete:
            self.repo.git("rm", "-q", path)
        stamp = 20261231000000 + len(self.repo.git("rev-list", "HEAD").split())
        return self.repo.commit(dict(files, **{f"{rollback.MIGRATIONS}{stamp}_x.up.sql": "select 1;\n"}))

    def moved(self):
        """The script, with WORKFLOW naming the moved file."""
        script = SCRIPT.read_text()
        moved = script.replace(f'WORKFLOW = "{rollback.WORKFLOW}"', f'WORKFLOW = "{self.new}"')
        self.assertNotEqual(script, moved)
        return moved

    def wait(self, script, base, merge):
        """Run script's wait on merge against base, with a run that passed; return its result, calls and output."""
        title = f"Daemon rollback for #5 at {'h' * 40}"
        call, calls = self.fake([{"workflow_runs": [dict(run(), display_title=title)]}, {"jobs": jobs(**PASSED)},
                                 dict(run(), display_title=title)])
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            result = script.run_wait(dict(self.env(merge), LEGION_BASE_SHA=base), call=call, sleep=self.fail)
        return result, calls, printed.getvalue()

    def test_a_move_in_three_pull_requests_passes_each_wait(self):
        new_path = f".github/workflows/{self.new}"
        # 1. Add the new file, with a concurrency group of its own, and keep the old one: the base's wait reads
        # the old one. A group is shared across workflows, so the same group would cancel one of the two runs.
        # The new group is the live one with a suffix of its own, put before any comment on its line, so it
        # differs whatever the live one is; GitHub compares group names without regard to case.
        new_text, count = re.subn(r"(?m)^(  group: .*?)(\s+#.*)?$", r"\1-move-fixture\2", WORKFLOW_TEXT)
        self.assertEqual(1, count)
        live = yaml.safe_load(WORKFLOW_TEXT)["concurrency"]["group"]
        self.assertEqual(f"{live}-move-fixture", yaml.safe_load(new_text)["concurrency"]["group"])
        self.assertNotEqual(self.group(WORKFLOW_TEXT).lower(), self.group(new_text).lower())
        self.assertIn("a concurrency group of its own", rollback.WORKFLOW_MOVE)
        first = self.stage({new_path: new_text})
        result, calls, printed = self.wait(rollback, self.base, first)
        self.assertEqual(0, result, printed)
        self.assertIn(f"/workflows/{rollback.WORKFLOW}/runs?", calls[0])
        # 2. Set WORKFLOW to the new file: the base's wait still reads the old one, which the merge keeps. The
        # merge's own tests read the file at this file's WORKFLOW_PATH, from the test's data in BUILD.bazel.
        self.assertIn(f"WORKFLOW to the new file's name and WORKFLOW_PATH in .github/scripts/{Path(__file__).name} to "
                      "its path from the repository root, and add the new file to that test's data in BUILD.bazel",
                      rollback.WORKFLOW_MOVE)
        self.assertIn("then delete this one and its entry in that data, and update the docs and comments that name it",
                      rollback.WORKFLOW_MOVE)
        self.base, second = first, self.stage({COPY: self.moved()})
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(second))
        result, calls, printed = self.wait(rollback, first, second)
        self.assertEqual(0, result, printed)
        self.assertIn(f"/workflows/{rollback.WORKFLOW}/runs?", calls[0])
        # 3. Delete the old file: the base's copy now names the new one.
        self.base, third = second, self.stage({}, delete=[WORKFLOW_PATH])
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(third))
        result, calls, printed = self.wait(self.merge_copy(second), second, third)
        self.assertEqual(0, result, printed)
        self.assertIn(f"/workflows/{self.new}/runs?", calls[0])

    def test_a_move_in_one_pull_request_fails_the_wait_with_the_staged_remedy(self):
        merge = self.stage({f".github/workflows/{self.new}": WORKFLOW_TEXT, COPY: self.moved()}, delete=[WORKFLOW_PATH])
        # The plan job runs the merge's copy, which names the new file: only ci's wait can refuse the move.
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(merge))

        def refuse(path):
            raise AssertionError(f"read {path}")

        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            self.assertEqual(1, rollback.run_wait(self.env(merge), call=refuse, sleep=refuse))
        self.assertIn(f"::error::cannot read {WORKFLOW_PATH} at {merge}", printed.getvalue())
        self.assertIn("move it in three pull requests", printed.getvalue())



class WaitAPITest(unittest.TestCase):
    def setUp(self):
        selector = patch.object(rollback, "plan", return_value=(True, True, ["the test's plan needs every job"]))
        selector.start()
        self.addCleanup(selector.stop)
        # TESTED_SHA is no commit here: the wait reads the real daemon-rollback.yaml.
        workflow = patch.object(rollback, "read_workflow", create=True,
                                side_effect=lambda merge: rollback.parse_workflow(WORKFLOW_TEXT, f"{WORKFLOW_PATH} at {merge}"))
        workflow.start()
        self.addCleanup(workflow.stop)
        self.head = "c" * 40
        self.env = {"LEGION_BASE_SHA": "b" * 40, "TESTED_SHA": "a" * 40,
                    "GITHUB_REPOSITORY": "o/r", "PR_HEAD": self.head, "PR_NUMBER": "5", "GH_TOKEN": "t"}

    def no_sleep(self, seconds):
        # These runs are completed: a sleep means the wait found no run by its title, so fail now, not after
        # the start window of real time.
        self.fail(f"the wait slept {seconds} s: it found no completed run titled for #5 at {self.head}")

    def test_a_different_fork_run_at_the_same_head_cannot_pass(self):
        own = dict(run("failure"), display_title=f"Daemon rollback for #5 at {self.head}", pull_requests=[])
        other = dict(run(number=8), id=100, display_title=f"Daemon rollback for #6 at {self.head}", pull_requests=[])

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [other, own]}
            if not path.endswith("/jobs?filter=all&per_page=100&page=1"):
                return other if path.endswith("/runs/100") else own
            conclusion = "success" if "/runs/100/" in path else "failure"
            return {"jobs": jobs(**dict(PASSED, **{TEMPLATE_JOB: conclusion})), "total_count": len(PASSED)}

        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=self.no_sleep))

    def test_ready_ci_waits_for_the_run_after_draft_promotion(self):
        title = f"Daemon rollback for #5 at {self.head}"
        draft = dict(run(), display_title=f"{title} (draft)")
        ready = dict(run(number=8), id=100, display_title=title)
        runs = iter(([draft], [draft, ready]))

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": next(runs)}
            if path.endswith("/runs/100"):
                return ready
            conclusion = "success" if "/runs/100/" in path else "skipped"
            return {"jobs": jobs(**dict(PASSED, **{name: conclusion for name in PASSED if name != PLAN_JOB})),
                    "total_count": len(PASSED)}

        slept = []
        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=slept.append))
        self.assertEqual([rollback.POLL_SECONDS], slept)

    def test_a_failed_job_rerun_keeps_passing_jobs_from_the_first_attempt(self):
        finished = dict(run(), run_attempt=2, display_title=f"Daemon rollback for #5 at {self.head}")
        replay = {"name": TEMPLATE_JOB, "conclusion": "success", "run_attempt": 2}

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [finished]}
            if path.endswith("/runs/99"):
                return finished
            if "/attempts/" in path:
                return {"jobs": [replay], "total_count": 1}
            first = [{"name": name, "conclusion": "success", "run_attempt": 1} for name in (PLAN_JOB, STATIC_JOB, REPLAY_JOB)]
            return {"jobs": [replay, *first, dict(replay, run_attempt=1, conclusion="failure")], "total_count": 5}

        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=self.no_sleep))

    def test_a_rerun_that_starts_between_api_reads_cannot_use_the_old_verdict(self):
        title = f"Daemon rollback for #5 at {self.head}"
        earlier = dict(run(), display_title=title)
        later = dict(run("failure"), display_title=title, run_attempt=2)
        runs = iter((earlier, later))
        results = [{"name": name, "conclusion": "success", "run_attempt": 1} for name in PASSED]
        results.append({"name": TEMPLATE_JOB, "conclusion": "failure", "run_attempt": 2})

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [next(runs)]}
            if path.endswith("/runs/99"):
                return later
            return {"jobs": results}

        slept = []
        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=slept.append))
        self.assertEqual([rollback.POLL_SECONDS], slept)

    def test_a_rerun_queued_after_the_jobs_read_cannot_use_the_old_verdict(self):
        # The jobs read can still show only attempt 1 while attempt 2 is queued; the run read after it shows it.
        title = f"Daemon rollback for #5 at {self.head}"
        earlier = dict(run(), display_title=title)
        queued = dict(run(status="queued", conclusion=None), display_title=title, run_attempt=2)
        later = dict(run("failure"), display_title=title, run_attempt=2)
        first = [{"name": name, "conclusion": "success", "run_attempt": 1} for name in PASSED]
        answers = iter([{"workflow_runs": [earlier]}, {"jobs": first}, queued,
                        {"workflow_runs": [later]},
                        {"jobs": first + [{"name": TEMPLATE_JOB, "conclusion": "failure", "run_attempt": 2}]},
                        later])

        slept = []
        self.assertEqual(1, rollback.run_wait(self.env, call=lambda _: next(answers), sleep=slept.append))
        self.assertEqual([rollback.POLL_SECONDS], slept)

    def test_a_transient_jobs_api_failure_is_retried(self):
        finished = dict(run(), display_title=f"Daemon rollback for #5 at {self.head}")
        attempts = []

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [finished]}
            if path.endswith("/runs/99"):
                return finished
            attempts.append(path)
            if len(attempts) == 1:
                raise urllib.error.HTTPError("https://github.test/jobs", 502, "Bad Gateway", {}, None)
            return {"jobs": jobs(**PASSED), "total_count": len(PASSED)}

        # A clock that the retry's sleep moves: a wait that finds no run by its title ends at its start window.
        now = [0]

        def sleep(seconds):
            now[0] += seconds

        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=sleep, clock=lambda: now[0]))
        self.assertEqual(2, len(attempts))

    def test_start_window_still_applies_during_an_api_outage(self):
        now = [0]

        def call(path):
            if now[0] > rollback.START_SECONDS + rollback.POLL_SECONDS:
                self.fail("continued to poll after the startup deadline")
            raise urllib.error.URLError("connection reset")

        def sleep(seconds):
            now[0] += seconds

        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=sleep, clock=lambda: now[0]))

    def test_a_permission_error_stops_waiting(self):
        def call(path):
            raise urllib.error.HTTPError("https://github.test/runs", 403, "Resource not accessible", {}, None)

        def sleep(seconds):
            self.fail("retried a permanent GitHub permission failure")

        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=sleep))

    def test_a_secondary_rate_limit_without_retry_after_is_retried(self):
        finished = dict(run(), display_title=f"Daemon rollback for #5 at {self.head}")
        throttled = urllib.error.HTTPError("https://github.test/runs", 403, "Forbidden", {},
                                           io.BytesIO(b'{"message":"You have exceeded a secondary rate limit."}'))
        responses = iter([throttled, {"workflow_runs": [finished]},
                          {"jobs": jobs(**PASSED)}, finished])

        def call(path):
            response = next(responses)
            if isinstance(response, Exception):
                raise response
            return response

        slept = []
        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=slept.append))
        self.assertEqual([60], slept)

    def test_no_run_fails_after_the_start_window(self):
        replies = iter([{"workflow_runs": []}] * (rollback.START_SECONDS // rollback.POLL_SECONDS + 2))
        now = [0]

        def sleep(seconds):
            now[0] += seconds

        self.assertEqual(1, rollback.run_wait(self.env, call=lambda _: next(replies), sleep=sleep, clock=lambda: now[0]))

    def test_a_started_run_has_a_completion_deadline(self):
        started = dict(run(status="in_progress", conclusion=None), display_title=f"Daemon rollback for #5 at {self.head}")
        limit = wait_step()["timeout-minutes"] * 60
        now = [0]

        def call(path):
            self.assertLess(now[0], limit, "polled after the CI wait step's limit")
            return {"workflow_runs": [started]}

        def sleep(seconds):
            now[0] += limit

        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=sleep, clock=lambda: now[0]))

    def test_a_reopened_pull_request_is_judged_by_its_newest_run(self):
        title = f"Daemon rollback for #5 at {self.head}"
        older = dict(run(), id=99, display_title=title)
        newer = dict(run("failure", number=8), id=100, display_title=title)

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [newer, older]}
            if path.endswith("/runs/100"):
                return newer
            if path.endswith("/runs/99"):
                return older
            conclusion = "failure" if "/runs/100/" in path else "success"
            return {"jobs": jobs(**dict(PASSED, **{TEMPLATE_JOB: conclusion})), "total_count": len(PASSED)}

        self.assertEqual(1, rollback.run_wait(self.env, call=call, sleep=self.no_sleep))


def expressions():
    """ci_concurrency_test's model of GitHub's expressions."""
    spec = importlib.util.spec_from_file_location("ci_concurrency_test", SCRIPT.with_name("ci_concurrency_test.py"))
    model = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(model)
    return model


def wait_step():
    """ci.yaml's step of the required ci job that runs the wait."""
    steps = yaml.safe_load((WORKFLOWS / "ci.yaml").read_text())["jobs"]["ci"]["steps"]
    found = [step for step in steps if step.get("name") == WAIT_STEP]
    if len(found) != 1:
        raise AssertionError(f"ci.yaml's ci job has {len(found)} steps named {WAIT_STEP!r}")
    return found[0]


class WorkflowTest(unittest.TestCase):
    def test_the_wait_reads_the_jobs_the_workflow_runs(self):
        workflow = yaml.safe_load(WORKFLOW_TEXT)
        self.assertEqual(WORKFLOW_PATH, rollback.WORKFLOW_PATH)
        self.assertEqual([(PLAN_JOB, None), (STATIC_JOB, "migrations"), (REPLAY_JOB, "migrations"),
                          (TEMPLATE_JOB, "templates")], workflow_jobs())
        # Each output that plan gives gates a job, and the wait knows each key that gates one.
        self.assertEqual(set(rollback.OUTPUTS), {key for _, key in workflow_jobs() if key})
        self.assertEqual(set(rollback.OUTPUTS), set(workflow["jobs"]["plan"]["outputs"]) - {"previous"})
        # GitHub starts the run on every pull request: a path filter would leave ci waiting on none.
        self.assertEqual({"types": ["opened", "synchronize", "reopened", "ready_for_review"]}, workflow[True]["pull_request"])

    def test_each_check_runs_the_wrapper_in_its_mode(self):
        jobs = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())["jobs"]
        wrapper = ".github/scripts/release-check-daemon-rollback.sh"
        self.assertEqual(f'{wrapper} --static "$PREVIOUS_VERSION" "$GITHUB_SHA"', jobs["static"]["steps"][-1]["run"])
        self.assertEqual(f'{wrapper} "$PREVIOUS_VERSION" "$GITHUB_SHA"', jobs["replay"]["steps"][-1]["run"])
        fixture, replay = jobs["template-replay"]["steps"][-2:]
        self.assertEqual('python3 -I .github/scripts/ci-daemon-rollback.py fixture "$GITHUB_SHA"', fixture["run"])
        self.assertEqual(f"${{{{ steps.{fixture['id']}.outputs.commit }}}}", replay["env"]["FIXTURE"])
        self.assertEqual(f'{wrapper} --previous-commit "$GITHUB_SHA" "$FIXTURE"', replay["run"])

    def test_a_new_head_cancels_the_replaced_heads_run_and_a_rerun_cancels_none(self):
        concurrency = expressions()
        setting = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())["concurrency"]

        def entry(number, head, run_id, attempt="1", draft=False):
            pull_request = {"number": number, "draft": draft, "head": {"sha": head}}
            github = {"run_id": run_id, "run_attempt": attempt, "event": {"pull_request": pull_request}}
            return concurrency.entry(setting, {"github": github, "inputs": {}, "vars": {}})[:2]

        replaced, new = entry(5, "a" * 40, "1"), entry(5, "b" * 40, "2")
        self.assertEqual(replaced[0], new[0])
        self.assertTrue(new[1])
        self.assertEqual(new, entry(5, "b" * 40, "3", draft=True))
        self.assertNotEqual(new[0], entry(6, "b" * 40, "4")[0])
        rerun = entry(5, "b" * 40, "2", attempt="2")
        self.assertNotEqual(new[0], rerun[0])
        self.assertFalse(rerun[1])

    def test_the_run_title_is_the_one_the_wait_looks_for(self):
        model = expressions()
        # GitHub reads a newline inside an expression as a space; the model reads an expression on one line.
        run_name = yaml.safe_load(WORKFLOW_TEXT)["run-name"].replace("\n", " ")

        def title(draft):
            pull_request = {"number": 5, "draft": draft, "head": {"sha": "a" * 40}}
            return model.interpolate(run_name, {"github": {"event": {"pull_request": pull_request}}, "inputs": {}, "vars": {}})

        wanted, _, _ = rollback.parse_workflow(WORKFLOW_TEXT, WORKFLOW_PATH)
        self.assertEqual(wanted(5, "a" * 40), title(False))
        # A draft's run skips every job: the wait must not take it for the ready pull request's run.
        self.assertNotEqual(wanted(5, "a" * 40), title(True))

    def test_the_wait_runs_on_each_ready_pull_request(self):
        # The ci job's if: and the wait step's if: decide whether the wait runs; plan compares the step alone.
        # This evaluates both for a ready pull request from a branch, whose package jobs are skipped, and from a
        # fork, whose run them, and the step's if: for the other selections and a push. The step's if: reads no
        # env, which an earlier step could change through $GITHUB_ENV.
        model = expressions()
        job = yaml.safe_load((WORKFLOWS / "ci.yaml").read_text())["jobs"]["ci"]
        step = wait_step()
        self.assertNotRegex(step["if"], r"\benv\b")
        condition = job["if"].strip().removeprefix("${{").removesuffix("}}")
        if not any(f"{name}(" in condition for name in model.STATUS_FUNCTIONS):
            condition = f"success() && ({condition})"  # GitHub adds success() to an if: with no status function

        def context(fork=False, result="skipped", event="pull_request", selection=None, job_id="ci"):
            pull_request = {"number": 5, "draft": False, "user": {"login": "someone"},
                            "head": {"sha": "a" * 40, "repo": {"full_name": "fork/r" if fork else "o/r"}}}
            return {"github": {"event_name": event, "event": {"pull_request": pull_request} if event == "pull_request" else {},
                               "repository": "o/r", "job": job_id},
                    "inputs": {} if selection is None else {"selection": selection}, "vars": {},
                    "needs": {name: {"result": result} for name in job["needs"]},
                    "status": {"needs": [result for _ in job["needs"]], "cancelled": False}}

        def runs(expression, given):
            return model.truthy(model.Expression(expression, given).evaluate())

        for fork, result in ((False, "skipped"), (True, "success")):
            with self.subTest(fork=fork):
                self.assertTrue(runs(condition, context(fork, result)), condition)
                self.assertTrue(runs(step["if"], context(fork, result)), step["if"])
        self.assertTrue(runs(step["if"], context(selection="required")), step["if"])
        # ci-full.yaml calls ci.yaml with the larger selection; a push is the merge bot's staging run; package-part
        # runs the same steps.
        for case, given in {"larger": context(selection="larger"), "affected": context(selection="affected"),
                            "a push": context(event="push"), "package-part": context(job_id="package-part")}.items():
            with self.subTest(case=case):
                self.assertFalse(runs(step["if"], given), step["if"])

    def test_the_plan_reads_the_step_that_runs_the_wait(self):
        self.assertEqual(WORKFLOWS / "ci.yaml", SCRIPT.parents[2] / CI)
        self.assertEqual([wait_step()], rollback.wait_steps((WORKFLOWS / "ci.yaml").read_text()))
        self.assertEqual(WAIT_STEP, rollback.WAIT_STEP)

    def test_the_wait_outlasts_the_checks_and_ends_within_its_step(self):
        # ci's wait starts after Build and test, which takes 4 minutes or more: the plan job and the longest
        # check after it must end within the wait, and the wait must give up before GitHub stops its step.
        jobs = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())["jobs"]
        checks = max(job["timeout-minutes"] for name, job in jobs.items() if name != "plan")
        self.assertLessEqual(jobs["plan"]["timeout-minutes"] + checks, rollback.WAIT_SECONDS // 60 + 4)
        self.assertLess(rollback.WAIT_SECONDS, wait_step()["timeout-minutes"] * 60)

    def test_the_plan_job_and_the_wait_step_hold_the_closure_listing(self):
        # plan lists the template replay's Go closure for up to CLOSURE_SECONDS: in the plan job after a
        # checkout of up to 4 minutes, and in ci's wait before the wait starts (run_wait).
        jobs = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())["jobs"]
        self.assertLessEqual(4 * 60 + rollback.CLOSURE_SECONDS + 60, jobs["plan"]["timeout-minutes"] * 60)
        self.assertLessEqual(rollback.CLOSURE_SECONDS + rollback.WAIT_SECONDS + 60, wait_step()["timeout-minutes"] * 60)

    def test_the_wrapper_finds_the_migrations_the_plan_selects_by(self):
        # plan selects the migration jobs by a change under MIGRATIONS; the wrapper they run finds the new
        # migrations by its own glob.
        globs = re.findall(r"^path=':\(glob\)([^']*)'$", WRAPPER.read_text(), re.M)
        self.assertEqual([rollback.MIGRATIONS + "*.up.sql"], globs)

    def test_each_output_a_job_reads_has_a_producer(self):
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        jobs = workflow["jobs"]
        read = re.compile(r"\b(steps|needs)\.([\w-]+)\.outputs\.([\w-]+)")
        found = 0
        for name, job in jobs.items():
            needs = job.get("needs", [])
            needs = [needs] if isinstance(needs, str) else needs
            parts, ids = [], []
            for step in job["steps"]:
                parts.append((step, list(ids)))
                ids.append(step.get("id"))
            parts.append(({key: job.get(key) for key in ("outputs", "if", "env")}, ids))
            for part, before in parts:
                for kind, source, output in read.findall(yaml.safe_dump(part)):
                    found += 1
                    with self.subTest(job=name, read=f"{kind}.{source}.outputs.{output}"):
                        if kind == "steps":
                            self.assertIn(source, before, "no earlier step of the job has that id")
                        else:
                            self.assertIn(source, needs, "the job does not need that job")
                            self.assertIn(output, jobs[source].get("outputs", {}), "that job has no such output")
        self.assertGreater(found, 0, "read no output reference: the pattern is blind")

    def test_migration_jobs_use_the_same_published_release_from_the_plan(self):
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        selectors = [name for name, job in workflow["jobs"].items() for step in job["steps"]
                     if "release-rollback-target.sh" in step.get("run", "")]
        self.assertEqual(["plan"], selectors)
        previous = [step for step in workflow["jobs"]["plan"]["steps"] if step.get("id") == "previous"]
        self.assertEqual(1, len(previous))
        self.assertEqual("steps.plan.outputs.migrations == 'true'", previous[0]["if"])
        self.assertEqual("${{ steps.previous.outputs.version }}", workflow["jobs"]["plan"]["outputs"]["previous"])
        for job_name in ("static", "replay"):
            check = workflow["jobs"][job_name]["steps"][-1]
            self.assertEqual("${{ needs.plan.outputs.previous }}", check["env"]["PREVIOUS_VERSION"])

    def test_a_merge_that_needs_the_migration_jobs_requires_a_published_release(self):
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        guards = [step for step in workflow["jobs"]["plan"]["steps"] if step.get("name") == "Require a published release"]
        self.assertEqual(1, len(guards))
        guard = guards[0]
        self.assertEqual("steps.plan.outputs.migrations == 'true'", guard["if"])
        self.assertEqual("${{ steps.previous.outputs.version }}", guard["env"]["PREVIOUS_VERSION"])
        for version, want in (("0.0.0", 1), ("1.0.0", 0)):
            with self.subTest(version=version):
                result = subprocess.run(["bash", "-ec", guard["run"]], capture_output=True, text=True,
                                        env=os.environ | {"PREVIOUS_VERSION": version})
                self.assertEqual(want, result.returncode, result.stdout + result.stderr)
                if want:
                    self.assertIn("No published legion-v release is in this merge", result.stdout + result.stderr)

    def test_the_required_ci_job_waits_for_the_run(self):
        workflow = yaml.safe_load((WORKFLOWS / "ci.yaml").read_text())
        steps = [step for step in workflow["jobs"]["ci"]["steps"] if step.get("name") == WAIT_STEP]
        self.assertEqual(1, len(steps))
        step = steps[0]
        self.assertEqual("github.job == 'ci' && github.event_name == 'pull_request' && "
                         "(!inputs.selection || inputs.selection == 'required')", step["if"])
        self.assertEqual({"GH_TOKEN": "${{ github.token }}", "PR_HEAD": "${{ github.event.pull_request.head.sha }}",
                          "PR_NUMBER": "${{ github.event.pull_request.number }}"}, step["env"])
        self.assertFalse(step.get("continue-on-error", False))
        # Last, after the test reports are uploaded: a slow run cannot cost them.
        self.assertIs(step, workflow["jobs"]["ci"]["steps"][-1])
        with tempfile.TemporaryDirectory() as workspace:
            root = Path(workspace)
            merge = root / ".worktrees" / "source"
            base_waiter = root / ".github" / "scripts" / SCRIPT.name
            merge_waiter = merge / ".github" / "scripts" / SCRIPT.name
            base_waiter.parent.mkdir(parents=True)
            merge_waiter.parent.mkdir(parents=True)
            base_waiter.write_text("import sys\nassert sys.argv[1:] == ['wait']\nraise SystemExit(17)\n")
            merge_waiter.write_text("import sys\nassert sys.argv[1:] == ['wait']\n")
            env = os.environ | {"GITHUB_WORKSPACE": workspace}
            result = subprocess.run(["bash", "-ec", step["run"]], cwd=merge, env=env, capture_output=True, text=True)
            self.assertEqual(17, result.returncode, result.stdout + result.stderr)
            base_waiter.unlink()
            result = subprocess.run(["bash", "-ec", step["run"]], cwd=merge, env=env, capture_output=True, text=True)
            self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertEqual("read", workflow["permissions"]["actions"])
        caller = yaml.safe_load((WORKFLOWS / "ci-full.yaml").read_text())
        self.assertEqual("read", caller["permissions"]["actions"])


WRAPPER = SCRIPT.with_name("release-check-daemon-rollback.sh")
# A stand-in for `go build`: the checker it builds records its arguments and exits CHECKER_STATUS.
GO_STUB = """#!/usr/bin/env bash
set -euo pipefail
if [[ $# -ne 6 || $1 != -C || $3 != build || $4 != -o || $6 != ./packages/daemon/cmd/migration-rollback-check ]]; then
  echo "go stub: unexpected arguments: $*" >&2
  exit 2
fi
cat > "$5" <<'CHECKER'
#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$CHECKER_CALLS"
if [[ $1 == --records ]]; then
  if [[ $2 == --release ]]; then exit "${RELEASE_RECORDS_STATUS:-0}"; fi
  exit 0
fi
exit "${CHECKER_STATUS:-0}"
CHECKER
chmod +x "$5"
"""
# The line that the wrapper's exit trap prints when it stops before a check gives its verdict.
NO_VERDICT = "Daemon rollback check gave no verdict: "


class WrapperTest(InRepository):
    """The pull-request modes of release-check-daemon-rollback.sh, with a stand-in checker."""

    def setUp(self):
        super().setUp()
        self.repo.git("tag", "legion-v1.0.0")
        tools = tempfile.TemporaryDirectory()
        self.addCleanup(tools.cleanup)
        go = Path(tools.name, "go")
        go.write_text(GO_STUB)
        go.chmod(0o755)
        self.calls = Path(tools.name, "calls")
        self.env = os.environ | ENV | {"PATH": f"{tools.name}:{os.environ['PATH']}", "CHECKER_CALLS": str(self.calls)}
        self.env.pop("LEGION_TEST_PG_DSN", None)

    def wrapper(self, *args, status=0, dsn=None):
        self.calls.write_text("")
        env = self.env | {"CHECKER_STATUS": str(status)} | ({"LEGION_TEST_PG_DSN": dsn} if dsn else {})
        result = subprocess.run(["bash", str(WRAPPER), *args], env=env, stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT, text=True)
        # A checker run that checks only accepted-migration records is not the mode under test.
        calls = [line for line in self.calls.read_text().splitlines() if not line.startswith("--records")]
        return result.returncode, result.stdout, calls

    def assert_no_verdict(self, out, reason):
        """The wrapper refused: one no-verdict line names the reason, and one ::error:: annotation repeats it."""
        lines = [line for line in out.splitlines() if line.startswith(NO_VERDICT)]
        self.assertEqual(1, len(lines), out)
        self.assertIn(reason, lines[0])
        self.assertEqual([f"::error::{lines[0]}"], [line for line in out.splitlines() if "::error::" in line], out)

    def migration(self):
        return self.repo.commit({"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})

    def test_static_checks_the_new_migrations_without_postgresql(self):
        head = self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(0, status, out)
        self.assertEqual([f"--static refs/tags/legion-v1.0.0 {head}"], calls)

    def test_static_refuses_a_candidate_that_fails_the_release_record_check(self):
        self.repo.git("rm", "-q", MIGRATION)
        head = self.repo.commit({})
        self.env["RELEASE_RECORDS_STATUS"] = "7"
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(7, status, out)
        self.assertNotIn(NO_VERDICT, out)
        self.assertEqual([], calls)

    def test_static_fails_with_the_checker(self):
        head = self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", head, status=1)
        self.assertNotEqual(0, status, out)
        self.assertNotIn(NO_VERDICT, out)
        self.assertEqual([f"--static refs/tags/legion-v1.0.0 {head}"], calls)

    def test_static_with_no_new_migration_runs_no_check(self):
        head = self.repo.commit({"README.md": "changed\n"})
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(0, status, out)
        self.assertIn("No new daemon migrations", out)
        self.assertEqual([], calls)

    def test_static_refuses_a_merge_without_the_release(self):
        self.repo.git("checkout", "-q", "--orphan", "other")
        head = self.repo.commit({"README.md": "other\n"})
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(1, status, out)
        self.assert_no_verdict(out, "does not contain the published daemon release legion-v1.0.0")
        self.assertNotIn("rollback_target", out)
        self.assertEqual([], calls)

    def test_static_refuses_a_reserved_tag(self):
        head = self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", head, "legion-v1.0.1")
        self.assertNotEqual(0, status, out)
        self.assertEqual([], calls)

    def test_a_previous_commit_is_replayed_as_the_release_before(self):
        previous = self.repo.git("rev-parse", "HEAD")
        head = self.migration()
        status, out, calls = self.wrapper("--previous-commit", previous, head, dsn="postgres://replay.invalid/unused")
        self.assertEqual(0, status, out)
        self.assertEqual([f"--replay {previous} {head}"], calls)
        status, out, calls = self.wrapper("--previous-commit", previous, head, status=1, dsn="postgres://replay.invalid/unused")
        self.assertNotEqual(0, status, out)
        self.assertNotIn(NO_VERDICT, out)

    def test_a_previous_commit_without_an_added_migration_fails_the_replay(self):
        previous = self.repo.git("rev-parse", "HEAD")
        head = self.repo.commit({"README.md": "changed\n"})
        status, out, calls = self.wrapper("--previous-commit", previous, head, dsn="postgres://replay.invalid/unused")
        self.assertEqual(1, status, out)
        self.assert_no_verdict(out, "No new daemon migrations")
        self.assertEqual([], calls)

    def test_a_previous_commit_must_be_a_full_ancestor(self):
        previous = self.repo.git("rev-parse", "HEAD")
        head = self.migration()
        for args, message in (((previous[:12], head), "[[ $# -eq 2 && $previous_ref =~"),
                              ((head, previous), "does not contain the previous commit")):
            with self.subTest(args=args):
                if args[1] != self.repo.git("rev-parse", "HEAD"):
                    self.repo.git("checkout", "-q", "--detach", args[1])
                status, out, calls = self.wrapper("--previous-commit", *args, dsn="postgres://replay.invalid/unused")
                self.assertNotEqual(0, status, out)
                self.assert_no_verdict(out, message)
                self.assertEqual([], calls)

    def test_the_candidate_must_be_the_checkout(self):
        previous = self.repo.git("rev-parse", "HEAD")
        self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", previous)
        self.assertEqual(1, status, out)
        self.assert_no_verdict(out, "did not receive the selected image commit")
        self.assertEqual([], calls)



# A Go workspace in the daemon's layout, whose packages import only the standard library, so go lists
# and dry-runs its builds without a network. The checker's replayPackages are store and record; the
# checker imports pg and migrations, as store does, and pgdump, which nothing else imports. TESTPG holds
# only testdb, with no Go file above it.
DAEMON_MODULE = "github.com/sjawhar/legion/daemon"
CLOSURE_CHECKER = "packages/daemon/cmd/migration-rollback-check/"
REPLAY_GO = CLOSURE_CHECKER + "replay.go"
CHECKER_BUILD = CLOSURE_CHECKER + "BUILD.bazel"
CLOSURE_MAIN = CLOSURE_CHECKER + "main.go"
GO_MOD_PATH = "packages/daemon/go.mod"
STORE = "packages/daemon/internal/store/"
RECORD = "packages/daemon/internal/record/"
# A record test that reads a file in each form of path plan takes, from record's directory, where it runs.
READS_TEST = r'''package record

import (
	"os"
	"path/filepath"
	"testing"
)

var cwFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

// A regular expression, not a path. Its class holds a slash, so as a pattern of Glob its first element is
// malformed, and Glob matches nothing with it (the round-5 recount of Reviewer19718's R4-L2).
var sessionName = "^[^/]+/[^/]+$"

func TestReads(t *testing.T) {
	for _, path := range []string{
		filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"),
		filepath.Join(cwFixtures, "closed"+".json"),
		"../../../contracts/notes/one.txt",
		`../../../contracts/raw.json`,
		"..\x2f..\u002f..\057contracts/escaped.json",
		filepath.Join(
			"..", "..", // up to packages/daemon
			"..", /* packages */ "envoy", "text", "testdata", "cases.json"),
		// Reviewer19718's n2 of round 3: Join drops an empty element, a comment can stand before its (,
		// and go drops a carriage return in a raw literal.
		filepath.Join("", "..", "..", "..", "contracts", "empty-first.json"),
		filepath.Join /* the contracts */ ("..", "..", "..", "contracts", "commented.json"),
		`../../../contracts/<CR>bare.json`,
		// Reviewer19718's R4-L2 of round 4: a literal path that holds a pattern character.
		"../[v1]/x.json",
	} {
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{
		filepath.Join("..", "..", "..", "contracts", "globbed", "*.json"),
		"../../../contracts/patterns/?.txt",
		// Reviewer19718's R4-L2 of round 4: a pattern whose directory is above the package's.
		"../../../*.json",
	} {
		if matches, err := filepath.Glob(pattern); err != nil || matches == nil {
			t.Fatal(pattern, err)
		}
	}
}
'''.replace("<CR>", "\r")
# A program that prints, as JSON, the paths filepath.Glob matches for each pattern it is given, from the
# directory its first argument names; none for a malformed pattern, where Glob matches nothing.
GLOB_PROGRAM = """package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

func main() {
	if err := os.Chdir(os.Args[1]); err != nil {
		panic(err)
	}
	globbed := [][]string{}
	for _, pattern := range os.Args[2:] {
		matches, err := filepath.Glob(pattern)
		if err != nil || matches == nil {
			matches = []string{}
		}
		globbed = append(globbed, matches)
	}
	if err := json.NewEncoder(os.Stdout).Encode(globbed); err != nil {
		panic(err)
	}
}
"""
# Non-test code of testdb that returns the path of a file of its own testdata, from its own directory.
SEED_SOURCE = """package testdb

import (
	"path/filepath"
	"runtime"
)

func seedPath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata", "seed.sql")
}
"""
PG = "packages/daemon/internal/platform/pg/"
PGDUMP = "packages/daemon/internal/platform/pgdump/dump.go"
UNRELATED = "packages/daemon/internal/unrelated/unrelated.go"
REPLAY_SOURCE = f"""package main

import "fmt"

const replayModule = "{DAEMON_MODULE}/"

var replayPackages = []string{{
\treplayModule + "internal/store",
\treplayModule + "internal/record",
}}

// replayed reads the list in each form the checker reads it.
func replayed() []error {{
\tproblems := make([]error, 0, len(replayPackages))
\tfor i, pkg := range replayPackages {{
\t\tproblems = append(problems, fmt.Errorf("run replay tests in %s: %s", replayPackages[i], pkg))
\t}}
\treturn problems
}}
"""
CHECKER_BUILD_SOURCE = """load("//bazel/go:defs.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "migration-rollback-check_lib",
    srcs = ["main.go", "replay.go"],
    importpath = "github.com/sjawhar/legion/daemon/cmd/migration-rollback-check",
    deps = [
        "//packages/daemon/internal/platform/pg",
        "//packages/daemon/internal/store/migrations",
        "@org_golang_google_protobuf//reflect/protoreflect",
    ],
)

go_binary(
    name = "migration-rollback-check",
    embed = [":migration-rollback-check_lib"],
)

go_test(
    name = "migration-rollback-check_test",
    srcs = ["rollback_test.go"],
    embed = [":migration-rollback-check_lib"],
    deps = ["//packages/daemon/internal/checkertest"],
)
"""
GO_TREE = {
    "README.md": "readme\n",
    "go.work": "go 1.24\n\nuse ./packages/daemon\n",
    GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n",
    CLOSURE_MAIN: f'package main\n\nimport (\n\t"{DAEMON_MODULE}/internal/platform/pg"\n\t"{DAEMON_MODULE}/internal/platform/pgdump"\n'
                  f'\t"{DAEMON_MODULE}/internal/store/migrations"\n)\n\n'
                  'const daemon = "packages/daemon"\n\nfunc main() { pg.Open(daemon); pgdump.Dump(); migrations.All() }\n',
    PGDUMP: "package pgdump\n\nfunc Dump() {}\n",
    REPLAY_GO: REPLAY_SOURCE,
    CHECKER_BUILD: CHECKER_BUILD_SOURCE,
    CLOSURE_CHECKER + "rollback_test.go": f'package main\n\nimport _ "{DAEMON_MODULE}/internal/checkertest"\n',
    "packages/daemon/internal/checkertest/checkertest.go": "package checkertest\n",
    PG + "open.go": "package pg\n\nfunc Open(dsn string) {}\n",
    PG + "migrate.go": "package pg\n\nfunc Migrate() {}\n",
    PG + "tx.go": "package pg\n\nfunc begin() {}\n",
    PG + "pg_test.go": 'package pg\n\nimport "testing"\n\nfunc TestOpen(t *testing.T) { Open("") }\n',
    PG + "BUILD.bazel": 'go_library(name = "pg", srcs = ["migrate.go", "open.go", "tx.go"])\n',
    STORE + "migrations/migrations.go": 'package migrations\n\nimport "embed"\n\n//go:embed *.sql\nvar files embed.FS\n\nfunc All() embed.FS { return files }\n',
    MIGRATION: "alter table claims add column boot_relaunch_owed boolean not null default false;\n",
    STORE + "store.go": f'package store\n\nimport (\n\t"{DAEMON_MODULE}/internal/platform/pg"\n\t"{DAEMON_MODULE}/internal/store/migrations"\n)\n\n'
                        "type Store struct{}\n\nfunc Migrations() { migrations.All() }\n\nfunc (s *Store) Migrate() { Migrations(); pg.Migrate() }\n",
    STORE + "claim_indexes.go": "package store\n\nfunc (s *Store) BuildClaimIndexes() {}\n",
    STORE + "main_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\nvar migratedStoreTemplate testdb.Template\n',
    STORE + "store_test.go": 'package store\n\nimport "testing"\n\nfunc TestMigrateAppliesNothingASecondTime(t *testing.T) {}\n',
    STORE + "BUILD.bazel": 'go_library(name = "store", srcs = ["claim_indexes.go", "store.go"])\n',
    STORE + "testdata/golden.txt": "golden\n",
    "packages/daemon/internal/record/record.go": "package record\n",
    "packages/daemon/internal/record/record_test.go": f'package record\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\nvar template testdb.Template\n',
    "packages/daemon/internal/testpg/testdb/template.go": "package testdb\n\ntype Template struct{}\n",
    "packages/daemon/internal/testpg/testdb/template_test.go": 'package testdb\n\nimport "testing"\n\nfunc TestTemplate(t *testing.T) {}\n',
    UNRELATED: "package unrelated\n\nfunc Unrelated() {}\n",
    "packages/daemon/internal/unrelated/testdata/golden.txt": "golden\n",
}

# A go.sum line in the form go reads: a module, its version and a hash.
SUM_LINE = "golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n"


def go_dry_run(module, *args):
    """The files go's dry run (-n) of `go *args` in module compiles or embeds, as absolute paths."""
    with tempfile.TemporaryDirectory() as out:
        args = [arg.replace("{out}", out) for arg in args]
        result = subprocess.run(["go", *args], cwd=module, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                text=True, env=os.environ | {"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1"})
    if result.returncode:
        raise AssertionError(f"go {' '.join(args)}: {result.stdout[-2000:]}")
    files, here, embedcfg = set(), module, None
    for line in result.stdout.splitlines():
        if embedcfg is not None:
            embedcfg.append(line)
            if line.endswith("}EOF"):
                embedcfg[-1] = line[:-3]
                files.update(json.loads("\n".join(embedcfg))["Files"].values())
                embedcfg = None
        elif line.startswith("cd "):
            here = line[3:]
        elif re.match(r"cat >\S*/embedcfg << 'EOF'", line):
            embedcfg = []
        elif line.split(" ", 1)[0].endswith("/compile"):
            files.update(os.path.normpath(os.path.join(here, word)) for word in line.split() if word.endswith(".go"))
    return files


class GoTextTest(unittest.TestCase):
    """plan's reading of Go text, which needs no go."""

    def named_paths(self, source, seconds=30):
        """named_paths of source, in a child process that may take at most seconds."""
        code = ("import importlib.util, json, sys\n"
                "spec = importlib.util.spec_from_file_location('rollback', sys.argv[1])\n"
                "rollback = importlib.util.module_from_spec(spec)\n"
                "spec.loader.exec_module(rollback)\n"
                "print(json.dumps(sorted(rollback.named_paths(sys.stdin.read()))))\n")
        try:
            result = subprocess.run([sys.executable, "-I", "-c", code, str(SCRIPT)], input=source, text=True,
                                    stdout=subprocess.PIPE, check=True, timeout=seconds)
        except subprocess.TimeoutExpired:
            self.fail(f"named_paths took more than {seconds} s on {source[:60]!r}")
        return set(json.loads(result.stdout))

    def test_comments_before_a_missing_token_take_linear_time(self):
        # Reviewer19718's R4-L3 of round 4: with no ( or string after them, n adjacent comments took time 2^n
        # (0.58 s for 21 on its machine), in the plan job's own process, where CLOSURE_SECONDS bounds nothing.
        comments = " /**/" * 40
        for case, source, want in (
                ("after a Join", f"x := strings.Join{comments}\n", set()),
                ("in a Join's arguments", f"x := filepath.Join({comments} y)\n", set()),
                # Control: with the ( and the strings there, the same comments lead to the Join's path.
                ("control: a Join after them", f'x := filepath.Join{comments}("a",{comments} "b")\n', {"a", "b", "a/b"})):
            with self.subTest(case=case):
                self.assertEqual(want, self.named_paths(source))

    def test_a_join_with_space_or_a_comment_at_its_dot_names_its_path(self):
        # Reviewer19718's n-a of round 4: gofmt never writes these forms, but go compiles them.
        for form, source in (("space around the dot", 'x := filepath . Join("..", "contracts", "f.json")'),
                             ("a comment and a line break after the dot", 'x := filepath./* c */\n\tJoin("..", "contracts", "f.json")'),
                             ("control: gofmt's form", 'x := filepath.Join("..", "contracts", "f.json")')):
            with self.subTest(form=form):
                self.assertIn("../contracts/f.json", rollback.named_paths(source))

    def test_a_class_that_holds_a_slash_names_no_pattern(self):
        # The round-5 recount of Reviewer19718's R4-L2: Glob splits a pattern at each slash, also one in a class,
        # and matches nothing where an element is then malformed, as "^[^" is in the regular expression
        # "^[^/]+$". The script gave such a name as a pattern, and go_match raised ValueError for a changed
        # path, which no caller catches.
        for name in ("^[^/]+$", "../../../contracts/[^/]*.json", "../../../contracts/[/]", "[a/]b"):
            with self.subTest(name=name):
                self.assertIsNone(rollback.named_pattern(name, RECORD.rstrip("/")))
        # Control: the same names with another character for the slash are patterns.
        for name in ("^[^x]+$", "../../../contracts/[^x]*.json", "../../../contracts/[x]", "[ax]b"):
            with self.subTest(name=name):
                self.assertIsNotNone(rollback.named_pattern(name, RECORD.rstrip("/")))

    def test_a_malformed_part_after_a_star_names_no_pattern(self):
        # Reviewer19718's r5-n1 of round 5: filepath.Match stops at the first part that fails to match, so a
        # go_match without path.Match's check of the rest passes "a*[" to named_pattern's go_match(element, ""),
        # and raises ValueError for a changed path such as "ab". Glob matches no file with such an element.
        for name in ("a*[", "a*[]", "a*\\", "../x/a*["):
            with self.subTest(name=name):
                self.assertIsNone(rollback.named_pattern(name, RECORD.rstrip("/")))
        # Control: the same names with the malformed part completed are patterns.
        for name in ("a*[b]", "a*[^b]", "a*\\*", "../x/a*[b]"):
            with self.subTest(name=name):
                self.assertIsNotNone(rollback.named_pattern(name, RECORD.rstrip("/")))

    def test_the_escapes_go_reads_in_a_string_literal_decode_as_go_decodes_them(self):
        # Control for the escapes plan refuses (ReplayClosureTest): the value of each escape the Go
        # specification gives a string literal (String literals), and of the highest byte and code point.
        for literal, want in (('"\\a\\b\\f\\n\\r\\t\\v\\\\\\""', '\a\b\f\n\r\t\v\\"'), ('"\\101\\x41\\u0041\\U00000041"', "AAAA"),
                              ('"\\u00e9\\xc3\\xa9"', "éé"), ('"\\377"', "\udcff"), ('"\\U0010FFFF"', "\U0010ffff"),
                              ('"\\uE000"', "\ue000"), ("`a\\q\r\n`", "a\\q\n")):
            with self.subTest(literal=literal):
                self.assertEqual(want, rollback.go_string(literal))


class ReplayClosureTest(unittest.TestCase):
    """plan selects the template replay by the Go closure of what the replay builds. The expected
    selection comes from the fixture's Go side: what go's dry run of the replay's build compiles, or a
    fixture edit that makes a replayed test reach a file; never from the script's own reading."""

    @classmethod
    def setUpClass(cls):
        caches = tempfile.TemporaryDirectory()
        cls.addClassCleanup(caches.cleanup)
        cls.caches = Path(caches.name)

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        root = Path(scratch.name, "repository")
        root.mkdir()
        self.repo = Repository(str(root))
        cwd = os.getcwd()
        os.chdir(root)
        self.addCleanup(os.chdir, cwd)
        caches = self.caches
        go_env = {"GOCACHE": str(caches / "build"), "GOMODCACHE": str(caches / "mod"), "GOPATH": str(caches),
                  "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOWORK": ""}
        patcher = patch.dict(os.environ, go_env)
        patcher.start()
        self.addCleanup(patcher.stop)
        self.real_go = shutil.which("go")
        self.assertIsNotNone(self.real_go, "these tests need go on PATH")
        self.base = self.repo.commit(GO_TREE, "base")
        self.scratch = scratch.name

    def templates(self, base, files=None, removed=()):
        """The merge of base and the change (files written, removed deleted): whether plan selects the
        template replay, and its reasons. plan must not select the migration jobs."""
        self.repo.git("checkout", "-q", "--detach", base)
        for path in removed:
            self.repo.git("rm", "-q", "-r", path)
        merge = self.repo.commit(files or {}, "later")
        migrations, templates, reasons = rollback.plan(base, merge)
        self.assertFalse(migrations, reasons)
        return templates, reasons

    def tree_edit(self, files, removed=()):
        """A new base: the fixture with an earlier change merged."""
        self.repo.git("checkout", "-q", "--detach", self.base)
        for path in removed:
            self.repo.git("rm", "-q", "-r", path)
        return self.repo.commit(files, "earlier")

    def assertSelects(self, base, files=None, removed=()):
        templates, reasons = self.templates(base, files, removed)
        self.assertTrue(templates, reasons)
        return reasons

    def assertSelectsNothing(self, base, files=None, removed=()):
        templates, reasons = self.templates(base, files, removed)
        self.assertFalse(templates, reasons)

    def replay_build(self, commit):
        """The repository paths that go's dry run of the builds the closure covers compiles or embeds at
        commit: the replay's `go test -c` of replayPackages, and `go build` of TESTPG's packages and of the
        checker, as release-check-daemon-rollback.sh builds it."""
        self.repo.git("checkout", "-q", "--detach", commit)
        root = os.path.realpath(self.repo.root)
        module = os.path.join(root, "packages/daemon")
        built = go_dry_run(module, "test", "-c", "-n", "-o", "{out}", "./internal/store", "./internal/record")
        built |= go_dry_run(module, "build", "-n", "./internal/testpg/...")
        built |= go_dry_run(module, "build", "-n", "-o", "{out}/checker", "./cmd/migration-rollback-check")
        return {os.path.relpath(path, root) for path in built if path.startswith(root + os.sep)}

    # Gaps found in #18617's lists (StalledPass18617, items 1, 3 and 4); each selected nothing at c860fe19.

    def test_renaming_a_test_the_replay_names_selects_the_template_replay(self):
        test = GO_TREE[STORE + "store_test.go"]
        self.assertSelects(self.base, {STORE + "store_test.go": test.replace("ASecondTime", "Twice")})

    def test_a_function_moved_out_of_its_file_and_changed_later_selects_the_template_replay(self):
        moved = self.tree_edit({
            STORE + "store.go": GO_TREE[STORE + "store.go"].replace("func Migrations() { migrations.All() }\n\n", ""),
            STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\n'
                                         "func Migrations() { migrations.All() }\n",
        })
        self.assertSelects(moved, {STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\n'
                                                                "func Migrations() { _ = migrations.All() }\n"})

    def test_code_the_template_setup_and_the_applier_call_selects_the_template_replay(self):
        for path, text in ((STORE + "claim_indexes.go", "package store\n\nfunc (s *Store) BuildClaimIndexes() { _ = 1 }\n"),
                           (PG + "tx.go", "package pg\n\nfunc begin() { _ = 1 }\n")):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: text})

    def test_a_template_made_through_an_alias_in_another_file_selects_the_template_replay(self):
        aliased = self.tree_edit({STORE + "helpers_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\n'
                                                             "type storeTemplate = testdb.Template\n"})
        self.assertSelects(aliased, {STORE + "claims_test.go": "package store\n\nvar stoppedAt storeTemplate\n"})

    # Terms of the ruling: test-only dependencies, the base's closure, and failed discovery.

    def test_a_helper_package_only_a_replayed_test_imports_selects_the_template_replay(self):
        helper = "packages/daemon/internal/storehelp/storehelp.go"
        used = self.tree_edit({helper: "package storehelp\n\nfunc Seed() {}\n",
                               STORE + "seed_test.go": f'package store_test\n\nimport "{DAEMON_MODULE}/internal/storehelp"\n\n'
                                                       "var _ = storehelp.Seed\n"})
        self.assertSelects(used, {helper: "package storehelp\n\nfunc Seed() { _ = 1 }\n"})
        # Control: before a replayed test imports it, the same package selects nothing.
        self.assertSelectsNothing(self.base, {helper: "package storehelp\n\nfunc Seed() { _ = 1 }\n"})

    def test_a_file_deleted_from_the_base_closure_selects_the_template_replay(self):
        # TESTPG's extra package reaches a helper; the merge deletes both, so the merge's closure holds neither.
        helper = "packages/daemon/internal/extrahelp/extrahelp.go"
        extra = "packages/daemon/internal/testpg/extra/extra.go"
        held = self.tree_edit({helper: "package extrahelp\n\nfunc Help() {}\n",
                               extra: f'package extra\n\nimport "{DAEMON_MODULE}/internal/extrahelp"\n\nvar _ = extrahelp.Help\n'})
        reasons = self.assertSelects(held, removed=[extra, helper])
        self.assertIn(helper, reasons[-1])
        # go's side: the base's builds compile the helper, and the merge's compile no file of either package.
        merge = self.repo.git("rev-parse", "HEAD")
        self.assertIn(helper, self.replay_build(held))
        built = self.replay_build(merge)
        for directory in (posixpath.dirname(extra), posixpath.dirname(helper)):
            self.assertFalse([path for path in built if posixpath.dirname(path) == directory], directory)

    def test_a_file_renamed_out_of_the_closure_selects_the_template_replay(self):
        # git's rename detection would name only the new path, which no closure holds.
        body = "".join(f"func claimAgent{n}() int {{ return {n} }}\n\n" for n in range(12))
        held = self.tree_edit({STORE + "claim_agent.go": "package store\n\n" + body})
        reasons = self.assertSelects(held, {"packages/daemon/internal/unrelated/claim_agent.go": "package unrelated\n\n" + body},
                                     removed=[STORE + "claim_agent.go"])
        self.assertIn(f"changes: {STORE}claim_agent.go", reasons[-1])
        # Control: git sees the change as a rename.
        self.assertEqual("R", self.repo.git("diff", "--name-status", "-M", held, "HEAD")[0])

    def test_a_closure_go_cannot_list_runs_the_template_replay(self):
        later = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        # Control: with a closure go can list, the same change selects nothing, also when the checker reads
        # replayPackages in each form of a read that plan takes.
        self.assertSelectsNothing(self.base, later)
        reads = ('if replayPackages[0] == "x" { y := 1; _ = y }; x := replayPackages[0]; _ = x; '
                 'for i := 0; replayPackages[i] != ""; i++ { }; seen := map[string]bool{}; seen[replayPackages[0]] = true; '
                 'f := func(string, func()) {}; f(replayPackages[0], func() { x = "" }); '
                 '_ = []string{replayPackages[0]} // replayPackages = nil\n\tfmt.Println("replayPackages = nil")\n'
                 '\tz := replayPackages[0]\n\t_ = z\n'
                 # Reviewer19718's read of R3-L2, round 3: the element in an if's header, then an else.
                 '\tif replayPackages[0] != "" { } else if x := len("x"); x > 0 { }\n'
                 # Reviewer19718's R4-L1 of round 4: daemon and replayModule as operands, and an index of an
                 # element.
                 '\t_ = daemon + replayModule; _ = map[string]int{daemon: 1}; _ = daemon[0]; _ = len(daemon)\n'
                 '\t_ = []string{daemon, replayModule}; _ = replayPackages[0][1:]\n'
                 '\tswitch daemon {\n\tcase replayModule:\n\t}\n')
        # A method declared as len shadows no builtin: a call of it is x.len(...), which plan refuses.
        method = "\ntype lenT struct{}\n\nfunc (lenT) len(s []string) int { return len(s) }\n"
        with self.subTest(case="control: each form of a read"):
            self.assertSelectsNothing(self.tree_edit({CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\nfunc init() {{ {reads} }}\n" + method}), later)
        broken = {
            "a go.mod go cannot read": {GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire (\n"},
            "replayPackages from a function": {REPLAY_GO: f'package main\n\nconst replayModule = "{DAEMON_MODULE}/"\n\n'
                                                          'var replayPackages = packages()\n\nfunc packages() []string { return nil }\n'},
            "replayPackages set again in another file": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + '\nfunc init() { replayPackages = append(replayPackages, "x") }\n'},
            **{f"replayPackages changed by {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\nfunc init() {{ {statement} }}\n"}
               for form, statement in (("an assignment of two values", 'replayPackages, _ = append(replayPackages, "x"), 0'),
                                       ("an element in an assignment of two", 'replayPackages[0], _ = "x", 0'),
                                       ("a copy into it", 'copy(replayPackages, []string{"x"})'),
                                       ("its address", 'p := &replayPackages; *p = nil'),
                                       ("an element's address", 'p := &replayPackages[0]; *p = "x"'),
                                       ("a slice of it", 's := replayPackages[:1]; s[0] = "x"'),
                                       ("a call that takes it whole", 'fill(replayPackages)'),
                                       # Reviewer19718's R2-L1 of round 2, and its deep review's forms.
                                       ("a parenthesized element", '(replayPackages[0]) = "x"'),
                                       ("the address of a parenthesized element", 'p := &(replayPackages[0]); *p = "x"'),
                                       ("an element, a comment and an assignment", 'replayPackages[0] /* c */ = "x"'),
                                       ("an element beside an index with a call", 'm := map[string]string{}; replayPackages[0], m[f()] = "x", "y"'),
                                       ("an if statement's assignment", 'var ok bool; if replayPackages[0], ok = os.LookupEnv("X"); ok { }'),
                                       ("a range clause's assignment", 'm := map[string]int{}; for replayPackages[0], _ = range m { }'),
                                       ("a select case's assignment", 'var ok bool; ch := make(chan string); select { case replayPackages[0], ok = <-ch: }'),
                                       ("a labeled assignment", 'var x int; L: replayPackages[0], x = "x", 1; goto L'),
                                       ("an assignment over two lines", 'var x int; replayPackages[0],\n\t\tx = "x", 1'),
                                       ("an assignment with an operator", 'replayPackages[0] += "x"'),
                                       # Reviewer19718's R3-L2 of round 3.
                                       ("a parenthesized element beside another assignment",
                                        'm := map[string]string{}; (replayPackages[0]), m["key"] = "x", "y"'))},
            # Reviewer19718's R3-L1 of round 3: another declaration of replayPackages, or a len that is not
            # the builtin, where the checker reads the list.
            **{f"replayPackages read through {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\n{text}\n"}
               for form, text in (("a local variable", 'func init() { var replayPackages = []string{"x"}; for _, p := range replayPackages { _ = p } }'),
                                  ("a parameter", "func use(replayPackages []string) int { return len(replayPackages) }"),
                                  ("a named result", "func use() (replayPackages []string) { return }"),
                                  ("a method named len", "type t struct{}\n\nfunc (t) len([]string) int { return 0 }\n\n"
                                                         "func init() { _ = t{}.len(replayPackages) }"),
                                  ("a function named len", 'func len(s []string) int { s[0] = "x"; return 0 }'),
                                  ("a variable named len", 'func init() { len := func(s []string) int { s[0] = "x"; return 0 }; _ = len(replayPackages) }'))},
            # Reviewer19718's R4-L1 of round 4, and forms of the same kind: another declaration of len,
            # replayPackages, daemon or replayModule that the round-4 reader took for a read.
            **{f"{name} declared as {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\n{text}\n"}
               for name, form, text in (
                   ("len", "a variable of a parenthesized type",
                    'func init() {\n\tvar len (func([]string) int) = func(s []string) int { s[0] = "x"; return 0 }\n\t_ = len(replayPackages)\n}'),
                   ("len", "a variable in a group",
                    'func init() {\n\tvar (\n\t\tlen (func([]string) int) = func(s []string) int { s[0] = "x"; return 0 }\n\t)\n\t_ = len(replayPackages)\n}'),
                   ("len", "a parameter of a parenthesized type", "func use(len (func([]string) int)) int { return len(replayPackages) }"),
                   ("replayPackages", "an array parameter", "func use(replayPackages [2]string) string { return replayPackages[0] }"),
                   ("replayPackages", "an array of arrays parameter", "func use(replayPackages [2][3]string) string { return replayPackages[0][1] }"),
                   ("replayPackages", "an array named result",
                    "func use() (replayPackages [1]string) {\n\tfor _, p := range replayPackages {\n\t\t_ = p\n\t}\n\treturn\n}"),
                   ("replayPackages", "an array in a group",
                    'func init() {\n\tvar (\n\t\treplayPackages [2]string = [2]string{"a", "b"}\n\t)\n\tfor _, p := range replayPackages {\n\t\t_ = p\n\t}\n}'),
                   ("daemon", "a local constant", 'func shadow() string { const daemon = "packages/other"; return daemon }'),
                   ("daemon", "a parameter", "func shadow(daemon string) string { return daemon }"),
                   ("daemon", "a parameter before another", "func shadow(daemon, other string) string { return daemon + other }"),
                   ("daemon", "a short variable", 'func shadow() string {\n\tdaemon := "packages/other"\n\treturn daemon\n}'),
                   ("daemon", "a variable in a group", 'func shadow() string {\n\tvar (\n\t\tother, daemon = "a", "b"\n\t)\n\treturn other + daemon\n}'),
                   ("daemon", "a named result", "func shadow() (daemon string) { return }"),
                   ("daemon", "a range variable", 'func shadow() {\n\tfor _, daemon := range []string{"x"} {\n\t\t_ = daemon\n\t}\n}'),
                   ("daemon", "a type parameter", "func shadow[daemon any]() {}"),
                   ("replayModule", "a local constant", 'func shadow() string { const replayModule = "x/"; return replayModule }'),
                   ("replayModule", "a function literal's parameter", "var shadow = func(replayModule string) string { return replayModule }"))},
            "a replayed package that is gone": {REPLAY_GO: REPLAY_SOURCE.replace('"internal/record"', '"internal/gone"')},
            # go parses the package clause and imports of each test file of a package it loads, also of one
            # whose tests the replay does not build (Reviewer19718's R2-L3 of round 2).
            "a test file the replay does not build with another package clause": {
                PG + "pg_test.go": GO_TREE[PG + "pg_test.go"].replace("package pg", "package wrong")},
            "no daemon directory": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN].replace("const daemon", "var daemon")},
            # go list reads a file only up to its imports. It keeps the Dir of a package whose import block
            # does not parse, and sets its Error and Incomplete.
            "a closure package whose import block does not parse": {PG + "tx.go": 'package pg\n\nimport (\n\t"fmt"\n\nfunc begin() {}\n'},
            # Reviewer19718's n1 of round 3: go list reads a file only up to its imports, and go refuses these
            # escapes when it compiles.
            **{f"a string literal with {form}": {STORE + "escape.go": f'package store\n\nvar escaped = "{escape}"\n'}
               for form, escape in (("an octal escape above 255", "\\400"), ("an escape of no code point", "\\U00110000"),
                                    ("an escape of a surrogate half", "\\uD800"),
                                    # Reviewer19718's n-b of round 4: escapes a string literal may not hold.
                                    ("an unknown escape", "\\q"), ("a hex escape of one digit", "\\x1"),
                                    ("a quote escape of a rune literal", "\\'"))},
        }
        for case, files in broken.items():
            with self.subTest(case=case):
                reasons = self.assertSelects(self.tree_edit(files), later)
                self.assertIn("is unknown, so it runs", reasons[-1])

    def test_the_replayed_packages_come_from_the_checker_s_code_not_a_comment(self):
        # Reviewer19718's R3-L1 of round 3: a block comment holds a declaration in gofmt's form that names
        # record alone; the code declares store and record on one line. So a change to store selects.
        declared = 'var replayPackages = []string{\n\treplayModule + "internal/store",\n\treplayModule + "internal/record",\n}\n'
        self.assertIn(declared, REPLAY_SOURCE)
        commented = '/*\nvar replayPackages = []string{\n\treplayModule + "internal/record",\n}\n*/\n\n'
        change = {STORE + "claim_indexes.go": "package store\n\nfunc (s *Store) BuildClaimIndexes() { _ = 1 }\n"}
        both = REPLAY_SOURCE.replace(declared, commented + 'var replayPackages = []string{replayModule + "internal/store", replayModule + "internal/record"}\n')
        reasons = self.assertSelects(self.tree_edit({REPLAY_GO: both}), change)
        self.assertIn(f"changes: {STORE}claim_indexes.go", reasons[-1])
        # Control: when the code names record alone, the same change selects nothing.
        record = REPLAY_SOURCE.replace(declared, commented + 'var replayPackages = []string{replayModule + "internal/record"}\n')
        self.assertSelectsNothing(self.tree_edit({REPLAY_GO: record}), change)

    def test_a_package_only_a_file_go_cannot_parse_imports_runs_the_template_replay(self):
        # Tester19718's case C4g: go keeps the Dir of store, whose unchanged file's import block does not
        # parse, so only Incomplete shows that go could not read that file's import of zzq, the package the
        # merge changes.
        zzq = "packages/daemon/internal/zzq/q.go"
        broken = self.tree_edit({zzq: "package zzq\n\nfunc Q() {}\n",
                                 STORE + "zzq.go": f'package store\n\nimport (\n\t"{DAEMON_MODULE}/internal/zzq"\n\nvar _ = zzq.Q\n'})
        reasons = self.assertSelects(broken, {zzq: "package zzq\n\nfunc Q() { _ = 1 }\n"})
        self.assertIn("is unknown, so it runs", reasons[-1])
        self.assertIn("cannot load", reasons[-1])

    def fake_go(self):
        """The environment that puts FAKE_GO before the real go on PATH."""
        tools = Path(self.scratch, "tools")
        if not tools.exists():
            tools.mkdir()
            fake = tools / "go"
            fake.write_text(f"#!{sys.executable} -I\n" + FAKE_GO)
            fake.chmod(0o755)
        return patch.dict(os.environ, {"PATH": f"{tools}{os.pathsep}{os.environ['PATH']}", "REAL_GO": self.real_go})

    def test_go_list_output_that_is_not_all_of_it_runs_the_template_replay(self):
        later = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        with self.fake_go():
            for mode in ("real", "truncated", "record dropped", "dependency dropped", "empty", "failed"):
                with self.subTest(mode=mode), patch.dict(os.environ, {"FAKE_GO": mode}):
                    if mode == "real":
                        # Control: the stand-in passes go's output through unchanged.
                        self.assertSelectsNothing(self.base, later)
                    else:
                        reasons = self.assertSelects(self.base, later)
                        self.assertIn("is unknown, so it runs", reasons[-1])

    def test_go_s_error_text_stays_on_one_line(self):
        # A line of go's error that starts with :: would be a command to GitHub Actions.
        with self.fake_go(), patch.dict(os.environ, {"FAKE_GO": "failed with a command"}):
            reasons = self.assertSelects(self.base, {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"})
        self.assertIn("\\n::error::planted", reasons[-1])
        self.assertNotIn("\n", "".join(reasons))

    def test_a_path_with_a_line_break_stays_on_one_line(self):
        # Reviewer19718's R2-n2 of round 2: git diff -z names a path with a line break whole, and each
        # reason that names it is printed.
        planted = "a\n::error::planted.txt"
        reasons = self.assertSelects(self.base, {STORE + "testdata/" + planted: "golden\n"})
        self.assertIn("changes: " + STORE + "testdata/a\\n::error::planted.txt", reasons[-1])
        self.assertNotIn("\n", "".join(reasons))
        # The reasons for a change to the check and to migrations too.
        self.repo.git("checkout", "-q", "--detach", self.base)
        merge = self.repo.commit({CLOSURE_CHECKER + planted: "x\n", rollback.MIGRATIONS + planted: "x\n"}, "later")
        migrations, templates, reasons = rollback.plan(self.base, merge)
        self.assertEqual((True, True, 2), (migrations, templates, len(reasons)), reasons)
        self.assertNotIn("\n", "".join(reasons))

    # Controls: what the closure does not hold selects nothing, and an import brings a package in.

    def test_a_closure_that_outlasts_its_limit_runs_the_template_replay(self):
        change = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        self.assertSelectsNothing(self.base, change)
        with patch.object(rollback, "CLOSURE_SECONDS", 0):
            reasons = self.assertSelects(self.base, change)
        self.assertIn("took more than 0 s", reasons[0])

    def test_a_failure_before_go_runs_runs_the_template_replay(self):
        self.repo.git("checkout", "-q", "--detach", self.base)
        merge = self.repo.commit({UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}, "later")
        # Control: with nothing failing, the change selects nothing.
        self.assertEqual((False, []), rollback.replayed_changes(self.base, merge, [UNRELATED]))
        git = rollback.git

        def failing(step):
            def fail(*args, **kwargs):
                if args[0] == step:
                    raise subprocess.CalledProcessError(128, ["git", *args])
                return git(*args, **kwargs)
            return patch.object(rollback, "git", fail)

        failures = {"git ls-tree": failing("ls-tree"), "git hash-object": failing("hash-object"),
                    "no temporary directory": patch.object(tempfile, "tempdir", os.path.join(self.scratch, "gone"))}
        for failure, patcher in failures.items():
            with self.subTest(failure=failure), patcher:
                templates, reasons = rollback.replayed_changes(self.base, merge, [UNRELATED])
                self.assertTrue(templates, reasons)
                self.assertIn("is unknown, so it runs", reasons[-1])

    def test_a_change_outside_the_closure_selects_nothing(self):
        for path, text in ((UNRELATED, "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"),
                           ("packages/daemon/internal/unrelated/testdata/golden.txt", "changed\n"),
                           ("packages/daemon/internal/checkertest/checkertest.go", "package checkertest\n\nvar _ = 1\n"),
                           ("README.md", "changed\n")):
            with self.subTest(path=path):
                self.assertSelectsNothing(self.base, {path: text})

    def test_a_file_a_replayed_test_names_selects_the_template_replay(self):
        # Tester19718's finding: record's tests read packages/contracts/fixtures, where no Go package is, with
        # paths such as filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"). The test
        # below reads each file in one form of path, and so does testdb's code, from the directory where the
        # test runs.
        reads = self.tree_edit({RECORD + "reads_test.go": READS_TEST, "packages/envoy/text/text.go": "package text\n",
                                "packages/daemon/internal/testpg/testdb/seed.go":
                                    'package testdb\n\n// seedFile names a file from the directory of the test that runs.\nconst seedFile = "../../../contracts/seed.sql"\n'})
        named = {
            "a Join of literals": "packages/contracts/fixtures/dedupe-keys.json",
            "a file in a directory that a Join of literals names": "packages/contracts/fixtures/dispatch-results/closed.json",
            "a new file in that directory": "packages/contracts/fixtures/dispatch-results/new.json",
            "one literal": "packages/contracts/notes/one.txt",
            "a raw literal": "packages/contracts/raw.json",
            "a literal with escapes": "packages/contracts/escaped.json",
            "a Join over lines with a comment": "packages/envoy/text/testdata/cases.json",
            "a literal in a package the replay runs no test of": "packages/contracts/seed.sql",
            "a .gitattributes above a named file": "packages/contracts/.gitattributes",
            # Reviewer19718's R3-L3 of round 3 and R4-L2 of round 4: a pattern of filepath.Glob names the paths
            # it matches, element by element as Glob matches them, also where its directory is above the
            # package's; and a literal path names itself, also where it holds a pattern character.
            "a file a pattern of a Join matches": "packages/contracts/globbed/one.json",
            "a file a pattern in one literal matches": "packages/contracts/patterns/a.txt",
            # Reviewer19718's n2 of round 3.
            "a Join whose first element is empty": "packages/contracts/empty-first.json",
            "a Join with a comment before its (": "packages/contracts/commented.json",
            "a raw literal with a carriage return": "packages/contracts/bare.json",
            # Reviewer19718's R4-L2 of round 4.
            "a literal path with a pattern character": "packages/daemon/internal/[v1]/x.json",
            "a file a pattern above the package matches": "packages/payload.json",
            "a file in a directory a pattern matches": "packages/daemon/internal/v/x.json",
            "a .gitattributes in a directory a pattern matches": "packages/daemon/internal/v/.gitattributes",
        }
        for form, path in named.items():
            with self.subTest(form=form):
                reasons = self.assertSelects(reads, {path: "changed\n"})
                self.assertIn(f"changes: {path}", reasons[-1])
                # Control: before the test names it, the same change selects nothing.
                self.assertSelectsNothing(self.base, {path: "changed\n"})
        # Controls: files beside the named ones, which no test names, and one below packages/daemon/internal,
        # the directory above record that the test's ".." names before it joins more.
        for path in ("packages/contracts/fixtures/other.json", "packages/contracts/notes/two.txt",
                     "packages/envoy/text/testdata/other.json", "packages/contracts/other/.gitattributes",
                     "packages/daemon/internal/unrelated/testdata/golden.txt", "packages/contracts/unglobbed/one.json",
                     "packages/payload.txt", "packages/daemon/internal/w/x.json", "packages/daemon/internal/w/.gitattributes"):
            with self.subTest(path=path):
                self.assertSelectsNothing(reads, {path: "changed\n"})

    def test_a_pattern_holds_the_paths_go_s_glob_matches(self):
        # Reviewer19718's R4-L2 of round 4: plan matches a pattern element by element, below the directory
        # that its elements before the first pattern element name, as filepath.Glob does. The expected matches
        # come from Glob itself, which go runs over a tree of files from record's directory, where record's
        # tests run. A file below a matched directory counts, as a file below a named path does.
        files = ["packages/payload.json", "packages/payload.txt", "packages/contracts/a.json", "packages/contracts/b.txt",
                 "packages/contracts/.hidden.json", "packages/contracts/[ab].json", "packages/contracts/star*.json",
                 "packages/contracts/é.json", "packages/contracts/sub/deep.json", "packages/daemon/internal/x.json",
                 "packages/daemon/internal/[v1]/x.json", "packages/daemon/internal/v/x.json", "packages/daemon/internal/1/x.json",
                 "packages/daemon/internal/w/x.json", RECORD + "r.json", "README.md", "docs/a.md", "docs/b.mdx"]
        patterns = ["../../../*.json", "../*.json", "../../../../*.md", "../../../contracts/*.json", "../[v1]/x.json",
                    "../[^v]/x.json", "../../../contracts/?.json", "../../../contracts/*/deep.json", "../../../contracts/\\[ab\\].json",
                    "../../../contracts/star\\*.json", "../../../contracts/[a-c].*", "../../../../docs/*.md*", "*.json", "../../*",
                    # Tester19718's round-4 gap: a pattern element after .. alone.
                    "../*/x.json",
                    # Malformed patterns, elements that no entry of a directory has, and a class that holds a slash,
                    # which Glob splits into two elements, the first malformed: Glob matches nothing.
                    "../../../contracts/[", "../[]]/x.json", "../[v-]/x.json", "../../../contracts/*.json\\",
                    "../../../*/..", "../../../contracts/*/", "../../../contracts/[^/]*.json", "../../../contracts/[/]"]
        tree = Path(self.scratch, "globbed")
        for path in files:
            Path(tree, path).parent.mkdir(parents=True, exist_ok=True)
            Path(tree, path).write_text("globbed\n")
        program = Path(self.scratch, "glob")
        program.mkdir()
        (program / "go.mod").write_text("module glob\n\ngo 1.21\n")
        (program / "main.go").write_text(GLOB_PROGRAM)
        ran = subprocess.run(["go", "run", ".", str(tree / RECORD), *patterns], cwd=program, env=os.environ | {"GOWORK": "off"},
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertEqual(0, ran.returncode, ran.stderr[-2000:])
        globbed = json.loads(ran.stdout)
        # Control: Glob matched something for each of the first 15 patterns, and nothing for the others.
        self.assertEqual([True] * 15 + [False] * 8, [bool(matches) for matches in globbed])
        record = RECORD.rstrip("/")
        for pattern, matches in zip(patterns, globbed):
            matched = {posixpath.normpath(posixpath.join(record, match)) for match in matches}
            want = {path for path in files if any(path == match or path.startswith(match + "/") for match in matched)}
            with self.subTest(pattern=pattern):
                named = rollback.named_pattern(pattern, record)
                self.assertEqual(want, {path for path in files if named and rollback.pattern_holds(path, *named)})

    def test_data_of_a_replayed_package_and_the_files_it_builds_with_select_the_template_replay(self):
        for path, text in ((STORE + "testdata/golden.txt", "changed\n"),
                           (STORE + "fixtures/notes.json", "{}\n"),
                           (GO_MOD_PATH, GO_TREE[GO_MOD_PATH] + "\n// edited\n"),
                           ("go.work", GO_TREE["go.work"] + "\n// edited\n")):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: text})

    def test_a_file_the_replay_s_go_does_not_read_selects_nothing(self):
        # The replay builds the tests of replayPackages only, and go reads no Bazel file.
        built = self.replay_build(self.base)
        self.assertIn(STORE + "store_test.go", built)
        for path in (PG + "pg_test.go", "packages/daemon/internal/testpg/testdb/template_test.go"):
            with self.subTest(path=path):
                self.assertNotIn(path, built)
                self.assertSelectsNothing(self.base, {path: GO_TREE[path] + "\n// edited\n"})
        for path in (STORE + "BUILD.bazel", PG + "BUILD.bazel"):
            with self.subTest(path=path):
                self.assertSelectsNothing(self.base, {path: GO_TREE[path] + "# edited\n"})
        # A file that only pg's tests embed, from a directory of no closure package.
        embedded = PG + "assets/x.sql"
        base = self.tree_edit({PG + "assets/assets.go": "package assets\n", embedded: "select 1;\n",
                               PG + "embed_test.go": 'package pg\n\nimport _ "embed"\n\n//go:embed assets/x.sql\nvar x string\n'})
        with self.subTest(path=embedded):
            self.assertNotIn(embedded, self.replay_build(base))
            self.assertSelectsNothing(base, {embedded: "select 2;\n"})
        # Control: a test file of a replayed package, and a file its tests read, select.
        for path in (STORE + "store_test.go", STORE + "testdata/golden.txt"):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: GO_TREE[path] + "\n// edited\n"})

    def test_a_gitattributes_that_git_archive_reads_for_the_closure_selects_the_template_replay(self):
        # The replay's extractTree and plan's extract write the tree with git archive, which applies the
        # .gitattributes of the directory and each directory above.
        reasons = self.assertSelects(self.base, {".gitattributes": f"{PG}tx.go export-ignore\n"})
        self.assertIn("changes: .gitattributes", reasons[-1])
        archived = subprocess.run(["git", "archive", "HEAD"], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
        with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
            self.assertNotIn(PG + "tx.go", tar.getnames())
        reasons = self.assertSelects(self.base, {STORE + ".gitattributes": "claim_indexes.go export-ignore\n"})
        self.assertIn(f"changes: {STORE}.gitattributes", reasons[-1])
        # Control: a .gitattributes above no closure package.
        self.assertSelectsNothing(self.base, {"packages/daemon/internal/unrelated/.gitattributes": "unrelated.go export-ignore\n"})

    def test_a_gitattributes_below_a_closure_package_selects_the_template_replay(self):
        # Reviewer19718's cases (R2-M1 of round 2): git archive applies a .gitattributes to its own directory
        # and each one below, so one in store's testdata drops the file store's tests read, and one beside a
        # file pg embeds from another directory rewrites that file. go embeds only from a package's directory
        # and below it, and each file below store counts anyway (Reviewer19718's R3-L3 of round 3), so the
        # embedding package is pg, whose tests the replay does not run.
        with self.subTest(case="store/testdata/.gitattributes"):
            reasons = self.assertSelects(self.base, {STORE + "testdata/.gitattributes": "golden.txt export-ignore\n"})
            self.assertIn(f"changes: {STORE}testdata/.gitattributes", reasons[-1])
            archived = subprocess.run(["git", "archive", "HEAD"], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
            with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
                self.assertNotIn(STORE + "testdata/golden.txt", tar.getnames())
        assets = PG + "assets/"
        outside = {assets + "assets.go": "package assets\n", assets + "schema.sql": "-- $Format:%H$\n"}
        with self.subTest(case="pg/assets/.gitattributes beside an embedded file"):
            embedded = self.tree_edit(outside | {PG + "embed.go": 'package pg\n\nimport _ "embed"\n\n//go:embed assets/schema.sql\nvar schema string\n'})
            self.assertIn(assets + "schema.sql", self.replay_build(embedded))
            reasons = self.assertSelects(embedded, {assets + ".gitattributes": "schema.sql export-subst\n"})
            self.assertIn(f"changes: {assets}.gitattributes", reasons[-1])
        with self.subTest(case="control: the same .gitattributes when nothing embeds the file"):
            self.assertSelectsNothing(self.tree_edit(outside), {assets + ".gitattributes": "schema.sql export-subst\n"})

    # Guards that only a file outside every closure package's directory reaches (Reviewer19718's L1).

    def test_a_file_a_closure_package_embeds_from_another_package_selects_the_template_replay(self):
        # go embeds only from a package's directory and below it. Each file below a replayed package such as
        # store counts without embed detection (Reviewer19718's R3-L3 of round 3), so an embed of store, of its
        # tests or of its external tests tests nothing here, and this test has none (Reviewer19718's n-e of round
        # 4). pg's tests do not run in the replay, and its assets are another package, outside the closure, so
        # only embed detection holds the file that pg embeds from there.
        embed = '\n\nimport _ "embed"\n\n//go:embed assets/schema.sql\nvar schema string\n'
        assets = PG + "assets/"
        base = self.tree_edit({assets + "assets.go": "package assets\n", assets + "schema.sql": "select 1;\n",
                               PG + "embed.go": "package pg" + embed})
        self.assertIn(assets + "schema.sql", self.replay_build(base))
        reasons = self.assertSelects(base, {assets + "schema.sql": "select 2;\n"})
        self.assertIn(f"changes: {assets}schema.sql", reasons[-1])
        # Control: embedded by nothing, the file below pg is in a package outside the closure.
        self.assertSelectsNothing(self.tree_edit({assets + "assets.go": "package assets\n", assets + "schema.sql": "select 1;\n"}),
                                  {assets + "schema.sql": "select 2;\n"})

    def test_the_sums_a_closure_builds_with_select_the_template_replay(self):
        for path in ("packages/daemon/go.sum", "go.work.sum"):
            with self.subTest(path=path):
                reasons = self.assertSelects(self.base, {path: SUM_LINE})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: the go.sum of no module of the workspace.
        self.assertSelectsNothing(self.base, {"packages/other/go.sum": SUM_LINE})

    def test_the_go_mod_of_a_replacement_in_the_tree_selects_the_template_replay(self):
        dep = "example.com/dep"
        replaced = self.tree_edit({
            "go.work": GO_TREE["go.work"] + f"\nreplace {dep} => ./packages/dep\n",
            GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire {dep} v0.0.0\n",
            "packages/dep/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            STORE + "dep.go": f'package store\n\nimport "{dep}/lib"\n\nvar _ = lib.Dep\n',
        })
        self.assertIn("packages/dep/lib/lib.go", self.replay_build(replaced))
        reasons = self.assertSelects(replaced, {"packages/dep/go.mod": f"module {dep}\n\ngo 1.24\n\n// edited\n"})
        self.assertIn("changes: packages/dep/go.mod", reasons[-1])

    def test_a_data_file_in_a_directory_go_ignores_belongs_to_the_package_above(self):
        for ignored in ("testdata", "_fixtures", ".hidden"):
            with self.subTest(ignored=ignored):
                helper, data = f"{STORE}{ignored}/helper.go", f"{STORE}{ignored}/golden.txt"
                base = self.tree_edit({helper: "package helper\n", data: "golden\n"})
                self.assertNotIn(helper, self.replay_build(base))
                reasons = self.assertSelects(base, {data: "changed\n"})
                self.assertIn(f"changes: {data}", reasons[-1])

    def test_testdata_of_a_package_whose_tests_the_replay_does_not_run_selects_nothing(self):
        # Tester19718's nit: a testdata file of pgplan selected, though the replay runs no testpg test. By go's
        # convention only a package's tests read its testdata. In the real tree pgplan's own code embeds
        # testdata/history-claims.sql, so that file still selects (EmbedFiles); this pgplan embeds nothing, and
        # testdata/seq-scan.out stands for a file that only pgplan's tests read (Reviewer19718's n3 of round 3).
        pgplan, testdb = "packages/daemon/internal/testpg/pgplan/", "packages/daemon/internal/testpg/testdb/"
        base = self.tree_edit({pgplan + "plan.go": "package pgplan\n", pgplan + "testdata/seq-scan.out": "Seq Scan\n",
                               pgplan + "include/plan.h": "#define PLAN 1\n", testdb + "testdata/seed.sql": "select 1;\n",
                               testdb + "seed.go": SEED_SOURCE})
        self.assertIn(pgplan + "plan.go", self.replay_build(base))
        for path in (pgplan + "testdata/seq-scan.out", pgplan + "testdata/.gitattributes"):
            with self.subTest(path=path):
                self.assertSelectsNothing(base, {path: "changed\n"})
        # Controls: pgplan's own directory, a directory below it that is not testdata, the testdata of a
        # replayed package, and testdata that testdb's code names from its own directory.
        for path in (pgplan + "plan.go", pgplan + "include/plan.h", pgplan + ".gitattributes", STORE + "testdata/golden.txt",
                     testdb + "testdata/seed.sql"):
            with self.subTest(path=path):
                reasons = self.assertSelects(base, {path: "package pgplan\n\nvar _ = 1\n" if path.endswith(".go") else "changed\n"})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: as in the real tree, a testdata file that pgplan's own code embeds selects.
        embeds = self.tree_edit({pgplan + "plan.go": "package pgplan\n", pgplan + "testdata/history-claims.sql": "select 1;\n",
                                 pgplan + "fixture.go": 'package pgplan\n\nimport _ "embed"\n\n//go:embed testdata/history-claims.sql\nvar historyClaims string\n'})
        self.assertIn(pgplan + "testdata/history-claims.sql", self.replay_build(embeds))
        reasons = self.assertSelects(embeds, {pgplan + "testdata/history-claims.sql": "select 2;\n"})
        self.assertIn(f"changes: {pgplan}testdata/history-claims.sql", reasons[-1])

    def test_a_file_in_a_package_below_a_replayed_package_selects_the_template_replay(self):
        # Reviewer19718's R3-L3 of round 3: a replayed test runs in its package's directory and can read each
        # file below it, also in a package there that no build of the closure compiles.
        gen, beside = STORE + "internal/gen/", "packages/daemon/internal/gen/"
        base = self.tree_edit({gen + "gen.go": "package gen\n", gen + "data.json": "{}\n",
                               beside + "gen.go": "package gen\n", beside + "data.json": "{}\n"})
        # go's side: gen is no closure package.
        built = self.replay_build(base)
        self.assertNotIn(gen + "gen.go", built)
        for path in (gen + "data.json", gen + "gen.go"):
            with self.subTest(path=path):
                reasons = self.assertSelects(base, {path: "package gen\n\nvar _ = 1\n" if path.endswith(".go") else '{"x": 1}\n'})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: the same package below no replayed package selects nothing.
        self.assertNotIn(beside + "gen.go", built)
        for path in (beside + "data.json", beside + "gen.go"):
            with self.subTest(path=path):
                self.assertSelectsNothing(base, {path: "package gen\n\nvar _ = 1\n" if path.endswith(".go") else '{"x": 1}\n'})

    def test_a_replace_in_another_workspace_module_selects_the_template_replay(self):
        # go builds a workspace with the replace lines of every module it uses: tools' go.mod chooses the
        # copy of example.com/dep that the replayed store compiles, though no replayed test imports tools.
        dep, tools_mod = "example.com/dep", "tools/go.mod"
        replaced = self.tree_edit({
            "go.work": "go 1.24\n\nuse (\n\t./packages/daemon\n\t./tools\n)\n",
            GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire {dep} v0.0.0\n",
            tools_mod: f"module example.com/tools\n\ngo 1.24\n\nreplace {dep} => ../packages/dep1\n",
            "tools/tool.go": "package tools\n",
            "packages/dep1/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep1/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            "packages/dep2/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep2/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            STORE + "dep.go": f'package store\n\nimport "{dep}/lib"\n\nvar _ = lib.Dep\n',
        })
        templates, reasons = self.templates(replaced, {tools_mod: f"module example.com/tools\n\ngo 1.24\n\nreplace {dep} => ../packages/dep2\n"})
        merge = self.repo.git("rev-parse", "HEAD")
        # go's side: the change moves the replay's build from one copy to the other.
        self.assertIn("packages/dep1/lib/lib.go", self.replay_build(replaced))
        self.assertIn("packages/dep2/lib/lib.go", self.replay_build(merge))
        self.assertNotIn("packages/dep1/lib/lib.go", self.replay_build(merge))
        self.assertTrue(templates, reasons)
        self.assertIn(f"changes: {tools_mod}", reasons[-1])
        reasons = self.assertSelects(replaced, {"tools/go.sum": SUM_LINE})
        self.assertIn("changes: tools/go.sum", reasons[-1])
        # Control: tools' own package, which no replayed test imports, is not in the closure.
        self.assertSelectsNothing(replaced, {"tools/tool.go": "package tools\n\nvar _ = 1\n"})

    def test_the_checker_s_roots_are_the_packages_its_go_source_imports(self):
        # The release check builds the checker with `go build`: a package only the checker imports is in
        # the closure, and go's dry run of that build compiles it.
        self.assertIn(PGDUMP, self.replay_build(self.base))
        reasons = self.assertSelects(self.base, {PGDUMP: "package pgdump\n\nfunc Dump() { _ = 1 }\n"})
        self.assertIn(f"changes: {PGDUMP}", reasons[-1])
        # Control: a package that only the checker's BUILD.bazel names is not, as Bazel does not build it.
        named = self.tree_edit({CHECKER_BUILD: CHECKER_BUILD_SOURCE.replace(
            '"//packages/daemon/internal/platform/pg",', '"//packages/daemon/internal/platform/pg",\n        "//packages/daemon/internal/unrelated",')})
        self.assertSelectsNothing(named, {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"})

    def test_a_package_only_a_checker_file_that_git_archive_leaves_out_imports_selects_the_template_replay(self):
        # Reviewer19718's R2-L2 of round 2: the release check builds the checker in a checkout, which holds
        # a file that export-ignore leaves out of git archive's tree.
        only, extra = "packages/daemon/internal/checkeronly/only.go", CLOSURE_CHECKER + "extra.go"
        base = self.tree_edit({only: "package checkeronly\n\nfunc Only() {}\n",
                               extra: f'package main\n\nimport "{DAEMON_MODULE}/internal/checkeronly"\n\nvar _ = checkeronly.Only\n',
                               ".gitattributes": f"{extra} export-ignore\n"})
        # go's side: the checker's build in the checkout compiles the package, and git archive leaves out
        # the only file that imports it.
        self.assertIn(only, self.replay_build(base))
        archived = subprocess.run(["git", "archive", base], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
        with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
            self.assertNotIn(extra, tar.getnames())
        reasons = self.assertSelects(base, {only: "package checkeronly\n\nfunc Only() { _ = 1 }\n"})
        self.assertIn(f"changes: {only}", reasons[-1])
        # Control: the same package, which no file of the checker imports, selects nothing.
        alone = self.tree_edit({only: "package checkeronly\n\nfunc Only() {}\n", ".gitattributes": f"{extra} export-ignore\n"})
        self.assertSelectsNothing(alone, {only: "package checkeronly\n\nfunc Only() { _ = 1 }\n"})

    def test_each_go_file_the_replays_build_compiles_selects_and_no_other_does(self):
        """Perturbation: after each earlier tree edit, a later edit of each Go file and each embedded file
        selects the template replay exactly when go's dry run of the builds the closure covers
        (replay_build) compiles a file of that file's directory, or embeds the file."""
        helper = "packages/daemon/internal/storehelp/storehelp.go"
        edits = {
            "none": {},
            "a test the replay names renamed": {STORE + "store_test.go": GO_TREE[STORE + "store_test.go"].replace("ASecondTime", "Twice")},
            "Migrations moved to another file": {
                STORE + "store.go": GO_TREE[STORE + "store.go"].replace("func Migrations() { migrations.All() }\n\n", ""),
                STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\nfunc Migrations() {{ migrations.All() }}\n'},
            "a template type aliased": {STORE + "helpers_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\ntype storeTemplate = testdb.Template\n'},
            "a template embedded in a struct of another package": {
                "packages/daemon/internal/fixtures/fixtures.go": f'package fixtures\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\ntype Fixture struct{{ testdb.Template }}\n',
                "packages/daemon/internal/record/fixture_test.go": f'package record\n\nimport "{DAEMON_MODULE}/internal/fixtures"\n\nvar _ fixtures.Fixture\n'},
            "a helper package a replayed test imports": {helper: "package storehelp\n\nfunc Seed() {}\n",
                                                         STORE + "seed_test.go": f'package store_test\n\nimport "{DAEMON_MODULE}/internal/storehelp"\n\nvar _ = storehelp.Seed\n'},
            "pg.Open moved into another package": {
                PG + "open.go": f'package pg\n\nimport "{DAEMON_MODULE}/internal/platform/pgopen"\n\nfunc Open(dsn string) {{ pgopen.Open(dsn) }}\n',
                "packages/daemon/internal/platform/pgopen/open.go": "package pgopen\n\nfunc Open(dsn string) {}\n"},
            "the unrelated package imported by a replayed test": {
                STORE + "unrelated_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/unrelated"\n\nvar _ = unrelated.Unrelated\n'},
        }
        selected_unrelated = {}
        for edit, files in edits.items():
            base = self.tree_edit(files)
            built = self.replay_build(base)
            directories = {posixpath.dirname(path) for path in built if path.endswith(".go")}
            tested = {posixpath.dirname(path) for path in built if path.endswith("_test.go")}
            tracked = self.repo.git("ls-files").splitlines()
            self.assertIn(STORE + "store.go", built, "the dry run names no file the replay compiles")
            self.assertIn(MIGRATION, built, "the dry run names no file the replay embeds")
            for path in tracked:
                # The checker is CHECK, and a migration file selects the migration jobs: both select every job.
                if not (path.endswith(".go") or path in built) or path.startswith((CLOSURE_CHECKER, rollback.MIGRATIONS)):
                    continue
                # A test file is compiled only where the dry run compiles the package's tests.
                want = path in built or posixpath.dirname(path) in (tested if path.endswith("_test.go") else directories)
                with self.subTest(edit=edit, path=path, want=want):
                    text = Path(self.repo.root, path).read_text()
                    templates, reasons = self.templates(base, {path: text + ("\n// edited\n" if path.endswith(".go") else "-- edited\n")})
                    self.assertEqual(want, templates, reasons)
                if path == UNRELATED:
                    selected_unrelated[edit] = templates
        # Control: the instrument fires. The unrelated package selects only after a replayed test imports it.
        self.assertEqual({"none": False, "the unrelated package imported by a replayed test": True},
                         {edit: selected_unrelated[edit] for edit in ("none", "the unrelated package imported by a replayed test")})


# A stand-in for go: it runs the real go (REAL_GO) and hands the output of its package listings on whole
# or in part (FAKE_GO).
FAKE_GO = """import json, os, subprocess, sys
result = subprocess.run([os.environ["REAL_GO"], *sys.argv[1:]], stdout=subprocess.PIPE)
out, mode = result.stdout, os.environ.get("FAKE_GO", "real")
if sys.argv[1:2] == ["list"] and "-deps" in sys.argv and mode != "real":
    if mode == "failed":
        sys.exit(1)
    if mode == "failed with a command":
        sys.stderr.write("go: failed\\n::error::planted\\n")
        sys.exit(1)
    if mode == "empty":
        out = b""
    elif mode == "truncated":
        out = out[: len(out) // 2]
    elif mode in ("record dropped", "dependency dropped"):
        # Each package of the root record, or pg, which only other packages name, in their Deps.
        if mode == "record dropped":
            kept = lambda path: "/internal/record" not in path
        else:
            kept = lambda path: not path.endswith("/internal/platform/pg")
        decoder, text, packages, position = json.JSONDecoder(), out.decode(), [], 0
        while position < len(text.rstrip()):
            package, end = decoder.raw_decode(text, position + len(text[position:]) - len(text[position:].lstrip()))
            if kept(package["ImportPath"]):
                packages.append(json.dumps(package))
            position = end
        out = "\\n".join(packages).encode()
sys.stdout.buffer.write(out)
sys.exit(result.returncode)
"""



class ZZTimingProbe(unittest.TestCase):
    def test_zz_the_probe_fails_so_bazel_prints_the_log(self):
        self.fail("timing probe: not a real failure")


_timing_run = unittest.TestCase.run


def _timed_run(self, result=None):
    start = time.monotonic()
    try:
        return _timing_run(self, result)
    finally:
        sys.stderr.write(f"PROBE-TIME {time.monotonic() - start:8.2f} {self.id()}\n")
        sys.stderr.flush()


unittest.TestCase.run = _timed_run


if __name__ == "__main__":
    unittest.main()