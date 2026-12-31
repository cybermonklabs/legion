import importlib.util
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

SCRIPT = Path(__file__).absolute().with_name("ci-daemon-rollback.py")
WORKFLOWS = SCRIPT.parents[1] / "workflows"
spec = importlib.util.spec_from_file_location("ci_daemon_rollback", SCRIPT)
rollback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rollback)

MIGRATION = "packages/daemon/internal/store/migrations/20261230195906_claims_boot_relaunch_owed.up.sql"
STORE_MAIN = "packages/daemon/internal/store/main_test.go"
STORE_TEST = "packages/daemon/internal/store/claims_test.go"
TEMPLATE = "packages/daemon/internal/testpg/testdb/template.go"
CHECKER = "packages/daemon/cmd/migration-rollback-check/sql.go"
ENV = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_NAME": "test",
       "GIT_AUTHOR_EMAIL": "test@example.com", "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com"}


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
            if text is None:
                file.unlink()
                continue
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")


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
            STORE_MAIN: "package store\n\nvar migratedStoreTemplate testdb.Template\n",
            STORE_TEST: "package store\n",
            TEMPLATE: "package testdb\n",
            CHECKER: "package main\n",
        })


class PlanTest(InRepository):
    def plan(self, files):
        merge = self.repo.commit(files)
        migrations, templates, _ = rollback.plan(self.base, merge)
        return migrations, templates

    def test_an_unrelated_change_needs_no_check(self):
        self.assertEqual((False, False), self.plan({"README.md": "changed\n"}))

    def test_a_store_test_that_makes_no_template_needs_no_check(self):
        self.assertEqual((False, False), self.plan({STORE_TEST: "package store\n\nfunc TestA() {}\n"}))

    def test_a_new_migration_needs_the_checks_against_the_published_release(self):
        added = "packages/daemon/internal/store/migrations/20261231000000_x.up.sql"
        self.assertEqual((True, False), self.plan({added: "comment on table claims is 'x';\n"}))

    def test_a_changed_test_database_template_needs_the_template_replay(self):
        self.assertEqual((False, True), self.plan({TEMPLATE: "package testdb\n\n// changed\n"}))

    def test_a_test_file_that_makes_a_template_needs_the_template_replay(self):
        second = "package store\n\nvar stoppedAt testdb.Template\n"
        self.assertEqual((False, True), self.plan({STORE_TEST: second}))

    def test_a_test_file_that_stops_making_a_template_needs_the_template_replay(self):
        self.assertEqual((False, True), self.plan({STORE_MAIN: "package store\n"}))

    def test_a_change_to_the_check_runs_every_job(self):
        self.assertEqual((True, True), self.plan({CHECKER: "package main\n\n// changed\n"}))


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


def run(conclusion="success", status="completed", number=7):
    return {"id": 99, "run_number": number, "run_attempt": 1, "status": status, "conclusion": conclusion,
            "html_url": f"https://github.test/runs/{number}", "pull_requests": [{"number": 5}]}


def jobs(**conclusions):
    return [{"name": name, "conclusion": conclusion} for name, conclusion in conclusions.items()]


PASSED = {rollback.PLAN_JOB: "success", rollback.STATIC_JOB: "success", rollback.REPLAY_JOB: "success",
          rollback.TEMPLATE_JOB: "skipped"}


class JudgeTest(unittest.TestCase):
    def test_each_needed_job_must_pass(self):
        needed = rollback.needed_jobs(True, False)
        self.assertEqual([], rollback.judge(run(), [{"name": k, "conclusion": v} for k, v in PASSED.items()], needed))
        for job, conclusion in ((rollback.REPLAY_JOB, "failure"), (rollback.REPLAY_JOB, "skipped"),
                                (rollback.STATIC_JOB, "cancelled")):
            with self.subTest(job=job, conclusion=conclusion):
                found = [{"name": k, "conclusion": conclusion if k == job else v} for k, v in PASSED.items()]
                self.assertEqual([f"https://github.test/runs/7: job {job!r}, which this merge needs, concluded {conclusion}"],
                                 rollback.judge(run(), found, needed))

    def test_a_missing_job_or_a_failed_run_fails(self):
        needed = rollback.needed_jobs(False, True)
        self.assertEqual([f"https://github.test/runs/7 has no job {rollback.TEMPLATE_JOB!r}, which this merge needs"],
                         rollback.judge(run(), [{"name": rollback.PLAN_JOB, "conclusion": "success"}], needed))
        found = [{"name": rollback.PLAN_JOB, "conclusion": "success"}, {"name": rollback.TEMPLATE_JOB, "conclusion": "success"}]
        self.assertEqual(["https://github.test/runs/7 concluded failure"], rollback.judge(run("failure"), found, needed))


