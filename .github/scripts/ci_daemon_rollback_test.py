import contextlib
import importlib.util
import io
import json
import os
import re
import subprocess
import tempfile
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
STORE_MAIN = "packages/daemon/internal/store/main_test.go"
STORE_TEST = "packages/daemon/internal/store/claims_test.go"
TEMPLATE = "packages/daemon/internal/testpg/testdb/template.go"
CHECKER = "packages/daemon/cmd/migration-rollback-check/sql.go"
COPY = ".github/scripts/ci-daemon-rollback.py"
STORE_GO = "packages/daemon/internal/store/store.go"
# The daemon's go.mod and the module it names, which TEMPLATE_API's import paths are under.
GO_MOD, MODULE = "packages/daemon/go.mod", "github.com/sjawhar/legion/daemon"
# A definition of each runner of MIGRATION_RUNNER, at its file.
RUNNERS = {
    STORE_GO: "package store\n\nfunc (s *Store) Migrate(ctx context.Context) error {}\n",
    "packages/daemon/internal/platform/pg/migrate.go": "package pg\n\nfunc (p *Pool) Migrate(ctx context.Context) error {}\n",
    "packages/daemon/internal/platform/pg/open.go": "package pg\n\nfunc Open(ctx context.Context, url string) (*Pool, error) {}\n",
}
# A definition of each name of TEMPLATE_API, at its file.
TEMPLATE_DEFINITIONS = {
    "packages/daemon/internal/testpg/template.go": "package testpg\n\nfunc Main(prefix string, run func() int) int { return run() }\n",
    TEMPLATE: "package testdb\n\ntype Template struct{}\n",
}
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

    def test_an_edited_migration_needs_the_checks_against_the_published_release(self):
        edited = "alter table claims add column boot_relaunch_owed boolean not null default false check (boot_relaunch_owed);\n"
        self.assertEqual((True, False), self.plan({MIGRATION: edited}))

    def test_a_changed_test_database_template_needs_the_template_replay(self):
        self.assertEqual((False, True), self.plan({TEMPLATE: "package testdb\n\n// changed\n"}))

    def test_a_test_file_that_makes_a_template_needs_the_template_replay(self):
        second = "package store\n\nvar stoppedAt testdb.Template\n"
        self.assertEqual((False, True), self.plan({STORE_TEST: second}))

    def test_record_test_main_configuring_the_shared_template_needs_replay(self):
        main = "packages/daemon/internal/record/main_test.go"
        source = '''package record
import (
    "testing"
    "github.com/sjawhar/legion/daemon/internal/testpg"
)
func TestMain(m *testing.M) { testpg.Main("record", m.Run) }
'''
        self.assertEqual((False, True), self.plan({main: source}))

    def test_an_aliased_template_type_needs_replay(self):
        path = '"github.com/sjawhar/legion/daemon/internal/testpg/testdb"'
        # Go allows a comment between an import's tokens.
        for line in (f"import db {path}", f"import db /* the template */ {path}", f"import /* the template */ db {path}",
                     f"import (\n\tdb/* the template */{path}\n)"):
            with self.subTest(line=line):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.assertEqual((False, True), self.plan({STORE_TEST: f"package store\n{line}\nvar template db.Template\n"}))

    def test_a_test_file_removed_after_making_a_template_needs_the_template_replay(self):
        self.repo.git("rm", "-q", STORE_MAIN)
        migrations, templates, _ = rollback.plan(self.base, self.repo.commit({}))
        self.assertEqual((False, True), (migrations, templates))

    def test_a_blob_none_clone_fetches_the_changed_files_in_one_request(self):
        # The plan job reads a blob:none clone, where git fetches each missing file by itself, about a second
        # each from GitHub: a merge that changes many daemon files would outlast the job.
        def parts(version):
            return {f"packages/daemon/internal/store/part{i}_test.go": f"package store\n\n// part {i}, {version}\n"
                    for i in range(12)}
        # Each changed file is at both commits, each with its own bytes, so a reader that fetches one by one
        # at either commit fails.
        base = self.repo.commit(parts("before"))
        merge = self.repo.commit(dict(parts("after"), **{STORE_TEST: "package store\n\nvar template testdb.Template\n"}))
        self.repo.git("config", "uploadpack.allowFilter", "true")
        self.repo.git("config", "uploadpack.allowAnySHA1InWant", "true")
        with tempfile.TemporaryDirectory() as scratch:
            clone, trace = Path(scratch, "clone"), Path(scratch, "trace.json")
            subprocess.run(["git", "clone", "-q", "--no-checkout", "--filter=blob:none", f"file://{self.repo.root}",
                            str(clone)], check=True, env=os.environ | ENV)
            os.chdir(clone)
            try:
                with patch.dict(os.environ, {"GIT_TRACE2_EVENT": str(trace)}):
                    migrations, templates, _ = rollback.plan(base, merge)
            finally:
                os.chdir(self.repo.root)
            events = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual((False, True), (migrations, templates))
        fetches = [event for event in events if event.get("event") == "cmd_name" and event.get("name") == "fetch"]
        self.assertNotEqual(0, len(fetches), "read no fetch: the clone held the files, so the test proves nothing")
        self.assertEqual(1, len(fetches), "fetched the files one by one")

    def test_a_file_that_cannot_be_read_fails_the_plan(self):
        # As in a blob:none or sparse clone whose fetch of the file fails: the tree names it, its bytes are gone.
        merge = self.repo.commit({STORE_TEST: "package store\n\nvar template testdb.Template\n"})
        lost = self.repo.git("rev-parse", f"{merge}:{STORE_TEST}")
        Path(self.repo.root, ".git", "objects", lost[:2], lost[2:]).unlink()
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.plan(self.base, merge)
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.blobs(merge, [STORE_TEST])

    def test_a_changed_file_the_plan_does_not_read_need_not_be_readable(self):
        notes = "packages/daemon/internal/store/notes.md"
        merge = self.repo.commit({notes: "notes\n", STORE_TEST: "package store\n\n// changed\n"})
        lost = self.repo.git("rev-parse", f"{merge}:{notes}")
        Path(self.repo.root, ".git", "objects", lost[:2], lost[2:]).unlink()
        self.assertEqual((False, False), rollback.plan(self.base, merge)[:2])

    def test_a_go_path_that_is_not_a_file_fails_the_plan(self):
        # A submodule at a .go path has no bytes to read: it must not read as a file that makes no template.
        self.repo.git("update-index", "--add", "--cacheinfo", f"160000,{self.base},packages/daemon/internal/store/linked.go")
        self.repo.git("commit", "-q", "-m", "link")
        with self.assertRaises(subprocess.CalledProcessError):
            rollback.plan(self.base, self.repo.git("rev-parse", "HEAD"))

    def test_a_test_file_that_stops_making_a_template_needs_the_template_replay(self):
        self.assertEqual((False, True), self.plan({STORE_MAIN: "package store\n"}))

    def test_a_change_to_the_check_runs_every_job(self):
        self.assertEqual((True, True), self.plan({CHECKER: "package main\n\n// changed\n"}))

    def test_a_change_to_the_migration_runner_needs_the_template_replay(self):
        # The receiver's name is not part of the method: renaming it keeps the definition in its file.
        definitions = {
            "packages/daemon/internal/store/store.go": ["func (s *Store) Migrate(", "func (store *Store) Migrate(",
                                                        "func (*Store) Migrate("],
            "packages/daemon/internal/platform/pg/migrate.go": ["func (p *Pool) Migrate(", "func (pool *Pool) Migrate("],
            "packages/daemon/internal/platform/pg/open.go": ["func Open("],
        }
        self.assertCountEqual(definitions, rollback.MIGRATION_RUNNER)
        for path, variants in definitions.items():
            for definition in variants:
                with self.subTest(path=path, definition=definition):
                    self.repo.git("reset", "-q", "--hard", self.base)
                    self.assertEqual((False, True), self.plan({path: f"package x\n\n{definition}) {{}}\n"}))


