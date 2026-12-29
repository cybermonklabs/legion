"""Controls for the command: the exit code of each result, over small fixtures.

The contract's codes hold everywhere: 0 pass, 1 fail, 2 incomplete or UNKNOWN.
"""

import json
import ast
import pathlib
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from inventory import cli, evidence
from inventory.testrun import Run, bazel_report

GO_REPORT = ('<?xml version="1.0"?><testsuites><testsuite name="p">'
             '<testcase name="TestA"/></testsuite></testsuites>')
BUN_REPORT = ('<?xml version="1.0"?><testsuites name="bun test"><testsuite name="x.test.ts">'
              '<testcase name="adds" file="x.test.ts" line="4"/></testsuite></testsuites>')

LABEL = "//p:t_test"
VARIANT = {"Label": LABEL, "Files": ["p/a_test.go"], "Tags": [], "Arch": "amd64", "Run": "",
           "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": True}
PLAN = {"schema": "legion.inventory.plan.v1", "excluded": [], "restricted": [], "unknown": [],
        "commit": "c0ffee",
        "targets": [{"label": LABEL, "runner": "go", "binary": "//p:t_inner", "variant": VARIANT,
                     "unknown": []}]}
CENSUS = {"Label": LABEL, "Names": ["TestA"], "Absent": []}
CASES = {"Label": LABEL, "Files": ["p/a_test.go"], "Subtests": [], "Computed": [], "Skips": [],
         "Unknown": []}

INVENTORY = {"schema": "legion.inventory.v1", "commit": "c0ffee", "status": "complete",
             "restricted": [], "excluded": [], "unknown": [], "unreadable": [],
             "evidence_run": {"invocation": "gather-1", "options": [], "option_words": 2},
             "targets": [
                 {"label": LABEL, "runner": "go", "status": "complete", "unknown": [],
                  "tests": [{"name": "TestA", "kind": "top", "evidence": ["list", "run"]}]}]}


def rule(name, kind, *, srcs=(), tags=()):
    return json.dumps({"type": "RULE", "rule": {
        "name": name, "ruleClass": kind,
        "attribute": [{"name": "srcs", "stringListValue": list(srcs)},
                      {"name": "tags", "stringListValue": list(tags)}],
        "ruleInput": list(srcs), "ruleOutput": []}})


CONFIGURATION = "bazel test --config=ci --nocache_test_results"


def observations(label, tests, *, cached=False, run="inv-1", role="under-test",
                 commit="c0ffee", configuration=CONFIGURATION):
    return {"schema": "legion.inventory.observations.v1", "run": run, "commit": commit,
            "invocation": f"{run}-invocation", "options": ["--cache_test_results=0"],
            "option_words": 2, "configuration": configuration, "role": role,
            "unknown": [], "unreadable": [], "targets": [
                {"label": label, "status": "PASSED", "cached": cached,
                 "actions": [{"run": 1, "shard": 1, "attempt": 1, "status": "PASSED",
                              "writer": "test"}],
                 "tests": [{"name": name, "result": result,
                            "attempt": {"run": 1, "shard": 1, "attempt": 1}}
                           for name, result in tests]}]}


