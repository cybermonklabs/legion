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


def failed_test(label, status="FAILED"):
    return json.dumps({"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}})


BROKEN = "ERROR: BUILD.bazel:1:1: Compiling small failed: (Exit 1)\nsmall.go:1:1: planted\n"
BUILD_ERROR = "ERROR: BUILD.bazel:2:1: Compiling library failed: (Exit 1)\nlib.go:1:1: planted\n"


def build_failure(label, diagnostic):
    return [
        {"id": {"progress": {}}, "progress": {"stderr": diagnostic}},
        {"id": {"targetCompleted": {"label": label}}, "completed": {}},
    ]


def write_events(path, command, exit_code, *events):
    started = {"id": {"started": {}}, "started": {"command": command}}
    stream = [started, *events]
    if exit_code is not None:
        stream.append({"id": {"buildFinished": {}},
                       "finished": {"exitCode": {"name": "EXIT", "code": exit_code}}, "lastMessage": True})
    path.write_text("".join(json.dumps(event) + "\n" for event in stream))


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
        bazel.write_text(r"""#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  build) status=$BAZEL_BUILD_EXIT ;;
  test) status=$BAZEL_TEST_EXIT ;;
  *) exit 97 ;;
esac
printf '%s\n' "$1" >> "$RUNNER_TEMP/bazel-calls"
printf '%s\0' "$@" > "$BAZEL_SAW/$PART.$1.args"
events=
for arg in "$@"; do
  case $arg in
    --target_pattern_file=*) cp "${arg#*=}" "$BAZEL_SAW/$PART.$1" ;;
    --build_event_json_file=*) events=${arg#*=} ;;
    --execution_log_compact_file=*) printf '%s\n' "$1" > "${arg#*=}" ;;
  esac
done
saved=$RUNNER_TEMP/bazel-bep/ci-failed-targets.json
if [[ $1 == build && -f $saved ]]; then cp "$saved" "$RUNNER_TEMP/saved-before-build.json"; fi
if [[ $status == crashed ]]; then exit 37; fi
printf '{"id":{"started":{}},"started":{"command":"%s"}}\n' "$1" > "${events:?}"
case "$1:$status" in
  test:1) printf '%s\n' "$BAZEL_BROKEN" "$BAZEL_INDEPENDENT_PASS" >> "$events" ;;
  test:3 | test:killed) printf '%s\n' "$BAZEL_FAILED" >> "$events" ;;
  build:1 | build:2) printf '%s\n' "$BAZEL_BUILD_ERROR" >> "$events" ;;
esac
# The parent is timeout, and its parent is the step's shell.
if [[ $status == killed ]]; then
  read -r _ _ _ step _ < "/proc/$PPID/stat"
  kill -KILL "$step" "$PPID"
  exit 1
fi
printf '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"EXIT","code":%s}},"lastMessage":true}\n' "$status" >> "$events"
exit "$status"
""")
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
            BAZEL=str(self.bin / "bazel"),
            BEP_DIR=str(temp / "bazel-bep"),
            HOME=str(temp),
            PATH=f"{self.bin}:{os.environ['PATH']}",
            RUNNER_TEMP=str(temp),
            GITHUB_ENV=str(temp / "env"),
            GITHUB_OUTPUT=str(temp / "output"),
            GITHUB_WORKSPACE=str(self.tree),
            GITHUB_SHA=self.commits[1],
            GITHUB_REPOSITORY="owner/repository",
            GITHUB_RUN_ID="1",
            GITHUB_RUN_ATTEMPT="1",
            GITHUB_JOB=name,
            BAZEL_SAW=str(self.saw),
            BAZEL_FAILED=failed_test("//:small"),
            BAZEL_BROKEN="\n".join(map(json.dumps, build_failure("//:small", BROKEN))),
            BAZEL_BUILD_ERROR="\n".join(map(json.dumps, build_failure("//:library", BUILD_ERROR))),
            BAZEL_INDEPENDENT_PASS=failed_test("//:independent", "PASSED"),
            **given,
        )

    def step(self, job, name, environment):
        (step,) = (step for step in JOBS[job]["steps"] if step.get("name") == name)
        Path(environment["GITHUB_ENV"]).touch()
        ran = subprocess.run(["bash", "-c", step["run"]], cwd=self.tree, env=environment, capture_output=True, text=True)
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

    def take(self, selection, part, test_exit=0, build_exit=0, event="push"):
        self.git(self.tree, "fetch", "-q", "--depth=1", "origin")
        machine = self.machine(f"{part}-{test_exit}-{build_exit}-{event}", PART=part,
                               BAZEL_TEST_EXIT=str(test_exit), BAZEL_BUILD_EXIT=str(build_exit),
                               **JOBS["main-cache"]["env"])
        if event is None:
            machine.pop("GITHUB_EVENT_NAME", None)
        else:
            machine["GITHUB_EVENT_NAME"] = event
        (Path(machine["RUNNER_TEMP"]) / "selection").symlink_to(selection)
        return self.step("main-cache", "Take this part of the selection", machine), machine

    def records(self, machine):
        ran = self.step("main-cache", "Record failed targets and how Bazel ended", machine)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        return {path.stem: json.loads(path.read_text()) for path in Path(machine["BEP_DIR"]).glob("ci-failed-targets*.json")}

    def build(self, selection, part, test_exit=0):
        taken, machine = self.take(selection, part, test_exit)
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

    def test_a_pull_request_runs_small_tests_before_the_full_build(self):
        selection, _ = self.select("//:small", "//:manual")
        for event, order, test_jobs, build_keep_going in (
            ("pull_request", ["test", "build"], ["--jobs=64"], "--keep_going=0"),
            ("push", ["build", "test"], ["--jobs=64", "--jobs=8"], "--keep_going=1"),
            (None, ["build", "test"], ["--jobs=64", "--jobs=8"], "--keep_going=1"),
        ):
            with self.subTest(event=event):
                taken, machine = self.take(selection, "rest", event=event)
                self.assertEqual(taken.returncode, 0, taken.stderr)
                ran = self.step("main-cache", "Build and test", machine)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                calls = Path(machine["RUNNER_TEMP"], "bazel-calls")
                self.assertEqual(calls.read_text().splitlines(), order)
                events = Path(machine["BEP_DIR"])
                self.assertEqual(
                    [arg for arg in (self.saw / "rest.test.args").read_text().split("\0") if arg.startswith("--jobs=")],
                    test_jobs,
                )
                for command, flags, bep in (
                    ("test", {"--build_tests_only", "--test_tag_filters=-manual", "--test_size_filters=small"}, "bep.json"),
                    ("build", {"--build_tag_filters=-manual", build_keep_going}, "build.json"),
                ):
                    execution_log = events / f"{command}-exec.binpb.zst"
                    args = (self.saw / f"rest.{command}.args").read_text().split("\0")[:-1]
                    self.assertTrue(flags.issubset(args), args)
                    self.assertIn(f"--build_event_json_file={events / bep}", args)
                    self.assertIn(f"--execution_log_compact_file={execution_log}", args)
                    self.assertEqual((self.saw / f"rest.{command}").read_text(), "//:manual\n//:small\n")
                    self.assertEqual(execution_log.read_text(), command + "\n")

    def test_a_pull_request_still_builds_its_selection_when_no_test_is_eligible(self):
        selection, _ = self.select("//:library")
        for build_exit in (0, 1):
            with self.subTest(build_exit=build_exit):
                taken, machine = self.take(selection, "rest", test_exit=4, build_exit=build_exit, event="pull_request")
                self.assertEqual(taken.returncode, 0, taken.stderr)
                ran = self.step("main-cache", "Build and test", machine)
                self.assertEqual(ran.returncode, build_exit, ran.stderr)
                calls = Path(machine["RUNNER_TEMP"], "bazel-calls")
                self.assertEqual(calls.read_text().splitlines(), ["test", "build"])
                for command in ("test", "build"):
                    self.assertEqual((self.saw / f"rest.{command}").read_text(), "//:library\n")
                records = self.records(machine)
                test = records["ci-failed-targets"]
                self.assertEqual((test["command"], test["termination"], test["exit_code"], test["tests_judged"]),
                                 ("test", "exited", 4, 0))
                build = records["ci-failed-targets-build"]
                self.assertEqual((build["command"], build["termination"], build["exit_code"]), ("build", "exited", build_exit))

    def test_the_step_fails_with_either_phase_and_each_phase_keeps_its_record(self):
        selection, _ = self.select("//:small", "//:independent", "//:library")
        for event, test_exit, build_exit, want, tests, build in (
            ("pull_request", 0, 0, 0, ("exited", 0), ("exited", 0)),
            ("pull_request", 3, 0, 3, ("exited", 3), ("exited", 0)),
            ("pull_request", 0, 1, 1, ("exited", 0), ("exited", 1)),
            ("pull_request", 3, 1, 3, ("exited", 3), ("exited", 1)),
            ("pull_request", 1, 0, 1, ("exited", 1), ("exited", 0)),
            ("pull_request", 1, 2, 1, ("exited", 1), ("exited", 2)),
            ("pull_request", 3, 124, 3, ("exited", 3), ("timed_out", 124)),
            ("pull_request", 0, 124, 124, ("exited", 0), ("timed_out", 124)),
            ("pull_request", 3, "killed", -9, ("exited", 3), ("interrupted", None)),
            ("pull_request", 0, "killed", -9, ("exited", 0), ("interrupted", None)),
            ("pull_request", "killed", 0, -9, ("interrupted", None), ("not_started", None)),
            ("pull_request", "crashed", 0, 37, ("exited", 37), ("exited", 0)),
            ("pull_request", 124, 0, 124, ("timed_out", 124), ("not_started", None)),
            ("pull_request", 8, 0, 8, ("interrupted", 8), ("not_started", None)),
            ("pull_request", 137, 0, 137, ("interrupted", 137), ("not_started", None)),
            ("push", 3, 0, 3, ("exited", 3), ("exited", 0)),
            ("push", "crashed", 0, 37, ("exited", 37), ("exited", 0)),
            ("push", 0, 1, 1, None, ("exited", 1)),
            (None, 0, 1, 1, None, ("exited", 1)),
        ):
            with self.subTest(event=event, test_exit=test_exit, build_exit=build_exit):
                taken, machine = self.take(selection, "rest", test_exit, build_exit, event)
                self.assertEqual(taken.returncode, 0, taken.stderr)
                ran = self.step("main-cache", "Build and test", machine)
                self.assertEqual(ran.returncode, want, ran.stderr)
                records = self.records(machine)
                test_name, build_name = "ci-failed-targets", "ci-failed-targets-build"
                expected = {test_name: ("build", *build)} if tests is None else {
                    test_name: ("test", *tests),
                    build_name: (None if build[0] == "not_started" else "build", *build),
                }
                self.assertEqual({name: (row["command"], row["termination"], row["exit_code"])
                                  for name, row in records.items()}, expected)
                phase_files = {"bep.json": "build"} if tests is None else {}
                if tests is not None and test_exit != "crashed":
                    phase_files["bep.json"] = "test"
                if tests is not None and build[0] != "not_started":
                    phase_files["build.json"] = "build"
                self.assertEqual({file.name: json.loads(file.read_text().splitlines()[0])["started"]["command"]
                                  for file in Path(machine["BEP_DIR"]).glob("*.json")
                                  if file.name in ("bep.json", "build.json", "test-build.json")}, phase_files)
                test_rows = {
                    1: [("test", "//:small", "build_failure")],
                    3: [("test", "//:small", "test_failure")],
                }
                for row in records.values():
                    failed = [(target["phase"], target["label"], target["kind"]) for target in row["failed_targets"]]
                    if row["command"] == "test":
                        self.assertEqual(failed, test_rows.get(test_exit, []))
                        self.assertEqual(row["first_error"], {"phase": "test", "text": BROKEN.rstrip()} if test_exit == 1 else None)
                        if test_exit == 1:
                            self.assertEqual(row["test_summaries"], [
                                {"label": "//:independent", "configuration": None, "status": "PASSED"},
                            ])
                        if test_exit == "crashed":
                            self.assertEqual((row["event_file"], row["events_read"], row["tests_judged"]),
                                             ("missing", False, None))
                    else:
                        failed_build = build[0] == "exited" and build_exit in (1, 2)
                        self.assertEqual(failed, [("build", "//:library", "build_failure")] if failed_build else [])
                        self.assertEqual(row["first_error"], {"phase": "build", "text": BUILD_ERROR.rstrip()} if failed_build else None)
                calls = Path(machine["RUNNER_TEMP"], "bazel-calls")
                tested_first = event == "pull_request"
                order = (["test"] + (["build"] if build[0] != "not_started" else [])
                         if tested_first else ["build"] + (["test"] if tests is not None else []))
                self.assertEqual(calls.read_text().splitlines(), order)
                saved = Path(machine["RUNNER_TEMP"], "saved-before-build.json")
                if tested_first and build[0] != "not_started":
                    self.assertEqual(json.loads(saved.read_text()), records[test_name])
                else:
                    self.assertFalse(saved.exists())

    def test_a_pull_request_with_missing_test_evidence_keeps_its_build_record_separate(self):
        selection, _ = self.select("//:small")
        taken, machine = self.take(selection, "rest", test_exit=3, event="pull_request")
        self.assertEqual(taken.returncode, 0, taken.stderr)
        ran = self.step("main-cache", "Build and test", machine)
        self.assertEqual(ran.returncode, 3, ran.stderr)
        events = Path(machine["BEP_DIR"])
        build = (events / "build.json").read_bytes()
        early_record = events / "ci-failed-targets.json"
        saved = early_record.read_bytes()
        (events / "bep.json").unlink()
        records = self.records(machine)
        self.assertEqual(early_record.read_bytes(), saved)
        self.assertEqual([row["label"] for row in records["ci-failed-targets"]["failed_targets"]], ["//:small"])
        (Path(machine["RUNNER_TEMP"]) / "ci-build-and-test/test.exit").unlink()
        records = self.records(machine)
        self.assertEqual(early_record.read_bytes(), saved)
        self.assertEqual([row["label"] for row in records["ci-failed-targets"]["failed_targets"]], ["//:small"])
        early_record.unlink()
        records = self.records(machine)
        self.assertFalse((events / "bep.json").exists())
        self.assertEqual((events / "build.json").read_bytes(), build)
        test = records["ci-failed-targets"]
        self.assertEqual((test["command"], test["termination"], test["exit_code"], test["event_file"], test["events_read"]),
                         (None, "not_started", None, "missing", False))
        self.assertEqual(records["ci-failed-targets-build"]["command"], "build")

    def test_the_workflow_without_a_recorder_promotes_only_a_build_first_failure(self):
        selection, _ = self.select("//:small")
        for event, test_exit, build_exit, want, promoted in (
            ("pull_request", "crashed", 0, 37, False),
            ("push", 0, 1, 1, True),
        ):
            with self.subTest(event=event):
                taken, machine = self.take(selection, "rest", test_exit, build_exit, event)
                self.assertEqual(taken.returncode, 0, taken.stderr)
                scripts = Path(machine["RUNNER_TEMP"], "base", ".github/scripts")
                scripts.mkdir(parents=True)
                oom = scripts / "ci-oom-kills.sh"
                oom.write_bytes(SCRIPT.with_name(oom.name).read_bytes())
                oom.chmod(0o755)
                machine["GITHUB_WORKSPACE"] = str(scripts.parents[1])
                ran = self.step("main-cache", "Build and test", machine)
                self.assertEqual(ran.returncode, want, ran.stderr)
                events = Path(machine["BEP_DIR"])
                build = (events / "build.json").read_bytes()
                ran = self.step("main-cache", "Record failed targets and how Bazel ended", machine)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                kept, absent = ("bep.json", "build.json") if promoted else ("build.json", "bep.json")
                self.assertFalse((events / absent).exists())
                self.assertEqual((events / kept).read_bytes(), build)

    def test_the_recorder_keeps_a_historical_test_build_failure_after_later_commands(self):
        for test_exit, build_exit, command in ((0, 0, "build"), (None, None, "test"), (0, None, "build")):
            with self.subTest(test_exit=test_exit, build_exit=build_exit):
                machine = self.machine(f"earlier-{test_exit}-{build_exit}", TESTED_SHA=self.commits[1], GITHUB_EVENT_NAME="pull_request")
                state = Path(machine["RUNNER_TEMP"], "ci-build-and-test")
                events = Path(machine["BEP_DIR"])
                state.mkdir()
                events.mkdir()
                (state / "command").write_text(command + "\n")
                (state / "test-build.exit").write_text("1\n")
                write_events(events / "test-build.json", "build", 1, *build_failure("//:small", BROKEN))
                write_events(events / "bep.json", "test", test_exit)
                if test_exit is not None:
                    (state / "test.exit").write_text(f"{test_exit}\n")
                if command == "build":
                    write_events(events / "build.json", "build", build_exit)
                if build_exit is not None:
                    (state / "build.exit").write_text(f"{build_exit}\n")
                records = self.records(machine)
                for name, expected in (
                    ("ci-failed-targets-test-build", ("build", "exited", 1)),
                    ("ci-failed-targets", ("test", "interrupted", None) if test_exit is None else ("test", "exited", 0)),
                ):
                    record = records[name]
                    self.assertEqual((record["command"], record["termination"], record["exit_code"]), expected)
                    self.assertEqual([(row["phase"], row["label"], row["kind"]) for row in record["failed_targets"]],
                                     [("test-build", "//:small", "build_failure")])
                    self.assertEqual(record["first_error"], {"phase": "test-build", "text": BROKEN.rstrip()})

    def test_the_recorder_classifies_a_stop_in_the_historical_test_build(self):
        for code, termination in ((8, "interrupted"), (124, "timed_out"), (None, "interrupted")):
            with self.subTest(code=code):
                machine = self.machine(f"earlier-{code}", TESTED_SHA=self.commits[1], GITHUB_EVENT_NAME="pull_request")
                state = Path(machine["RUNNER_TEMP"], "ci-build-and-test")
                events = Path(machine["BEP_DIR"])
                state.mkdir()
                events.mkdir()
                (state / "command").write_text("test-build\n")
                if code is not None:
                    (state / "test-build.exit").write_text(f"{code}\n")
                write_events(events / "test-build.json", "build", None)
                records = self.records(machine)
                self.assertEqual({name: (row["command"], row["termination"], row["exit_code"], row["events_read"])
                                  for name, row in records.items()}, {
                    "ci-failed-targets": (None, "not_started", None, False),
                    "ci-failed-targets-build": (None, "not_started", None, False),
                    "ci-failed-targets-test-build": ("build", termination, code, False),
                })

    def test_a_stopped_run_names_what_failed_before_its_clean_up_and_nothing_later(self):
        selection, _ = self.select()
        _, machine = self.take(selection, "rest", "killed", event="pull_request")
        self.assertEqual(self.step("main-cache", "Build and test", machine).returncode, -9)
        self.assertEqual(self.step("main-cache", "Release report disk reserve", machine).returncode, 0)
        records = Path(machine["RUNNER_TEMP"], "bazel-bep")
        with (records / "bep.json").open("a") as events:
            events.write(failed_test("//:clean-up") + "\n")
        self.assertEqual(self.step("main-cache", "Record failed targets and how Bazel ended", machine).returncode, 0)
        record = json.loads((records / "ci-failed-targets.json").read_text())
        self.assertEqual((record["termination"], record["event_file"], record["events_read"]), ("interrupted", "incomplete", True))
        self.assertEqual([(row["phase"], row["label"], row["status"]) for row in record["failed_targets"]], [("test", "//:small", "FAILED")])

    def test_reports_come_from_the_folder_of_the_test_in_any_configuration(self):
        machine = self.machine("reports")
        root = Path(machine["RUNNER_TEMP"]).resolve()
        out = root / "bazel-out"
        events = []
        for name, folder in (
            ("plain", out / "k8-fastbuild/testlogs/a/plain"),
            ("own_options", out / "k8-fastbuild-ST-1/testlogs/a/own_options"),
            ("other_test", out / "k8-fastbuild/testlogs/a/plain"),
            ("not_logs", out / "k8-fastbuild/bin/a/not_logs"),
            ("outside", root / "testlogs/a/outside"),
        ):
            folder.mkdir(parents=True, exist_ok=True)
            (folder / "test.xml").write_text(f"<testsuites name='{folder.name}'/>")
            output = {"name": "test.xml", "uri": (folder / "test.xml").as_uri()}
            events.append({"id": {"testResult": {"label": f"//a:{name}"}}, "testResult": {"status": "PASSED", "testActionOutput": [output]}})
        records = root / "bazel-bep"
        records.mkdir(exist_ok=True)
        (records / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        (root / "testlogs-path").write_text(f"{out}/k8-fastbuild/testlogs\n")
        step = self.step("main-cache", "Collect test reports", machine)
        self.assertEqual(step.returncode, 0, step.stderr)
        self.assertEqual({file.parent.name: file.read_text() for file in (records / "test-reports").rglob("test.xml")},
                         {name: f"<testsuites name='{name}'/>" for name in ("plain", "own_options")})

    def test_a_part_refuses_the_selection_of_another_commit(self):
        selection, _ = self.select("//lint:x")
        record = selection / "run.env"
        base, head = self.commits
        record.write_text(record.read_text().replace(f"TESTED_SHA={head}", f"TESTED_SHA={base}"))
        taken, machine = self.take(selection, "rest")
        self.assertNotEqual(taken.returncode, 0)
        self.assertNotIn("LEGION_SELECTION_COMPLETE", machine)