class PlanPathTest(unittest.TestCase):
    def test_an_unrelated_path_with_non_utf8_bytes_needs_no_check(self):
        with patch.object(rollback, "git", return_value=b"notes-\xff.txt\0"):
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
        self.assertEqual([], rollback.judge(run(), jobs(**PASSED), needed))
        for job, conclusion in ((rollback.REPLAY_JOB, "failure"), (rollback.REPLAY_JOB, "skipped"),
                                (rollback.STATIC_JOB, "cancelled")):
            with self.subTest(job=job, conclusion=conclusion):
                found = jobs(**dict(PASSED, **{job: conclusion}))
                self.assertEqual([f"https://github.test/runs/7: job {job!r}, which this merge needs, concluded {conclusion}"],
                                 rollback.judge(run(), found, needed))

    def test_a_missing_job_or_a_failed_run_fails(self):
        needed = rollback.needed_jobs(False, True)
        self.assertEqual([f"https://github.test/runs/7 has no job {rollback.TEMPLATE_JOB!r}, which this merge needs"],
                         rollback.judge(run(), jobs(**{rollback.PLAN_JOB: "success"}), needed))
        found = jobs(**{rollback.PLAN_JOB: "success", rollback.TEMPLATE_JOB: "success"})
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
                title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"
                other = dict(run(number=8), display_title=f"Daemon rollback for #6 at {self.env(merge)['PR_HEAD']}")
                call, calls = self.fake([
                    {"workflow_runs": [dict(run(status="in_progress", conclusion=None), display_title=title), other]},
                    {"workflow_runs": [dict(run(conclusion=replay), display_title=title), other]},
                    {"jobs": jobs(**dict(PASSED, **{rollback.REPLAY_JOB: replay}))},
                    dict(run(conclusion=replay), display_title=title),
                ])
                slept = []
                self.assertEqual(want, rollback.run_wait(self.env(merge), call=call, sleep=slept.append))
                self.assertEqual([rollback.POLL_SECONDS], slept)
                self.assertEqual(["/repos/o/r/actions/runs/99/jobs?filter=all&per_page=100&page=1",
                                  "/repos/o/r/actions/runs/99"], calls[-2:])
                self.assertIn(f"head_sha={'h' * 40}", calls[0])


