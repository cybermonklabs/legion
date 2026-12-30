import concurrent.futures
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).absolute().parents[2]
STEPS = {step.get("name"): step.get("run") for step in yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]["steps"]}
COLD_STREAM = Path(__file__).with_name("testdata") / "bazel-cold-test-start.jsonl"
COLD_LABEL = "//:check_ci_workflow_steps\n"
HEAD = "a" * 40
LIMIT, STEP_SECONDS = 1 << 20, 30
BAZEL = r"""#!/usr/bin/env bash
phase=${ci_bazel_phase:-$1} events=/dev/null
printf '%s\n' "$@" > "$RUNNER_TEMP/$phase.args"
for arg in "$@"; do case $arg in --build_event_json_file=*) events=${arg#*=} ;; esac; done
exit_name=BAZEL_EXIT_${phase//-/_} events_name=BAZEL_EVENTS_${phase//-/_}
status=${!exit_name:-0}
if [[ $phase == test && -n ${BAZEL_TEST_STREAM:-} ]]; then
    printf '%s\n' "$BAZEL_TEST_STREAM" > "$events" || exit
    exit "$status"
fi
printf '{"id":{"started":{}},"started":{"command":"%s"}}\n' "$1" > "$events"
if [[ -n ${!events_name:-} ]]; then printf '%s\n' "${!events_name}" >> "$events"; fi
case " ${BAZEL_FULL_DISK:-} " in *" $phase "*) ln -sfn /dev/full "$RUNNER_TEMP/ci-build-and-test/$phase.exit" ;; esac
case $status in
  stops-on-term) exec sleep 30 ;;
  ignores-term) trap '' TERM; exec sleep 30 ;;
  fills-stderr-and-ignores-term) trap '' TERM; yes xxxxxxx | head -c 262144 >&2; exec sleep 30 ;;
  ignores-and-notes-term) trap ': > "$RUNNER_TEMP/$phase.term"' TERM; while :; do sleep 0.1; done ;;
  stops-2-s-after-term) trap ': > "$RUNNER_TEMP/$phase.term"; trap "" TERM; sleep 2; exit 8' TERM; sleep 30 & wait; exit 1 ;;
  bazelisk) bash -c 'trap "exit 8" TERM; sleep 30 & wait' & client=$!; trap '' TERM; wait "$client"; exit ;;
  cancels)
    trap 'printf "%s\n" "$phase" >> "$RUNNER_TEMP/interrupted"; kill "$!"; exit 8' INT TERM
    sleep 30 > /dev/null 2>&1 &
    : > "$RUNNER_TEMP/$phase.waiting"
    wait; exit 1 ;;
esac
if [[ $status == 0 ]]; then
  printf '{"id":{"buildFinished":{}},"finished":{"overallSuccess":true,"exitCode":{"name":"SUCCESS"}}}\n' >> "$events"
  if [[ -z ${BAZEL_TRUNCATED:-} ]]; then printf '{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}\n' >> "$events"; fi
else
  printf '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"EXIT","code":%s}},"lastMessage":true}\n' "$status" >> "$events"
fi
exit "$status"
"""


def events(*items):
    return "\n".join(json.dumps(item) for item in items)


def summary(label, status):
    return {"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}}


def package_test(label="//:small", shards=1, configuration="linux"):
    target = {"label": label, "configuration": {"id": configuration}}
    completion = {"targetCompleted": target}
    attempts = [{"testResult": dict(target, run=1, shard=shard, attempt=1)} for shard in range(1, shards + 1)]
    counts = {"overallStatus": "PASSED", "runCount": 1, "attemptCount": 1, "totalRunCount": shards}
    if shards > 1:
        counts["shardCount"] = shards
    return [
        {"id": {"targetConfigured": {"label": label}}, "configured": {"testSize": "SMALL"}, "children": [completion]},
        {"id": completion, "completed": {"success": True}, "children": [*attempts, {"testSummary": target}]},
        *({"id": attempt, "testResult": {"status": "PASSED"}} for attempt in reversed(attempts)),
        {"id": {"testSummary": target}, "testSummary": counts},
    ]


def package_events(*items):
    return events(*({"id": {"configuration": {"id": name}}, "configuration": {}} for name in ("linux", "other")), *items)


ERROR = "ERROR: BUILD.bazel:1:1: Compiling broken failed: (Exit 1)\n  long command line\n", "broken.go:7:2: undefined: Foo\n"
FIRST_ERROR = "test-build", "".join(ERROR).rstrip()
BROKEN = events(*({"id": {"progress": {}}, "progress": {"stderr": text}} for text in ERROR),
                {"id": {"targetCompleted": {"label": "//:broken"}}, "completed": {}})
FAILED = events(summary("//:small", "FAILED"))
BUILT, TESTED = ("test-build", "//:broken", "FAILED_TO_BUILD"), ("test", "//:small", "FAILED")
FIRST_BUILD = ("build", "exited", 1, "complete", [BUILT], FIRST_ERROR)
LAST_BUILD = ("build", "exited", 0, "complete", [], None)
GUARD = "//bazel/go:check_go_work_sum"
UNSUMMED = events(summary(GUARD, "FAILED"))
CHECKED, UNCHECKED = ("guard", GUARD, "FAILED"), ("guard", GUARD, "FAILED_TO_BUILD")
UNBUILT = events({"id": {"progress": {}}, "progress": {"stderr": "ERROR: BUILD.bazel:9:1: the check has no source\n"}},
                 {"id": {"targetCompleted": {"label": GUARD}}, "completed": {}})
CHECK_ERROR = "guard", "ERROR: BUILD.bazel:9:1: the check has no source"
BOTH = dict(BAZEL_EXIT_test_build="1", BAZEL_EVENTS_test_build=BROKEN, BAZEL_EXIT_test="3", BAZEL_EVENTS_test=FAILED)


def cut(path, lines):
    path.write_text("".join(path.read_text().splitlines(keepends=True)[:lines]))


def unwritten_files_left_empty(before=""):
    """A write to a link to /dev/full leaves an empty file, as on a full disk. A link into an absent directory stays,
    as a file that could not be made."""
    return ('bazel() { ci_bazel_run "$@"; }',
            'bazel() { ' + before + 'ci_bazel_run "$@"; local status=$?; for path in "$state"/*; do '
            'if [[ -L $path && -e $path ]]; then rm -- "$path"; : > "$path"; fi; done; return "$status"; }')


def budget(ran):
    lines = [line for line in ran.stderr.splitlines() if line.startswith("::error::Bazel build budget expired ")]
    return [line.split(" (")[0].removeprefix("::error::Bazel build budget expired ") for line in lines]


def written(runner):
    records = {}
    for path in sorted((runner / "bazel-bep").glob("ci-failed-targets*.json")):
        record = json.loads(path.read_text())
        rows = [(row["phase"], row["label"], row["status"]) for row in record["failed_targets"]]
        error = record["first_error"] and (record["first_error"]["phase"], record["first_error"]["text"])
        records[path.stem] = record["command"], record["termination"], record["exit_code"], record["event_file"], rows, error
    return records


class BuildAndTestStep(unittest.TestCase):
    """Run ci.yaml's steps that run Bazel and record how it ended, with a stand-in for Bazel, on a pull request."""

    @classmethod
    def setUpClass(cls):
        cls.temp = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        stand_in = cls.temp / "bin"
        stand_in.mkdir()
        (stand_in / "bazel").write_text(BAZEL)
        (stand_in / "bazel").chmod(0o755)
        home = cls.temp / "home"
        home.mkdir()
        (home / ".bazelrc").write_text("test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-0123456789ab\n")
        cls.environment = dict(
            PATH=f"{stand_in}:{os.environ['PATH']}", HOME=str(home), GITHUB_WORKSPACE=str(ROOT),
            GITHUB_EVENT_NAME="pull_request", GITHUB_REPOSITORY="owner/repository", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="1",
            GITHUB_JOB="ci", LEGION_BASE_SHA="b" * 40, LEGION_BASE_KIND="pull-request", REGISTRY_MODE="head",
            REGISTRY_BASE_SHA="b" * 40, REGISTRY_HEAD_SHA=HEAD, TESTED_SHA=HEAD, LEGION_SELECTION_COMPLETE=HEAD,
            BAZEL_REPOSITORY_CACHE="", CI_TEST_HEAD=HEAD,
            CI_DISK_FLOOR_BYTES="0", CI_DISK_FLOOR_INODES_PERCENT="0",
        )

    @classmethod
    def bash(cls, script, runner, interrupt=None, **given):
        environment = dict(cls.environment, RUNNER_TEMP=str(runner), BEP_DIR=str(runner / "bazel-bep"), **given)
        # Steps run in the tested checkout and call some of its scripts by a relative path.
        checkout = runner / ".github"
        if runner.is_dir() and not os.path.lexists(checkout):
            checkout.symlink_to(ROOT / ".github")
        stopped = []

        def stop(reason):
            stopped.append(reason)
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass

        def read(stream):
            data = stream.read(LIMIT)
            if len(data) == LIMIT:
                stop(f"{LIMIT} bytes of output")
            return data.decode(errors="replace")

        with subprocess.Popen(["bash", "-e", "-c", script], cwd=runner, env=environment, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, start_new_session=True) as process, \
                concurrent.futures.ThreadPoolExecutor(2) as pool:
            streams = [pool.submit(read, stream) for stream in (process.stdout, process.stderr)]
            started = time.monotonic()
            sent = False
            if interrupt:
                while not (runner / interrupt).exists() and process.poll() is None and time.monotonic() < started + STEP_SECONDS:
                    time.sleep(0.05)
                started = time.monotonic()
                # The cancel comes only at its moment: a SIGINT sent when the wait for it ran out would be an earlier cancel.
                if process.poll() is None and (runner / interrupt).exists():
                    os.kill(process.pid, signal.SIGINT)
                    sent = True
            try:
                process.wait(STEP_SECONDS)
            except subprocess.TimeoutExpired:
                stop(f"{STEP_SECONDS} s")
            stdout, stderr = (stream.result() for stream in streams)
        if stopped:
            raise AssertionError(f"the step was stopped after {stopped[0]}; its stderr began {stderr[:300]!r}")
        if interrupt and not sent:
            raise AssertionError(f"the step got no SIGINT, since it made no {interrupt} while it ran; its stderr began {stderr[:300]!r}")
        ran = subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)
        ran.seconds = time.monotonic() - started
        ran.interrupted = sent
        return ran

    @classmethod
    def step(cls, name, runner, *edits, interrupt=None, **given):
        script = STEPS[name]
        for old, new in edits:
            if script.count(old) != 1:
                raise AssertionError(f"{name} holds {script.count(old)} of {old!r}")
            script = script.replace(old, new)
        return cls.bash(script, runner, interrupt, **given)