class Scene:
    """One Go target's evidence, laid out as collect.sh lays it out."""

    def __init__(self, temp):
        self.root = Path(temp)
        (self.root / "lists").mkdir()
        self.write("plan.json", json.dumps(PLAN))
        self.write("census.jsonl", json.dumps(CENSUS) + "\n")
        self.write("cases.jsonl", json.dumps(CASES) + "\n")
        self.write(f"lists/{evidence.mangle(LABEL)}.txt", "TestA\n")
        self.write("hand.tsv", "# target\tcase\treason\n")
        self.ran(LABEL, GO_REPORT)
        # `collect.sh` passes `--unreadable` to both documents of every run, so the scene does
        # too, and a case that asks what a document without it says passes `unreadable=None`.
        self.write("unknown.txt", "")

    def write(self, name, text):
        path = self.root / name
        path.write_text(text)
        return str(path)

    def ran(self, label, report):
        """The run of this scene: one test action of one target, and the report it left."""
        Run("inv-1").add(label, report).write(self.root)

    def path(self, name):
        return str(self.root / name)

    def read(self, name):
        return json.loads((self.root / name).read_text())

    def build(self, *extra, unreadable="unknown.txt"):
        gathered = ["--unreadable", self.path(unreadable)] if unreadable else []
        if "--commit" not in extra:
            gathered += ["--commit", "c0ffee"]
        return cli.main(["build", "--plan", self.path("plan.json"),
                         "--census", self.path("census.jsonl"), "--cases", self.path("cases.jsonl"),
                         "--lists", self.path("lists"), "--testlogs", self.path("testlogs"),
                         "--bep", self.path("bep.json"), *gathered,
                         "--out", self.path("inventory.json"), *extra])

    def observe(self, *extra, commit="c0ffee", configuration=CONFIGURATION, role="under-test",
                unreadable="unknown.txt"):
        words = ["observe", "--bep", self.path("bep.json"),
                 "--testlogs", self.path("testlogs"), "--plan", self.path("plan.json"),
                 "--out", self.path("observations.json")]
        if unreadable:
            words += ["--unreadable", self.path(unreadable)]
        for flag, value in (("--commit", commit), ("--configuration", configuration),
                            ("--role", role)):
            if value is not None:
                words += [flag, value]
        return cli.main([*words, *extra])

    def compare(self, inventory, observed, *extra, references=None):
        """The references default to one separate unchanged run: these fixtures describe one
        target, and a comparison with no reference is refused."""
        self.write("inventory.json", json.dumps(inventory))
        paths = []
        for number, document in enumerate(observed, 1):
            paths += ["--observed", self.write(f"observed-{number}.json", json.dumps(document))]
        if references is None and observed:
            references = [observations(LABEL, [("TestA", "pass")], run="reference-run",
                                       role="reference")]
        for number, document in enumerate(references or (), 1):
            paths += ["--reference", self.write(f"reference-{number}.json", json.dumps(document))]
        return cli.main(["compare", "--inventory", self.path("inventory.json"), *paths, *extra])


def saved(root, *rules, commit="c0ffee"):
    """A saved answer of the query of the graph, and beside it the commit it is of."""
    (root / "rules.jsonl").write_text("".join(line + "\n" for line in rules))
    if commit is not None:
        (root / "rules.jsonl.commit").write_text(commit + "\n")


