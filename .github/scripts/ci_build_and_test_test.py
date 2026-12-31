import concurrent.futures
import json
import os
import random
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
# A step that runs a script of .github/scripts/ci-steps runs that script in place of a run: block.
STEP_SCRIPT = re.compile(r"exec bash -e (\.github/scripts/ci-steps/[\w.-]+\.sh)")


def step_script(run):
    found = STEP_SCRIPT.fullmatch(run or "")
    return (ROOT / found[1]).read_text() if found else run


STEPS = {step.get("name"): step_script(step.get("run"))
         for step in yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]["steps"]}


def uploaded_by(workflow, job):
    """The record step's script in `job` of `workflow`, and the directory under $RUNNER_TEMP that the next step uploads."""
    steps = yaml.safe_load((ROOT / ".github/workflows" / workflow).read_text())["jobs"][job]["steps"]
    index = [step.get("name") for step in steps].index("Record failed targets and how Bazel ended")
    return steps[index]["run"], steps[index + 1]["with"]["path"].removeprefix("${{ runner.temp }}/").rstrip("/")


RECORD_STEP, UPLOAD = uploaded_by("ci.yaml", "ci")
COLD_STREAM = Path(__file__).with_name("testdata") / "bazel-cold-test-start.jsonl"
COLD_LABEL = "//:check_ci_workflow_steps\n"
HEAD = "a" * 40
LIMIT, STEP_SECONDS = 1 << 20, 30
BAZEL = r"""#!/usr/bin/env bash
phase=${ci_bazel_phase:-$1} events=/dev/null log=''
printf '%s\n' "$@" > "$RUNNER_TEMP/$phase.args"
for arg in "$@"; do
  case $arg in --build_event_json_file=*) events=${arg#*=} ;; --execution_log_compact_file=*) log=${arg#*=} ;; esac
done
exit_name=BAZEL_EXIT_${phase//-/_} events_name=BAZEL_EVENTS_${phase//-/_}
status=${!exit_name:-0}
if [[ $phase == test && -n ${BAZEL_TEST_STREAM:-} ]]; then
    printf '%s\n' "$BAZEL_TEST_STREAM" > "$events" || exit
    exit "$status"
fi
printf '{"id":{"started":{}},"started":{"command":"%s"}}\n' "$1" > "$events"
# BAZEL_CLIENT_ENV: as Bazel, its client's environment in its unstructured command line, which Bazel's JSON
# writer escapes = and & in. BAZEL_WRITES: a line that it writes into its event file and execution log.
if [[ -n ${BAZEL_CLIENT_ENV:-} ]]; then
  python3 -I -c 'import json, os
print(json.dumps({"id": {"unstructuredCommandLine": {}}, "unstructuredCommandLine": {"args": [
    f"--client_env={name}={value}" for name, value in os.environ.items()]}}).replace("=", "\\u003d").replace("&", "\\u0026"))' >> "$events"
fi
if [[ -n ${BAZEL_WRITES:-} ]]; then
  printf '%s\n' "$BAZEL_WRITES" >> "$events"
  if [[ -n $log ]]; then printf 'spawn %s\n' "$BAZEL_WRITES" | zstd -qf -o "$log"; fi
fi
if [[ -n ${!events_name:-} ]]; then printf '%s\n' "${!events_name}" >> "$events"; fi
case " ${BAZEL_FULL_DISK:-} " in *" $phase "*) ln -sfn /dev/full "$RUNNER_TEMP/ci-build-and-test/$phase.exit" ;; esac
case $status in
  stops-on-term) exec sleep 30 ;;
  ignores-term) trap '' TERM; exec sleep 30 ;;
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
# The job's Actions identity request, which the runner gives each step of a job with `id-token: write`. Each
# marker is searched for on its own, and the URL's = is escaped where Bazel writes it.
TOKEN_MARKER, URL_MARKER = "request-token-5e1f", "idtoken-9c2d"
IDENTITY_REQUEST = dict(ACTIONS_ID_TOKEN_REQUEST_TOKEN=TOKEN_MARKER,
                        ACTIONS_ID_TOKEN_REQUEST_URL=f"https://token.github.test/{URL_MARKER}?api-version=2.0")


def holding(directory, marker):
    """The files under directory that hold marker, in their bytes or, where zstd reads them (a zstd frame or a skippable
    frame first), in their decoded bytes."""
    found = []
    for path in sorted(path for path in directory.rglob("*") if path.is_file()):
        data = path.read_bytes()
        if data[:4] == b"\x28\xb5\x2f\xfd" or (len(data) >= 4 and data[0] & 0xF0 == 0x50 and data[1:4] == b"\x2a\x4d\x18"):
            data += subprocess.run(["zstd", "-dqc", "--", str(path)], capture_output=True).stdout
        if marker.encode() in data:
            found.append(str(path.relative_to(directory)))
    return found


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
    directory = runner / UPLOAD if (runner / UPLOAD).is_dir() else runner / "bazel-bep"
    for path in sorted(directory.glob("ci-failed-targets*.json")):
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
            if interrupt:
                while not (runner / interrupt).exists() and process.poll() is None and time.monotonic() < started + STEP_SECONDS:
                    time.sleep(0.05)
                started = time.monotonic()
                if process.poll() is None:
                    os.kill(process.pid, signal.SIGINT)
            try:
                process.wait(STEP_SECONDS)
            except subprocess.TimeoutExpired:
                stop(f"{STEP_SECONDS} s")
            stdout, stderr = (stream.result() for stream in streams)
        if stopped:
            raise AssertionError(f"the step was stopped after {stopped[0]}; its stderr began {stderr[:300]!r}")
        ran = subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)
        ran.seconds = time.monotonic() - started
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

    def test_a_base_recorder_without_check_records_plans_no_workers(self):
        """prepare-packages plans no workers when the base's recorder has no check-records, so the selection's check of
        the plan passes on to the selection itself (whose own workspace check then stops this stand-in); with the current
        recorder in the same workspace, the same plan output fails as a lost plan."""
        workspace = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
        scripts = workspace / ".github/scripts"
        scripts.mkdir(parents=True)
        for path in (ROOT / ".github/scripts").iterdir():
            if path.name != "ci-build-and-test.sh":
                (scripts / path.name).symlink_to(path)
        current = (ROOT / ".github/scripts/ci-build-and-test.sh").read_text()
        for name, recorder, lost in (("current recorder", current, True),
                                     ("older recorder", current.replace("check-records)", "record)"), False),
                                     ("no recorder", None, False)):
            with self.subTest(name):
                if recorder is None:
                    (scripts / "ci-build-and-test.sh").unlink()
                else:
                    (scripts / "ci-build-and-test.sh").write_text(recorder)
                runner = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
                ran = self.step("Select affected targets with bazel-diff", runner, GITHUB_WORKSPACE=str(workspace),
                                LEGION_PLAN_RESULT="success", LEGION_PART_RESULT="skipped", LEGION_PACKAGE_PARTS="",
                                GITHUB_ENV=str(runner / "env"))
                self.assertNotEqual(ran.returncode, 0)
                self.assertEqual("The package plan lost its workers" in ran.stdout, lost, ran.stdout)
                self.assertEqual("GITHUB_WORKSPACE does not match the comparison base" in ran.stderr, not lost, ran.stderr)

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


class CheckedWholeTest(LocalBuildStep):
    def test_the_record_step_uploads_only_regular_files_that_it_checked_whole(self):
        """The uploader follows links, zstd can stop before the end of a file, zstd passes over a skippable frame, a process
        can still write to a file, and forms can overlap: a link stays out, such a zstd file stays out, a skippable frame
        does not hide a log, a checked copy goes up and never the file itself, and each byte of each overlapping form
        becomes an x."""
        runner, ran = self.build_and_test("checked whole")
        self.assertEqual(ran.returncode, 0, ran.stderr)
        uploaded, outside = runner / "bazel-bep", self.temp / "checked whole, outside"
        (outside / "folder").mkdir(parents=True)
        for path in outside / "target.json", outside / "folder/inner.json":
            path.write_text(TOKEN_MARKER + "\n")
        (uploaded / "alias.json").symlink_to(outside / "target.json")
        (uploaded / "linked").symlink_to(outside / "folder", target_is_directory=True)
        url = IDENTITY_REQUEST["ACTIONS_ID_TOKEN_REQUEST_URL"]

        def zstd(data):
            return subprocess.run(["zstd", "-qc"], input=data, capture_output=True, check=True).stdout
        # The first frame's checksum is wrong, after zstd has written some of its bytes, so zstd stops there and does
        # not read the second frame.
        first = zstd(os.urandom(1 << 20))
        cut_log = first[:-4] + bytes(b ^ 0xff for b in first[-4:]) + zstd(URL_MARKER.encode())
        decoded = subprocess.run(["zstd", "-dqc"], input=cut_log, capture_output=True)
        self.assertTrue(decoded.returncode and decoded.stdout, "control: zstd writes bytes, then fails")
        (uploaded / "cut-exec.binpb.zst").write_bytes(cut_log)
        # A log that a stopped Bazel left empty has nothing to decode.
        (uploaded / "empty-exec.binpb.zst").write_bytes(b"")
        # A skippable frame first, which zstd passes over, and the URL in it and in the frame after it. No .zst name. The
        # frame's literals are Huffman-coded (most are a or b), so its bytes do not hold the URL as it is.
        payload = f"skipped {url}\n".encode()
        filler = "".join(random.Random(7).choice("ab") for _ in range(8192))
        frame = zstd(f"{filler} spawn {url}\n{filler[::-1]}\n".encode())
        self.assertNotIn(URL_MARKER.encode(), frame, "control: the frame holds the URL only compressed")
        (uploaded / "skip-exec.binpb").write_bytes(b"\x50\x2a\x4d\x18" + len(payload).to_bytes(4, "little") + payload + frame)
        self.assertIn(URL_MARKER.encode(), subprocess.run(["zstd", "-dqc"], input=(uploaded / "skip-exec.binpb").read_bytes(),
                                                          capture_output=True, check=True).stdout, "control: zstd reads the URL")
        token = "ab-ab-ab"
        (uploaded / "overlap.json").write_text(token + "-ab\n")
        with open(uploaded / "open.json", "ab", buffering=0) as writer:
            writer.write(b'{"open":1}\n')
            # A link outside $BEP_DIR to each file keeps its inode number taken, so that no copy can get it.
            (outside / "kept").mkdir()
            inodes = set()
            for index, path in enumerate(path for path in uploaded.rglob("*") if path.is_file() and not path.is_symlink()):
                os.link(path, outside / "kept" / str(index))
                inodes.add(path.stat().st_ino)
            identity = dict(IDENTITY_REQUEST, ACTIONS_ID_TOKEN_REQUEST_TOKEN=token)
            self.assertEqual(self.step("Release report disk reserve", runner, **identity).returncode, 0)
            ran = self.step("Record failed targets and how Bazel ended", runner, **identity)
            writer.write(f'{{"late":"{url}"}}\n'.encode())
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertEqual([line.split(" is left out")[0] for line in ran.stderr.splitlines() if " is left out of the upload" in line],
                         ["::error::cut-exec.binpb.zst"], "the step fails and names the one file it left out")
        uploaded = runner / UPLOAD
        names = {str(path.relative_to(uploaded)) for path in uploaded.rglob("*")}
        self.assertLessEqual({"open.json", "overlap.json", "bep.json", "skip-exec.binpb", "empty-exec.binpb.zst"}, names,
                             "control: the regular files are uploaded")
        self.assertEqual({"alias.json", "linked", "linked/inner.json"} & names, set(), "links")
        self.assertNotIn("cut-exec.binpb.zst", names, "a zstd file that does not decode to its end")
        self.assertEqual((uploaded / "overlap.json").read_text(), "x" * len(token + "-ab") + "\n", "overlapping forms")
        self.assertEqual(holding(uploaded, URL_MARKER), [], "a skippable frame, or written after the check")
        self.assertEqual((uploaded / "open.json").read_bytes(), b'{"open":1}\n')
        self.assertEqual({path.stat().st_ino for path in uploaded.rglob("*") if path.is_file()} & inodes, set(),
                         "a checked copy goes up, never the file itself")
        self.assertEqual((outside / "target.json").read_text(), TOKEN_MARKER + "\n", "a file outside $BEP_DIR is left as it is")

class CheckedUploadTest(LocalBuildStep):
    """CI uploads only what check-records moved after its check: a file whose move fails, and each file of a record step
    that stops before check-records, stay out of the upload."""
    MARKER = "synthetic-marker-77"

    def plant(self, name):
        runner, ran = self.build_and_test(name)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        (runner / "bazel-bep/marker.json").write_text(self.MARKER + "\n")
        self.assertEqual(self.step("Release report disk reserve", runner).returncode, 0)
        return runner

    def uploaded_markers(self, runner):
        return holding(runner / UPLOAD, self.MARKER) if (runner / UPLOAD).exists() else []

    def test_a_file_whose_move_fails_stays_out_of_the_upload(self):
        runner = self.plant("move fails")
        # A directory where check-records puts the marker's checked copy.
        (runner / "bazel-bep-checked/marker.json").mkdir(parents=True)
        ran = self.step("Record failed targets and how Bazel ended", runner)
        self.assertEqual(ran.returncode, 1, ran.stderr)
        self.assertIn("::error::marker.json is left out of the upload", ran.stderr)
        self.assertEqual(holding(runner / "bazel-bep", self.MARKER), ["marker.json"], "control: the move failed")
        self.assertEqual(self.uploaded_markers(runner), [])
        self.assertTrue((runner / UPLOAD / "bep.json").is_file(), "control: the other files are uploaded")

    def test_a_record_step_stopped_before_the_check_uploads_no_file(self):
        runner = self.plant("stopped before the check")
        record = ('record github-actions "$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB${LEGION_REPORT_SUFFIX:-}"'
                  ' || status=$?')
        ran = self.step("Record failed targets and how Bazel ended", runner, (record, record + "; kill -KILL $$"))
        self.assertEqual(ran.returncode, -signal.SIGKILL, ran.stderr)
        self.assertTrue((runner / "bazel-bep/ci-failed-targets.json").is_file(), "control: the record ran")
        self.assertEqual(holding(runner / "bazel-bep", self.MARKER), ["marker.json"])
        self.assertEqual(self.uploaded_markers(runner), [])

    def recorder(self, name, body):
        """A checkout whose ci-build-and-test.sh runs body (a bash snippet) before anything else."""
        checkout = self.temp / f"{name}, checkout"
        (checkout / ".github/scripts").mkdir(parents=True)
        if body is not None:
            (checkout / ".github/scripts/ci-build-and-test.sh").write_text(
                body + f'\nexec bash {shlex.quote(str(ROOT / ".github/scripts/ci-build-and-test.sh"))} "$@"\n')
        return str(checkout)

    def test_no_recorder_with_check_records_uploads_an_unchecked_file(self):
        """A pull request's run takes the recorder from its base, which may have no check-records, or no recorder at all,
        or a recorder that is stopped or fails: no unchecked file goes up on any of these paths."""
        older = '[[ $# == 3 && $1 == record ]] || { echo "usage: ci-build-and-test.sh record" >&2; exit 2; }'
        for name, body in (
            ("older recorder", older),
            ("older recorder whose record fails", '[[ $1 == record ]] && exit 23\n' + older),
            ("missing recorder", None),
            ("recorder stopped after the record", '[[ $1 == record ]] || kill -KILL $$'),
        ):
            with self.subTest(name):
                runner = self.plant(name)
                ran = self.step("Record failed targets and how Bazel ended", runner,
                                GITHUB_WORKSPACE=self.recorder(name, body))
                self.assertEqual(self.uploaded_markers(runner), [], ran.stderr)
                self.assertEqual([path for path in (runner / UPLOAD).rglob("*") if path.is_file()]
                                 if (runner / UPLOAD).exists() else [], [], "no file goes up")
                self.assertNotEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual(holding(runner / "bazel-bep", self.MARKER), ["marker.json"], "control: the marker stays")

    def test_the_record_step_keeps_the_first_failure(self):
        """The step runs check-records after a failed record, and exits with the record's status."""
        runner = self.plant("both fail")
        for name, body, status in (
            ("both fail", '[[ $1 == record ]] && exit 23\n[[ $1 == check-records ]] && exit 2', 23),
            ("only the check fails", '[[ $1 == check-records ]] && exit 2', 2),
        ):
            with self.subTest(name):
                ran = self.step("Record failed targets and how Bazel ended", runner,
                                GITHUB_WORKSPACE=self.recorder(name, body))
                self.assertEqual(ran.returncode, status, ran.stderr)

    def test_a_directory_that_check_records_cannot_list_fails_the_check(self):
        if os.geteuid() == 0:
            self.skipTest("root lists every directory")
        runner = self.plant("unlisted directory")
        hidden = runner / "bazel-bep/hidden"
        hidden.mkdir()
        (hidden / "inner.json").write_text(self.MARKER + "\n")
        hidden.chmod(0)
        try:
            ran = self.step("Record failed targets and how Bazel ended", runner)
        finally:
            hidden.chmod(0o755)
        self.assertNotEqual(ran.returncode, 0, ran.stderr)
        self.assertIn("::error::hidden is left out of the upload, since it could not be listed", ran.stderr)
        self.assertEqual(holding(runner / UPLOAD, self.MARKER), ["marker.json"], "control: a listed file goes up")
        self.assertEqual(holding(hidden, self.MARKER), ["inner.json"], "control: the file stays where it was")

    def test_main_cache_records_and_uploads_as_ci_does(self):
        self.assertEqual(UPLOAD, "bazel-bep-checked")
        self.assertEqual(uploaded_by("main-cache.yaml", "main-cache"), (RECORD_STEP, UPLOAD))



