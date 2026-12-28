import contextlib
import io
import json
import os
import runpy
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import yaml

SCRIPT = Path(__file__).with_name("main-cache-parts.py")
WORKFLOW = Path(__file__).parents[1] / "workflows/main-cache.yaml"
MODULE = runpy.run_path(str(SCRIPT))
JOBS = yaml.safe_load(WORKFLOW.read_text())["jobs"]
DIVISION = {"a": ("a", "c/d"), "deep": ("a/b/deep",)}
PACKAGES = {
    "": "rest",
    "new-tomorrow": "rest",
    "a": "a",
    "a/new-tomorrow": "a",
    "a/b": "a",
    "a/b/deep": "deep",
    "a/b/deep/er": "deep",
    "a/b/deeper": "a",
    "ab": "rest",
    "c": "rest",
    "c/d/e": "a",
}


class MainCachePartsTest(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.dict(MODULE["PARTS"], DIVISION, clear=True))
        tree = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(contextlib.chdir(tree))
        for package in PACKAGES:
            Path(package).mkdir(parents=True, exist_ok=True)
            Path(package, "BUILD.bazel").touch()
        subprocess.run(["git", "init", "-q"], check=True)
        subprocess.run(["git", "add", "-A"], check=True)
        self.temp = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.selection = self.temp / "affected-targets.txt"

    def divide(self, *labels, into="parts"):
        self.selection.write_text("".join(f"{label}\n" for label in labels))
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed), contextlib.redirect_stderr(io.StringIO()):
            MODULE["divide"](self.selection, self.temp / into)
        listed = json.loads(printed.getvalue())
        self.assertEqual(listed, sorted(file.stem for file in (self.temp / into).iterdir()))
        return {part: (self.temp / into / f"{part}.txt").read_text().split() for part in listed}

    def refusal(self, directory):
        with self.assertRaises(SystemExit) as refused:
            MODULE["check"](self.selection, directory)
        return refused.exception.code.splitlines()

    def test_every_target_puts_each_tracked_package_in_the_part_of_its_deepest_directory(self):
        want = {}
        for package, part in PACKAGES.items():
            want.setdefault(part, []).append(f"//{package}:all")
        self.assertEqual(self.divide("//..."), {part: sorted(labels) for part, labels in want.items()})

    def test_a_selection_of_targets_is_divided_as_its_packages_are(self):
        labels = [f"{prefix}//{package}:x" for package in PACKAGES for prefix in ("", "@@")]
        parts = self.divide(*labels, "@@rules_go//a:x")
        self.assertEqual(sorted(sum(parts.values(), [])), sorted([*labels, "@@rules_go//a:x"]))
        for part, held in parts.items():
            for label in held:
                package = label.partition("//")[2].removesuffix(":x")
                self.assertEqual(part, "rest" if label.startswith("@@rules_go") else PACKAGES[package], label)

    def test_a_part_with_no_target_is_not_listed(self):
        self.assertEqual(self.divide("//a:x"), {"a": ["//a:x"]})

    def test_a_selection_of_nothing_is_one_empty_part(self):
        self.assertEqual(self.divide(), {"rest": []})

    def test_a_pattern_that_is_no_label_is_refused(self):
        for line in ("//a/...", "-//a:x", "a"):
            with self.subTest(line=line), self.assertRaisesRegex(SystemExit, "is no target label"):
                self.divide("//c:x", line)

    def test_a_package_with_a_target_named_all_is_refused(self):
        for text, refused in (('sh_library(name = "all")\n', True), ('sh_library(name = "all_files")\n', False)):
            Path("a/b/BUILD.bazel").write_text(text)
            with self.subTest(text=text), self.assertRaisesRegex(SystemExit, "a/b/BUILD.bazel") if refused else contextlib.nullcontext():
                self.divide("//...")

    def test_the_check_names_a_target_that_the_division_leaves_out_or_repeats(self):
        for into, selected in (("all", ["//..."]), ("some", [f"//{package}:x" for package in PACKAGES])):
            name = "all" if into == "all" else "x"
            directory = self.temp / into
            with self.subTest(selected=into):
                self.divide(*selected, into=into)
                MODULE["check"](self.selection, directory)
                rest = directory / "rest.txt"
                text = rest.read_text()
                rest.write_text(text.replace(f"//:{name}\n", ""))
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //:{name} is in 0 parts, not 1"])
                rest.write_text(f"{text}//a:{name}\n")
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //a:{name} is in 2 parts, not 1"])
                rest.write_text(f"{text}//gone:{name}\n")
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //gone:{name} is in a part and not selected"])
                rest.unlink()
                self.assertEqual(len(self.refusal(directory)), list(PACKAGES.values()).count("rest"))