class PlanJobCase(InRepository):
    """A base that holds each path the plan job checks the merge for: the real script at its own path."""

    env, fake = WaitTest.env, WaitTest.fake

    def setUp(self):
        super().setUp()
        held = dict(RUNNERS, **TEMPLATE_DEFINITIONS, **{GO_MOD: f"module {MODULE}\n\ngo 1.24\n"})
        for path in (rollback.MIGRATIONS, rollback.TESTPG, *rollback.CHECK):
            held[path + "BUILD.bazel" if path.endswith("/") else path] = "# held\n"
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
        """Run the plan job's step, with the merge's copy of the script unless script is given; return its outputs."""
        script = script or self.merge_copy(merge)
        with tempfile.TemporaryDirectory() as scratch:
            output = Path(scratch, "output")
            with patch.dict(os.environ, {"GITHUB_OUTPUT": str(output)}), contextlib.redirect_stdout(io.StringIO()):
                script.run_plan(self.base, merge)
            return output.read_text().split()

    def listing(self, old, new):
        """The script, with the list entry of old naming new."""
        text = SCRIPT.read_text()
        edited = text.replace(f'    "{old}": ("', f'    "{new}": ("')
        self.assertNotEqual(text, edited, "the edit did not change the list")
        return edited


class PlanJobListsTest(PlanJobCase):
    """The plan job refuses a merge that lacks a path its lists name: a later change at the place the
    path moved to would need no check. It runs the merge's copy of the script."""

    def test_a_merge_that_holds_each_listed_path_passes(self):
        # TEMPLATE_API's files are inside TESTPG: the merge's listing must still show TESTPG itself.
        self.assertCountEqual(RUNNERS, rollback.MIGRATION_RUNNER)
        merge = self.repo.commit({"README.md": "changed\n"})
        self.assertEqual(["migrations=false", "templates=false"], self.run_plan(merge))

    def test_a_listed_path_the_merge_lacks_fails_the_plan(self):
        named = [("MIGRATIONS", rollback.MIGRATIONS), ("TESTPG", rollback.TESTPG)]
        named += [("CHECK", path) for path in rollback.CHECK]
        named += [("MIGRATION_RUNNER", path) for path in rollback.MIGRATION_RUNNER]
        named += [("TEMPLATE_API", path) for path in rollback.TEMPLATE_API]
        for name, path in named:
            with self.subTest(path=path):
                self.repo.git("reset", "-q", "--hard", self.base)
                self.repo.git("rm", "-r", "-q", path.rstrip("/"))
                merge = self.repo.commit({})
                with self.assertRaisesRegex(SystemExit, f"{name} in \\S+ names {re.escape(path)}, but the merge has no "):
                    self.run_plan(merge, script=rollback)

    def test_a_file_where_a_list_names_a_directory_fails_the_plan(self):
        self.repo.git("rm", "-r", "-q", rollback.TESTPG.rstrip("/"))
        merge = self.repo.commit({rollback.TESTPG.rstrip("/"): "not a directory\n"})
        with self.assertRaisesRegex(SystemExit, f"TESTPG in \\S+ names {re.escape(rollback.TESTPG)}, but the merge "
                                    "has no directory there \\(a file is there\\): name where it moved"):
            self.run_plan(merge, script=rollback)

    def test_a_list_entry_that_names_a_missing_file_fails_the_plan(self):
        # Nothing moves: the edit of the list alone turns off the check of the runner's real file.
        missing = "packages/daemon/internal/store/stor.go"
        merge = self.repo.commit({COPY: self.listing(STORE_GO, missing)})
        with self.assertRaisesRegex(SystemExit, f"MIGRATION_RUNNER in \\S+ names {re.escape(missing)}, but the merge "
                                    "has no file there: name the file that defines Store.Migrate"):
            self.run_plan(merge)

    def test_a_list_entry_that_names_an_unchanged_file_without_its_runner_fails_the_plan(self):
        merge = self.repo.commit({COPY: self.listing(STORE_GO, STORE_TEST)})
        with self.assertRaisesRegex(SystemExit, f"{re.escape(STORE_TEST)} no longer defines Store.Migrate: "
                                    "name the file that does in MIGRATION_RUNNER"):
            self.run_plan(merge)

    def test_a_runner_moved_out_of_its_file_fails_the_plan(self):
        # A method of another type whose name ends in the runner's type is not the runner.
        for path, source in ((STORE_GO, "package store\n"),
                             (STORE_GO, "func (s *Store) MigrateAll() {}\n"),
                             (STORE_GO, "func (ShadowStore) Migrate() {}\n"),
                             (STORE_GO, "func (s *ShadowStore) Migrate() {}\n"),
                             ("packages/daemon/internal/platform/pg/migrate.go", "func (SubPool) Migrate() {}\n")):
            with self.subTest(path=path, source=source):
                self.repo.git("reset", "-q", "--hard", self.base)
                with self.assertRaisesRegex(SystemExit, f"{re.escape(path)} no longer defines \\S+: name the file "
                                            "that does in MIGRATION_RUNNER"):
                    self.run_plan(self.repo.commit({path: source}))

    def test_a_listed_path_of_the_wrong_kind_fails_the_plan(self):
        # A symbolic link or a submodule is not the file that a list names; nor is a directory, however spelled.
        check_file = ".github/scripts/release-plan.sh"

        def symlink():
            self.repo.git("rm", "-q", check_file)
            os.symlink("release-plan-moved.sh", Path(self.repo.root, check_file))
            return self.repo.commit({".github/scripts/release-plan-moved.sh": "# moved\n"})

        def directory():
            self.repo.git("rm", "-q", check_file)
            return self.repo.commit({check_file + "/README.md": "a directory\n"})

        def submodule():
            self.repo.git("rm", "-q", STORE_GO)
            self.repo.git("update-index", "--add", "--cacheinfo", f"160000,{self.base},{STORE_GO}")
            self.repo.git("commit", "-q", "-m", "link")
            return self.repo.git("rev-parse", "HEAD")

        def runner_directory():
            return self.repo.commit({COPY: self.listing(STORE_GO, rollback.TESTPG)})

        for make, name, path, found in ((symlink, "CHECK", check_file, "a symbolic link"),
                                        (directory, "CHECK", check_file, "a directory"),
                                        (submodule, "MIGRATION_RUNNER", STORE_GO, "a submodule"),
                                        (runner_directory, "MIGRATION_RUNNER", rollback.TESTPG, "a directory")):
            with self.subTest(path=path, found=found):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = make()
                with self.assertRaisesRegex(SystemExit, f"{name} in \\S+ names {re.escape(path)}, but the merge has no "
                                            f"file there \\({found} is there\\)"):
                    self.run_plan(merge, script=None if make is runner_directory else rollback)

    def test_a_definition_in_a_comment_or_a_literal_does_not_count(self):
        # The runner moved to migrate.go, store.go keeps its old signature as text, and the list is unchanged.
        moved = "func (s *Store) Migrate(ctx context.Context) error {}"
        for text in (f"// Moved: {moved} is in migrate.go.", f"/*\n{moved}\n*/", f'const doc = "{moved}"',
                     f"const doc = `\n{moved}\n`", f"const doc = `// Moved:\n{moved}\n`"):
            with self.subTest(text=text):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = self.repo.commit({STORE_GO: f"package store\n\n{text}\n",
                                          "packages/daemon/internal/store/migrate.go": f"package store\n\n{moved}\n"})
                with self.assertRaisesRegex(SystemExit, f"{re.escape(STORE_GO)} no longer defines Store.Migrate"):
                    self.run_plan(merge)

    def test_a_definition_between_literals_that_hold_comment_marks_counts(self):
        # Each literal is read as a literal: as code, its comment mark or its quote would hide the definition.
        runner = "func (s *Store) Migrate(ctx context.Context) error {}"
        for before, after in (('const open = "/*"', "const shut, mark = `*/`, '/'"),
                              ("const open = `/*`", "const shut = `*/`"),
                              ("const quote, open = '\"', \"/*\"", 'const shut = "*/"'),
                              ("const tick = '`'", "const tock = '`'")):
            with self.subTest(before=before, after=after):
                self.repo.git("reset", "-q", "--hard", self.base)
                merge = self.repo.commit({STORE_GO: f"package store\n\n{before}\n\n{runner}\n\n{after}\n"})
                self.assertEqual(["migrations=false", "templates=true"], self.run_plan(merge))

    def test_a_runner_in_another_package_fails_the_plan(self):
        open_go = "packages/daemon/internal/platform/pg/open.go"
        merge = self.repo.commit({open_go: "package pgx\n\nfunc Open(ctx context.Context, url string) (*Pool, error) {}\n"})
        with self.assertRaisesRegex(SystemExit, f"{re.escape(open_go)} no longer defines pg.Open: name the file that "
                                    "does in MIGRATION_RUNNER"):
            self.run_plan(merge)

    def test_the_template_api_out_of_its_files_fails_the_plan(self):
        # A later change to template code that left TESTPG, or a renamed testdb.Template or testpg.Main, selects nothing.
        # A declaration counts at the start of a line only: a type local to a function is not the package's, and a
        # grouped declaration is refused too, which fails closed.
        self.assertCountEqual(TEMPLATE_DEFINITIONS, rollback.TEMPLATE_API)
        main_go = "packages/daemon/internal/testpg/template.go"

        def moved_out():
            self.repo.git("mv", str(Path(TEMPLATE).parent), "packages/daemon/internal/testdb")
            return self.repo.commit({})

        def moved_out_and_listed():
            moved_out()
            return self.repo.commit({COPY: self.listing(TEMPLATE, "packages/daemon/internal/testdb/template.go")})

        def template(source):
            return lambda: self.repo.commit({TEMPLATE: source})

        gone = f"{re.escape(TEMPLATE)} no longer defines testdb.Template: name the file that does in TEMPLATE_API"
        for case, make, refusal in (
                ("moved out", moved_out, f"TEMPLATE_API in \\S+ names {re.escape(TEMPLATE)}, but the merge has no file "
                                         "there: name the file that defines testdb.Template"),
                ("moved out and listed", moved_out_and_listed, "TEMPLATE_API in \\S+ names packages/daemon/internal/testdb/"
                                                              f"template.go, which is outside TESTPG \\({re.escape(rollback.TESTPG)}\\)"),
                ("renamed", template("package testdb\n\ntype Fixture struct{}\n"), gone),
                ("local to a function", template("package testdb\n\nfunc fixture() {\n\ttype Template struct{}\n}\n"), gone),
                ("grouped", template("package testdb\n\ntype (\n\tTemplate struct{}\n)\n"), gone),
                ("in a comment", lambda: self.repo.commit({main_go: "package testpg\n\n// func Main(prefix string, run func() int) int\n"}),
                 f"{re.escape(main_go)} no longer defines testpg.Main: name the file that does in TEMPLATE_API")):
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                with self.assertRaisesRegex(SystemExit, refusal):
                    self.run_plan(make(), script=None if make is moved_out_and_listed else rollback)

    def test_a_renamed_template_name_selects_by_the_name_template_api_gives(self):
        # The refusal of a renamed testdb.Template says to name it in TEMPLATE_API; after that, a test file that
        # makes a template by the new name, directly or through an alias, needs the template replay.
        script = SCRIPT.read_text()
        listed = [line for line in script.splitlines() if line.startswith(f'    "{TEMPLATE}": ("testdb.Template", ')]
        self.assertEqual(1, len(listed))
        renamed_line = listed[0].replace('"testdb.Template"', '"testdb.Fixture"').replace(r'+Template\b"', r'+Fixture\b"')
        self.assertNotEqual(listed[0], renamed_line)
        renamed = self.repo.commit({TEMPLATE: "package testdb\n\ntype Fixture struct{}\n",
                                    COPY: script.replace(listed[0], renamed_line)})
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(renamed))
        merge_copy = self.merge_copy(renamed)
        imported = '"github.com/sjawhar/legion/daemon/internal/testpg/testdb"'
        for source in (f"package store\n\nimport {imported}\n\nvar template testdb.Fixture\n",
                       f"package store\n\nimport db {imported}\n\nvar template db.Fixture\n"):
            with self.subTest(source=source):
                self.repo.git("reset", "-q", "--hard", renamed)
                later = self.repo.commit({STORE_TEST: source})
                migrations, templates, reasons = merge_copy.plan(renamed, later)
                self.assertEqual((False, True), (migrations, templates), reasons)

    def test_a_template_api_entry_states_its_package_and_member_once(self):
        # The name gives the package and the member that plan selects by: an entry that follows a rename in its
        # path, package or pattern but not in its name, or whose name misspells the package, is refused.
        script = SCRIPT.read_text()
        listed = [line for line in script.splitlines() if line.startswith(f'    "{TEMPLATE}": ("testdb.Template", ')]
        self.assertEqual(1, len(listed))
        moved_dir = "packages/daemon/internal/testpg/templatedb"
        moved = f"{moved_dir}/template.go"

        def package_renamed(name):
            # testdb becomes templatedb, directory and package; the entry follows in every field it has but its name.
            self.repo.git("mv", str(Path(TEMPLATE).parent), moved_dir)
            line = listed[0].replace(TEMPLATE, moved).replace('"testdb", rb', '"templatedb", rb')
            return self.repo.commit({COPY: script.replace(listed[0], line.replace('"testdb.Template"', f'"{name}"')),
                                     moved: "package templatedb\n\ntype Template struct{}\n"})

        def type_renamed():
            # Template becomes Fixture; the entry follows in every field it has but its name.
            line = listed[0].replace(r'+Template\b"', r'+Fixture\b"')
            return self.repo.commit({COPY: script.replace(listed[0], line),
                                     TEMPLATE: "package testdb\n\ntype Fixture struct{}\n"})

        def misspelled():
            return self.repo.commit({COPY: script.replace(listed[0], listed[0].replace('"testdb.Template"', '"testbd.Template"'))})

        for case, make, refusal in (("package renamed, name left", lambda: package_renamed("testdb.Template"),
                                     f"{re.escape(moved)} no longer defines testdb.Template"),
                                    ("type renamed, name left", type_renamed,
                                     f"{re.escape(TEMPLATE)} no longer defines testdb.Template"),
                                    ("package misspelled in the name", misspelled,
                                     f"{re.escape(TEMPLATE)} no longer defines testbd.Template")):
            with self.subTest(case=case):
                self.repo.git("reset", "-q", "--hard", self.base)
                with self.assertRaisesRegex(SystemExit, refusal):
                    self.run_plan(make())
        # The control: the name follows the rename, and a later test file that uses the new package is selected.
        self.repo.git("reset", "-q", "--hard", self.base)
        followed = package_renamed("templatedb.Template")
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(followed))
        later = self.repo.commit({STORE_TEST: f'package store\n\nimport "{MODULE}/internal/testpg/templatedb"\n\n'
                                              "var template templatedb.Template\n"})
        migrations, templates, reasons = self.merge_copy(followed).plan(followed, later)
        self.assertEqual((False, True), (migrations, templates), reasons)

    def test_a_template_file_moved_inside_testpg_selects_by_its_new_import_path(self):
        # TEMPLATE_API's import paths come from its files' places: after testdb moves inside TESTPG and the list
        # follows it, a test file that imports the new path under an alias needs the template replay.
        moved_to = "packages/daemon/internal/testpg/templatedb"
        self.repo.git("mv", str(Path(TEMPLATE).parent), moved_to)
        moved = self.repo.commit({COPY: self.listing(TEMPLATE, f"{moved_to}/template.go")})
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(moved))
        later = self.repo.commit({STORE_TEST: f'package store\n\nimport db "{MODULE}/{moved_to[len("packages/daemon/"):]}"'
                                              "\n\nvar template db.Template\n"})
        migrations, templates, reasons = self.merge_copy(moved).plan(moved, later)
        self.assertEqual((False, True), (migrations, templates), reasons)

    def test_a_go_mod_that_names_another_module_fails_the_plan(self):
        # TEMPLATE_API's import paths are under the module that the daemon's go.mod names.
        for files in ({GO_MOD: "module example.com/daemon\n\ngo 1.24\n"}, {GO_MOD: f"module {MODULE}/v2\n"}):
            with self.subTest(files=files):
                self.repo.git("reset", "-q", "--hard", self.base)
                with self.assertRaisesRegex(SystemExit, f"{re.escape(GO_MOD)} does not name the module {re.escape(MODULE)}"):
                    self.run_plan(self.repo.commit(files))
        self.repo.git("reset", "-q", "--hard", self.base)
        self.repo.git("rm", "-q", GO_MOD)
        with self.assertRaisesRegex(SystemExit, f"{re.escape(GO_MOD)} does not name the module"):
            self.run_plan(self.repo.commit({}))

    def test_the_plan_job_reads_the_listed_files_a_blob_none_clone_lacks_in_one_request(self):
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
        self.assertNotEqual(0, len(fetches), "fetched no file: the plan job did not read the listed files")
        self.assertEqual(1, len(fetches), "fetched the listed files one by one")


