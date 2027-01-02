import contextlib
import importlib.util
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import patch

import yaml

SCRIPT = Path(__file__).absolute().with_name("ci-daemon-rollback-r.py")
WORKFLOWS = SCRIPT.parents[1] / "workflows"
spec = importlib.util.spec_from_file_location("ci_daemon_rollback", SCRIPT)
rollback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rollback)

MIGRATION = "packages/daemon/internal/store/migrations/20261230195906_claims_boot_relaunch_owed.up.sql"
STORE_TEST = "packages/daemon/internal/store/claims_test.go"
TEMPLATE = "packages/daemon/internal/testpg/testdb/template.go"
CHECKER = "packages/daemon/cmd/migration-rollback-check/sql.go"
REPLAY_LIST = "packages/daemon/cmd/migration-rollback-check/replay-packages.txt"
COPY = ".github/scripts/ci-daemon-rollback.py"
IMAGES = "bazel/images/images.MODULE.bazel"
# The one name of the workflow in this file: a move of the workflow changes it here (WORKFLOW_MOVE).
WORKFLOW_PATH = ".github/workflows/daemon-rollback.yaml"
CI = ".github/workflows/ci.yaml"
WAIT_STEP = "Wait for the daemon rollback check"
# The repository's own checker: its non-test Go files and its list of replayed packages, in this test's data.
CHECKER_ROOT = SCRIPT.with_name("testdata") / "probe-red"
# Edits of the checker's Go code that keep its list of replayed packages as it is.
CHECKER_EDITS = {
    "a parameter named daemon": "package main\n\nfunc editParameter(daemon string) string { return daemon }\n",
    "a struct field named daemon": "package main\n\ntype editConfig struct{ daemon string }\n",
    "the list joined": 'package main\n\nimport "strings"\n\nvar editJoined = strings.Join(replayPackages, " ")\n',
}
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

    def test_a_change_to_the_list_of_replayed_packages_runs_every_job_and_lists_no_closure(self):
        # plan lists the closure only where the checker, and with it its list, is the same at the base and at
        # the merge.
        listed = patch.object(rollback, "closure_changes", side_effect=AssertionError("plan listed the closure"))
        merge = self.repo.commit({REPLAY_LIST: "internal/store\n"})
        with listed:
            migrations, templates, reasons = rollback.plan(self.base, merge)
        self.assertEqual((True, True), (migrations, templates), reasons)
        self.assertIn(f"the rollback check changes: {REPLAY_LIST}", reasons)
        # Control: a change outside the check lists the closure.
        self.repo.git("reset", "-q", "--hard", self.base)
        other = self.repo.commit({"README.md": "changed\n"})
        with listed, self.assertRaisesRegex(AssertionError, "plan listed the closure"):
            rollback.plan(self.base, other)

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



# The record package of the Go workspace that ci_daemon_rollback_closure_test.py builds; GoTextTest
# names its paths from record's directory.
RECORD = "packages/daemon/internal/record/"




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


class ReplayPackagesTest(unittest.TestCase):
    """plan reads the packages whose tests the template replay runs from the list that the checker embeds
    (REPLAY_PACKAGES), not from the checker's Go code."""

    def tree(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        return scratch.name

    def test_an_edit_of_the_checker_s_go_code_keeps_its_replayed_packages(self):
        # A copy of the repository's own checker, as this test's data holds it.
        tree = self.tree()
        source, checker = CHECKER_ROOT / rollback.CHECKER, Path(tree, rollback.CHECKER)
        checker.mkdir(parents=True)
        for path in source.iterdir():
            shutil.copy(path, checker / path.name)
        self.assertTrue(list(checker.glob("*.go")), f"this test's data holds no Go file of {rollback.CHECKER}")
        roots = rollback.replay_roots(tree)
        self.assertTrue(roots[1], roots)
        for case, text in CHECKER_EDITS.items():
            with self.subTest(case=case):
                edit = checker / "edit.go"
                edit.write_text(text)
                try:
                    self.assertEqual(roots, rollback.replay_roots(tree))
                finally:
                    edit.unlink()

    def test_the_list_names_a_package_on_each_line_in_the_checker_s_form(self):
        # The lines of replay.go's TestReplayPackagesComeFromTheListThePlanReads: the checker stops for each
        # line that plan refuses, so a list that the checker reads is one that plan reads too.
        tree = self.tree()
        listed = Path(tree, rollback.REPLAY_PACKAGES)
        listed.parent.mkdir(parents=True)
        for text, want in (("# a comment\n\ninternal/store\ninternal/record\n", ["./internal/store", "./internal/record"]),
                           ("internal/store", ["./internal/store"])):
            with self.subTest(text=text):
                listed.write_bytes(text.encode())
                self.assertEqual(("packages/daemon", want), rollback.replay_roots(tree))
        for text in ("./internal/store\n", "/internal/store\n", "internal/store/\n", "internal//store\n", "internal/../store\n",
                     ".hidden/store\n", "internal/store\r\n", "internal store\n", "internal\\store\n", " internal/store\n",
                     "# a comment alone\n\n"):
            with self.subTest(text=text):
                listed.write_bytes(text.encode())
                with self.assertRaises(rollback.ClosureError):
                    rollback.replay_roots(tree)


if __name__ == "__main__":
    unittest.main()