class PackagePartsStepTest(BuildAndTestStep):
    parts = {"layout": ["//packages/dispatch:e2e_layout_shard_1"], "web": [],
             "other": ["//packages/envoy:go_vet_darwin", "//packages/envoy:go_vet_linux"]}

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        cls.environment.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")

        def git(*args):
            return subprocess.check_output(["git", "-c", "user.name=test", "-c", "user.email=test@example.com", *args],
                                           cwd=cls.temp, env=cls.environment, text=True).strip()

        git("init", "-q")
        packages = [cls.temp / "packages/dispatch", cls.temp / "packages/envoy"]
        for package in packages:
            package.mkdir(parents=True)
            (package / "BUILD.bazel").touch()
        git("add", "packages")
        tree = git("write-tree")
        cls.previous_base = git("commit-tree", tree, "-m", "same packages")
        base = git("commit-tree", tree, "-p", cls.previous_base, "-m", "base")
        for package in packages:
            (package / "changed").touch()
        git("add", "packages")
        tree = git("write-tree")
        head = git("commit-tree", tree, "-p", base, "-m", "head")
        merge = git("commit-tree", tree, "-p", base, "-p", head, "-m", "merge")
        git("update-ref", "HEAD", merge)
        cls.environment.update(LEGION_BASE_SHA=base, TESTED_SHA=merge, LEGION_SELECTION_COMPLETE=merge,
                               REGISTRY_BASE_SHA=base, REGISTRY_HEAD_SHA=merge, CI_TEST_HEAD=merge,
                               LEGION_PACKAGE_TESTS="required", LEGION_PACKAGE_PARTS=json.dumps(list(cls.parts)),
                               GITHUB_RUN_ID="123", GITHUB_RUN_ATTEMPT="2")
        cls.selection = "".join(label + "\n" for labels in cls.parts.values() for label in labels)
        for part, labels in cls.parts.items():
            worker = cls.temp / part
            ran = cls.run_worker(worker, part, labels)
            if ran.returncode:
                raise AssertionError(f"{part}: {ran.stdout}{ran.stderr}")

    def test_only_the_completed_split_can_skip_disk_cleanup(self):
        setup = 'PATH=/dev/null; df() { :; }; sudo() { echo cleanup; exit 0; }\n'
        complete = dict(LEGION_PLAN_RESULT="success", LEGION_PART_RESULT="success")
        for changed in [{}, {"GITHUB_JOB": "package-part"}, {"GITHUB_JOB": "main-cache"},
                        {"LEGION_PACKAGE_PARTS": ""}, {"LEGION_PACKAGE_TESTS": "larger"},
                        {"LEGION_PLAN_RESULT": "failure"}, {"LEGION_PART_RESULT": "cancelled"}]:
            with self.subTest(changed=changed):
                ran = self.bash(setup + STEPS["Free disk space"], self.temp, **(complete | changed))
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(ran.stdout, "cleanup\n" if changed else "")

    def test_the_build_service_keeps_the_disk_and_still_reserves_room_for_reports(self):
        setup = 'PATH=/dev/null; df() { :; }; sudo() { echo "sudo $1"; }; fallocate() { echo "reserve $2"; }\n'
        oidc = dict(ACTIONS_ID_TOKEN_REQUEST_URL="https://token.invalid")
        deletes = "sudo rm\nsudo docker\n"
        keeps = "Build service: Build and test sends its actions to the build service, so this step deletes nothing.\n"
        # build-service.sh signs in only with both the secret and an OIDC token; with either missing,
        # Build and test runs its actions on this runner, which needs the room.
        for given, deleted in [({}, deletes), (oidc, deletes), (dict(LEGION_BUILD_SERVICE="false", **oidc), deletes),
                               (dict(LEGION_BUILD_SERVICE="true"), deletes),
                               (dict(LEGION_BUILD_SERVICE="true", **oidc), keeps)]:
            with self.subTest(given=given):
                ran = self.bash(setup + STEPS["Free disk space"], self.temp, **given)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(ran.stdout, deleted + "reserve 256M\n")

    @classmethod
    def metadata(cls, part):
        receipt = f"{cls.environment['GITHUB_RUN_ID']}:{cls.environment['GITHUB_RUN_ATTEMPT']}:{part}"
        return {"COMMIT_SHA": cls.environment["TESTED_SHA"], "LEGION_PACKAGE_RECEIPT": receipt}

    @classmethod
    def run_worker(cls, runner, part, labels, *, metadata=None, **given):
        runner.mkdir()
        (runner / "affected-targets.txt").write_text(cls.selection)
        if metadata is None:
            metadata = cls.metadata(part)
        reports = [event for label in labels for event in package_test(label)]
        if metadata:
            reports.insert(0, {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": metadata}})
        return cls.step("Build and test", runner, GITHUB_JOB="package-part", LEGION_PACKAGE_PART=part,
                        LEGION_REPORT_SUFFIX=f"-part-2-{part}", BAZEL_EVENTS_test=package_events(*reports), **given)

    def collector(self):
        runner = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
        (runner / "affected-targets.txt").write_text(self.selection)
        for part in self.parts:
            shutil.copytree(self.temp / part / "bazel-bep", runner / "package-results" / f"bazel-bep-part-2-{part}")
        return runner

    def collect(self, runner, status=1, **given):
        results = dict(LEGION_PLAN_RESULT="success", LEGION_PART_RESULT="success")
        ran = self.step("Build and test", runner, **(results | given))
        self.assertEqual(ran.returncode, status, ran.stdout + ran.stderr)
        self.assertFalse(list(runner.glob("*.args")), "ci ran Bazel instead of checking the workers' results")
        return ran.stdout + ran.stderr

    def test_only_a_worker_can_take_a_part_even_if_an_earlier_step_sets_the_environment(self):
        runner = self.collector()
        shutil.rmtree(runner / "package-results")
        self.collect(runner, LEGION_PACKAGE_PART="web")
        self.assertEqual(self.selection, (runner / "affected-targets.txt").read_text())
        self.assertFalse((runner / "bazel-bep/part.json").exists())
        self.collect(self.collector(), GITHUB_JOB="package-part", LEGION_PACKAGE_PART="")

    def test_incomplete_pr_runs_stop_before_the_checkout(self):
        steps = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]["steps"]
        first = steps[0]
        self.assertEqual("Check package job results", first["name"])
        self.assertEqual(".", first["working-directory"])
        self.assertEqual("always() && env.LEGION_PACKAGE_TESTS == 'required'", first["if"])
        for step in steps[1:]:
            if step.get("if", "").startswith("always()") and step.get("name") != "Stop isolated test Docker":
                self.assertIn(f"steps.{first['id']}.outcome != 'failure'", step["if"])
        outcomes = ("success", "skipped", "failure", "cancelled", "")
        for plan in outcomes:
            for workers in outcomes:
                for parts in ("", '["other"]'):
                    with self.subTest(plan=plan, workers=workers, parts=parts):
                        ran = self.step(first["name"], self.temp, LEGION_PLAN_RESULT=plan,
                                        LEGION_PART_RESULT=workers, LEGION_PACKAGE_PARTS=parts)
                        expected = plan == "success" and workers == ("success" if parts else "skipped")
                        self.assertEqual(expected, ran.returncode == 0, ran.stdout + ran.stderr)

    def test_workers_require_a_plan_from_the_same_attempt_before_checkout(self):
        for attempt in ("2", "1", ""):
            with self.subTest(plan_attempt=attempt):
                ran = self.step("Check package job results", self.temp, GITHUB_JOB="package-part",
                                GITHUB_RUN_ATTEMPT="2", LEGION_PLAN_ATTEMPT=attempt)
                self.assertEqual(attempt == "2", ran.returncode == 0, ran.stdout + ran.stderr)
                if attempt != "2":
                    self.assertIn("re-run all jobs", ran.stdout)

    def test_workers_run_only_their_tests_and_ci_accepts_their_evidence_without_running_bazel(self):
        for part, labels in self.parts.items():
            with self.subTest(part=part):
                worker = self.temp / part
                selected = worker / "affected-targets.txt"
                self.assertEqual(selected.read_text().splitlines(), labels)
                self.assertEqual(json.loads((worker / "bazel-bep/part.json").read_text())["labels"], labels)
                self.assertEqual([path.name for path in worker.glob("*.args")], ["test.args"] if labels else [])
                if labels:
                    args = (worker / "test.args").read_text().splitlines()
                    self.assertIn(f"--target_pattern_file={selected}", args)
                    for key, value in self.metadata(part).items():
                        self.assertIn(f"--build_metadata={key}={value}", args)
        runner = self.collector()
        self.collect(runner, status=0)
        self.assertEqual((runner / "bazel-bep/required-targets.txt").read_text(), self.selection)

    def test_a_worker_rejects_results_for_the_whole_selection_and_preserves_a_bazel_failure(self):
        ran = self.run_worker(self.temp / "whole", "layout", self.selection.splitlines())
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertIn("Unexpected or duplicate test event", ran.stderr)
        ran = self.run_worker(self.temp / "failed", "layout", self.parts["layout"], BAZEL_EXIT_test="3")
        self.assertEqual(ran.returncode, 3, ran.stderr)

    def test_worker_and_ci_reject_missing_or_stale_metadata_even_with_the_right_manifest_and_passing_tests(self):
        valid = self.metadata("other")
        wrong_job = "Wrong package job, run or attempt."
        for change, metadata, reason in (
            ("missing", {}, "Missing package metadata."),
            ("commit", dict(valid, COMMIT_SHA=self.environment["LEGION_BASE_SHA"]), "Package tests ran on a different commit."),
            ("run", dict(valid, LEGION_PACKAGE_RECEIPT="122:2:other"), wrong_job),
            ("attempt", dict(valid, LEGION_PACKAGE_RECEIPT="123:1:other"), wrong_job),
            ("part", self.metadata("layout"), wrong_job),
        ):
            with self.subTest(change=change):
                worker = self.temp / f"stale-{change}"
                ran = self.run_worker(worker, "other", self.parts["other"], metadata=metadata)
                self.assertEqual(ran.returncode, 1, ran.stderr)
                self.assertIn(reason, ran.stderr)
                runner = self.collector()
                shutil.copyfile(worker / "bazel-bep/bep.json", runner / "package-results/bazel-bep-part-2-other/bep.json")
                self.assertIn(reason, self.collect(runner))

    def test_ci_refuses_test_records_that_contradict_the_command(self):
        reports = (self.temp / 'layout/bazel-bep/bep.json').read_text().splitlines()
        for change, reason in [('commit', 'command line and package commit disagree'),
                               ('pattern', 'did not announce the selected package tests'),
                               ('time', 'uncached local test predates this Bazel command')]:
            with self.subTest(change=change):
                rows = [json.loads(row) for row in reports]
                if change == 'time':
                    rows[0]['started']['startTimeMillis'] = '1000'
                    attempt, = [row['testResult'] for row in rows if 'testResult' in row]
                    attempt.update(executionInfo={'strategy': 'linux-sandbox'}, testAttemptStartMillisEpoch='900')
                else:
                    commit = 'other' if change == 'commit' else self.environment['TESTED_SHA']
                    flags = ['--build_metadata=COMMIT_SHA=' + commit, '--target_pattern_file=targets']
                    rows.insert(1, {'id': {'optionsParsed': {}}, 'optionsParsed': {'cmdLine': flags}})
                runner = self.collector()
                (runner / 'package-results/bazel-bep-part-2-layout/bep.json').write_text(events(*rows) + '\n')
                self.assertIn(reason, self.collect(runner))

    def test_ci_checks_each_event_file_against_its_worker_even_when_all_workers_succeeded(self):
        layout = (self.temp / "layout/bazel-bep/bep.json").read_text()
        other = (self.temp / "other/bazel-bep/bep.json").read_text()
        for change, first, last, reason in (
            ("missing", None, other, "layout/bep.json"),
            ("failed", layout, other.replace('"PASSED"', '"FAILED"', 1), "reported FAILED"),
            ("wrong test", layout, other.replace(self.parts["other"][0], "//:wrong"), "Unexpected or duplicate test event"),
            ("swapped", other, layout, "Wrong package job"),
            ("same worker twice", layout, layout, "Wrong package job"),
            ("concatenated", layout, other + other, "concatenated"),
        ):
            with self.subTest(change=change):
                runner = self.collector()
                for part, contents in (("layout", first), ("other", last)):
                    path = runner / "package-results" / f"bazel-bep-part-2-{part}/bep.json"
                    if contents is None:
                        path.unlink()
                    else:
                        path.write_text(contents)
                self.assertIn(reason, self.collect(runner))

    def test_ci_requires_one_artifact_from_each_worker_including_the_empty_one(self):
        for change, reason in (("missing", "Expected exactly"), ("duplicate", "Expected exactly"), ("wrong", "different tests")):
            with self.subTest(change=change):
                runner = self.collector()
                results = runner / "package-results"
                empty = results / "bazel-bep-part-2-web"
                if change == "missing":
                    shutil.rmtree(empty)
                elif change == "duplicate":
                    shutil.copytree(empty, results / "bazel-bep-part-2-extra")
                else:
                    shutil.copytree(results / "bazel-bep-part-2-layout", empty, dirs_exist_ok=True)
                output = self.collect(runner)
                self.assertIn(reason, output)
                self.assertIn("re-run all jobs", output)

    def test_valid_artifacts_cannot_replace_a_successful_plan_and_workers(self):
        for given in (dict(LEGION_PLAN_RESULT="failure"), dict(LEGION_PART_RESULT="failure"),
                      dict(LEGION_PART_RESULT="cancelled"), dict(LEGION_PART_RESULT="skipped"), dict(LEGION_PACKAGE_PARTS="")):
            with self.subTest(**given):
                self.assertIn("::error::", self.collect(self.collector(), **given))

    def test_lost_plan_output_cannot_turn_a_split_run_into_an_ordinary_one(self):
        runner = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
        ran = self.step("Select affected targets with bazel-diff", runner,
                        LEGION_PLAN_RESULT="success", LEGION_PART_RESULT="skipped", LEGION_PACKAGE_PARTS="",
                        GITHUB_ENV=str(runner / "env"))
        self.assertNotEqual(ran.returncode, 0)
        self.assertIn('The package plan lost its workers: ["layout","web","other"]', ran.stdout)
        self.assertFalse((runner / "affected-targets.txt").exists())

    def test_an_empty_selection_cannot_skip_the_check_against_the_workers(self):
        runner = self.collector()
        (runner / "affected-targets.txt").write_text("")
        self.assertIn("layout: different tests", self.collect(runner))

    def test_ci_refuses_a_different_run_attempt_base_or_tested_commit(self):
        base = self.environment["LEGION_BASE_SHA"]
        for given, reason in (
            (dict(GITHUB_RUN_ID="124"), "different tests, merge, base or run attempt"),
            (dict(GITHUB_RUN_ATTEMPT="3"), "Expected exactly"),
            (dict(LEGION_BASE_SHA=self.previous_base), "different tests, merge, base or run attempt"),
            (dict(LEGION_SELECTION_COMPLETE=base), "Package selection did not complete"),
            (dict(TESTED_SHA=base, LEGION_SELECTION_COMPLETE=base), "checkout does not match"),
        ):
            with self.subTest(**given):
                self.assertIn(reason, self.collect(self.collector(), **given))


class LocalBuildStep(BuildAndTestStep):
    @classmethod
    def build_and_test(cls, name, before="", deadline=3590, full=(), labels="//:small\n", interrupt=None, **given):
        runner = cls.temp / name
        state = runner / "ci-build-and-test"
        state.mkdir(parents=True)
        for path in full:
            (state / path).symlink_to("/dev/full")
        (runner / "affected-targets.txt").write_text(labels)
        return runner, cls.step("Build and test", runner, ("ci_bazel_prepare 3590", f"ci_bazel_prepare {deadline}"),
                                unwritten_files_left_empty(before), interrupt=interrupt, **given)


class PackageResultsTest(LocalBuildStep):
    def test_package_check_accepts_a_cold_bazel_stream(self):
        _, ran = self.build_and_test("cold-package", labels=COLD_LABEL, LEGION_PACKAGE_TESTS="required",
                                     BAZEL_TEST_STREAM=COLD_STREAM.read_text().rstrip("\n"))
        self.assertEqual(ran.returncode, 0, ran.stderr)

    def test_package_check_runs_the_tested_checkouts_copy_even_when_the_base_lacks_it(self):
        # The step runs the checker from its working directory, the tested checkout, as it ran this
        # code when the code was in ci.yaml. The comparison base at GITHUB_WORKSPACE can predate it.
        stream = COLD_STREAM.read_text().rstrip("\n")
        base = self.temp / "base without the checker"
        shutil.copytree(ROOT / ".github/scripts", base / ".github/scripts",
                        ignore=shutil.ignore_patterns("ci-package-results.py"))
        _, ran = self.build_and_test("checker of the tested checkout", labels=COLD_LABEL, LEGION_PACKAGE_TESTS="required",
                                     BAZEL_TEST_STREAM=stream, GITHUB_WORKSPACE=str(base))
        self.assertEqual(ran.returncode, 0, ran.stderr)
        refusing = self.temp / "tested checker refuses"
        shutil.copytree(ROOT / ".github/scripts", refusing / ".github/scripts")
        tested_copy = refusing / ".github/scripts/ci-package-results.py"
        # A remote executor's runfiles are read-only, and copytree keeps their mode.
        tested_copy.chmod(0o644)
        tested_copy.write_text("import sys\nsys.exit('::error::the tested copy ran')\n")
        _, ran = self.build_and_test(refusing.name, labels=COLD_LABEL, LEGION_PACKAGE_TESTS="required", BAZEL_TEST_STREAM=stream)
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertIn("::error::the tested copy ran", ran.stderr)

    def test_package_check_rejects_missing_start_and_premature_evidence(self):
        progress, fetch, start, *body = COLD_STREAM.read_text().splitlines()
        preamble = [progress, fetch]
        attempt = next(line for line in body if "testResult" in json.loads(line)["id"])
        unknown = '{"id":{"unknownEvent":{}}}'
        disguised = '{"id":{"progress":{}},"testResult":{"status":"PASSED"}}'
        fetch_event = json.loads(fetch)
        failed_finish = {"overallSuccess": False, "exitCode": {"name": "BUILD_FAILURE", "code": 1}}
        disguised_finish = json.dumps(dict(fetch_event, finished=failed_finish))
        missing_fetch_payload = json.dumps({"id": fetch_event["id"]})
        for name, lines, diagnostic in (
            ("no-start", [*preamble, *body], "Missing Bazel test start"),
            ("duplicate-start", [*preamble, start, start, *body], "Expected one Bazel test command"),
            ("early-attempt", [*preamble, attempt, start, *body], "Missing Bazel test start"),
            ("unknown-before-start", [*preamble, unknown, start, *body], "Missing Bazel test start"),
            ("disguised-attempt", [*preamble, disguised, start, *body], "Unexpected test evidence in progress"),
            ("disguised-finish", [progress, disguised_finish, start, *body], "Malformed Bazel fetch event before test start"),
            ("missing-fetch-payload", [progress, missing_fetch_payload, start, *body], "Malformed Bazel fetch event before test start"),
            ("missing-attempt", [*preamble, start, *(line for line in body if line != attempt)], "Missing test events"),
        ):
            with self.subTest(name):
                _, ran = self.build_and_test(name, labels=COLD_LABEL, LEGION_PACKAGE_TESTS="required",
                                             BAZEL_TEST_STREAM="\n".join(lines))
                self.assertEqual(ran.returncode, 1, ran.stderr)
                self.assertIn(diagnostic, ran.stderr)

    def test_bazel_success_must_account_for_every_selected_package_test(self):
        passed = package_test()
        vet = package_test("//mod:go_vet", configuration="other")
        for name, reports, status in (
            ("all", package_events(*vet, *passed), 0),
            ("filtered", package_events(*passed), 1),
            ("substitute", package_events(*passed, *package_test("//:other")), 1),
            ("extra", package_events(*passed, *vet, *package_test("//:other")), 1),
            ("skipped", package_events(*passed, *vet[:-1], summary("//mod:go_vet", "NO_STATUS")), 1),
            ("none", "", 1),
            ("malformed", package_events(*vet, *passed) + "\n{", 1),
        ):
            with self.subTest(name):
                _, ran = self.build_and_test(f"summaries-{name}", LEGION_PACKAGE_TESTS="required",
                                             labels="//:small\n//mod:go_vet\n", BAZEL_EVENTS_test=reports)
                self.assertEqual(ran.returncode, status, ran.stderr)
                if name == "filtered":
                    self.assertIn("//mod:go_vet", ran.stderr)

    def test_package_checks_require_one_passing_attempt_per_shard(self):
        configured, completed, result, report = package_test()
        retry = {"id": {"testResult": dict(result["id"]["testResult"], attempt=2)}, "testResult": {"status": "PASSED"}}
        flaky = dict(report, testSummary=dict(report["testSummary"], overallStatus="FLAKY"))
        for mode in ("required", "larger"):
            for name, records, status in (
                ("sharded", package_test(shards=2), 0),
                ("flaky", [configured, completed, result, flaky], 1),
                ("hidden-retry", [configured, completed, result, retry, report], 1),
                ("second-only", [configured, completed, retry, report], 1),
                ("failed", [configured, completed, dict(result, testResult={"status": "FAILED"}), report], 1),
            ):
                with self.subTest(mode=mode, name=name):
                    _, ran = self.build_and_test(f"{mode}-{name}", LEGION_PACKAGE_TESTS=mode, BAZEL_EVENTS_test=package_events(*records))
                    self.assertEqual(ran.returncode, status, ran.stderr)

    def test_package_check_matches_the_announced_shards_and_summary_counts(self):
        configured, completed, second, first, report = package_test(shards=2)
        for name, records in (
            ("missing-shard", [configured, completed, first, report]),
            ("duplicate-shard", [configured, completed, first, first, report]),
            ("unannounced-shard", [configured, dict(completed, children=completed["children"][1:]), first, second, report]),
            ("failed-build", [configured, dict(completed, completed={}), first, second, report]),
            ("early-end", [configured, completed, first, second, dict(report, lastMessage=True)]),
        ):
            with self.subTest(name=name):
                _, ran = self.build_and_test(name, LEGION_PACKAGE_TESTS="required", BAZEL_EVENTS_test=package_events(*records))
                self.assertEqual(ran.returncode, 1, ran.stderr)
        for field in ("runCount", "attemptCount", "totalRunCount", "shardCount"):
            with self.subTest(field=field):
                changed = dict(report, testSummary={**report["testSummary"], field: 3})
                _, ran = self.build_and_test(field, LEGION_PACKAGE_TESTS="required",
                                             BAZEL_EVENTS_test=package_events(configured, completed, first, second, changed))
                self.assertEqual(ran.returncode, 1, ran.stderr)

    def test_package_check_matches_each_event_to_its_announced_configuration_once(self):
        records = package_test()
        other = package_test(configuration="other")
        for index, record in enumerate(records):
            prefix, suffix = records[:index], records[index + 1:]
            for change, replacement in (("missing", []), ("duplicate", [record, record]), ("other-config", [other[index]])):
                with self.subTest(change=change, event=record["id"]):
                    _, ran = self.build_and_test(f"{change}-{index}", LEGION_PACKAGE_TESTS="required",
                                                 BAZEL_EVENTS_test=package_events(*prefix, *replacement, *suffix))
                    self.assertEqual(ran.returncode, 1, ran.stderr)

    def test_package_check_rejects_a_file_cut_after_build_finished(self):
        _, ran = self.build_and_test("truncated", LEGION_PACKAGE_TESTS="larger", BAZEL_TRUNCATED="1",
                                     BAZEL_EVENTS_test=package_events(*package_test()))
        self.assertEqual(ran.returncode, 1, ran.stderr)

    def test_broad_selection_can_exclude_incompatible_targets(self):
        runner, ran = self.build_and_test("incompatible", BAZEL_EXIT_test="4")
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertIn("--skip_incompatible_explicit_targets", (runner / "test.args").read_text().splitlines())

    def test_larger_package_check_runs_only_the_other_sizes(self):
        runner, ran = self.build_and_test("larger", LEGION_PACKAGE_TESTS="larger", BAZEL_EXIT_test="3")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
        self.assertIn("--test_size_filters=medium,large,enormous", (runner / "test.args").read_text().splitlines())
        self.assertIn("--flaky_test_attempts=1", (runner / "test.args").read_text().splitlines())

    def test_only_a_complete_empty_selection_can_pass_without_running_bazel(self):
        for marker, expected in ((HEAD, 0), ("", 1), ("e" * 40, 1)):
            runner, ran = self.build_and_test(f"empty-{marker}", labels="", LEGION_PACKAGE_TESTS="required",
                                              LEGION_SELECTION_COMPLETE=marker)
            self.assertEqual(ran.returncode, expected, ran.stderr)
            self.assertFalse(list((runner / "ci-build-and-test").glob("*.exit")))


class RecorderTest(LocalBuildStep):
    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        background = cls.enterClassContext(concurrent.futures.ThreadPoolExecutor(5))
        cls.real_deadlines = {client: background.submit(
            cls.build_and_test, f"real deadline, {client}", deadline=3, BAZEL_EXIT_test_build=client,
            full=("test-build.timeout", "test-build.exit")) for client in ("stops-on-term", "ignores-term")}
        dangling = 'mkdir -p "$state" && ln -sfn "$RUNNER_TEMP/absent/test.expired" "$state/test.expired"; '
        # The tests are the route's only command, so a busy machine cannot spend their budget on a build before them.
        alone = dict(deadline=6, LEGION_PACKAGE_TESTS="required")
        cls.killed_unmarked = background.submit(cls.build_and_test, "real deadline, ignores-term, unmade marker",
                                                before=dangling, BAZEL_EXIT_test="ignores-term", **alone)
        # A write of 124 that fails after its truncation, as on a full disk.
        failing = "printf() { if [[ $1 == '124\\n' ]]; then return 1; fi; builtin printf \"$@\"; }; "
        cls.term_unmarked = background.submit(
            cls.build_and_test, "real deadline, stops-on-term, unmade marker, failed write", before=dangling + failing,
            BAZEL_EXIT_test="stops-on-term", **alone)
        # The status write of 124 fails after its truncation, as on a full disk, and leaves test.exit empty.
        unwritten = "printf() { if [[ $1 == '%s\\n' && $2 == 124 ]]; then return 1; fi; builtin printf \"$@\"; }; "
        cls.status_unwritten = background.submit(
            cls.build_and_test, "real deadline, stops-on-term, unmade marker, failed status write",
            before=dangling + unwritten, BAZEL_EXIT_test="stops-on-term", **alone)
        cls.both, ran = cls.build_and_test("both", **BOTH)
        cls.both_exit = ran.returncode

    def test_only_required_stops_on_the_first_build_or_test_failure(self):
        for mode in ("required", "larger", ""):
            with self.subTest(mode=mode):
                runner, ran = self.build_and_test(f"stop-{mode}", LEGION_PACKAGE_TESTS=mode, BAZEL_EXIT_test="3")
                self.assertEqual(ran.returncode, 3, ran.stderr)
                arguments = (runner / "test.args").read_text().splitlines()
                for flag in ("--nokeep_going", "--notest_keep_going"):
                    self.assertEqual(mode == "required", flag in arguments, flag)

    def test_required_runs_only_tests_and_preserves_their_exit(self):
        for status in (0, 1, 3, 4):
            runner, ran = self.build_and_test(f"required-{status}", LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test=str(status),
                                              BAZEL_EVENTS_test=package_events(*package_test()) if not status else "")
            self.assertEqual(ran.returncode, status, ran.stderr)
            self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
            self.assertIn("--test_size_filters=small", (runner / "test.args").read_text().splitlines())
            self.assertIn("--flaky_test_attempts=1", (runner / "test.args").read_text().splitlines())
            self.assertIn("--package_path=%workspace%", (runner / "test.args").read_text().splitlines())
        self.assertIn("--test_size_filters=small", (self.both / "test.args").read_text().splitlines())

    def record(self, runner):
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            ran = self.step(name, runner)
            self.assertEqual(ran.returncode, 0, ran.stderr)
        return written(runner)

    def changed(self, name, change):
        runner = self.temp / name
        shutil.copytree(self.both, runner, symlinks=True)
        change(runner / "bazel-bep", runner / "ci-build-and-test")
        return self.record(runner)

    def test_the_last_record_keeps_what_the_first_named_after_an_event_file_was_cut_or_removed(self):
        self.assertEqual(self.both_exit, 1)
        tests = ("test", "exited", 3, "complete", [BUILT, TESTED], FIRST_ERROR)
        for name, change, want in (
            ("unchanged", lambda records, state: None, {}),
            ("bep.json cut before its failure, test-build.json removed",
             lambda records, state: [cut(records / "bep.json", 1), (records / "test-build.json").unlink()],
             {"ci-failed-targets": ("test", "exited", 3, "incomplete", [BUILT, TESTED], FIRST_ERROR),
              "ci-failed-targets-test-build": ("build", "exited", 1, "missing", [BUILT], FIRST_ERROR)}),
            ("bep.json cut after its failure, test-build.json cut inside its first error",
             lambda records, state: [cut(records / "bep.json", 2), cut(records / "test-build.json", 2)],
             {"ci-failed-targets": ("test", "exited", 3, "incomplete", [BUILT, TESTED], FIRST_ERROR),
              "ci-failed-targets-test-build": ("build", "exited", 1, "incomplete", [BUILT], FIRST_ERROR)}),
            ("bep.json and test.exit removed", lambda records, state: [(records / "bep.json").unlink(), (state / "test.exit").unlink()],
             {"ci-failed-targets": ("test", "interrupted", None, "missing", [BUILT, TESTED], FIRST_ERROR)}),
            ("monitor files removed", lambda records, state: [path.unlink() for path in state.glob("*.timeout")], {}),
        ):
            with self.subTest(name):
                self.assertEqual(self.changed(name, change), {
                    "ci-failed-targets": tests, "ci-failed-targets-test-build": FIRST_BUILD, "ci-failed-targets-build": LAST_BUILD, **want})

    def test_a_complete_event_file_drops_a_saved_failure_that_it_shows_passed(self):
        replaced = events({"id": {"started": {}}, "started": {"command": "test"}}, summary("//:small", "PASSED"),
                          summary("//:other", "FAILED"),
                          {"id": {"buildFinished": {}}, "finished": {"exitCode": {"name": "EXIT", "code": 3}}, "lastMessage": True})
        records = self.changed("replaced", lambda records, state: (records / "bep.json").write_text(replaced + "\n"))
        self.assertEqual(records["ci-failed-targets"],
                         ("test", "exited", 3, "complete", [BUILT, ("test", "//:other", "FAILED")], FIRST_ERROR))

    def test_a_saved_record_that_is_not_this_commands_in_this_run_is_not_kept(self):
        for key, value in (("version", 2), ("producer", "other"), ("run_id", "owner/repository/1/2/ci"),
                           ("head_sha", "c" * 40), ("command", "build"), ("unreadable", None)):
            with self.subTest(key):
                runner = self.temp / f"other {key}"
                shutil.copytree(self.both, runner, symlinks=True)
                cut(runner / "bazel-bep/bep.json", 1)
                saved = runner / "bazel-bep/ci-failed-targets.json"
                saved.write_text("{" if key == "unreadable" else json.dumps({**json.loads(saved.read_text()), key: value}))
                ran = self.bash('source "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh"\n'
                                'record_phase test "$BEP_DIR/bep.json" "$BEP_DIR/ci-failed-targets.json" github-actions '
                                '"$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB"', runner)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(written(runner)["ci-failed-targets"], ("test", "exited", 3, "incomplete", [BUILT], FIRST_ERROR))

    def test_a_command_stopped_with_its_events_still_private_names_what_failed_before_the_clean_up(self):
        # The test command stopped (test.timeout, no test.exit) before build-service.sh published its event
        # file, or while it did. Bazel then wrote a failure after the size snapshot.
        private_value = "grpcs://buildbarn.private.test"
        stream = events({"id": {"started": {}}, "started": {"command": "test"}},
                        {"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": [f"--remote_executor={private_value}"]}},
                        summary("//:gazelle_test", "FAILED")) + "\n"
        for name, publish_stopped in (("before the publish", False), ("in the publish", True)):
            with self.subTest(name):
                runner = self.temp / f"private, stopped {name}"
                state, records, private = runner / "ci-build-and-test", runner / "bazel-bep", runner / "build-service"
                for directory in (state, records, private / "raw", runner / "testlogs"):
                    directory.mkdir(parents=True)
                (runner / "testlogs-path").write_text(f"{runner}/out/testlogs\n")
                (private / "redact").write_text(f"{private_value}\nbuildbarn.private.test\n")
                (private / "raw/bep.json").write_text(stream)
                (state / "command").write_text("test\n")
                (state / "test.timeout").touch()
                if publish_stopped:
                    (private / "partial").mkdir()
                    (private / "partial/bep.json").write_text(stream[:40])
                    (records / "REDACTION-INCOMPLETE.txt").write_text("build-service.sh publish ended with status 124.\n")
                self.assertEqual(self.step("Release report disk reserve", runner).returncode, 0)
                with (private / "raw/bep.json").open("a") as raw:
                    raw.write(events(summary("//:after_cleanup", "FAILED")) + "\n")
                for step in ("Collect test reports", "Record failed targets and how Bazel ended"):
                    ran = self.step(step, runner)
                    self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(json.loads((records / "test-xml-index.json").read_text()), {})
                record = json.loads((records / "ci-failed-targets.json").read_text())
                self.assertEqual((record["termination"], record["events_read"], record["stopped_at"]),
                                 ("interrupted", True, len(stream)))
                self.assertEqual(written(runner)["ci-failed-targets"][4], [("test", "//:gazelle_test", "FAILED")])
                self.assertEqual([*(private / "raw").iterdir()], [])
                self.assertFalse((records / "REDACTION-INCOMPLETE.txt").exists())
                self.assertNotIn(b"private.test", b"".join(path.read_bytes() for path in records.rglob("*") if path.is_file()))

    def test_a_base_whose_helper_has_no_sizes_still_bounds_a_stopped_command(self):
        # A pull request's run takes ci-build-and-test.sh from its base. A base from before `sizes` and
        # `publish` accepts only `record`; its Bazel ran here and wrote the published file.
        old = self.temp / "old base"
        (old / ".github/scripts").mkdir(parents=True)
        (old / ".github/scripts/ci-build-and-test.sh").write_text(
            '[[ $# == 3 && $1 == record ]] || { echo "usage: ci-build-and-test.sh record <producer> <run-id>" >&2; exit 2; }\n'
            f'exec bash {shlex.quote(str(ROOT / ".github/scripts/ci-build-and-test.sh"))} "$@"\n')
        stream = events({"id": {"started": {}}, "started": {"command": "test"}}, summary("//:gazelle_test", "FAILED")) + "\n"
        runner = self.temp / "stopped, old base"
        state, records = runner / "ci-build-and-test", runner / "bazel-bep"
        for directory in (state, records, runner / "testlogs"):
            directory.mkdir(parents=True)
        (runner / "testlogs-path").write_text(f"{runner}/out/testlogs\n")
        (records / "bep.json").write_text(stream)
        (state / "command").write_text("test\n")
        (state / "test.timeout").touch()
        ran = self.step("Release report disk reserve", runner, GITHUB_WORKSPACE=str(old))
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertIn("usage: ci-build-and-test.sh record", ran.stderr)
        with (records / "bep.json").open("a") as late:
            late.write(events(summary("//:after_cleanup", "FAILED")) + "\n")
        for step in ("Collect test reports", "Record failed targets and how Bazel ended"):
            ran = self.step(step, runner, GITHUB_WORKSPACE=str(old))
            self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertEqual(json.loads((records / "test-xml-index.json").read_text()), {})
        record = json.loads((records / "ci-failed-targets.json").read_text())
        self.assertEqual((record["termination"], record["events_read"], record["stopped_at"]), ("interrupted", True, len(stream)))
        self.assertEqual(written(runner)["ci-failed-targets"][4], [("test", "//:gazelle_test", "FAILED")])

    def test_a_full_disk_as_a_command_ends_keeps_its_record_and_fails_the_step(self):
        unread = ("test", "interrupted", None, "incomplete")
        for name, given, step_exit, want in (
            ("tests fail after the first build failed", dict(BOTH, BAZEL_FULL_DISK="test"), 1,
             {"ci-failed-targets": (*unread, [BUILT, TESTED], FIRST_ERROR), "ci-failed-targets-test-build": FIRST_BUILD,
              "ci-failed-targets-build": LAST_BUILD}),
            ("tests fail", dict(BAZEL_EXIT_test="3", BAZEL_EVENTS_test=FAILED, BAZEL_FULL_DISK="test"), 3,
             {"ci-failed-targets": (*unread, [TESTED], None), "ci-failed-targets-build": LAST_BUILD}),
            ("tests pass", dict(BAZEL_FULL_DISK="test"), 1,
             {"ci-failed-targets": (*unread, [], None), "ci-failed-targets-build": LAST_BUILD}),
            ("no eligible test", dict(BAZEL_EXIT_test="4", BAZEL_FULL_DISK="test"), 1,
             {"ci-failed-targets": (*unread, [], None), "ci-failed-targets-build": LAST_BUILD}),
            ("the first build fails", dict(BOTH, BAZEL_FULL_DISK="test-build"), 1,
             {"ci-failed-targets": ("test", "exited", 3, "complete", [BUILT, TESTED], FIRST_ERROR),
              "ci-failed-targets-test-build": ("build", "interrupted", None, "incomplete", [BUILT], FIRST_ERROR),
              "ci-failed-targets-build": LAST_BUILD}),
            ("the first build passes", dict(BAZEL_FULL_DISK="test-build"), 1,
             {"ci-failed-targets": ("test", "exited", 0, "complete", [], None),
              "ci-failed-targets-test-build": ("build", "interrupted", None, "incomplete", [], None),
              "ci-failed-targets-build": LAST_BUILD}),
            ("the last build passes", dict(BAZEL_FULL_DISK="build"), 1,
             {"ci-failed-targets": ("test", "exited", 0, "complete", [], None),
              "ci-failed-targets-build": ("build", "interrupted", None, "incomplete", [], None)}),
        ):
            with self.subTest(name):
                runner, ran = self.build_and_test(name, **given)
                self.assertEqual(ran.returncode, step_exit, ran.stderr)
                self.assertEqual(self.record(runner), want)

    def test_a_full_disk_at_the_deadline_keeps_the_timeout_and_its_error(self):
        not_started = (None, "not_started", None, "missing", [], None)
        for name, given, step_exit, want, message in (
            ("the tests", dict(BAZEL_EXIT_test="124", BAZEL_EVENTS_test=FAILED, BAZEL_FULL_DISK="test"), 124,
             {"ci-failed-targets": ("test", "timed_out", None, "incomplete", [TESTED], None), "ci-failed-targets-build": not_started}, None),
            ("the last build", dict(BAZEL_EXIT_test="3", BAZEL_EVENTS_test=FAILED, BAZEL_EXIT_build="124", BAZEL_FULL_DISK="test build"), 124,
             {"ci-failed-targets": ("test", "interrupted", None, "incomplete", [TESTED], None),
              "ci-failed-targets-build": ("build", "timed_out", None, "incomplete", [], None)}, "after the tests had ended"),
        ):
            with self.subTest(name):
                runner, ran = self.build_and_test(f"deadline in {name}", **given)
                self.assertEqual(ran.returncode, step_exit, ran.stderr)
                self.assertEqual(budget(ran), [message] if message else [])
                self.assertEqual(self.record(runner), want)

    def test_a_full_disk_at_a_real_deadline_keeps_the_timeout_whether_bazel_stops_on_term_or_is_killed(self):
        not_started = (None, "not_started", None, "missing", [], None)
        # ci_bazel_exit ends the step with 124 after either, where timeout itself returned 137 after its KILL.
        for client, step_exit, signals in (("stops-on-term", 124, ["TERM"]), ("ignores-term", 124, ["TERM", "KILL"])):
            with self.subTest(client):
                runner, ran = self.real_deadlines[client].result()
                self.assertEqual(ran.returncode, step_exit, ran.stderr)
                self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), signals)
                self.assertEqual(budget(ran), ["with no tests judged"])
                self.assertEqual(self.record(runner), {
                    "ci-failed-targets-test-build": ("build", "timed_out", None, "incomplete", [], None),
                    "ci-failed-targets": not_started, "ci-failed-targets-build": not_started})

    def test_a_marker_that_cannot_be_made_keeps_the_timeout_and_starts_no_later_command(self):
        # test.exit holds the stand-in's 124, and test.expired is a link into an absent directory.
        dangling = 'mkdir -p "$state" && ln -sfn "$RUNNER_TEMP/absent/test.expired" "$state/test.expired"; '
        for route in ("pull_request", "required", "larger"):
            with self.subTest(route):
                given = dict(LEGION_PACKAGE_TESTS=route) if route != "pull_request" else {}
                runner, ran = self.build_and_test(f"unmade marker, {route}", before=dangling, BAZEL_EXIT_test="124", **given)
                self.assertEqual(ran.returncode, 124, ran.stderr)
                self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
                self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
                self.assertFalse((runner / "build.args").exists(), "a build started after the stopped tests")
                self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "timed_out", 124))

    def test_a_marker_that_cannot_be_made_does_not_rewrite_a_recorded_124(self):
        # Review round 19: writing 124 again truncates test.exit first, so a write that then failed left it empty, and
        # the record said interrupted with no exit code.
        runner, ran = self.term_unmarked.result()
        self.assertTrue((runner / "test.args").exists(), "the tests did not start before the deadline")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), ["TERM"])
        self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "timed_out", 124))

    def test_a_marker_that_cannot_be_made_rewrites_a_status_whose_write_failed(self):
        # Review round 20: the guard read the status in memory, which was 124, so it left the emptied test.exit as it
        # was, and the record said interrupted with no exit code. It now reads the file.
        runner, ran = self.status_unwritten.result()
        self.assertTrue((runner / "test.args").exists(), "the tests did not start before the deadline")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), ["TERM"])
        self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "timed_out", 124))

    def test_a_kill_at_a_real_deadline_with_a_marker_that_cannot_be_made_records_the_timeout(self):
        # Review round 18: timeout returns 137 after its KILL. Without the marker, test.exit holds 124 instead, so the
        # record does not read the kill as an interruption.
        runner, ran = self.killed_unmarked.result()
        self.assertTrue((runner / "test.args").exists(), "the tests did not start before the deadline")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), ["TERM", "KILL"])
        self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
        self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "timed_out", 124))

    def test_a_first_build_that_ran_out_of_time_keeps_its_record_with_no_status_or_event_file(self):
        # Review round 21: the first build got a record only for an event file or a status other than 0, so one that ran
        # out of time and could write neither had no record, although its marker said that it timed out.
        unwritable = ('mkdir -p "$state" "$BEP_DIR" && ln -sfn "$RUNNER_TEMP/absent/test-build.exit" '
                      '"$state/test-build.exit" && ln -sfn "$RUNNER_TEMP/absent/test-build.json" "$BEP_DIR/test-build.json"; ')
        runner, ran = self.build_and_test("first build out of time, no status or events", before=unwritable,
                                          BAZEL_EXIT_test_build="124")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertTrue((runner / "ci-build-and-test/test-build.expired").exists())
        self.assertFalse((runner / "ci-build-and-test/test-build.exit").exists())
        self.assertFalse((runner / "bazel-bep/test-build.json").exists())
        records = self.record(runner)
        self.assertIn("ci-failed-targets-test-build", records, "the first build has no record")
        self.assertEqual(records["ci-failed-targets-test-build"][:3], ("build", "timed_out", None))
        self.assertEqual(records["ci-failed-targets"][1], "not_started")

    def test_a_status_that_cannot_be_read_keeps_the_timeout_of_its_marker(self):
        # Review round 21: a test.exit that held something but could not be read gave the recorder an empty exit code,
        # which it refused, so the tests had no record. A directory in its place cannot be read, also by root.
        runner, ran = self.build_and_test("unreadable status", BAZEL_EXIT_test="124")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        status = runner / "ci-build-and-test/test.exit"
        self.assertEqual(status.read_text(), "124\n")
        status.unlink()
        status.mkdir()
        self.assertTrue((runner / "ci-build-and-test/test.expired").exists())
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "timed_out", None))

    def test_a_full_disk_with_a_marker_that_cannot_be_made_still_ends_with_124(self):
        # Review round 22: with test.exit a link to /dev/full, the guard for an unmade marker read it, and a read of
        # /dev/full does not end, so the step hung. Only a regular file is read now; the write of 124 fails, so the
        # record says interrupted.
        dangling = 'mkdir -p "$state" && ln -sfn "$RUNNER_TEMP/absent/test.expired" "$state/test.expired"; '
        runner, ran = self.build_and_test("full disk, unmade marker", before=dangling, BAZEL_EXIT_test="124",
                                          BAZEL_FULL_DISK="test")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
        self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
        self.assertEqual((runner / "ci-build-and-test/test.exit").read_text(), "")
        self.assertFalse((runner / "build.args").exists(), "a build started after the stopped tests")
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "interrupted", None))

    def test_a_status_in_a_form_that_printf_does_not_write_leaves_the_command_interrupted(self):
        # Review round 22: digits that printf does not write for an exit status, such as 0124 or 1000, passed the check
        # as an integer, and ci-failed-targets.py refused the exit code, so the tests had no record.
        tested, ran = self.build_and_test("odd status", BAZEL_EXIT_test="3")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        interrupted = ("test", "interrupted", None)
        for name, content, want in (("124", "124\n", ("test", "timed_out", 124)), ("255", "255\n", ("test", "interrupted", 255)),
                                    ("0124", "0124\n", interrupted), ("1000", "1000\n", interrupted),
                                    ("256", "256\n", interrupted), ("124 junk", "124 junk\n", interrupted)):
            with self.subTest(name):
                runner = self.temp / f"odd status {name}"
                shutil.copytree(tested, runner, symlinks=True)
                (runner / "ci-build-and-test/test.exit").write_text(content)
                for path in (runner / "bazel-bep").glob("ci-failed-targets*.json"):
                    path.unlink()
                records = self.record(runner)
                self.assertIn("ci-failed-targets", records, "the tests have no record")
                self.assertEqual(records["ci-failed-targets"][:3], want)

    def test_a_disk_under_the_floor_stops_bazel_and_fails_the_step_with_the_reason(self):
        for client, step_exit in (("stops-on-term", 143), ("bazelisk", 8)):
            with self.subTest(client):
                runner, ran = self.build_and_test(f"disk floor {client}", BAZEL_EXIT_test_build=client,
                                                  CI_DISK_FLOOR_BYTES=str(1 << 62))
                self.assertEqual(ran.returncode, step_exit, ran.stderr)
                self.assertTrue((runner / "test-build.args").exists(), "the watcher stopped the step before Bazel ran")
                self.assertRegex(ran.stderr, r"(?m)^::error title=Runner disk below its floor::Bazel test-build was "
                                             r"stopped because / had [0-9.]+ GiB and ")
                self.assertEqual(budget(ran), [])
                self.assertEqual(re.findall(r"^timeout: sending signal", ran.stderr, re.MULTILINE), [])
                self.assertFalse((runner / "test.args").exists(), "a Bazel command started after the disk stop")
                records = self.record(runner)
                self.assertEqual(records["ci-failed-targets-test-build"][:2], ("build", "interrupted"))
                self.assertEqual(records["ci-failed-targets"][1], "not_started")

    def test_a_step_stopped_at_the_disk_floor_does_not_end_before_it_says_why(self):
        """The watcher writes its reason after it signals Bazel: here a second later, as on a busy runner, and after the
        SIGTERM that the time limit or a cancel sends to its whole process group."""
        late = self.temp / "late-reason"
        late.mkdir()
        python = shlex.quote(shutil.which("python3"))
        (late / "python3").write_text(f"""#!/usr/bin/env bash
if [[ ${{2-}} != */ci-disk-floor.py ]]; then exec {python} "$@"; fi
exec {python} -I -c '
import os, runpy, signal, sys, time
write = os.write
os.write = lambda *args: os.kill(0, signal.SIGTERM) or time.sleep(1) or write(*args)
del sys.argv[0]
runpy.run_path(sys.argv[0], run_name="__main__")' "${{@:2}}"
""")
        (late / "python3").chmod(0o755)
        _, ran = self.build_and_test("late reason", 'trap "echo the step ended >&2" EXIT; ', BAZEL_EXIT_test_build="bazelisk",
                                     CI_DISK_FLOOR_BYTES=str(1 << 62), PATH=f"{late}:{self.environment['PATH']}")
        self.assertEqual(ran.returncode, 8, ran.stderr)
        self.assertEqual(re.findall(r"(?m)^(::error title=Runner disk below its floor|the step ended)", ran.stderr),
                         ["::error title=Runner disk below its floor", "the step ended"])

    def test_required_workspace_guard_uses_the_ordinary_small_test_report(self):
        for status, records, failures in (
            (0, package_events(*package_test(GUARD)), []),
            (3, UNSUMMED, [("test", GUARD, "FAILED")]),
        ):
            with self.subTest(status=status):
                runner, ran = self.build_and_test(f"required guard {status}", labels=f"{GUARD}\n",
                                                 LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test=str(status),
                                                 BAZEL_EVENTS_test=records)
                self.assertEqual(ran.returncode, status, ran.stderr)
                self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
                args = (runner / "test.args").read_text().splitlines()
                self.assertIn("--test_size_filters=small", args)
                self.assertIn("--test_timeout=60,300,900,4200", args)
                self.assertFalse((runner / "bazel-bep/go-work-sum-bep.json").exists())
                self.assertEqual(self.record(runner)["ci-failed-targets"],
                                 ("test", "exited", status, "complete", failures, None))

    def test_historical_go_workspace_check_has_its_own_record_and_the_tests_record_names_it(self):
        failed = dict(BAZEL_EXIT_guard="3", BAZEL_EVENTS_guard=UNSUMMED)
        unbuilt = dict(BAZEL_EXIT_guard="1", BAZEL_EVENTS_guard=UNBUILT)
        passed = "test", "exited", 0, "complete"
        for name, given, truncate, want in (
            ("it alone fails", failed, False,
             {"ci-failed-targets": (*passed, [CHECKED], None),
              "ci-failed-targets-guard": ("test", "exited", 3, "complete", [CHECKED], None), "ci-failed-targets-build": LAST_BUILD}),
            ("the first build and the tests failed before it, and the last build cuts its event file",
             dict(BOTH, **unbuilt), True,
             {"ci-failed-targets": ("test", "exited", 3, "complete", [BUILT, TESTED, UNCHECKED], FIRST_ERROR),
              "ci-failed-targets-test-build": FIRST_BUILD,
              "ci-failed-targets-guard": ("test", "exited", 1, "incomplete", [UNCHECKED], CHECK_ERROR), "ci-failed-targets-build": LAST_BUILD}),
            ("the deadline stops it after its error", dict(unbuilt, BAZEL_EXIT_guard="124"), False,
             {"ci-failed-targets": (*passed, [UNCHECKED], CHECK_ERROR),
              "ci-failed-targets-guard": ("test", "timed_out", 124, "incomplete", [UNCHECKED], CHECK_ERROR),
              "ci-failed-targets-build": (None, "not_started", None, "missing", [], None)}),
        ):
            with self.subTest(name):
                runner = self.temp / f"historical guard, {name}"
                state = runner / "ci-build-and-test"
                state.mkdir(parents=True)
                records = runner / "bazel-bep"
                records.mkdir()
                deadline = given["BAZEL_EXIT_guard"] == "124"
                for phase, filename, command in (
                    ("test-build", "test-build", "build"),
                    ("test", "bep", "test"),
                    ("guard", "go-work-sum-bep", "test"),
                    ("build", "build", "build"),
                ):
                    if (phase == "test-build" and "BAZEL_EXIT_test_build" not in given) or (phase == "build" and deadline):
                        continue
                    key = phase.replace("-", "_")
                    status = int(given.get(f"BAZEL_EXIT_{key}", "0"))
                    (state / f"{phase}.exit").write_text(f"{status}\n")
                    contents = [events({"id": {"started": {}}, "started": {"command": command}})]
                    if payload := given.get(f"BAZEL_EVENTS_{key}"):
                        contents.append(payload)
                    if phase == "guard" and deadline:
                        (state / "guard.expired").touch()
                    else:
                        code = {"name": "EXIT", "code": status} if status else {"name": "SUCCESS"}
                        contents.append(events({"id": {"buildFinished": {}}, "finished": {"exitCode": code}, "lastMessage": True}))
                    (records / f"{filename}.json").write_text("\n".join(contents) + "\n")
                if truncate:
                    self.record(runner)
                    cut(records / "go-work-sum-bep.json", 1)
                self.assertEqual(self.record(runner), want)

    def test_a_step_whose_output_is_closed_fails_although_bazel_does_not_start(self):
        runner, ran = self.build_and_test("closed output", "exec >&-; ")
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertEqual(sorted((runner / "bazel-bep").glob("bep.json")), [])

    def test_a_command_that_could_not_write_its_name_did_not_start_and_leaves_each_record_its_own(self):
        no_room = 'if [[ ${ci_bazel_phase:-$1} == "$NO_ROOM_FOR" ]]; then ln -sfn /dev/full "$state/command"; fi; '
        for phase, given, want, event_files in (
            ("test", dict(BAZEL_EXIT_test_build="1", BAZEL_EVENTS_test_build=BROKEN),
             {"ci-failed-targets": (None, "not_started", None, "missing", [BUILT], FIRST_ERROR),
              "ci-failed-targets-test-build": FIRST_BUILD, "ci-failed-targets-build": LAST_BUILD},
             ["build.json", "test-build.json"]),
            ("test-build", dict(BAZEL_EXIT_test="3", BAZEL_EVENTS_test=FAILED),
             {"ci-failed-targets": ("test", "exited", 3, "complete", [TESTED], None), "ci-failed-targets-build": LAST_BUILD},
             ["bep.json", "build.json"]),
        ):
            with self.subTest(phase):
                runner, ran = self.build_and_test(f"no room for {phase}", no_room, NO_ROOM_FOR=phase, **given)
                self.assertEqual(ran.returncode, 1, ran.stderr)
                self.assertEqual(sorted(path.name for path in (runner / "ci-build-and-test").glob("*.timeout")),
                                 sorted(f"{other}.timeout" for other in ("test-build", "test", "build") if other != phase))
                self.assertEqual(self.record(runner), want)
                self.assertEqual(sorted(path.name for path in (runner / "bazel-bep").glob("*.json") if "failed" not in path.name),
                                 event_files)