class MovedRunnerRemedyTest(PlanJobCase):
    """The refusal of a moved runner says to name its new file in MIGRATION_RUNNER. The plan job runs the
    merge's copy of the script and ci's wait the base's, so a pull request that does so must pass both."""

    OLD, NEW = STORE_GO, "packages/daemon/internal/store/migrate.go"

    def move(self, listed=None):
        """Move Store.Migrate from OLD to NEW; with listed, the list names listed in place of OLD."""
        files = {self.OLD: "package store\n\nfunc (s *Store) Close() {}\n",
                 self.NEW: "package store\n\nfunc (s *Store) Migrate(ctx context.Context) error {}\n"}
        if listed:
            files[COPY] = self.listing(self.OLD, listed)
        return self.repo.commit(files)

    def wait(self, merge, conclusions, slept):
        title = f"Daemon rollback for #5 at {self.env(merge)['PR_HEAD']}"
        failed = "failure" if "failure" in conclusions.values() else "success"
        call, calls = self.fake([
            {"workflow_runs": [dict(run(conclusion=failed), display_title=title)]},
            {"jobs": jobs(**conclusions)},
            dict(run(conclusion=failed), display_title=title),
        ])
        return rollback.run_wait(self.env(merge), call=call, sleep=slept.append)

    def test_the_plan_job_passes_the_remedy_and_refuses_the_move_alone(self):
        # The remedy must pass both copies: the plan job runs the merge's, ci's wait the base's.
        remedied = self.move(listed=self.NEW)
        self.assertEqual(["migrations=true", "templates=true"], self.run_plan(remedied))
        passed = {job: "success" for job in (rollback.PLAN_JOB, rollback.STATIC_JOB, rollback.REPLAY_JOB,
                                             rollback.TEMPLATE_JOB)}
        self.assertEqual(0, self.wait(remedied, passed, []))
        self.repo.git("reset", "-q", "--hard", self.base)
        moved = self.move()
        with self.assertRaisesRegex(SystemExit, "no longer defines Store.Migrate: name the file that does in MIGRATION_RUNNER"):
            self.run_plan(moved)

    def test_the_plan_job_refuses_a_remedy_that_names_a_missing_file(self):
        misspelled = "packages/daemon/internal/store/migrat.go"
        merge = self.move(listed=misspelled)
        with self.assertRaisesRegex(SystemExit, f"MIGRATION_RUNNER in \\S+ names {re.escape(misspelled)}, but the "
                                    "merge has no file there"):
            self.run_plan(merge)

    def test_the_base_waiter_takes_the_run_result_for_the_remedy(self):
        remedied = self.move(listed=self.NEW)
        all_jobs = {rollback.PLAN_JOB: "success", rollback.STATIC_JOB: "success", rollback.REPLAY_JOB: "success",
                    rollback.TEMPLATE_JOB: "success"}
        for job, conclusion, want in ((None, None, 0), (rollback.TEMPLATE_JOB, "failure", 1),
                                      (rollback.TEMPLATE_JOB, "skipped", 1), (rollback.PLAN_JOB, "failure", 1)):
            with self.subTest(job=job, conclusion=conclusion):
                slept = []
                conclusions = all_jobs if job is None else dict(all_jobs, **{job: conclusion})
                self.assertEqual(want, self.wait(remedied, conclusions, slept))
                self.assertEqual([], slept)

    def test_the_base_waiter_needs_the_plan_job_for_the_move_alone(self):
        # The merge's copy is the base's, so the plan job refuses the move: the wait fails on its result.
        moved = self.move()
        migrations, templates, reasons = rollback.plan(self.base, moved)
        self.assertEqual((False, True), (migrations, templates))
        self.assertIn(f"{self.OLD} no longer defines Store.Migrate", "\n".join(reasons))
        slept = []
        self.assertEqual(1, self.wait(moved, {rollback.PLAN_JOB: "failure", rollback.TEMPLATE_JOB: "skipped"}, slept))
        self.assertEqual([], slept)

    def test_the_base_waiter_fails_without_a_run_for_the_remedy(self):
        remedied = self.move(listed=self.NEW)
        replies = iter([{"workflow_runs": []}] * (rollback.START_SECONDS // rollback.POLL_SECONDS + 2))
        now = [0]

        def sleep(seconds):
            now[0] += seconds

        self.assertEqual(1, rollback.run_wait(self.env(remedied), call=lambda _: next(replies), sleep=sleep,
                                              clock=lambda: now[0]))



class WaitAPITest(unittest.TestCase):
    def setUp(self):
        selector = patch.object(rollback, "plan", return_value=(False, True, ["test-database template setup changes"]))
        selector.start()
        self.addCleanup(selector.stop)
        self.head = "c" * 40
        self.env = {"LEGION_BASE_SHA": "b" * 40, "TESTED_SHA": "a" * 40,
                    "GITHUB_REPOSITORY": "o/r", "PR_HEAD": self.head, "PR_NUMBER": "5", "GH_TOKEN": "t"}

    def test_a_different_fork_run_at_the_same_head_cannot_pass(self):
        own = dict(run("failure"), display_title=f"Daemon rollback for #5 at {self.head}", pull_requests=[])
        other = dict(run(number=8), id=100, display_title=f"Daemon rollback for #6 at {self.head}", pull_requests=[])

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [other, own]}
            if not path.endswith("/jobs?filter=all&per_page=100&page=1"):
                return other if path.endswith("/runs/100") else own
            conclusion = "success" if "/runs/100/" in path else "failure"
            return {"jobs": jobs(plan="success", **{rollback.TEMPLATE_JOB: conclusion}), "total_count": 2}

        self.assertEqual(1, rollback.run_wait(self.env, call=call))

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
            return {"jobs": jobs(plan="success", **{rollback.TEMPLATE_JOB: conclusion}), "total_count": 2}

        slept = []
        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=slept.append))
        self.assertEqual([rollback.POLL_SECONDS], slept)

    def test_a_failed_job_rerun_keeps_passing_jobs_from_the_first_attempt(self):
        finished = dict(run(), run_attempt=2, display_title=f"Daemon rollback for #5 at {self.head}")
        replay = {"name": rollback.TEMPLATE_JOB, "conclusion": "success", "run_attempt": 2}

        def call(path):
            if "/workflows/" in path:
                return {"workflow_runs": [finished]}
            if path.endswith("/runs/99"):
                return finished
            if "/attempts/" in path:
                return {"jobs": [replay], "total_count": 1}
            return {"jobs": [replay, {"name": rollback.PLAN_JOB, "conclusion": "success", "run_attempt": 1},
                             dict(replay, run_attempt=1, conclusion="failure")], "total_count": 3}

        self.assertEqual(0, rollback.run_wait(self.env, call=call))

    def test_a_rerun_that_starts_between_api_reads_cannot_use_the_old_verdict(self):
        title = f"Daemon rollback for #5 at {self.head}"
        earlier = dict(run(), display_title=title)
        later = dict(run("failure"), display_title=title, run_attempt=2)
        runs = iter((earlier, later))
        results = [{"name": rollback.PLAN_JOB, "conclusion": "success", "run_attempt": 1},
                   {"name": rollback.TEMPLATE_JOB, "conclusion": "success", "run_attempt": 1},
                   {"name": rollback.TEMPLATE_JOB, "conclusion": "failure", "run_attempt": 2}]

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
        first = [{"name": rollback.PLAN_JOB, "conclusion": "success", "run_attempt": 1},
                 {"name": rollback.TEMPLATE_JOB, "conclusion": "success", "run_attempt": 1}]
        answers = iter([{"workflow_runs": [earlier]}, {"jobs": first}, queued,
                        {"workflow_runs": [later]},
                        {"jobs": first + [{"name": rollback.TEMPLATE_JOB, "conclusion": "failure", "run_attempt": 2}]},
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
            return {"jobs": jobs(plan="success", **{rollback.TEMPLATE_JOB: "success"}), "total_count": 2}

        self.assertEqual(0, rollback.run_wait(self.env, call=call, sleep=lambda _: None))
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
                          {"jobs": jobs(plan="success", **{rollback.TEMPLATE_JOB: "success"})}, finished])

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
        now = [0]

        def call(path):
            self.assertLess(now[0], 80 * 60, "polled after the CI wait step's limit")
            return {"workflow_runs": [started]}

        def sleep(seconds):
            now[0] += 80 * 60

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
            return {"jobs": jobs(plan="success", **{rollback.TEMPLATE_JOB: conclusion}), "total_count": 2}

        self.assertEqual(1, rollback.run_wait(self.env, call=call))