class PlanTests(unittest.TestCase):
    def setUp(self):
        """Bazel runs these tests in a tree git knows nothing of."""
        for held in (mock.patch.object(cli.bun_timeouts, "tracked_files", return_value=set()),
                     mock.patch.object(cli, "_head", return_value="c0ffee")):
            held.start()
            self.addCleanup(held.stop)

    def planned(self, root, *, head="c0ffee"):
        """The exit code and the plan of the graph saved under `root`, in a tree at `head`."""
        (root / "executables.tsv").write_text("//p:shell_test\tp/shell_test\n")
        with mock.patch.object(cli, "_head", return_value=head):
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--executables", str(root / "executables.tsv"),
                             "--out", str(root / "plan.json")])
        return code, json.loads((root / "plan.json").read_text())

    def test_the_plan_names_the_commit_of_its_graph(self):
        with TemporaryDirectory() as temp:
            saved(Path(temp), rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]))
            code, document = self.planned(Path(temp))
        self.assertEqual((code, document["commit"]), (0, "c0ffee"))

    def test_a_graph_saved_at_another_commit_is_refused(self):
        """A target added since is in no rule of it, and the plan would name nothing left out."""
        for commit, said in (("0ld", "is of 0ld and this tree of c0ffee"),
                             (None, "nothing says which commit the saved rule graph")):
            with self.subTest(commit=commit), TemporaryDirectory() as temp:
                saved(Path(temp), rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]),
                      commit=commit)
                code, document = self.planned(Path(temp))
                self.assertEqual(code, 2)
                line, = document["unknown"]
                self.assertIn(said, line)

    def test_the_answer_of_its_own_query_is_saved_with_its_commit(self):
        """So a later plan of the same tree reads it, and a plan of a later tree refuses it."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            lines = [rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"])]
            with mock.patch("bazel_patterns.query_lines", return_value=lines):
                self.assertEqual(self.planned(root)[0], 0)
            self.assertEqual((root / "rules.jsonl.commit").read_text(), "c0ffee\n")
            self.assertEqual(self.planned(root)[0], 0)
            self.assertEqual(self.planned(root, head="n3w")[0], 2)

    def test_a_tree_whose_files_git_does_not_list_is_named(self):
        """A Bun target's files are picked from the tracked ones, so a listing that failed and a
        tree with no Bun file are otherwise one plan."""
        failed = subprocess.CalledProcessError(128, ["git", "ls-files"])
        with TemporaryDirectory() as temp, \
                mock.patch.object(cli.bun_timeouts, "tracked_files", side_effect=failed):
            root = Path(temp)
            saved(root, rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]))
            (root / "executables.tsv").write_text("//p:shell_test\tp/shell_test\n")
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--executables", str(root / "executables.tsv"),
                             "--out", str(root / "plan.json")])
            document = json.loads((root / "plan.json").read_text())
        self.assertEqual(code, 2)
        line, = document["unknown"]
        self.assertIn("the tracked files could not be listed", line)
        self.assertIn("ls-files", line)

    def test_a_graph_with_a_harness_test_plans_it_and_passes(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            saved(root, rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]))
            (root / "executables.tsv").write_text("//p:shell_test\tp/shell_test\n")
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--executables", str(root / "executables.tsv"),
                             "--out", str(root / "plan.json")])
            document = json.loads((root / "plan.json").read_text())
        self.assertEqual(code, 0)
        self.assertEqual([target["label"] for target in document["targets"]], ["//p:shell_test"])
        self.assertEqual(document["targets"][0]["executable"], "p/shell_test")

    def test_a_plan_with_no_answer_of_the_configured_graph_is_incomplete(self):
        """Without it nothing but the run under test names the case of a report Bazel writes."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            saved(root, rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]))
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--out", str(root / "plan.json")])
            document = json.loads((root / "plan.json").read_text())
        self.assertEqual(code, 2)
        self.assertIsNone(document["targets"][0]["executable"])

    def test_an_executables_answer_that_cannot_be_read_is_named(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            saved(root, rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"]))
            (root / "executables.tsv").write_text("//p:shell_test p/shell_test\n")
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--executables", str(root / "executables.tsv"),
                             "--out", str(root / "plan.json")])
            document = json.loads((root / "plan.json").read_text())
        self.assertEqual(code, 2)
        self.assertTrue(any("executables of the configured graph" in line
                            for line in document["unknown"]), document["unknown"])

    def test_a_graph_that_names_no_test_is_incomplete(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            saved(root, rule("//p:library", "go_library"))
            code = cli.main(["plan", "--rules", str(root / "rules.jsonl"), "--root", str(root),
                             "--out", str(root / "plan.json")])
        self.assertEqual(code, 2)


class TreeCommitTests(unittest.TestCase):
    """Which commit a tree is, by git itself. A tree with a change in it is none."""

    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.git("init", "-q")
        (self.root / "BUILD.bazel").write_text("one\n")
        (self.root / ".gitignore").write_text("out\n")
        self.git("add", "-A")
        self.git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c",
                 "commit.gpgsign=false", "commit", "-qm", "one")

    def git(self, *args):
        return cli._git(str(self.root), *args)

    def plan(self, *, saved_as, during=lambda: None):
        """The exit code and the plan of this tree, whose query answers one target. `during` is
        done while Bazel answers."""
        out = self.root / "out"
        out.mkdir(exist_ok=True)
        (out / "executables.tsv").write_text("//p:shell_test\tp/shell_test\n")
        lines = [rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"])]

        def answer(*_, **__):
            during()
            return lines

        with mock.patch("bazel_patterns.query_lines", side_effect=answer), \
                mock.patch.object(cli.bun_timeouts, "tracked_files", return_value=set()):
            code = cli.main(["plan", "--rules", str(out / saved_as), "--root", str(self.root),
                             "--executables", str(out / "executables.tsv"),
                             "--out", str(out / "plan.json")])
        return code, json.loads((out / "plan.json").read_text())

    def test_a_tree_with_no_change_is_its_head_whatever_git_ignores(self):
        code, document = self.plan(saved_as="rules.jsonl")
        self.assertEqual((code, document["commit"]),
                         (0, self.git("rev-parse", "HEAD").strip()), document["unknown"])

    def test_a_tree_with_a_change_is_no_commit_and_its_graph_stays_refused(self):
        """Also once the change is gone: the saved graph is of the change."""
        for path in ("BUILD.bazel", "added.sh"):
            with self.subTest(path=path):
                name = f"rules-{path}.jsonl"
                (self.root / path).write_text("two\n")
                code, document = self.plan(saved_as=name)
                self.assertEqual((code, document["commit"]), (2, None))
                line, = document["unknown"]
                self.assertIn("is no commit: it holds 1 changes", line)
                self.assertIn(path, line)
                self.assertFalse((self.root / "out" / f"{name}.commit").exists())
                self.git("checkout", "-q", "--", ".")
                self.git("clean", "-qf")
                self.assertEqual(self.plan(saved_as=name)[0], 2)

    def test_a_tree_that_changed_while_bazel_answered_gives_the_graph_no_commit(self):
        code, document = self.plan(
            saved_as="rules.jsonl",
            during=lambda: (self.root / "BUILD.bazel").write_text("two\n"))
        self.assertEqual((code, document["commit"]), (2, None))
        line, = document["unknown"]
        self.assertIn("after it, so nothing says what the rule graph is of", line)
        self.assertFalse((self.root / "out/rules.jsonl.commit").exists())

    def test_the_commit_of_an_answer_that_is_gone_is_not_the_new_ones(self):
        (self.root / "out").mkdir()
        stamp = self.root / "out/rules.jsonl.commit"
        stamp.write_text(self.git("rev-parse", "HEAD"))
        (self.root / "BUILD.bazel").write_text("two\n")
        self.assertEqual(self.plan(saved_as="rules.jsonl")[0], 2)
        self.assertFalse(stamp.exists())


class PlanCommitTests(unittest.TestCase):
    """A plan is of one commit, and a run or an inventory of another one is not read by it."""

    def test_a_plan_of_another_commit_or_of_none_is_named(self):
        for commit in ("0ld", None):
            with self.subTest(commit=commit), TemporaryDirectory() as temp:
                scene = Scene(temp)
                scene.write("plan.json", json.dumps({**PLAN, "commit": commit}))
                self.assertEqual(scene.build("--commit", "c0ffee"), 2)
                self.assertTrue([line for line in scene.read("inventory.json")["unknown"]
                                 if "rule graph is of" in line])
                self.assertEqual(scene.observe(), 2)
                self.assertTrue([line for line in scene.read("observations.json")["unknown"]
                                 if "rule graph is of" in line])


class BuildTests(unittest.TestCase):
    def test_the_gathered_evidence_builds_a_complete_inventory(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build()
            document = scene.read("inventory.json")
        self.assertEqual(code, 0)
        self.assertEqual(document["status"], "complete")
        self.assertEqual([test["name"] for test in document["targets"][0]["tests"]], ["TestA"])

    def test_a_declared_skip_list_that_cannot_be_read_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.write("skips.sh", "#!/usr/bin/env bash\necho nothing\n")
            code = scene.build("--skips", scene.path("skips.sh"))
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("skips.sh" in line for line in document["unknown"]))

    def test_a_declared_skip_list_that_is_absent_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build("--skips", scene.path("gone-skips.sh"))
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertTrue(any("gone-skips.sh" in line for line in document["unknown"]))

    def test_a_hand_list_that_is_absent_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build("--hand", scene.path("gone-cases.tsv"))
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertTrue(any("gone-cases.tsv" in line for line in document["unknown"]))

    def test_a_malformed_hand_list_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.write("hand.tsv", "//p:t_test\tTestA/dynamic\n")
            code = scene.build("--hand", scene.path("hand.tsv"))
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertTrue(any("hand.tsv" in line for line in document["unknown"]))

    def test_a_readable_hand_list_builds_a_complete_inventory(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build("--hand", scene.path("hand.tsv"))
        self.assertEqual(code, 0)

    def test_what_the_gatherer_could_not_read_makes_the_inventory_unknown(self):
        """`collect.sh` writes every item it could not read to `unknown.txt`. Without the items
        the inventory says nothing of them, and a comparison over the saved files reads that
        gathering as one that found everything. The empty file is the control: the item makes
        the difference, not the flag."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            self.assertEqual(scene.build(), 0)
            scene.write("unknown.txt",
                        "//p:other_test: -test.list failed, so its tests could not be named\n")
            code = scene.build()
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertEqual(document["status"], "unknown")
        self.assertIn("//p:other_test: -test.list failed, so its tests could not be named",
                      document["unknown"])
        self.assertEqual(document["unreadable"], [
            "//p:other_test: -test.list failed, so its tests could not be named"])

    def test_an_inventory_built_without_the_gatherers_notes_says_so(self):
        """A gathering that reported UNKNOWN and a gatherer nobody asked would otherwise be one
        document, so the file records which it is."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build(unreadable=None)
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertIsNone(document["unreadable"])
        self.assertTrue(any("the gatherer of this evidence" in line
                            for line in document["unknown"]), document["unknown"])

    def test_a_file_of_unknown_items_that_cannot_be_read_is_itself_unknown(self):
        """The gatherer's own account is then unread, so the field that holds it says so. The
        failure is this command's and not an item the gatherer named."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.build(unreadable="gone-unknown.txt")
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertIsNone(document["unreadable"])
        self.assertTrue(any("gone-unknown.txt" in line for line in document["unknown"]))

    def test_what_the_command_itself_could_not_read_is_no_item_of_the_gatherer(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.write("unknown.txt", "//p:other_test: the run left no test report\n")
            code = scene.build("--hand", scene.path("gone-cases.tsv"))
            document = scene.read("inventory.json")
        self.assertEqual(code, 2)
        self.assertEqual(document["unreadable"], ["//p:other_test: the run left no test report"])
        self.assertTrue(any("gone-cases.tsv" in line for line in document["unknown"]))

    def test_a_build_event_file_the_command_cannot_read_is_named(self):
        """`--bep ""` gives no file and a path that holds nothing gives an unreadable one. Each
        is an UNKNOWN line, as it is for `--skips`, `--hand` and `--unreadable`, rather than an
        exception out of the command, which no exit code of the contract describes."""
        for given, words, evidence_run in (
                ("", "no build event file of the run that wrote the reports was given", None),
                ("gone-bep.json", "the build event file could not be read",
                 {"invocation": None, "options": None, "option_words": None})):
            with self.subTest(bep=given):
                with TemporaryDirectory() as temp:
                    scene = Scene(temp)
                    code = cli.main(["build", "--plan", scene.path("plan.json"),
                                     "--census", scene.path("census.jsonl"),
                                     "--cases", scene.path("cases.jsonl"),
                                     "--lists", scene.path("lists"),
                                     "--testlogs", scene.path("testlogs"),
                                     "--unreadable", scene.path("unknown.txt"),
                                     "--bep", scene.path(given) if given else "",
                                     "--out", scene.path("inventory.json")])
                    document = scene.read("inventory.json")
                self.assertEqual(code, 2)
                self.assertEqual(document["status"], "unknown")
                self.assertEqual(document["evidence_run"], evidence_run)
                self.assertTrue(any(words in line for line in document["unknown"]),
                                document["unknown"])


class ObserveTests(unittest.TestCase):
    def test_a_run_that_reports_its_target_passes(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.observe()
            document = scene.read("observations.json")
        self.assertEqual(code, 0)
        self.assertEqual(document["unknown"], [])
        self.assertEqual([test["name"] for test in document["targets"][0]["tests"]], ["TestA"])

    def test_a_build_event_file_that_names_no_test_action_is_incomplete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.write("bep.json", "")
            code = scene.observe()
            document = scene.read("observations.json")
        self.assertEqual(code, 2)
        self.assertTrue(any("no test action" in line for line in document["unknown"]))

    def test_a_bun_report_the_plan_does_not_name_is_incomplete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.ran("//c:bun_test", BUN_REPORT)
            code = scene.observe()
            document = scene.read("observations.json")
        self.assertEqual(code, 2)
        self.assertEqual(document["targets"][0]["tests"], [])
        self.assertTrue(any("//c:bun_test" in line for line in document["unknown"]))

    def test_a_bun_report_the_plan_names_carries_its_directory(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.ran("//c:bun_test", BUN_REPORT)
            scene.write("plan.json", json.dumps({
                "schema": "legion.inventory.plan.v1", "commit": "c0ffee",
                "excluded": [], "unknown": [], "targets": [
                    {"label": "//c:bun_test", "runner": "bun", "unknown": [],
                     "bun": {"directory": "packages/contracts",
                             "files": ["packages/contracts/x.test.ts"]}}]}))
            code = scene.observe()
            document = scene.read("observations.json")
        self.assertEqual(code, 0)
        self.assertEqual([test["name"] for test in document["targets"][0]["tests"]],
                         ['["packages/contracts/x.test.ts","adds"]'])

    def test_what_the_gatherer_could_not_read_reaches_the_observations(self):
        """The run's own document carries the gatherer's items as the inventory does: one
        gathering, one account of what it could not read, in both files it wrote."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.write("unknown.txt", "//p:other_test: the run left no test report\n")
            code = scene.observe()
            document = scene.read("observations.json")
        self.assertEqual(code, 2)
        self.assertIn("//p:other_test: the run left no test report", document["unknown"])
        self.assertEqual(document["unreadable"], ["//p:other_test: the run left no test report"])

    def test_a_file_of_unknown_items_the_command_cannot_read_is_named(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.observe(unreadable="gone-unknown.txt")
            document = scene.read("observations.json")
        self.assertEqual(code, 2)
        self.assertIsNone(document["unreadable"])
        self.assertTrue(any("gone-unknown.txt" in line for line in document["unknown"]))

    def test_an_observation_built_without_the_gatherers_notes_says_so(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.observe(unreadable=None)
            document = scene.read("observations.json")
        self.assertEqual(code, 2)
        self.assertIsNone(document["unreadable"])
        self.assertTrue(any("the gatherer of this run" in line
                            for line in document["unknown"]), document["unknown"])


class CompareTests(unittest.TestCase):
    def test_a_run_that_reports_each_expected_test_passes(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.compare(INVENTORY, [observations(LABEL, [("TestA", "pass")])])
        self.assertEqual(code, 0)

    def test_a_skip_the_inventory_does_not_declare_fails(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.compare(INVENTORY, [observations(LABEL, [("TestA", "skip")])])
        self.assertEqual(code, 1)

    def test_an_expected_test_the_run_does_not_report_is_incomplete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.compare(INVENTORY, [observations(LABEL, [])])
        self.assertEqual(code, 2)

    def test_a_wholly_cached_run_is_incomplete_and_passes_only_where_cache_is_allowed(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            cached = [observations(LABEL, [("TestA", "pass")], cached=True)]
            self.assertEqual(scene.compare(INVENTORY, cached), 2)
            self.assertEqual(scene.compare(INVENTORY, cached, "--allow-cached"), 0)

    def test_two_reference_runs_are_both_read_and_named(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            first = observations(LABEL, [("TestA", "pass")], run="ref-a", role="reference")
            second = observations(LABEL, [("TestA", "pass")], run="ref-b", role="reference")
            code = scene.compare(INVENTORY, [observations(LABEL, [("TestA", "pass")])],
                                 "--out", scene.path("verdict.json"),
                                 references=[first, second])
            document = scene.read("verdict.json")
        self.assertEqual(code, 0)
        self.assertEqual(document["references"], ["ref-a", "ref-b"])

    def test_two_reference_runs_that_disagree_are_incomplete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            first = observations(LABEL, [("TestA", "pass")], run="ref-a", role="reference")
            second = observations(LABEL, [], run="ref-b", role="reference")
            code = scene.compare(INVENTORY, [observations(LABEL, [("TestA", "pass")])],
                                 references=[first, second])
        self.assertEqual(code, 2)

    def test_a_comparison_with_no_reference_is_incomplete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            code = scene.compare(INVENTORY, [observations(LABEL, [("TestA", "pass")])],
                                 references=[])
        self.assertEqual(code, 2)

    def test_a_selection_of_the_targets_passes_only_where_the_caller_says_it_judges_one(self):
        """The flag is the caller's statement, so the command must carry it: without it the
        inventory a `--target` selection narrowed is refused, and nothing on the command line
        would say that the statement was dropped."""
        held = json.loads(json.dumps(INVENTORY))
        held["restricted"] = ["//x:a_test"]
        observed = [observations(LABEL, [("TestA", "pass")])]
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            refused = scene.compare(held, observed, "--out", scene.path("refused.json"))
            allowed = scene.compare(held, observed, "--subset", "--out", scene.path("allowed.json"))
            named = scene.read("refused.json")
            verdict = scene.read("allowed.json")
        self.assertEqual(refused, 2)
        self.assertEqual([row["kind"] for row in named["findings"]], ["inventory-restricted"])
        self.assertEqual(allowed, 0)
        self.assertEqual(verdict["waived"]["restricted"], ["//x:a_test"])


class RoleTests(unittest.TestCase):
    def test_the_command_takes_only_the_four_roles(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            with self.assertRaises(SystemExit):
                scene.observe(role="whatever")
            self.assertEqual(scene.observe(role="reference"), 0)
            self.assertEqual(scene.read("observations.json")["role"], "reference")


class StubAgreementTests(unittest.TestCase):
    """tools/inventory/collect.test.sh drives a stub of this command, and a required flag the
    stub does not know is a break the collector's suite cannot see. The stub's table is read
    from the harness and held to what this parser really refuses."""

    def required_of_the_stub(self):
        text = (pathlib.Path(__file__).resolve().parent / "collect.test.sh").read_text()
        start = text.index("required = {")
        table = text[start + len("required = ") : text.index("}", start) + 1]
        return {command: set(flags) for command, flags in ast.literal_eval(table).items()}

    def test_the_stub_requires_what_the_parser_requires(self):
        for command, flags in sorted(self.required_of_the_stub().items()):
            with self.subTest(command=command):
                self.assertEqual(flags, required_flags(command))


def required_flags(command):
    """Every flag argparse refuses to run `command` without."""
    found = set()
    for action in cli.parser()._subparsers._group_actions[0].choices[command]._actions:
        if getattr(action, "required", False) and action.option_strings:
            found.add(action.option_strings[0].lstrip("-"))
    return found


HARNESS = "//p:shell_test"
# Bazel's report of a test that failed and wrote none, as two real runs left it: a target of 12
# cases killed at its 60 seconds, and a target of one case that failed.
DASHBOARD = "packages/dispatch/e2e_multiprocess_dashboard_12"
WORK_SUM = "bazel/go/check_go_work_sum"
TIMED_OUT = bazel_report(DASHBOARD, code=142, seconds=60)
ONE_CASE_FAILED = bazel_report(WORK_SUM, code=1, seconds=32)
TEST_WROTE = """<testsuites>
	<testsuite errors="0" failures="0" skipped="0" tests="{count}" time="12.782" name="d.TestLive">
{cases}	</testsuite>
</testsuites>
"""
TEST_CASE = '\t\t<testcase classname="daemon" name="{name}" time="1.0"></testcase>\n'


def test_wrote(names):
    return TEST_WROTE.format(count=len(names),
                             cases="".join(TEST_CASE.format(name=name) for name in names))


class HarnessRunTests(unittest.TestCase):
    """A target whose runner enumerates no case of its own, through build, observe and compare,
    on each shape of report. Before this rule every such target was refused: the inventory
    expected the label and the run reported the file Bazel ran, so all 2,585 of them, 60% of the
    public test targets, were incomplete however complete their run."""

    def tree(self, root, name, report, invocation):
        """One run's gathered evidence, of the one test action that left this report."""
        run = Run(invocation).add(HARNESS, report,
                                  status="TIMEOUT" if report == TIMED_OUT else None)
        run.write(root / name)
        return root / name

    def judge(self, root, reference_report, run_report, *, executable="p/shell_test"):
        """The inventory from the reference run, the observations of both runs, and the verdict
        of the run under test against them. Returns the exit code of each step."""
        entry = {"label": HARNESS, "runner": "target", "unknown": [], "shards": 0,
                 "executable": executable}
        (root / "plan.json").write_text(json.dumps(
            {"schema": "legion.inventory.plan.v1", "commit": "c0ffee", "targets": [entry], "excluded": [],
             "restricted": [], "unknown": []}))
        for name in ("census.jsonl", "cases.jsonl"):
            (root / name).write_text("")
        (root / "unknown.txt").write_text("")
        reference = self.tree(root, "ref", reference_report, "ref-1")
        under = self.tree(root, "under", run_report, "under-1")
        built = cli.main([
            "build", "--plan", str(root / "plan.json"),
            "--census", str(root / "census.jsonl"), "--cases", str(root / "cases.jsonl"),
            "--testlogs", str(reference / "testlogs"), "--bep", str(reference / "bep.json"),
            "--unreadable", str(root / "unknown.txt"), "--commit", "c0ffee",
            "--out", str(root / "inventory.json")])
        watched = []
        for name, role, run in (("ref", "reference", "ref-run"), ("under", "under-test", "under")):
            watched.append(cli.main([
                "observe", "--plan", str(root / "plan.json"),
                "--bep", str(root / name / "bep.json"),
                "--testlogs", str(root / name / "testlogs"), "--commit", "c0ffee",
                "--configuration", CONFIGURATION, "--role", role, "--run-id", run,
                "--unreadable", str(root / "unknown.txt"),
                "--out", str(root / f"{name}.json")]))
        judged = cli.main([
            "compare", "--inventory", str(root / "inventory.json"),
            "--reference", str(root / "ref.json"), "--observed", str(root / "under.json"),
            "--out", str(root / "verdict.json")])
        return built, watched, judged, json.loads((root / "verdict.json").read_text())

    def test_a_complete_run_of_a_report_bazel_wrote_passes(self):
        with TemporaryDirectory() as temp:
            report = bazel_report("p/shell_test")
            built, watched, judged, verdict = self.judge(Path(temp), report, report)
        self.assertEqual((built, watched, judged), (0, [0, 0], 0), verdict["findings"])
        self.assertEqual(verdict["summary"]["tests"], 1)

    def test_a_complete_run_of_a_report_the_test_wrote_passes(self):
        with TemporaryDirectory() as temp:
            report = test_wrote(["TestLive", "TestLive/readers"])
            built, watched, judged, verdict = self.judge(Path(temp), report, report)
        self.assertEqual((built, watched, judged), (0, [0, 0], 0), verdict["findings"])
        self.assertEqual(verdict["summary"]["tests"], 2)

    def test_a_case_taken_out_of_the_run_is_refused_though_its_run_passed(self):
        """The planted run reports one case of the two and exits as the whole one does."""
        with TemporaryDirectory() as temp:
            built, watched, judged, verdict = self.judge(
                Path(temp), test_wrote(["TestLive", "TestLive/readers"]),
                test_wrote(["TestLive"]))
        self.assertEqual((built, watched), (0, [0, 0]))
        self.assertEqual(judged, 2)
        finding, = [row for row in verdict["findings"] if row["kind"] == "test-not-observed"]
        self.assertIn("TestLive/readers", finding["detail"])

    def test_a_run_whose_report_came_from_the_other_writer_is_refused(self):
        """Bazel writes a report only where the test wrote none, so a run whose report the test
        wrote did not run the thing the reference ran, whatever names it holds."""
        with TemporaryDirectory() as temp:
            built, watched, judged, verdict = self.judge(
                Path(temp), bazel_report("p/shell_test"), test_wrote(["p/shell_test"]))
        self.assertEqual(built, 0)
        self.assertEqual(judged, 2)
        self.assertIn("observation-writer", {row["kind"] for row in verdict["findings"]})

    def test_a_run_whose_report_bazel_wrote_under_another_name_is_refused(self):
        with TemporaryDirectory() as temp:
            built, watched, judged, verdict = self.judge(
                Path(temp), bazel_report("p/shell_test"),
                bazel_report("p/other_test"))
        self.assertEqual(built, 0)
        self.assertEqual(judged, 2)
        self.assertIn("test-not-observed", {row["kind"] for row in verdict["findings"]})

    def test_a_target_whose_file_nothing_names_does_not_pass(self):
        with TemporaryDirectory() as temp:
            report = bazel_report("p/shell_test")
            built, watched, judged, verdict = self.judge(Path(temp), report, report,
                                                         executable=None)
        self.assertEqual(built, 2)
        self.assertEqual(judged, 2)

    def test_two_runs_that_ended_before_their_reports_do_not_pass(self):
        """The run Bazel stopped at its time is UNKNOWN on its own; the one that failed is not,
        and holds one case that nothing ended."""
        for executable, report, watched_as in ((DASHBOARD, TIMED_OUT, 2),
                                               (WORK_SUM, ONE_CASE_FAILED, 0)):
            with self.subTest(executable=executable), TemporaryDirectory() as temp:
                built, watched, judged, verdict = self.judge(
                    Path(temp), report, report, executable=executable)
            self.assertEqual((built, watched, judged), (2, [watched_as] * 2, 2))
            self.assertEqual(verdict["verdict"], "incomplete")
            self.assertTrue(any(row["kind"] == "inventory-unknown" and row["label"] == HARNESS
                                and "wrote no report" in row["detail"]
                                for row in verdict["findings"]), verdict["findings"])

    def test_a_one_case_target_is_complete_only_where_its_run_passed(self):
        passed = bazel_report(WORK_SUM)
        with TemporaryDirectory() as temp:
            built, _, judged, verdict = self.judge(Path(temp), passed, passed, executable=WORK_SUM)
        self.assertEqual((built, judged), (0, 0), verdict["findings"])
        with TemporaryDirectory() as temp:
            built, _, judged, verdict = self.judge(
                Path(temp), passed, ONE_CASE_FAILED, executable=WORK_SUM)
        self.assertEqual((built, judged), (0, 2))
        finding, = verdict["findings"]
        self.assertEqual((finding["kind"], finding["run"], finding["label"]),
                         ("test-unreported", "under", HARNESS))
        self.assertIn(WORK_SUM, finding["detail"])

    def test_a_known_list_whose_run_ended_before_its_report_names_each_test(self):
        names = [f"[chromium] case {number}" for number in range(1, 13)]
        with TemporaryDirectory() as temp:
            built, _, judged, verdict = self.judge(
                Path(temp), test_wrote(names), TIMED_OUT, executable=DASHBOARD)
        self.assertEqual((built, judged), (0, 2))
        found = [row["detail"] for row in verdict["findings"] if row["kind"] == "test-not-observed"]
        self.assertEqual(len(found), 12)
        self.assertIn("observation-writer", {row["kind"] for row in verdict["findings"]})


if __name__ == "__main__":
    unittest.main()