TERM = "timeout: sending signal TERM to command 'bash'"
KILL = "timeout: sending signal KILL to command 'bash'"
REMOTE = "WARNING: Remote Cache: UNAVAILABLE: io exception"


class ExitTest(LocalBuildStep):
    """The exit code of ci.yaml's own "Build and test", with a stand-in Bazel.

    A short deadline runs out for real, and timeout prints its own lines. A stand-in exit of 124 is what
    ci-build-and-test.sh reads as an expiry without the wait. The TERM-ignoring client gets 6 s, so that a
    loaded machine still sets its trap before timeout sends TERM.
    """

    def builds(self, cases):
        with concurrent.futures.ThreadPoolExecutor(4) as pool:
            done = {name: pool.submit(self.build_and_test, name, deadline=deadline, **given)
                    for name, deadline, given in cases}
            return {name: future.result()[1] for name, future in done.items()}

    def stand_in(self, folder, script):
        """A bazel on PATH that runs `script`, then the stand-in Bazel."""
        (self.temp / folder).mkdir()
        (self.temp / folder / "bazel").write_text(f"#!/usr/bin/env bash\n{script}exec {self.temp}/bin/bazel \"$@\"\n")
        (self.temp / folder / "bazel").chmod(0o755)
        return f"{self.temp / folder}:{self.environment['PATH']}"

    def test_every_expiry_ends_the_step_with_124(self):
        no_time = '[[ ${ci_bazel_phase:-$1} != build ]] || ci_bazel_deadline=$SECONDS; '
        ran = self.builds((
            ("the first build stops on TERM", 3, dict(BAZEL_EXIT_test_build="stops-on-term")),
            ("the first build ignores TERM", 6, dict(BAZEL_EXIT_test_build="ignores-term")),
            ("the tests stop on the stand-in's 124", 3590, dict(BAZEL_EXIT_test="124")),
            ("the build after failed tests", 3, dict(BAZEL_EXIT_test="3", BAZEL_EXIT_build="stops-on-term")),
            ("the tests after a failed first build", 3, dict(BAZEL_EXIT_test_build="1", BAZEL_EXIT_test="stops-on-term")),
            ("no time left for the build after failed tests", 3590, dict(before=no_time, BAZEL_EXIT_test="3")),
        ))
        # Before this change: 124, 137, 124, 3, 1 and 3.
        for name, step in ran.items():
            with self.subTest(name):
                self.assertEqual(step.returncode, 124, step.stderr)
        self.assertNotIn("timeout: sending signal", ran["no time left for the build after failed tests"].stderr)

    def test_a_full_disk_ends_an_expiry_with_124_too(self):
        full = 'mkdir -p "$BEP_DIR" && ln -sfn /dev/full "$BEP_DIR/ci-failed-targets.part"; '
        ran = self.builds((
            ("the build after failed tests, on a full disk", 3590,
             dict(BAZEL_EXIT_test="3", BAZEL_EXIT_build="124", BAZEL_FULL_DISK="test build")),
            # The recorder runs after the tests and before the build, which does not start after an expiry.
            ("a full disk for the recorder", 6, dict(before=full, BAZEL_EXIT_test_build="1", BAZEL_EXIT_test="stops-on-term")),
        ))
        for name, step in ran.items():
            with self.subTest(name):
                self.assertEqual(step.returncode, 124, step.stderr)
                self.assertIn("No space left on device", step.stderr)

    def test_an_earlier_failure_outside_the_build_keeps_its_exit(self):
        # Bazel's codes for a failure outside the build, and three that are not. The tests then end on the stand-in's
        # 124, so no case waits for the budget.
        codes = {32: True, 33: True, 34: True, 36: True, 37: True, 38: True, 39: True, 45: True,
                 1: False, 35: False, 44: False}
        ran = self.builds((f"the first build exits {code}", 3590, dict(BAZEL_EXIT_test_build=str(code), BAZEL_EXIT_test="124"))
                          for code in codes)
        for code, outside in codes.items():
            with self.subTest(code=code):
                step = ran[f"the first build exits {code}"]
                self.assertEqual(step.returncode, code if outside else 124, step.stderr)

    def test_tests_that_the_budget_gave_no_time_print_the_budget_line(self):
        # The first build printed timeout's line as an action's output, then lost its remote cache, and used the budget.
        path = self.stand_in("remote", f"if [[ ${{ci_bazel_phase:-$1}} == test-build ]]; then printf '%s\\n' {TERM!r} "
                                       f"{REMOTE!r} >&2; fi\n")
        no_time = '[[ ${ci_bazel_phase:-$1} != test ]] || ci_bazel_deadline=$SECONDS; '
        _, ran = self.build_and_test("no time for the tests", before=no_time, PATH=path)
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertIn("::error::Bazel build budget expired with no tests judged", ran.stderr)
        self.assertLess(ran.stderr.index(REMOTE), ran.stderr.index("Bazel build budget expired"))

    def test_a_kill_or_a_test_failure_inside_the_budget_keeps_its_exit(self):
        ran = self.builds((("a killed client", 3590, dict(BAZEL_EXIT_test_build="137")),
                           ("failed tests", 3590, dict(BAZEL_EXIT_test="3"))))
        for name, code in (("a killed client", 137), ("failed tests", 3)):
            with self.subTest(name):
                self.assertEqual(ran[name].returncode, code, ran[name].stderr)
                self.assertNotIn("budget expired", ran[name].stderr)

    def test_a_test_that_prints_the_budget_s_lines_fails_as_itself(self):
        lines = [TERM, KILL, "::error::Bazel build budget expired with no tests judged (budget: 3 s, elapsed: 8 s).",
                 "##[error]The action 'Build and test' has timed out after 60 minutes.",
                 "##[error]Process completed with exit code 124."]
        path = self.stand_in("printer", f"if [[ ${{ci_bazel_phase:-$1}} == test ]]; then printf '%s\\n' "
                                        f"{' '.join(map(repr, lines))} >&2; fi\n")
        _, ran = self.build_and_test("printed budget lines", BAZEL_EXIT_test="3", PATH=path)
        self.assertEqual(ran.returncode, 3, ran.stderr)

    def test_a_signal_from_outside_keeps_137_until_the_budget_and_grace_have_passed(self):
        # The client ignores TERM and at TERM_AT sends it to its parent, timeout, which passes it on and sends KILL
        # after the grace. Just before the budget, that KILL comes after the budget, as at a real expiry's TERM.
        path = self.stand_in("outside", "if [[ ${ci_bazel_phase:-$1} == test-build ]]; then\n"
                                        "  trap '' TERM\n"
                                        "  sleep \"$(python3 -c 'import os, time; print(max(0, float(os.environ[\"TERM_AT\"]) - time.time()))')\"\n"
                                        "  kill -TERM \"$PPID\"\n"
                                        "  exec sleep 30\n"
                                        "fi\n")
        for name, budget, before in (("at once", 60, 60), ("3 s before the budget", 10, 3)):
            with self.subTest(name):
                term_at = time.time() + budget - before
                _, ran = self.build_and_test(f"outside {budget}", deadline=budget, TERM_AT=str(term_at), PATH=path)
                self.assertEqual(ran.returncode, 137, ran.stderr)
                self.assertIn(TERM, ran.stderr)
                self.assertIn(KILL, ran.stderr)
                self.assertNotIn("budget expired", ran.stderr)

    def test_a_base_without_ci_bazel_exit_keeps_the_step_s_old_exit(self):
        # A pull request's own run sources the script from its comparison base, which has no ci_bazel_exit until this
        # change is on main. The step then exits with its first failure, as before.
        _, ran = self.build_and_test("an old base", before="unset -f ci_bazel_exit; ", BAZEL_EXIT_test="3",
                                     BAZEL_EXIT_build="124")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertIn("ci_bazel_exit: command not found", ran.stderr)

    def test_a_failed_removal_of_the_disk_reserve_keeps_the_step_s_exit(self):
        # Review round 22: the step's EXIT trap runs under errexit, so a removal of the disk reserve that failed ended the
        # step with 1 in place of its own exit. A directory in the reserve's place cannot be removed by rm -f.
        reserve = 'mkdir -p "$RUNNER_TEMP/ci-report-disk-reserve"; '
        cases = {"expired, reserve not removed": 124, "failed tests, reserve not removed": 3}
        ran = self.builds((("expired, reserve not removed", 3590, dict(before=reserve, BAZEL_EXIT_test="124")),
                           ("failed tests, reserve not removed", 3590, dict(before=reserve, BAZEL_EXIT_test="3"))))
        for name, code in cases.items():
            with self.subTest(name):
                self.assertEqual(ran[name].returncode, code, ran[name].stderr)
                self.assertIn("ci-report-disk-reserve': Is a directory", ran[name].stderr)