class MainCacheJobsTest(unittest.TestCase):
    def test_a_part_that_did_not_pass_leaves_the_run_unsuccessful(self):
        for name, job in JOBS.items():
            with self.subTest(job=name):
                self.assertFalse({"if", "continue-on-error"} & job.keys())
        self.assertEqual(JOBS["main-cache"]["needs"], "select")


class MainCacheWorkflowTest(unittest.TestCase):
    """Run the steps that carry the selection from select to the parts, with a stand-in for Bazel."""

    @classmethod
    def setUpClass(cls):
        shared = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        cls.tree = shared / "tree"
        origin = shared / "origin"
        subprocess.run(["git", "init", "-q", "-b", "main", origin], check=True)
        for path in ("lint", "packages/daemon", ".github/scripts"):
            (origin / path).mkdir(parents=True)
        for path in ("BUILD.bazel", "lint/BUILD.bazel", "packages/daemon/BUILD.bazel"):
            (origin / path).touch()
        for name in ("main-cache-parts.py", "ci-build-and-test.sh", "ci-failed-targets.py", "ci-oom-kills.sh"):
            (origin / ".github/scripts" / name).write_bytes(SCRIPT.with_name(name).read_bytes())
            (origin / ".github/scripts" / name).chmod(0o755)
        identity = {f"GIT_{who}_{what}": "test" for who in ("AUTHOR", "COMMITTER") for what in ("NAME", "EMAIL")}
        cls.environment = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", **identity)
        cls.commits = []
        for message in ("base", "head"):
            cls.git(origin, "add", "-A")
            cls.git(origin, "commit", "-q", "--allow-empty", "-m", message)
            cls.commits.append(cls.git(origin, "rev-parse", "HEAD"))
        cls.git(origin, "config", "uploadpack.allowFilter", "true")
        cls.git(shared, "clone", "-q", "--depth=1", origin.as_uri(), cls.tree)
        cls.bin = shared / "bin"
        cls.bin.mkdir()
        bazel = cls.bin / "bazel"
        bazel.write_text(
            "#!/usr/bin/env bash\n"
            'size=every events=/dev/null status=$BAZEL_BUILD_EXIT\n[[ $1 == build ]] || status=$BAZEL_TEST_EXIT\n'
            'for arg in "$@"; do case $arg in\n'
            '--target_pattern_file=*) cp "${arg#*=}" "$BAZEL_SAW/$PART.$1" ;;\n'
            '--test_size_filters=*) size=${arg#*=} ;;\n--jobs=*) jobs=${arg#*=} ;;\n'
            '--build_event_json_file=*) events=${arg#*=} ;;\nesac; done\n'
            'echo "$1 $size $jobs" >> "$RUNNER_TEMP/commands"\n'
            '[[ $status == 37 ]] || echo "{}" > "$events"\nexit "$status"\n'
        )
        bazel.chmod(0o755)

    def setUp(self):
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.saw = self.work / "saw"
        self.saw.mkdir()

    @classmethod
    def git(cls, directory, *args):
        return subprocess.check_output(["git", "-C", directory, *args], env=cls.environment, text=True).strip()

    def machine(self, name, **given):
        temp = self.work / name
        temp.mkdir()
        (temp / ".bazelrc").write_text("test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-0123456789ab\n")
        return dict(
            self.environment,
            HOME=str(temp),
            PATH=f"{self.bin}:{os.environ['PATH']}",
            RUNNER_TEMP=str(temp),
            GITHUB_ENV=str(temp / "env"),
            GITHUB_OUTPUT=str(temp / "output"),
            GITHUB_WORKSPACE=str(self.tree),
            GITHUB_SHA=self.commits[1],
            BAZEL_SAW=str(self.saw),
            **given,
        )

    def step(self, job, name, environment):
        (step,) = (step for step in JOBS[job]["steps"] if step.get("name") == name)
        Path(environment["GITHUB_ENV"]).touch()
        run = step["run"]
        if environment.get("BAZEL_BUILD_EXIT") == "124":
            # timeout exits with 124 only after the deadline.
            run = run.replace('ci_bazel_run "$@"', 'ci_bazel_run "$@" || { ci_bazel_deadline=0; return 124; }')
        ran = subprocess.run(["bash", "-c", run], cwd=self.tree, env=environment, capture_output=True, text=True)
        environment.update(line.split("=", 1) for line in Path(environment["GITHUB_ENV"]).read_text().splitlines())
        return ran

    def select(self, *labels):
        base, head = self.commits
        machine = self.machine(
            "select",
            LEGION_BASE_SHA=base,
            LEGION_BASE_KIND="merged-range",
            REGISTRY_MODE="merged-range",
            REGISTRY_BASE_SHA=base,
            REGISTRY_HEAD_SHA=head,
            TESTED_SHA=head,
            LEGION_SELECTION_COMPLETE=head,
        )
        temp = Path(machine["RUNNER_TEMP"])
        (temp / "affected-targets.txt").write_text("".join(f"{label}\n" for label in labels))
        ran = self.step("select", "Divide the selection into parts", machine)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        name, _, parts = (temp / "output").read_text().strip().partition("=")
        self.assertEqual(JOBS["select"]["outputs"][name], "${{ steps.parts.outputs.parts }}")
        self.assertEqual(JOBS["main-cache"]["strategy"]["matrix"]["part"], "${{ fromJSON(needs.select.outputs.parts) }}")
        return temp / "selection", json.loads(parts)

    def take(self, selection, part, test_exit=0, event=None, build_exit=0):
        self.git(self.tree, "fetch", "-q", "--depth=1", "origin")
        given = {"GITHUB_EVENT_NAME": event} if event else {}
        given |= {"BAZEL_BUILD_EXIT": str(build_exit), "BAZEL_TEST_EXIT": str(test_exit), **JOBS["main-cache"]["env"]}
        machine = self.machine(f"{part}-{build_exit}-{test_exit}-{event}", PART=part, **given)
        (Path(machine["RUNNER_TEMP"]) / "selection").symlink_to(selection)
        return self.step("main-cache", "Take this part of the selection", machine), machine

    def build(self, selection, part, test_exit=0, event=None, build_exit=0):
        taken, machine = self.take(selection, part, test_exit, event, build_exit)
        self.assertEqual(taken.returncode, 0, taken.stderr)
        self.assertEqual(machine["LEGION_BASE_SHA"], self.commits[0])
        self.assertEqual(self.git(self.tree, "rev-parse", "refs/remotes/origin/main^"), self.commits[0])
        return self.step("main-cache", "Build and test", machine).returncode

    def test_the_parts_build_and_test_each_selected_target_once(self):
        selection, parts = self.select("//...")
        self.assertGreater(len(parts), 1)
        for part in parts:
            self.assertEqual(self.build(selection, part), 0)
        for command in ("build", "test"):
            seen = [label for file in self.saw.glob(f"*.{command}") for label in file.read_text().split()]
            self.assertEqual(sorted(seen), ["//:all", "//lint:all", "//packages/daemon:all"])

    def test_a_part_passes_with_no_small_test_and_with_no_target_and_fails_with_its_tests(self):
        selection, parts = self.select()
        self.assertEqual(parts, ["rest"])
        for test_exit, want in ((4, 0), (0, 0), (3, 3)):
            with self.subTest(test_exit=test_exit):
                self.assertEqual(self.build(selection, "rest", test_exit), want)
                self.assertEqual((self.saw / "rest.test").read_text(), "")

    def test_a_pull_request_builds_only_what_its_small_tests_need(self):
        selection, _ = self.select()
        small, every, tests = "build small 64", "build every 64", "test small 8"
        for event, build_exit, test_exit, want, commands in (
            ("pull_request", 0, 0, 0, [small, tests]),
            ("pull_request", 1, 3, 3, [small, tests]),
            ("pull_request", 124, 0, 124, [small]),
            ("push", 0, 0, 0, [every, tests]),
            ("push", 1, 0, 1, [every]),
            (None, 0, 0, 0, [every, tests]),
        ):
            with self.subTest(event=event, build_exit=build_exit, test_exit=test_exit):
                self.assertEqual(self.build(selection, "rest", test_exit, event, build_exit), want)
                ran = self.work / f"rest-{build_exit}-{test_exit}-{event}" / "commands"
                self.assertEqual(ran.read_text().splitlines(), commands)

    def test_the_record_names_the_last_command_and_only_its_events(self):
        selection, _ = self.select()
        for event, build_exit, test_exit, want, files in (
            ("push", 0, 37, ("test", "exited", 37), {"build.json"}),
            ("push", 1, 0, ("build", "exited", 1), {"bep.json"}),
            ("pull_request", 124, 0, ("build", "timed_out", 124), set()),
        ):
            with self.subTest(event=event, build_exit=build_exit, test_exit=test_exit):
                _, machine = self.take(selection, "rest", test_exit, event, build_exit)
                self.step("main-cache", "Build and test", machine)
                ran = self.step("main-cache", "Record failed targets and how Bazel ended", machine)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                held = Path(machine["RUNNER_TEMP"], "bazel-bep")
                record = json.loads((held / "ci-failed-targets.json").read_text())
                self.assertEqual((record["command"], record["termination"], record["exit_code"]), want)
                self.assertEqual({file.name for file in held.iterdir()} - {"ci-failed-targets.json"}, files)

    def test_a_part_refuses_the_selection_of_another_commit(self):
        selection, _ = self.select("//lint:x")
        record = selection / "run.env"
        base, head = self.commits
        record.write_text(record.read_text().replace(f"TESTED_SHA={head}", f"TESTED_SHA={base}"))
        taken, machine = self.take(selection, "rest")
        self.assertNotEqual(taken.returncode, 0)
        self.assertNotIn("LEGION_SELECTION_COMPLETE", machine)
