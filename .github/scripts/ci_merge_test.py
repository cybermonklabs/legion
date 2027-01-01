import os
import shlex
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml

SCRIPT = Path(__file__).absolute().with_name("ci-merge.py")
WORKFLOW_FILE = SCRIPT.parents[1] / "workflows" / "ci.yaml"
WORKFLOW = ".github/workflows/ci.yaml"
HELPER = ".github/scripts/ci-required.py"
REBUILD = (
    "import importlib.util, sys\n"
    "spec = importlib.util.spec_from_file_location('ci_merge', sys.argv[1])\n"
    "module = importlib.util.module_from_spec(spec)\n"
    "spec.loader.exec_module(module)\n"
    "print(module.merged(sys.argv[2], sys.argv[3]))\n"
)
WRONG_HELPER = (
    "import os, subprocess\n"
    "def git(*args):\n"
    "    return subprocess.run(['git', *args], check=True, stdout=subprocess.PIPE, text=True).stdout.strip()\n"
    "merge, base, head = os.environ['CI_MERGE'], os.environ['CI_MERGE_BASE'], os.environ['PR_HEAD']\n"
    "git('fetch', '-q', '--unshallow', '--filter=blob:none', 'origin', os.environ['GITHUB_SHA'], base)\n"
    "tree = subprocess.run(['git', 'merge-tree', '--write-tree', '--no-messages', base, head],\n"
    "                      stdout=subprocess.PIPE, text=True).stdout.strip()\n"
    "wrong = git('commit-tree', {tree}, '-p', {first}, '-p', {second}, '-m', 'wrong merge')\n"
    "git('checkout', '-q', '--detach', wrong)\n"
    "print(wrong, base)\n"
)
CHANGING_HELPER = (
    "import pathlib, subprocess, sys\n"
    "printed = subprocess.run([sys.executable, '-I', {script!r}, 'checkout'], check=True,\n"
    "                         stdout=subprocess.PIPE, text=True).stdout\n"
    "pathlib.Path({path!r}).write_text('changed\\n')\n"
    "print(printed, end='')\n"
)
WRONG_HELPERS = {
    "the base's tree": WRONG_HELPER.format(tree="base + '^{tree}'", first="base", second="head"),
    "swapped parents": WRONG_HELPER.format(tree="tree", first="head", second="base"),
    "a changed tracked file": CHANGING_HELPER.format(script=str(SCRIPT), path="proposed.txt"),
    "an added file": CHANGING_HELPER.format(script=str(SCRIPT), path="added.txt"),
}
CONFLICTED_HELPER = WRONG_HELPER.format(tree="tree", first="base", second="head")


class MergeTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.work = Path(work.name)
        self.env = {name: value for name, value in os.environ.items()
                    if not name.startswith(("GIT_", "GITHUB_", "CI_", "PR_"))}
        self.env |= {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
                     "GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.com",
                     "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com"}
        self.origin = self.work / "origin"
        self.git(self.origin.parent, "init", "-q", "-b", "main", str(self.origin))
        self.git(self.origin, "config", "uploadpack.allowFilter", "true")
        self.git(self.origin, "config", "uploadpack.allowAnySHA1InWant", "true")
        for path, text in ((WORKFLOW, "workflow\n"), (HELPER, "helper\n"), ("shared.txt", "one\n")):
            self.write(path, text)
        self.base = self.commit("base")
        self.git(self.origin, "checkout", "-q", "-b", "proposal")
        self.write("proposed.txt", "proposed\n")
        self.head = self.commit("proposal")
        self.git(self.origin, "checkout", "-q", "main")
        self.merge = self.github_merge(self.base)
        self.clones = 0

    def git(self, cwd, *args, env=None):
        return subprocess.run(["git", *args], cwd=cwd, env=env or self.env, check=True,
                              stdout=subprocess.PIPE, text=True).stdout.strip()

    def write(self, path, text):
        file = self.origin / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def commit(self, message):
        self.git(self.origin, "add", "-A")
        self.git(self.origin, "commit", "-q", "-m", message)
        return self.git(self.origin, "rev-parse", "HEAD")

    def github_merge(self, base):
        tree = self.git(self.origin, "merge-tree", "--write-tree", base, self.head)
        merge = self.git(self.origin, "commit-tree", tree, "-p", base, "-p", self.head, "-m", "GitHub's merge")
        self.git(self.origin, "update-ref", "refs/pull/7/merge", merge)
        self.git(self.origin, "update-ref", "refs/pull/7/head", self.head)
        return merge

    def advance(self, path, text):
        self.write(path, text)
        return self.commit(f"main changes {path}")

    def clone(self, depth, *, filtered=False):
        self.clones += 1
        directory = self.work / f"clone-{self.clones}"
        self.git(self.work, "init", "-q", str(directory))
        self.git(directory, "remote", "add", "origin", self.origin.as_uri())
        self.git(directory, "fetch", "-q", "--no-tags", f"--depth={depth}",
                 *(["--filter=blob:none"] if filtered else []), "origin", "refs/pull/7/merge")
        self.git(directory, "checkout", "-q", "--detach", "FETCH_HEAD")
        return directory

    def event(self, **changes):
        return self.env | {"GITHUB_REF": "refs/pull/7/merge", "GITHUB_SHA": self.merge, "PR_HEAD": self.head,
                           "PR_NUMBER": "7", "GITHUB_BASE_REF": "main"} | changes

    def choose(self, attempt, **changes):
        directory = self.clone(2, filtered=True)
        output = directory.parent / f"{directory.name}.output"
        env = self.event(GITHUB_RUN_ATTEMPT=str(attempt), GITHUB_OUTPUT=str(output),
                         GIT_AUTHOR_NAME="chooser", GIT_AUTHOR_DATE="@1000000000 +0000",
                         GIT_COMMITTER_NAME="chooser", GIT_COMMITTER_DATE="@1000000000 +0000") | changes
        result = subprocess.run([sys.executable, "-I", str(SCRIPT), "choose"], cwd=directory, env=env,
                                capture_output=True, text=True)
        written = output.read_text() if output.exists() else None
        outputs = dict(line.split("=", 1) for line in (written or "").splitlines())
        return result, outputs, directory

    def checkout(self, merge, base, config=(), **changes):
        directory = self.clone(1)
        for name, value in config:
            self.git(directory, "config", name, value)
        env = self.event(CI_MERGE=merge, CI_MERGE_BASE=base,
                         GIT_AUTHOR_NAME="checker", GIT_AUTHOR_DATE="@1100000000 +0000",
                         GIT_COMMITTER_NAME="checker", GIT_COMMITTER_DATE="@1100000000 +0000") | changes
        result = subprocess.run([sys.executable, "-I", str(SCRIPT), "checkout"], cwd=directory, env=env,
                                capture_output=True, text=True)
        return result, directory

    def comparison_step(self, directory, helper, merge, base, **changes):
        steps = yaml.safe_load(WORKFLOW_FILE.read_text())["jobs"]["ci"]["steps"]
        step, = [step for step in steps if step.get("name") == "Find the comparison base"]
        command = "python3 -I .github/scripts/ci-merge.py checkout"
        self.assertEqual(1, step["run"].count(command))
        script = directory.parent / f"{directory.name}.helper.py"
        script.write_text(helper)
        temp, written = directory.parent / f"{directory.name}.temp", directory.parent / f"{directory.name}.env"
        temp.mkdir()
        env = self.event(CI_MERGE=merge, CI_MERGE_BASE=base, GITHUB_EVENT_NAME="pull_request", PR_BASE_REF="main",
                         PR_BASE=self.base, PUSH_HEAD="", RUNNER_TEMP=str(temp), GITHUB_ENV=str(written)) | changes
        run = step["run"].replace(command, f"python3 -I {shlex.quote(str(script))} checkout")
        result = subprocess.run(["bash", "-c", run], cwd=directory, env=env, capture_output=True, text=True)
        return result, written.read_text() if written.exists() else ""

    def test_the_workflow_refuses_a_merge_that_is_not_the_head_on_its_base(self):
        tip = self.advance("later.txt", "later\n")
        _, outputs, _ = self.choose(2)
        chosen = ((outputs["merge"], tip), (self.merge, self.base))
        for merge, base in chosen:
            directory = self.clone(1)
            result, written = self.comparison_step(directory, SCRIPT.read_text(), merge, base)
            self.assertEqual(0, result.returncode, result.stderr)
            self.assertIn(f"TESTED_SHA={merge}\n", written)
            self.assertIn(f"LEGION_BASE_SHA={base}\n", written)
        for wrong, helper in WRONG_HELPERS.items():
            for merge, base in chosen:
                with self.subTest(wrong=wrong, merge=merge):
                    directory = self.clone(1)
                    result, written = self.comparison_step(directory, helper, merge, base)
                    self.assertNotEqual(0, result.returncode)
                    self.assertIn("::error::The tested merge", result.stderr)
                    self.assertEqual("", written)

    def test_the_workflow_refuses_a_merge_with_a_conflict_that_writes_a_tree(self):
        for name in ("one", "two"):
            self.advance(f"d/{name}.txt", f"{name}\n")
        self.git(self.origin, "checkout", "-q", "-b", "into-d")
        self.write("d/new.txt", "new\n")
        self.head = self.commit("adds a file to d")
        self.git(self.origin, "checkout", "-q", "main")
        self.merge = self.github_merge(self.git(self.origin, "rev-parse", "HEAD"))
        for name, side in (("one", "x"), ("two", "y")):
            self.write(f"{side}/{name}.txt", f"{name}\n")
            (self.origin / "d" / f"{name}.txt").unlink()
        tip = self.commit("splits d")
        conflict = subprocess.run(["git", "merge-tree", "--write-tree", "--no-messages", tip, self.head],
                                  cwd=self.origin, env=self.env, stdout=subprocess.PIPE, text=True)
        self.assertEqual(1, conflict.returncode)
        self.assertEqual(1, len(conflict.stdout.split()))
        result, written = self.comparison_step(self.clone(1), CONFLICTED_HELPER, self.merge, tip)
        self.assertNotEqual(0, result.returncode)
        self.assertIn("::error::The tested merge", result.stderr)
        self.assertEqual("", written)

    def test_a_job_with_another_commit_encoding_rebuilds_the_same_merge(self):
        tip = self.advance("later.txt", "later\n")
        _, outputs, _ = self.choose(2)
        result, tested = self.checkout(outputs["merge"], tip, config=[("i18n.commitEncoding", "ISO-8859-1")])
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(outputs["merge"], self.head_of(tested))

    def head_of(self, directory):
        return self.git(directory, "rev-parse", "HEAD")

    def test_the_first_attempt_tests_the_github_merge(self):
        self.advance("later.txt", "later\n")
        result, outputs, directory = self.choose(1)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual({"merge": self.merge, "base": self.base}, outputs)
        self.assertEqual(self.merge, self.head_of(directory))

    def test_a_later_attempt_on_an_unchanged_base_keeps_the_github_merge(self):
        result, outputs, directory = self.choose(2)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual({"merge": self.merge, "base": self.base}, outputs)
        self.assertEqual(self.merge, self.head_of(directory))

    def test_a_later_attempt_tests_the_head_on_the_current_base(self):
        tip = self.advance("later.txt", "later\n")
        result, outputs, directory = self.choose(2)
        self.assertEqual(0, result.returncode, result.stderr)
        fresh = outputs["merge"]
        self.assertEqual({"merge": fresh, "base": tip}, outputs)
        self.assertNotEqual(self.merge, fresh)
        self.assertEqual(fresh, self.head_of(directory))
        self.assertEqual(f"{fresh} {tip} {self.head}", self.git(directory, "rev-list", "--parents", "-1", fresh))
        self.assertIn(f"merged into main at {tip}: {fresh}", result.stdout)
        self.assertEqual("later\n", self.git(directory, "show", f"{fresh}:later.txt") + "\n")
        self.assertEqual("proposed\n", self.git(directory, "show", f"{fresh}:proposed.txt") + "\n")
        _, again, _ = self.choose(3)
        self.assertEqual(outputs, again)
        result, tested = self.checkout(fresh, tip)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(f"{fresh} {tip}", result.stdout.strip())
        self.assertEqual(fresh, self.head_of(tested))
        self.assertEqual("", self.git(tested, "status", "--porcelain"))
        self.assertEqual("later\n", (tested / "later.txt").read_text())

    def test_a_base_that_changes_the_workflow_keeps_the_github_merge(self):
        self.advance(WORKFLOW, "changed workflow\n")
        result, outputs, directory = self.choose(2)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual({"merge": self.merge, "base": self.base}, outputs)
        self.assertEqual(self.merge, self.head_of(directory))
        self.assertIn(f"::notice::main changed {WORKFLOW}", result.stdout)
        self.assertIn("push a new head", result.stdout)

    def test_a_base_that_conflicts_keeps_the_github_merge(self):
        self.advance("proposed.txt", "conflicting\n")
        result, outputs, directory = self.choose(2)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual({"merge": self.merge, "base": self.base}, outputs)
        self.assertEqual(self.merge, self.head_of(directory))
        self.assertIn("::warning::The pull request head does not merge cleanly", result.stdout)

    def test_a_changed_planner_names_the_tested_base(self):
        self.git(self.origin, "checkout", "-q", "proposal")
        self.write(HELPER, "proposed helper\n")
        self.head = self.commit("proposal changes the planner")
        self.git(self.origin, "checkout", "-q", "main")
        self.merge = self.github_merge(self.base)
        result, outputs, _ = self.choose(1)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(self.base, outputs["helper_ref"])
        tip = self.advance("later.txt", "later\n")
        result, outputs, _ = self.choose(2)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(tip, outputs["base"])
        self.assertEqual(tip, outputs["helper_ref"])

    def test_the_chooser_refuses_another_commit_than_the_github_merge(self):
        for changes in ({"PR_HEAD": self.base}, {"GITHUB_SHA": self.head}, {"PR_NUMBER": "8"}):
            with self.subTest(changes=changes):
                result, outputs, _ = self.choose(2, **changes)
                self.assertEqual(1, result.returncode)
                self.assertIn("::error::Expected the exact GitHub merge commit", result.stderr)
                self.assertEqual({}, outputs)

    def test_a_job_without_a_chosen_merge_tests_the_github_merge(self):
        for merge, base in (("", ""), (self.merge, self.base)):
            with self.subTest(merge=merge):
                result, tested = self.checkout(merge, base)
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(f"{self.merge} {self.base}", result.stdout.strip())
                self.assertEqual(self.merge, self.head_of(tested))
                self.assertEqual("false", self.git(tested, "rev-parse", "--is-shallow-repository"))

    def test_one_job_chooses_the_merge_itself_as_prepare_packages_would(self):
        tip = self.advance("later.txt", "later\n")
        _, chosen, _ = self.choose(2)
        result, tested = self.checkout("", "", LEGION_ONE_JOB="true", GITHUB_RUN_ATTEMPT="2")
        self.assertEqual(0, result.returncode, result.stderr)
        # The step reads the tested pair from the one line on stdout.
        self.assertEqual(f"{chosen['merge']} {tip}\n", result.stdout)
        self.assertIn(f"merged into main at {tip}: {chosen['merge']}", result.stderr)
        self.assertEqual(chosen["merge"], self.head_of(tested))
        self.assertEqual("later\n", (tested / "later.txt").read_text())
        result, written = self.comparison_step(self.clone(1), SCRIPT.read_text(), "", "",
                                               LEGION_ONE_JOB="true", GITHUB_RUN_ATTEMPT="2")
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertIn(f"TESTED_SHA={chosen['merge']}\n", written)
        self.assertIn(f"LEGION_BASE_SHA={tip}\n", written)
        for changes in ({"LEGION_ONE_JOB": "true", "GITHUB_RUN_ATTEMPT": "1"}, {"GITHUB_RUN_ATTEMPT": "2"},
                        {"LEGION_ONE_JOB": "false", "GITHUB_RUN_ATTEMPT": "2"}):
            with self.subTest(changes=changes):
                result, tested = self.checkout("", "", **changes)
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(f"{self.merge} {self.base}", result.stdout.strip())
                self.assertEqual(self.merge, self.head_of(tested))

    def test_a_job_refuses_another_commit_than_the_github_merge(self):
        result, tested = self.checkout("", "", PR_HEAD=self.base)
        self.assertEqual(1, result.returncode)
        self.assertIn("::error::Expected the pull request head as the second parent", result.stderr)
        result, tested = self.checkout("", "", GITHUB_SHA=self.head)
        self.assertEqual(1, result.returncode)
        self.assertIn("::error::Expected the GitHub pull request merge commit", result.stderr)
        self.assertEqual("", result.stdout)

    def test_a_job_refuses_a_merge_it_cannot_rebuild(self):
        tip = self.advance("later.txt", "later\n")
        tree = self.git(self.origin, "merge-tree", "--write-tree", tip, self.head)
        other = self.git(self.origin, "commit-tree", tree, "-p", tip, "-p", self.head, "-m", "another merge")
        self.git(self.origin, "update-ref", "refs/other", other)
        for merge, base, reason in ((other, tip, "could not rebuild the merge"),
                                    ("main", tip, "which are not commit names")):
            with self.subTest(merge=merge):
                result, tested = self.checkout(merge, base)
                self.assertEqual(1, result.returncode)
                self.assertIn(reason, result.stderr)
                self.assertEqual("", result.stdout)
                self.assertEqual(self.merge, self.head_of(tested))

    def test_a_job_refuses_a_merge_that_runs_another_workflow(self):
        tip = self.advance(WORKFLOW, "changed workflow\n")
        directory = self.clone(1)
        self.git(directory, "fetch", "-q", "--unshallow", "origin", tip, self.head)
        rebuilt = subprocess.run([sys.executable, "-I", "-c", REBUILD, str(SCRIPT), tip, self.head], cwd=directory,
                                 env=self.env, check=True, stdout=subprocess.PIPE, text=True).stdout.strip()
        result, tested = self.checkout(rebuilt, tip)
        self.assertEqual(1, result.returncode)
        self.assertIn("could not rebuild the merge", result.stderr)
        self.assertEqual(self.merge, self.head_of(tested))


if __name__ == "__main__":
    unittest.main()