class CancelledStepTest(LocalBuildStep):
    """The runner cancels a step by sending SIGINT to its shell alone, and sends SIGTERM 7.5 seconds later.

    Bazel's client must get the interrupt, so that it cancels the server's command, which would otherwise run on
    after the step and hold `bazel shutdown` in "Stop isolated test Docker". A separate Bazel target, so that the
    waits for the interrupt do not count against RecorderTest's time limit.
    """

    def setUp(self):
        """A shell cannot trap a signal that it starts with ignored, as a background job does, so the step starts with SIGINT live."""
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))

    def test_a_cancelled_step_passes_the_interrupt_to_bazel_and_starts_no_other_command(self):
        runner, ran = self.build_and_test("cancelled", interrupt="test-build.waiting", BAZEL_EXIT_test_build="cancels")
        self.assertEqual(set((runner / "interrupted").read_text().splitlines()), {"test-build"}, ran.stderr)
        self.assertLess(ran.seconds, 7.5, ran.stderr)
        self.assertEqual(ran.returncode, 8, ran.stderr)
        self.assertEqual(sorted(path.name for path in runner.glob("*.args")), ["test-build.args"])
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            self.assertEqual(self.step(name, runner).returncode, 0)
        self.assertEqual(written(runner)["ci-failed-targets-test-build"], ("build", "interrupted", 8, "incomplete", [], None))

    def late_timeout(self, name, seconds):
        """A timeout that starts `seconds` late, with SIGINT ignored, as a background command starts. Its wait holds none of the step's files."""
        late = self.temp / name
        late.mkdir()
        (late / "timeout").write_text('#!/usr/bin/env bash\n: > "$RUNNER_TEMP/launching"\n'
                                      f'sleep {seconds} < /dev/null > /dev/null 2>&1 3>&-\nexec {shlex.quote(shutil.which("timeout"))} "$@"\n')
        (late / "timeout").chmod(0o755)
        return f"{late}:{self.environment['PATH']}"

    def test_a_cancel_while_timeout_starts_is_not_lost(self):
        runner, ran = self.build_and_test("cancelled at launch", interrupt="launching", BAZEL_EXIT_test_build="cancels",
                                          PATH=self.late_timeout("late-timeout", 0.5))
        self.assertLess(ran.seconds, 7.5, ran.stderr)
        self.assertIn(ran.returncode, (8, 143), ran.stderr)
        self.assertLessEqual({path.name for path in runner.glob("*.args")}, {"test-build.args"})

    def test_a_stalled_launch_is_stopped_before_bazel_starts(self):
        runner, ran = self.build_and_test("cancelled at a stalled launch", interrupt="launching", BAZEL_EXIT_test_build="cancels",
                                          PATH=self.late_timeout("stalled-timeout", 10))
        self.assertLess(ran.seconds, 7.5, ran.stderr)
        self.assertEqual(ran.returncode, 143, ran.stderr)
        self.assertEqual(list(runner.glob("*.args")), [])

    def test_a_cancel_just_before_the_shell_waits_is_passed_on(self):
        """The cancel comes after the shell last looked for one and before it waits for timeout."""
        gap = ('wait() { if [[ ! -e $RUNNER_TEMP/gap ]]; then until [[ -e $RUNNER_TEMP/test-build.waiting ]]; do sleep 0.05; done; '
               ': > "$RUNNER_TEMP/gap"; sleep 1; fi; builtin wait "$@"; }; ')
        runner, ran = self.build_and_test("cancelled before the wait", gap, interrupt="gap", BAZEL_EXIT_test_build="cancels")
        self.assertEqual(set((runner / "interrupted").read_text().splitlines()), {"test-build"}, ran.stderr)
        self.assertLess(ran.seconds, 7.5, ran.stderr)
        self.assertEqual(ran.returncode, 8, ran.stderr)

    def test_a_cancel_after_a_command_ends_keeps_its_status_and_starts_no_other(self):
        """The cancel comes while the shell reads what timeout said, after Bazel exited 0."""
        draining = 'ci_bazel_said() { cat > /dev/null; : > "$RUNNER_TEMP/draining"; sleep 1; }; '
        runner, ran = self.build_and_test("cancelled after a command", draining, interrupt="draining")
        self.assertLess(ran.seconds, 7.5, ran.stderr)
        self.assertEqual(ran.returncode, 130, ran.stderr)
        self.assertEqual((runner / "ci-build-and-test/test-build.exit").read_text(), "0\n")
        self.assertEqual(sorted(path.name for path in runner.glob("*.args")), ["test-build.args"])

    def test_a_cancel_just_before_the_budget_ends_is_not_an_expiry(self):
        """Review round 23: the cancel comes 1 s before the budget ends, to a client that does not stop on TERM. After that
        TERM, timeout's next signal is KILL, which its own deadline sends 1 s later. The shell then reads what timeout said
        7 s late, as when the runner reads the step's output late, past the budget and the grace, where the rule for
        timeout's 137 read the kill as an expiry, and the step exited 124."""
        late = ('if [[ ${ci_bazel_phase:-$1} == test ]]; then '
                '(sleep "$((ci_bazel_deadline - SECONDS - 1))"; : > "$RUNNER_TEMP/cancel") > /dev/null 2>&1 & fi; '
                'ci_bazel_said() { local said; said=$(cat); printf "%s\\n" "$said" >&2; sleep 7; [[ $said != *" KILL "* ]]; }; ')
        runner, ran = self.build_and_test("cancelled before the budget ends", late, deadline=12, interrupt="cancel",
                                          LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test="ignores-term")
        self.assertEqual(ran.returncode, 137, ran.stderr)
        signals = re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE)
        self.assertEqual((signals[:1], signals[-1:]), (["TERM"], ["KILL"]), ran.stderr)
        self.assertNotIn("budget expired", ran.stderr)
        self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            self.assertEqual(self.step(name, runner).returncode, 0)
        self.assertEqual(written(runner)["ci-failed-targets"][:3], ("test", "interrupted", 137))

    def test_a_cancel_after_the_budget_ended_keeps_the_expiry(self):
        """Review round 24: the runner's time limit for the step comes about 10 s after the budget ends, so its SIGINT can
        reach the shell after timeout's TERM. The budget ended the command first, so the step exits 124 and the record
        says timed_out, as without the cancel. One client does not stop on TERM, and timeout kills it the grace after its
        deadline (137). The other is the build after failed tests, which stops 2 s after the TERM (124). Each client notes
        the TERM, and the cancel comes then."""
        cases = {
            "a client that ignores TERM": (
                dict(deadline=6, interrupt="test.term", LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test="ignores-and-notes-term"),
                ["TERM", "KILL"], "ci-failed-targets", ("test", "timed_out", 137)),
            # The budget ends 3 s after the build starts, so a busy machine cannot spend it before the build.
            "the build after failed tests": (
                dict(before='[[ ${ci_bazel_phase:-$1} != build ]] || ci_bazel_deadline=$((SECONDS + 3)); ',
                     interrupt="build.term", BAZEL_EXIT_test="3", BAZEL_EXIT_build="stops-2-s-after-term"),
                ["TERM"], "ci-failed-targets-build", ("build", "timed_out", 124)),
        }
        with concurrent.futures.ThreadPoolExecutor(len(cases)) as pool:
            done = {name: pool.submit(self.build_and_test, f"cancelled after the budget ended, {name}", **given)
                    for name, (given, *_) in cases.items()}
        for name, (given, signals, record, want) in cases.items():
            with self.subTest(name):
                runner, ran = done[name].result()
                # Without the cancel, the step ends the same way.
                self.assertTrue(ran.interrupted, ran.stderr)
                self.assertEqual(ran.returncode, 124, ran.stderr)
                self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), signals, ran.stderr)
                command = given["interrupt"].removesuffix(".term")
                self.assertTrue((runner / f"ci-build-and-test/{command}.expired").exists())
                if signals[-1] == "KILL":
                    # The cancel came after the TERM and well before the KILL, which came the grace after the TERM.
                    self.assertGreater(ran.seconds, 3, ran.stderr)
                for step in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
                    self.assertEqual(self.step(step, runner).returncode, 0)
                self.assertEqual(written(runner)[record][:3], want)