def expressions():
    """ci_concurrency_test's model of GitHub's expressions."""
    spec = importlib.util.spec_from_file_location("ci_concurrency_test", SCRIPT.with_name("ci_concurrency_test.py"))
    model = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(model)
    return model


class WorkflowTest(unittest.TestCase):
    def test_the_wait_names_the_jobs_the_workflow_runs(self):
        workflow = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())
        names = {job["name"]: job.get("if", "") for job in workflow["jobs"].values()}
        # One job per name: judge reads one conclusion for each name.
        self.assertCountEqual([rollback.PLAN_JOB, rollback.STATIC_JOB, rollback.REPLAY_JOB, rollback.TEMPLATE_JOB],
                              [job["name"] for job in workflow["jobs"].values()])
        self.assertIn("needs.plan.outputs.migrations == 'true'", names[rollback.STATIC_JOB])
        self.assertIn("needs.plan.outputs.migrations == 'true'", names[rollback.REPLAY_JOB])
        self.assertIn("needs.plan.outputs.templates == 'true'", names[rollback.TEMPLATE_JOB])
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
        run_name = yaml.safe_load((WORKFLOWS / rollback.WORKFLOW).read_text())["run-name"].replace("\n", " ")

        def title(draft):
            pull_request = {"number": 5, "draft": draft, "head": {"sha": "a" * 40}}
            return model.interpolate(run_name, {"github": {"event": {"pull_request": pull_request}}, "inputs": {}, "vars": {}})

        self.assertEqual(rollback.run_title(5, "a" * 40), title(False))
        # A draft's run skips every job: the wait must not take it for the ready pull request's run.
        self.assertNotEqual(rollback.run_title(5, "a" * 40), title(True))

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
        steps = [step for step in workflow["jobs"]["ci"]["steps"] if step.get("name") == "Wait for the daemon rollback check"]
        self.assertEqual(1, len(steps))
        step = steps[0]
        self.assertEqual("github.job == 'ci' && env.LEGION_PACKAGE_TESTS == 'required'", step["if"])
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

    def test_static_refuses_a_candidate_that_fails_the_release_record_check(self):
        self.repo.git("rm", "-q", MIGRATION)
        head = self.repo.commit({})
        self.env["RELEASE_RECORDS_STATUS"] = "7"
        status, out, calls = self.wrapper("--static", "1.0.0", head)
        self.assertEqual(7, status, out)
        self.assertEqual([], calls)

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

    def test_a_previous_commit_without_an_added_migration_fails_the_replay(self):
        previous = self.repo.git("rev-parse", "HEAD")
        head = self.repo.commit({"README.md": "changed\n"})
        status, out, calls = self.wrapper("--previous-commit", previous, head, dsn="postgres://replay.invalid/unused")
        self.assertEqual(1, status, out)
        self.assertIn("No new daemon migrations", out)
        self.assertEqual([], calls)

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