class RecorderTest(LocalBuildStep):
    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        background = cls.enterClassContext(concurrent.futures.ThreadPoolExecutor(2))
        cls.real_deadlines = {client: background.submit(
            cls.build_and_test, f"real deadline, {client}", deadline=3, BAZEL_EXIT_test_build=client,
            full=("test-build.timeout", "test-build.exit")) for client in ("stops-on-term", "ignores-term")}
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
            self.assertIn("--test_size_filters=small,medium", (runner / "test.args").read_text().splitlines())
            self.assertIn("--flaky_test_attempts=1", (runner / "test.args").read_text().splitlines())
            self.assertIn("--package_path=%workspace%", (runner / "test.args").read_text().splitlines())
        self.assertIn("--test_size_filters=small", (self.both / "test.args").read_text().splitlines())

    def record(self, runner, **given):
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            ran = self.step(name, runner, **given)
            self.assertEqual(ran.returncode, 0, ran.stderr)
        return written(runner)

    def test_no_uploaded_file_holds_the_actions_identity_request_after_any_phase(self):
        """Bazel writes its client's environment into each event file, and CI uploads $BEP_DIR as a public artifact:
        each phase, failed phases and a phase stopped at the deadline, on a hosted runner (build-service.test.sh has the
        build service's)."""
        cases = {"passed": ({}, ["bep.json", "build.json"]),
                 "failed": (BOTH, ["bep.json", "build.json", "test-build.json"]),
                 "stopped at the deadline": (dict(deadline=10, BAZEL_EXIT_test_build="stops-on-term"), ["test-build.json"])}
        for case, (given, recorded) in cases.items():
            with self.subTest(case=case):
                runner, ran = self.build_and_test(f"identity request, {case}", BAZEL_CLIENT_ENV="1", **IDENTITY_REQUEST, **given)
                uploaded = runner / "bazel-bep"
                self.assertEqual(sorted(path.name for path in uploaded.glob("*.json")
                                        if b"--client_env\\u003dGITHUB_JOB\\u003dci" in path.read_bytes()), recorded,
                                 "control: Bazel recorded its client's environment in each phase that ran")
                for marker in TOKEN_MARKER, URL_MARKER:
                    self.assertEqual(holding(uploaded, marker), [], f"Bazel got {marker}")
                self.assertTrue(self.record(runner, **IDENTITY_REQUEST))
                uploaded = runner / UPLOAD
                self.assertLessEqual(set(recorded), {path.name for path in uploaded.glob("*.json")}, "control: uploaded")
                for marker in TOKEN_MARKER, URL_MARKER:
                    self.assertEqual(holding(uploaded, marker), [], f"{marker} after the record step")

    def test_the_record_step_replaces_an_identity_request_that_a_record_holds_anyway(self):
        """The second layer: whatever wrote the request into a file under $BEP_DIR, the record step leaves no form of it
        there (as it is, JSON-escaped and with escaped slashes, compressed or not), and each file keeps its size."""
        url = IDENTITY_REQUEST["ACTIONS_ID_TOKEN_REQUEST_URL"]
        client_env = json.dumps({"id": {"unstructuredCommandLine": {}}, "unstructuredCommandLine": {"args": [
            f"--client_env={name}={value}" for name, value in IDENTITY_REQUEST.items()]}}).replace("=", "\\u003d")
        others = '{"id":{"progress":{}},"progress":{"stderr":"' + url + " " + url.replace("/", "\\/") + '"}}'
        runner, ran = self.build_and_test("identity request written anyway", BAZEL_WRITES=f"{client_env}\n{others}",
                                          **IDENTITY_REQUEST)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        uploaded = runner / "bazel-bep"
        files = ["bep.json", "build-exec.binpb.zst", "build.json", "test-exec.binpb.zst"]
        for marker in TOKEN_MARKER, URL_MARKER:
            self.assertLessEqual(set(files), set(holding(uploaded, marker)), f"control: the files hold {marker}")
        sizes = {name: len(subprocess.run(["zstd", "-dqcf", "--", str(uploaded / name)], capture_output=True, check=True).stdout)
                 for name in files}
        for name in "Release report disk reserve", "Record failed targets and how Bazel ended":
            ran = self.step(name, runner, **IDENTITY_REQUEST)
            self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertIn("::error::The records named the Actions identity request", ran.stderr)
        uploaded = runner / UPLOAD
        self.assertLessEqual(set(files), {path.name for path in uploaded.iterdir()}, "control: uploaded")
        for marker in TOKEN_MARKER, URL_MARKER:
            self.assertEqual(holding(uploaded, marker), [], marker)
        self.assertEqual({name: len(subprocess.run(["zstd", "-dqcf", "--", str(uploaded / name)], capture_output=True,
                                                   check=True).stdout) for name in files}, sizes)
        self.assertEqual(written(runner)["ci-failed-targets"][:2], ("test", "exited"))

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
                records = runner / UPLOAD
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
        self.assertEqual(self.step("Collect test reports", runner, GITHUB_WORKSPACE=str(old)).returncode, 0)
        ran = self.step("Record failed targets and how Bazel ended", runner, GITHUB_WORKSPACE=str(old))
        self.assertEqual(ran.returncode, 2, "this base has no check-records: " + ran.stderr)
        self.assertFalse((runner / UPLOAD).exists() and any(path.is_file() for path in (runner / UPLOAD).rglob("*")),
                         "nothing unchecked goes up")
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

    def test_a_full_disk_with_a_marker_that_cannot_be_made_still_ends_with_124(self):
        # The marker cannot be made and the status write fails, so the record says interrupted. The step still exits
        # 124, and no later command starts.
        dangling = 'mkdir -p "$state" && ln -sfn "$RUNNER_TEMP/absent/test.expired" "$state/test.expired"; '
        runner, ran = self.build_and_test("full disk, unmade marker", before=dangling, BAZEL_EXIT_test="124",
                                          BAZEL_FULL_DISK="test")
        self.assertEqual(ran.returncode, 124, ran.stderr)
        self.assertTrue((runner / "ci-build-and-test/test.expired").is_symlink())
        self.assertFalse((runner / "ci-build-and-test/test.expired").exists())
        self.assertEqual((runner / "ci-build-and-test/test.exit").read_text(), "")
        self.assertFalse((runner / "build.args").exists(), "a build started after the stopped tests")
        self.assertEqual(self.record(runner)["ci-failed-targets"][:3], ("test", "interrupted", None))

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
                self.assertIn("--test_size_filters=small,medium", args)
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
                    # The record alone, as the build step's own call makes it: check-records moves the files out.
                    self.assertEqual(self.step("Release report disk reserve", runner).returncode, 0)
                    ran = self.step("Record failed targets and how Bazel ended", runner,
                                    ('bash "$recorder" check-records || status=$((status ? status : $?))', ":"))
                    self.assertEqual(ran.returncode, 0, ran.stderr)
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
                self.assertEqual(sorted(path.name for path in (runner / UPLOAD).glob("*.json") if "failed" not in path.name),
                                 event_files)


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

    def test_every_expiry_ends_the_step_with_124(self):
        no_time = '[[ ${ci_bazel_phase:-$1} != build ]] || ci_bazel_deadline=$SECONDS; '
        ran = self.builds((
            ("the first build ignores TERM", 6, dict(BAZEL_EXIT_test_build="ignores-term")),
            ("the build after failed tests", 3, dict(BAZEL_EXIT_test="3", BAZEL_EXIT_build="stops-on-term")),
            ("no time left for the build after failed tests", 3590, dict(before=no_time, BAZEL_EXIT_test="3")),
        ))
        # Before this change: 137, 3 and 3.
        for name, step in ran.items():
            with self.subTest(name):
                self.assertEqual(step.returncode, 124, step.stderr)
        self.assertNotIn("timeout: sending signal", ran["no time left for the build after failed tests"].stderr)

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

    def test_a_kill_or_a_test_failure_inside_the_budget_keeps_its_exit(self):
        ran = self.builds((("a killed client", 3590, dict(BAZEL_EXIT_test_build="137")),
                           ("failed tests", 3590, dict(BAZEL_EXIT_test="3"))))
        for name, code in (("a killed client", 137), ("failed tests", 3)):
            with self.subTest(name):
                self.assertEqual(ran[name].returncode, code, ran[name].stderr)
                self.assertNotIn("budget expired", ran[name].stderr)

    def test_a_base_without_ci_bazel_exit_keeps_the_step_s_old_exit(self):
        # A pull request's own run sources the script from its comparison base, which has no ci_bazel_exit until this
        # change is on main. The step then exits with its first failure, as before.
        _, ran = self.build_and_test("an old base", before="unset -f ci_bazel_exit; ", BAZEL_EXIT_test="3",
                                     BAZEL_EXIT_build="124")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertIn("ci_bazel_exit: command not found", ran.stderr)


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

    def test_a_cancelled_phase_uploads_no_actions_identity_request(self):
        runner, ran = self.build_and_test("cancelled, identity request", interrupt="test-build.waiting",
                                          BAZEL_EXIT_test_build="cancels", BAZEL_CLIENT_ENV="1", **IDENTITY_REQUEST)
        self.assertEqual(ran.returncode, 8, ran.stderr)
        uploaded = runner / "bazel-bep"
        self.assertIn(b"--client_env\\u003dGITHUB_JOB\\u003dci", (uploaded / "test-build.json").read_bytes(),
                      "control: Bazel recorded its client's environment")
        for marker in TOKEN_MARKER, URL_MARKER:
            self.assertEqual(holding(uploaded, marker), [], f"Bazel got {marker}")
        for name in ("Release report disk reserve", "Record failed targets and how Bazel ended"):
            self.assertEqual(self.step(name, runner, **IDENTITY_REQUEST).returncode, 0)
        uploaded = runner / UPLOAD
        self.assertIn("test-build.json", {path.name for path in uploaded.iterdir()}, "control: uploaded")
        for marker in TOKEN_MARKER, URL_MARKER:
            self.assertEqual(holding(uploaded, marker), [], marker)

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


if __name__ == "__main__":
    unittest.main()