class FullStderrCancelTest(LocalBuildStep):
    """Round 23's cancel while the runner reads the step's output late, so that stderr is a full pipe. A separate Bazel
    target, so that its wait for the output does not count against CancelledStepTest's time limit."""

    def setUp(self):
        """As in CancelledStepTest, the step starts with SIGINT live."""
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))

    def test_a_cancel_just_before_the_budget_ends_with_a_full_stderr_is_not_an_expiry(self):
        """Review round 25: the client fills stderr, which is read only from 7 s after the deadline. The cancel comes 1 s
        before the budget ends, and timeout's own deadline sends KILL. As it reaped timeout, bash wrote a note of the kill
        to stderr, which held the shell past the deadline and the grace before it read the time, and the step exited 124."""
        late = ('if [[ ${ci_bazel_phase:-$1} == test ]]; then '
                '(sleep "$((ci_bazel_deadline - SECONDS - 1))"; : > "$RUNNER_TEMP/cancel") > /dev/null 2>&1 & '
                'exec 2> >(sleep "$((ci_bazel_deadline - SECONDS + 7))"; cat >&2); fi; ')
        runner, ran = self.build_and_test("cancelled before the budget ends, full stderr", late, deadline=12, interrupt="cancel",
                                          LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test="fills-stderr-and-ignores-term")
        tail = ran.stderr[-2000:]
        self.assertEqual(ran.returncode, 137, tail)
        self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), ["TERM", "KILL"], tail)
        self.assertNotIn(" Killed ", ran.stderr)
        # The client's output filled the pipe, which holds 64 KiB, before the reader started.
        self.assertGreaterEqual(ran.stderr.count("xxxxxxx\n"), 4096, tail)
        # The output was read only after the deadline and the grace: the cancel came 1 s before the deadline.
        self.assertGreater(ran.seconds, 6, tail)
        self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            self.assertEqual(self.step(name, runner).returncode, 0)
        self.assertEqual(written(runner)["ci-failed-targets"][:3], ("test", "interrupted", 137))


if __name__ == "__main__":
    unittest.main()
