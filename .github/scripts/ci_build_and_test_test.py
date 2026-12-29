import concurrent.futures
import json
import os
import re
import shutil
import signal
import subprocess
import tempfile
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
printf '%s\n' "$@" > "$RUNNER_TEMP/$phase.argv"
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
    wrapper = 'bazel() {\n  if [[ $1 == test ]]; then set -- "$@" "${test_options[@]}"; fi\n  ci_bazel_run "$@";\n}'
    on_exit = ('local status=$?; for path in "$state"/*; do '
               'if [[ -L $path ]]; then rm -- "$path"; : > "$path"; fi; done; return "$status"')
    return (wrapper, wrapper.replace('bazel() {\n', 'bazel() { ' + before + '\n').replace(
        'ci_bazel_run "$@";', 'ci_bazel_run "$@"; ' + on_exit,
    ))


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


class RecorderTest(unittest.TestCase):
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
        )
        background = cls.enterClassContext(concurrent.futures.ThreadPoolExecutor(2))
        cls.real_deadlines = {client: background.submit(
            cls.build_and_test, f"real deadline, {client}", deadline=3, BAZEL_EXIT_test_build=client,
            full=("test-build.timeout", "test-build.exit")) for client in ("stops-on-term", "ignores-term")}
        cls.both, ran = cls.build_and_test("both", **BOTH)
        cls.both_exit = ran.returncode

    @classmethod
    def bash(cls, script, runner, **given):
        environment = dict(cls.environment, RUNNER_TEMP=str(runner), BEP_DIR=str(runner / "bazel-bep"), **given)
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
            try:
                process.wait(STEP_SECONDS)
            except subprocess.TimeoutExpired:
                stop(f"{STEP_SECONDS} s")
            stdout, stderr = (stream.result() for stream in streams)
        if stopped:
            raise AssertionError(f"the step was stopped after {stopped[0]}; its stderr began {stderr[:300]!r}")
        return subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)

    @classmethod
    def step(cls, name, runner, *edits, **given):
        script = STEPS[name]
        for old, new in edits:
            if script.count(old) != 1:
                raise AssertionError(f"{name} holds {script.count(old)} of {old!r}")
            script = script.replace(old, new)
        return cls.bash(script, runner, **given)

    @classmethod
    def build_and_test(cls, name, before="", deadline=3590, full=(), selection="//:small\n", **given):
        runner = cls.temp / name
        state = runner / "ci-build-and-test"
        state.mkdir(parents=True)
        for path in full:
            (state / path).symlink_to("/dev/full")
        (runner / "affected-targets.txt").write_text(selection)
        options = runner / ".github/scripts/ci-test-options"
        options.parent.mkdir(parents=True)
        shutil.copyfile(ROOT / ".github/scripts/ci-test-options", options)
        return runner, cls.step("Build and test", runner, ("ci_bazel_prepare 3590", f"ci_bazel_prepare {deadline}"),
                                unwritten_files_left_empty(before), **given)

    def test_only_required_stops_on_the_first_build_or_test_failure(self):
        for mode in ("required", "larger", ""):
            with self.subTest(mode=mode):
                runner, ran = self.build_and_test(f"stop-{mode}", LEGION_PACKAGE_TESTS=mode, BAZEL_EXIT_test="3")
                self.assertEqual(ran.returncode, 3, ran.stderr)
                arguments = (runner / "test.argv").read_text().splitlines()
                for flag in ("--nokeep_going", "--notest_keep_going"):
                    self.assertEqual(mode == "required", flag in arguments, flag)

    def test_required_runs_only_tests_and_preserves_their_exit(self):
        for status in (0, 1, 3, 4):
            runner, ran = self.build_and_test(f"required-{status}", LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test=str(status),
                                              BAZEL_EVENTS_test=package_events(*package_test()) if not status else "")
            self.assertEqual(ran.returncode, status, ran.stderr)
            self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
            self.assertIn("--test_size_filters=small", (runner / "test.argv").read_text().splitlines())
            self.assertIn("--flaky_test_attempts=1", (runner / "test.argv").read_text().splitlines())
            self.assertIn("--package_path=%workspace%", (runner / "test.argv").read_text().splitlines())
        self.assertIn("--test_size_filters=small", (self.both / "test.argv").read_text().splitlines())

    def test_only_staging_pushes_run_every_test_size(self):
        for name, ref, sizes in (
            ("staging", "refs/heads/automation/merge-bot/group/1", "small,medium,large,enormous"),
            ("main-cache", "refs/heads/main", "small"),
        ):
            with self.subTest(name=name):
                runner, ran = self.build_and_test(name, GITHUB_EVENT_NAME="push", GITHUB_REF=ref)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(sorted(path.name for path in runner.glob("*.argv")), ["build.argv", "test.argv"])
                self.assertIn(f"--test_size_filters={sizes}", (runner / "test.argv").read_text().splitlines())

    def test_staging_size_filter_takes_precedence_over_package_modes(self):
        for mode in ("required", "larger"):
            with self.subTest(mode=mode):
                runner, ran = self.build_and_test(
                    f"staging-{mode}", GITHUB_EVENT_NAME="push", GITHUB_REF="refs/heads/automation/merge-bot/group/1",
                    LEGION_PACKAGE_TESTS=mode, BAZEL_EXIT_test="3",
                )
                self.assertEqual(ran.returncode, 3, ran.stderr)
                self.assertIn("--test_size_filters=small,medium,large,enormous", (runner / "test.argv").read_text().splitlines())

    def test_package_check_accepts_a_cold_bazel_stream(self):
        _, ran = self.build_and_test("cold-package", selection=COLD_LABEL, LEGION_PACKAGE_TESTS="required",
                                     BAZEL_TEST_STREAM=COLD_STREAM.read_text().rstrip("\n"))
        self.assertEqual(ran.returncode, 0, ran.stderr)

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
                _, ran = self.build_and_test(name, selection=COLD_LABEL, LEGION_PACKAGE_TESTS="required",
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
                                             selection="//:small\n//mod:go_vet\n", BAZEL_EVENTS_test=reports)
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
        self.assertIn("--skip_incompatible_explicit_targets", (runner / "test.argv").read_text().splitlines())

    def test_larger_package_check_runs_only_the_other_sizes(self):
        runner, ran = self.build_and_test("larger", LEGION_PACKAGE_TESTS="larger", BAZEL_EXIT_test="3")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
        self.assertIn("--test_size_filters=medium,large,enormous", (runner / "test.argv").read_text().splitlines())
        self.assertIn("--flaky_test_attempts=1", (runner / "test.argv").read_text().splitlines())

    def test_only_a_complete_empty_selection_can_pass_without_running_bazel(self):
        for marker, expected in ((HEAD, 0), ("", 1), ("e" * 40, 1)):
            runner, ran = self.build_and_test(f"empty-{marker}", selection="", LEGION_PACKAGE_TESTS="required",
                                              LEGION_SELECTION_COMPLETE=marker)
            self.assertEqual(ran.returncode, expected, ran.stderr)
            self.assertFalse(list((runner / "ci-build-and-test").glob("*.exit")))

    def test_launcher_refuses_changed_test_options_before_bazel(self):
        runner = self.temp / "changed test options"
        options = runner / ".github/scripts/ci-test-options"
        options.parent.mkdir(parents=True)
        options.write_text((ROOT / ".github/scripts/ci-test-options").read_text() + "--runs_per_test=2\n")
        ran = self.step("Build and test", runner)
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertIn("The tested tree has different Bazel test options.", ran.stdout)
        self.assertEqual(list(runner.glob("*.argv")), [])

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

    def test_launcher_forces_one_attempt_for_small_tests_and_workspace_guard(self):
        trace = 'printf "%s\\n" "${ci_bazel_phase:-$1}" >> "$RUNNER_TEMP/guard-commands"; '
        for name, before in (
            ("single", ""),
            ("extra-attempt", 'if [[ $1 == test ]]; then set -- "$@" --flaky_test_attempts=3 --runs_per_test=2; fi; '),
        ):
            with self.subTest(name=name):
                runner, ran = self.build_and_test(
                    name, before=trace + before, selection=f"//:small\n{GUARD}\n",
                )
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual((runner / "guard-commands").read_text().splitlines(),
                                 ["test-build", "test", "build"])
                selection_file = runner / "affected-targets.txt"
                args = (runner / "test.argv").read_text().splitlines()
                self.assertIn(f"--target_pattern_file={selection_file}", args)
                self.assertEqual(selection_file.read_text().splitlines(), ["//:small", GUARD])
                if before:
                    self.assertIn("--flaky_test_attempts=3", args[:-2])
                    self.assertIn("--runs_per_test=2", args[:-2])
                self.assertEqual(args[-2:], ["--flaky_test_attempts=1", "--runs_per_test=1"])
                for phase in ("test-build", "build"):
                    args = (runner / f"{phase}.argv").read_text().splitlines()
                    self.assertFalse(any(arg.startswith(("--flaky_test_attempts=", "--runs_per_test=")) for arg in args))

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
             {"ci-failed-targets": ("test", "exited", 3, "missing", [BUILT, TESTED], FIRST_ERROR)}),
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
                           ("head_sha", "c" * 40), ("base_sha", "c" * 40), ("command", "build"), ("unreadable", None)):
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
            ("the last build", dict(BAZEL_EXIT_test="3", BAZEL_EVENTS_test=FAILED, BAZEL_EXIT_build="124", BAZEL_FULL_DISK="test build"), 3,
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
        for client, step_exit, signals in (("stops-on-term", 124, ["TERM"]), ("ignores-term", 137, ["TERM", "KILL"])):
            with self.subTest(client):
                runner, ran = self.real_deadlines[client].result()
                self.assertEqual(ran.returncode, step_exit, ran.stderr)
                self.assertEqual(re.findall(r"^timeout: sending signal (\w+) ", ran.stderr, re.MULTILINE), signals)
                self.assertEqual(budget(ran), ["with no tests judged"])
                self.assertEqual(self.record(runner), {
                    "ci-failed-targets-test-build": ("build", "timed_out", None, "incomplete", [], None),
                    "ci-failed-targets": not_started, "ci-failed-targets-build": not_started})

    def test_required_workspace_guard_uses_the_ordinary_small_test_report(self):
        for status, records, failures in (
            (0, package_events(*package_test(GUARD)), []),
            (3, UNSUMMED, [("test", GUARD, "FAILED")]),
        ):
            with self.subTest(status=status):
                runner, ran = self.build_and_test(f"required guard {status}", selection=f"{GUARD}\n",
                                                 LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test=str(status),
                                                 BAZEL_EVENTS_test=records)
                self.assertEqual(ran.returncode, status, ran.stderr)
                self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
                args = (runner / "test.argv").read_text().splitlines()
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
                    (state / "guard.exit").write_text("")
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


if __name__ == "__main__":
    unittest.main()