class WaitTest(InRepository):
    def env(self, merge):
        return {"LEGION_BASE_SHA": self.base, "TESTED_SHA": merge, "GITHUB_REPOSITORY": "o/r", "PR_HEAD": "h" * 40,
                "PR_NUMBER": "5", "GH_TOKEN": "t"}

    def fake(self, answers):
        calls = []

        def call(path):
            calls.append(path)
            return answers.pop(0)

        return call, calls

    def test_an_unrelated_pull_request_waits_for_nothing(self):
        merge = self.repo.commit({"README.md": "changed\n"})

        def refuse(path):
            raise AssertionError(f"read {path}")

        self.assertEqual(0, rollback.run_wait(self.env(merge), call=refuse, sleep=refuse))

    def test_a_migration_waits_for_the_run_and_needs_both_jobs(self):
        merge = self.repo.commit({"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})
        for replay, want in (("success", 0), ("failure", 1)):
            with self.subTest(replay=replay):
                other = dict(run(number=8), pull_requests=[{"number": 6}])
                call, calls = self.fake([
                    {"workflow_runs": [run(status="in_progress", conclusion=None), other]},
                    {"workflow_runs": [run(conclusion="success" if replay == "success" else "failure"), other]},
                    {"jobs": jobs(**dict(PASSED, **{rollback.REPLAY_JOB: replay}))},
                ])
                slept = []
                self.assertEqual(want, rollback.run_wait(self.env(merge), call=call, sleep=slept.append))
                self.assertEqual([rollback.POLL_SECONDS], slept)
                self.assertEqual("/repos/o/r/actions/runs/99/attempts/1/jobs?per_page=100", calls[-1])
                self.assertIn(f"head_sha={'h' * 40}", calls[0])

    def test_no_run_fails_after_the_start_window(self):
        merge = self.repo.commit({TEMPLATE: "package testdb\n\n// changed\n"})
        now = [0]

        def sleep(seconds):
            now[0] += seconds

        call, _ = self.fake([{"workflow_runs": []} for _ in range(rollback.START_SECONDS // rollback.POLL_SECONDS + 2)])
        self.assertEqual(1, rollback.run_wait(self.env(merge), call=call, sleep=sleep, clock=lambda: now[0]))


class WorkflowTest(unittest.TestCase):
    def test_the_wait_names_the_jobs_the_workflow_runs(self):
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        names = {job["name"]: job.get("if", "") for job in workflow["jobs"].values()}
        self.assertEqual({rollback.PLAN_JOB, rollback.STATIC_JOB, rollback.REPLAY_JOB, rollback.TEMPLATE_JOB}, set(names))
        self.assertIn("needs.plan.outputs.migrations == 'true'", names[rollback.STATIC_JOB])
        self.assertIn("needs.plan.outputs.migrations == 'true'", names[rollback.REPLAY_JOB])
        self.assertIn("needs.plan.outputs.templates == 'true'", names[rollback.TEMPLATE_JOB])
        # GitHub starts the run on every pull request: a path filter would leave ci waiting on none.
        self.assertEqual({"types": ["opened", "synchronize", "reopened", "ready_for_review"]}, workflow[True]["pull_request"])

    def test_the_required_ci_job_waits_for_the_run(self):
        workflow = yaml.safe_load((WORKFLOWS / "ci.yaml").read_text())
        steps = [step for step in workflow["jobs"]["ci"]["steps"] if step.get("name") == "Wait for the daemon rollback check"]
        self.assertEqual(1, len(steps))
        self.assertEqual("python3 -I .github/scripts/ci-daemon-rollback.py wait", steps[0]["run"])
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
if [[ $1 == --records ]]; then exit 0; fi
exit "${CHECKER_STATUS:-0}"
CHECKER
chmod +x "$5"
"""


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

    def migration(self):
        return self.repo.commit({"packages/daemon/internal/store/migrations/20261231000000_x.up.sql": "select 1;\n"})

    def test_static_checks_the_new_migrations_without_postgresql(self):
        head = self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(0, status, out)
        self.assertEqual([f"--static refs/tags/legion-v1.0.0 {head}"], calls)

    def test_static_fails_with_the_checker(self):
        head = self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", head, status=1)
        self.assertNotEqual(0, status, out)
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
        self.assertIn("does not contain the published daemon release legion-v1.0.0", out)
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

    def test_a_previous_commit_must_be_a_full_ancestor(self):
        previous = self.repo.git("rev-parse", "HEAD")
        head = self.migration()
        for args, message in (((previous[:12], head), ""), ((head, previous), "does not contain the previous commit")):
            with self.subTest(args=args):
                if args[1] != self.repo.git("rev-parse", "HEAD"):
                    self.repo.git("checkout", "-q", "--detach", args[1])
                status, out, calls = self.wrapper("--previous-commit", *args, dsn="postgres://replay.invalid/unused")
                self.assertNotEqual(0, status, out)
                self.assertIn(message, out)
                self.assertEqual([], calls)

    def test_the_candidate_must_be_the_checkout(self):
        previous = self.repo.git("rev-parse", "HEAD")
        self.migration()
        status, out, calls = self.wrapper("--static", "1.0.0", previous)
        self.assertEqual(1, status, out)
        self.assertIn("did not receive the selected image commit", out)
        self.assertEqual([], calls)


if __name__ == "__main__":
    unittest.main()
