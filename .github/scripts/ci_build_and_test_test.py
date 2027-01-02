import concurrent.futures
import fnmatch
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
from ci_concurrency_test import Expression, interpolate, text as expression_text, truthy

ROOT = Path(__file__).absolute().parents[2]
# A step that runs a script of .github/scripts/ci-steps runs that script in place of a run: block.
STEP_SCRIPT = re.compile(r"exec bash -e (\.github/scripts/ci-steps/[\w.-]+\.sh)")


def step_script(run):
    found = STEP_SCRIPT.fullmatch(run or "")
    return (ROOT / found[1]).read_text() if found else run


STEPS = {step.get("name"): step_script(step.get("run"))
         for step in yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]["steps"]}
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
  stops-on-term) : > "$RUNNER_TEMP/$phase.ready"; exec sleep 30 ;;
  ignores-term) trap '' TERM; exec sleep 30 ;;
  bazelisk)
    bash -c 'trap "exit 8" TERM; : > "$0"; sleep 30 & wait' "$RUNNER_TEMP/$phase.client" & client=$!; trap '' TERM
    while [[ ! -e $RUNNER_TEMP/$phase.client ]] && kill -0 "$client" 2> /dev/null; do sleep 0.01; done
    : > "$RUNNER_TEMP/$phase.ready"; wait "$client"; exit ;;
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


def skipped_target(label, size):
    """What Bazel writes of a target that the machine cannot run, with the size of a test."""
    completion = {"targetCompleted": {"label": label, "configuration": {"id": "linux"}}}
    return [{"id": {"targetConfigured": {"label": label}}, "configured": {"testSize": size} if size else {}, "children": [completion]},
            {"id": completion, "aborted": {"reason": "SKIPPED", "description": f"Target {label} build was skipped."}}]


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


def watcher_after_stand_in(directory, watch='exec "$python" "$@"'):
    """Put in DIRECTORY a python3 that starts ci-disk-floor.py with WATCH only once the stand-in for Bazel has set how
    it takes SIGTERM (its PHASE.ready file) or has ended. The watcher can send SIGTERM half a second after it starts,
    and on a busy runner the stand-in may not have set its traps by then: the signal would end the stand-in's own
    shell with 143."""
    directory.mkdir(exist_ok=True)
    python = shlex.quote(shutil.which("python3"))
    shim = directory / "python3"
    shim.write_text(f"""#!/usr/bin/env bash
python={python}
if [[ ${{2-}} != */ci-disk-floor.py ]]; then exec "$python" "$@"; fi
while [[ ! -e $RUNNER_TEMP/${{4-}}.ready ]] && kill -0 "${{3-}}" 2> /dev/null; do sleep 0.01; done
{watch}
""")
    shim.chmod(0o755)
    return directory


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
        for name in (".github", "bazel"):
            if runner.is_dir() and not os.path.lexists(runner / name):
                (runner / name).symlink_to(ROOT / name)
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
            if not ran.returncode:
                ran = cls.write_report(worker, part)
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

    @classmethod
    def write_report(cls, runner, part, **given):
        return cls.step("Write the package report", runner, GITHUB_JOB="package-part", LEGION_PACKAGE_PART=part,
                        LEGION_REPORT_SUFFIX=f"-part-2-{part}", **given)

    @staticmethod
    def job_steps(job):
        return yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"][job]["steps"]

    def uploads(self):
        return [step for step in self.job_steps("package-part") if step.get("uses", "").startswith("actions/upload-artifact@")]

    def artifacts(self):
        """The artifacts that the workers' upload steps make, by name."""
        found = {}
        for part in self.parts:
            for step in self.uploads():
                name = step["with"]["name"].replace("${{ env.LEGION_REPORT_SUFFIX }}", f"-part-2-{part}")
                found[name] = Path(step["with"]["path"].replace("${{ runner.temp }}", str(self.temp / part)))
        return found

    def collector(self, artifacts=None):
        """A ci runner holding what its fetch step downloads from the artifacts (the workers' by default)."""
        runner = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
        (runner / "affected-targets.txt").write_text(self.selection)
        fetch, = [step for step in self.job_steps("ci") if step.get("name") == "Fetch the completed package tests"]
        pattern = fetch["with"]["pattern"].replace("${{ github.run_attempt }}", self.environment["GITHUB_RUN_ATTEMPT"])
        results = Path(fetch["with"]["path"].replace("${{ runner.temp }}", str(runner)))
        results.mkdir()
        for name, path in (self.artifacts() if artifacts is None else artifacts).items():
            if fnmatch.fnmatchcase(name, pattern):
                shutil.copytree(path, results / name)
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
        for one_job in ("", "false", "true"):
            for plan in outcomes:
                for workers in outcomes:
                    for parts in ("", '["other"]'):
                        with self.subTest(one_job=one_job, plan=plan, workers=workers, parts=parts):
                            # One job: prepare-packages' `if` was false, so neither a plan nor a worker ran, and no
                            # plan gave a build-service switch.
                            alone = one_job == "true" and not parts
                            ran = self.step(first["name"], self.temp, LEGION_ONE_JOB=one_job, LEGION_PLAN_RESULT=plan,
                                            LEGION_PART_RESULT=workers, LEGION_PACKAGE_PARTS=parts,
                                            LEGION_RUN_BUILD_SERVICE="" if alone else "true")
                            planned = "skipped" if alone else "success"
                            expected = plan == planned and workers == ("success" if parts else "skipped")
                            self.assertEqual(expected, ran.returncode == 0, ran.stdout + ran.stderr)

    def test_each_step_that_runs_after_a_failed_checkout_passes_in_an_empty_workspace(self):
        """On a staging push whose checkout fails, each later step whose `if` still holds runs in a workspace with no
        files. It must pass: the merge bot reads a later failed step as the tested change's failure, not the setup's.
        Each `if` is read as GitHub reads it, with an implied success() where it calls no status function."""
        job = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]
        steps = job["steps"]
        checkout = next(index for index, step in enumerate(steps) if step.get("uses", "").startswith("actions/checkout@"))
        context = {"github": {"event_name": "push", "job": "ci", "workflow": "CI", "event": {"after": HEAD},
                              "ref": "refs/heads/automation/merge-bot/1/1"},
                   "inputs": {}, "steps": {}, "needs": {need: {"result": "skipped", "outputs": {}} for need in job["needs"]}}
        context["env"] = {name: expression_text(interpolate(value, context)) for name, value in job["env"].items()}

        def holds(step, earlier_failed):
            condition = str(step.get("if", "success()")).strip().removeprefix("${{").removesuffix("}}")
            if not re.search(r"\b(?:success|failure|cancelled|always)\(", condition):
                condition = f"success() && ({condition})"
            state = {"needs": ["failure"] if earlier_failed else [], "cancelled": False}
            return truthy(Expression(condition, dict(context, status=state)).evaluate())

        for index, step in enumerate(steps[:checkout + 1]):
            outcome = "failure" if index == checkout else "success" if holds(step, False) else "skipped"
            if step.get("id"):
                context["steps"][step["id"]] = {"outcome": outcome, "conclusion": outcome}
        workspace, runner = (Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp))) for _ in range(2))
        commands = runner / "_runner_file_commands"
        commands.mkdir()
        given = dict(PATH=os.environ["PATH"], HOME=self.environment["HOME"], GITHUB_WORKSPACE=str(workspace),
                     RUNNER_TEMP=str(runner), GITHUB_EVENT_NAME="push", GITHUB_JOB="ci", GITHUB_REF=context["github"]["ref"],
                     GITHUB_SHA=HEAD, GITHUB_REPOSITORY="owner/repository", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="1",
                     **{name: str(commands / name.lower()) for name in ("GITHUB_ENV", "GITHUB_OUTPUT", "GITHUB_STEP_SUMMARY")},
                     **context["env"])
        ran, failed = [], []
        for step in steps[checkout + 1:]:
            if "run" not in step or not holds(step, True):
                continue
            ran.append(step["name"])
            directory = workspace / interpolate(step.get("working-directory", job["defaults"]["run"]["working-directory"]), context)
            if not directory.is_dir():
                failed.append(f"{step['name']}: GitHub cannot start it in the missing directory {directory}")
                continue
            env = dict(given, **{name: expression_text(interpolate(value, context)) for name, value in step.get("env", {}).items()})
            result = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=directory, env=env, capture_output=True, text=True,
                                    timeout=STEP_SECONDS)
            if result.returncode:
                failed.append(f"{step['name']}: exit {result.returncode}: {result.stderr.strip()}")
        self.assertTrue(ran, "no step runs after a failed checkout, so this test checks none")
        self.assertEqual([], failed, f"steps that ran: {ran}")

    def test_every_job_of_a_planned_run_needs_the_plans_build_service_switch(self):
        # GitHub drops a job output that a mask would change. Without the plan's switch a job would
        # select with its own secret, which can differ from the other jobs' (see ci_required_test).
        jobs = {"ci": dict(LEGION_PLAN_RESULT="success", LEGION_PART_RESULT="success", LEGION_PACKAGE_PARTS='["other"]'),
                "package-part": dict(GITHUB_RUN_ATTEMPT="2", LEGION_PLAN_ATTEMPT="2")}
        for job, given in jobs.items():
            for switch in ("true", "false", "", "True", "***"):
                with self.subTest(job=job, switch=switch):
                    ran = self.step("Check package job results", self.temp, GITHUB_JOB=job,
                                    LEGION_RUN_BUILD_SERVICE=switch, **given)
                    self.assertEqual(switch in ("true", "false"), ran.returncode == 0, ran.stdout + ran.stderr)
                    if switch not in ("true", "false"):
                        self.assertIn("no build-service switch", ran.stdout)

    def test_workers_require_a_plan_from_the_same_attempt_before_checkout(self):
        for attempt in ("2", "1", ""):
            with self.subTest(plan_attempt=attempt):
                ran = self.step("Check package job results", self.temp, GITHUB_JOB="package-part",
                                GITHUB_RUN_ATTEMPT="2", LEGION_PLAN_ATTEMPT=attempt, LEGION_RUN_BUILD_SERVICE="false")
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

    def test_ci_passes_on_the_workers_reports_after_their_full_records_are_deleted(self):
        steps = self.job_steps("package-part")
        uploads = {step["with"]["name"]: step for step in self.uploads()}
        report = uploads["ci-report${{ env.LEGION_REPORT_SUFFIX }}"]
        writer, = [step for step in steps if step.get("name") == "Write the package report"]
        (build,), (record,) = ([step for step in steps if step.get("name") == name]
                               for name in ("Build and test", "Record failed targets and how Bazel ended"))
        self.assertLess(steps.index(build), steps.index(writer))
        self.assertLess(steps.index(writer), min(steps.index(report), steps.index(record)))
        artifacts = self.artifacts()
        for part, labels in self.parts.items():
            self.assertEqual(sorted(path.name for path in artifacts[f"ci-report-part-2-{part}"].iterdir()),
                             ["bep.json", "part.json"] if labels else ["part.json"])
        reports = {name: path for name, path in artifacts.items() if not name.startswith("bazel-bep-")}
        runner = self.collector(reports)
        self.collect(runner, status=0)

    def test_a_report_holds_no_command_line_and_ci_accepts_it(self):
        marker = "report-marker-5f1c"
        flag = f"--client_env=MARKER={marker}"
        worker = self.temp / "command-lines"
        labels = self.parts["other"]
        pattern = {"pattern": {"pattern": labels}}
        command_lines = ("original", "canonical")
        tests = []
        for label in labels:
            configured, completed, result, summary = package_test(label)
            configured["configured"]["targetKind"] = marker
            completed["completed"]["importantOutput"] = [{"uri": f"file:///{marker}"}]
            result["testResult"].update(testActionOutput=[{"name": "test.log", "uri": f"file:///{marker}"}],
                                        executionInfo={"hostname": marker})
            summary["testSummary"]["passed"] = [{"uri": f"file:///{marker}"}]
            tests += [configured, completed, result, summary]
        stream = events(
            {"id": {"started": {}}, "started": {"command": "test", "startTimeMillis": "1000", "optionsDescription": flag},
             "children": [{"progress": {}}, {"unstructuredCommandLine": {}},
                          *({"structuredCommandLine": {"commandLineLabel": name}} for name in command_lines),
                          {"buildMetadata": {}}, {"optionsParsed": {}}, {"workspaceStatus": {}}, pattern, {"buildFinished": {}}]},
            {"id": {"unstructuredCommandLine": {}}, "unstructuredCommandLine": {"args": ["bazel", "test", flag]}},
            *({"id": {"structuredCommandLine": {"commandLineLabel": name}}, "structuredCommandLine": {
                "commandLineLabel": name, "sections": [{"sectionLabel": "command options", "optionList": {"option": [
                    {"combinedForm": flag, "optionName": "client_env", "optionValue": f"MARKER={marker}"}]}}]}}
              for name in command_lines),
            {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": dict(self.metadata("other"), OTHER=marker)}},
            {"id": {"optionsParsed": {}}, "optionsParsed": {
                "startupOptions": [flag], "explicitStartupOptions": [flag], "explicitCmdLine": [flag],
                "cmdLine": [f"--build_metadata=COMMIT_SHA={self.environment['TESTED_SHA']}",
                            f"--target_pattern_file={worker / 'affected-targets.txt'}", flag]}},
            {"id": {"workspaceStatus": {}}, "workspaceStatus": {"item": [{"key": "BUILD_USER", "value": marker}]}},
            {"id": pattern, "children": [{"targetConfigured": {"label": label}} for label in labels], "expanded": {}},
            {"id": {"progress": {}}, "children": [{"progress": {"opaqueCount": 1}}], "progress": {"stderr": flag}},
            {"id": {"progress": {"opaqueCount": 1}}, "progress": {"stdout": marker}},
            {"id": {"configuration": {"id": "linux"}}, "configuration": {"makeVariable": {"MARKER": marker}}},
            *tests,
            {"id": {"buildFinished": {}}, "children": [{"buildToolLogs": {}}],
             "finished": {"overallSuccess": True, "exitCode": {"name": "SUCCESS"}, "failureDetail": {"message": marker}}},
            {"id": {"buildToolLogs": {}}, "lastMessage": True,
             "buildToolLogs": {"log": [{"name": "command.profile.gz", "uri": f"file:///{marker}"}]}},
        )
        ran = self.run_worker(worker, "other", labels, BAZEL_TEST_STREAM=stream)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertIn(flag, (worker / "bazel-bep/bep.json").read_text())
        receipt = worker / "bazel-bep/part.json"
        ran = self.write_report(worker, "other")
        self.assertEqual(ran.returncode, 0, ran.stderr)
        report = (worker / "ci-report/bep.json").read_text()
        kinds = {kind for row in report.splitlines() for kind in json.loads(row)["id"]}
        self.assertEqual({"started", "buildMetadata", "optionsParsed", "pattern", "configuration", "targetConfigured",
                          "targetCompleted", "testResult", "testSummary", "buildFinished"}, kinds)
        self.assertNotIn("--client_env", report)
        self.assertNotIn(marker, report)
        self.assertNotIn("affected-targets.txt", report)
        self.assertIn('"--target_pattern_file="', report)
        self.assertEqual(json.loads(receipt.read_text()), json.loads((worker / "ci-report/part.json").read_text()))
        self.collect(self.collector(self.artifacts() | {"ci-report-part-2-other": worker / "ci-report"}), status=0)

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
                shutil.copyfile(worker / "bazel-bep/bep.json", runner / "package-results/ci-report-part-2-other/bep.json")
                self.assertIn(reason, self.collect(runner))

    def test_ci_refuses_test_records_that_contradict_the_command(self):
        reports = (self.temp / 'layout/ci-report/bep.json').read_text().splitlines()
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
                (runner / 'package-results/ci-report-part-2-layout/bep.json').write_text(events(*rows) + '\n')
                self.assertIn(reason, self.collect(runner))

    def test_ci_checks_each_event_file_against_its_worker_even_when_all_workers_succeeded(self):
        layout = (self.temp / "layout/ci-report/bep.json").read_text()
        other = (self.temp / "other/ci-report/bep.json").read_text()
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
                    path = runner / "package-results" / f"ci-report-part-2-{part}/bep.json"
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
                empty = results / "ci-report-part-2-web"
                if change == "missing":
                    shutil.rmtree(empty)
                elif change == "duplicate":
                    shutil.copytree(empty, results / "ci-report-part-2-extra")
                else:
                    shutil.copytree(results / "ci-report-part-2-layout", empty, dirs_exist_ok=True)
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

    def test_one_job_selects_every_required_test_without_a_plan(self):
        # A stand-in for the comparison base's selector: the plan is what this test is about.
        workspace = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
        (workspace / ".github/scripts").mkdir(parents=True)
        (workspace / ".github/scripts/ci-required.py").write_text("print('//:selected_test')\n")
        skipped = dict(LEGION_PLAN_RESULT="skipped", LEGION_PART_RESULT="skipped")
        for given, error in ((dict(skipped, LEGION_ONE_JOB="true"), None),
                             (dict(skipped, LEGION_ONE_JOB="false"), "Expected a successful plan"),
                             (dict(skipped, LEGION_ONE_JOB=""), "Expected a successful plan")):
            with self.subTest(**given):
                runner = Path(self.enterContext(tempfile.TemporaryDirectory(dir=self.temp)))
                ran = self.step("Select affected targets with bazel-diff", runner, LEGION_PACKAGE_PARTS="",
                                GITHUB_WORKSPACE=str(workspace), GITHUB_ENV=str(runner / "env"), **given)
                self.assertEqual(error is None, ran.returncode == 0, ran.stdout + ran.stderr)
                if error is None:
                    self.assertIn("//:selected_test\n", (runner / "affected-targets.txt").read_text())
                    self.assertEqual(f"LEGION_SELECTION_COMPLETE={self.environment['TESTED_SHA']}\n",
                                     (runner / "env").read_text())
                else:
                    self.assertIn(f"::error::{error}", ran.stdout)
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

    def test_a_test_that_bazel_skips_without_a_row_fails_a_command_that_bazel_ends_with_0(self):
        # No test of the list: its target_compatible_with is its dependency's.
        name, row = "//pkg:needs_arm", "//packages/envoy/cmd/listener:listener_ci_wait_test"
        refusal = f"::error::{name}: Bazel skipped this test"
        for case, event, phase, size, label, status, want in (
            ("test", "push", "test", "SMALL", name, 0, 1),
            ("no-test-left", "push", "test", "SMALL", name, 4, 1),
            ("beside-a-failed-test", "push", "test", "SMALL", name, 3, 3),
            ("larger-in-a-pull-request", "pull_request", "build", "LARGE", name, 0, 1),
            ("no-test", "push", "test", None, name, 0, 0),
            ("row", "push", "test", "SMALL", row, 0, 0),
        ):
            with self.subTest(case):
                planted = skipped_target(label, size)
                _, ran = self.build_and_test(f"skipped-{case}", GITHUB_EVENT_NAME=event,
                                             **{f"BAZEL_EXIT_{phase}": str(status), f"BAZEL_EVENTS_{phase}": events(*planted)})
                self.assertEqual(ran.returncode, want, ran.stderr)
                self.assertEqual(want != 0, refusal in ran.stderr, ran.stderr)

    def test_larger_package_check_runs_only_the_other_sizes(self):
        runner, ran = self.build_and_test("larger", LEGION_PACKAGE_TESTS="larger", BAZEL_EXIT_test="3")
        self.assertEqual(ran.returncode, 3, ran.stderr)
        self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
        arguments = (runner / "test.args").read_text().splitlines()
        self.assertIn("--test_size_filters=medium,large,enormous", arguments)
        self.assertIn("--flaky_test_attempts=1", arguments)
        clock_names = (
            "test.outputs/casecap/go-cases.jsonl",
            "test_attempts/attempt_1.outputs/casecap/go-1234.jsonl",
            "test.outputs/stall-notice-envoy.replay/casecap/go-cases.jsonl",
        )
        patterns = [flag.split("=", 1)[1] for flag in arguments if flag.startswith("--remote_download_regex=")]
        for name in clock_names:
            with self.subTest(name=name):
                path = f"bazel-out/k8-fastbuild/testlogs/pkg/go_test/{name}"
                self.assertTrue(any(re.fullmatch(pattern, path) for pattern in patterns))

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
        background = cls.enterClassContext(concurrent.futures.ThreadPoolExecutor(2))
        cls.real_deadlines = {client: background.submit(
            cls.build_and_test, f"real deadline, {client}", deadline=3, BAZEL_EXIT_test_build=client,
            full=("test-build.timeout", "test-build.exit")) for client in ("stops-on-term", "ignores-term")}
        cls.both, ran = cls.build_and_test("both", **BOTH)
        cls.both_exit = ran.returncode
        base = cls.temp / "collector base"
        collector = Path(".github/scripts/ci-collect-test-reports.py")
        (base / collector).parent.mkdir(parents=True)
        shutil.copyfile(ROOT / collector, base / collector)
        git_environment = dict(cls.environment, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")

        def git(*args):
            return subprocess.check_output(["git", "-c", "user.name=test", "-c", "user.email=test@example.com", *args],
                                           cwd=base, env=git_environment, text=True).strip()

        git("init", "-q")
        git("commit", "-qm", "before the collector", "--allow-empty")
        before = git("rev-parse", "HEAD")
        git("add", collector)
        git("commit", "-qm", "comparison base with collector")
        current = git("rev-parse", "HEAD")
        cls.collector_base = dict(GIT_DIR=str(base / ".git"), LEGION_BASE_SHA=current)
        cls.collector_bootstrap = dict(cls.collector_base, LEGION_BASE_SHA=before, TESTED_SHA=current)

    def test_keeps_go_clocks_for_passing_and_failed_attempts(self):
        runner = self.temp / "two attempts"
        reports = runner / "bazel-bep"
        reports.mkdir(parents=True)
        testlogs = runner / "out" / "k8-fastbuild" / "testlogs"
        (runner / "testlogs-path").write_text(f"{testlogs}\n")
        label = "//pkg:go_test"
        attempts = []
        clock_names = ("casecap/go-1234.jsonl", "stall-notice-envoy.replay/casecap/go-cases.jsonl")
        for attempt, (status, go_clock) in enumerate(zip(("FAILED", "PASSED"), clock_names), 1):
            target = testlogs / "pkg" / "go_test"
            prefix = target / "test_attempts" / "attempt_1" if attempt == 1 else target / "test"
            sources = {
                "test.xml": prefix.with_suffix(".xml"),
                "test.log": prefix.with_suffix(".log"),
                f"test.outputs/{go_clock}": prefix.with_suffix(".outputs") / go_clock,
            }
            for name, source in sources.items():
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_text(f"{name}, attempt {attempt}\n")
            attempts.append({
                "id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": attempt}},
                "testResult": {"status": status, "testActionOutput": [
                    {"name": name, "uri": source.as_uri()} for name, source in sources.items()
                ]},
            })
        (reports / "bep.json").write_text(events(*attempts) + "\n")
        ran = self.step("Collect test reports", runner, **self.collector_base)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        failed = reports / "failed-tests/pkg/go_test/run-1-shard-1-attempt-1"
        passed = reports / "test-reports/pkg/go_test/run-1-shard-1-attempt-2"
        for attempt, (root, clock) in enumerate(zip((failed, passed), clock_names), 1):
            name = f"test.outputs/{clock}"
            self.assertEqual((root / name).read_text(), f"{name}, attempt {attempt}\n")
        self.assertTrue((failed / "test.log").is_file())
        self.assertFalse((passed / "test.log").exists())

    def test_only_required_stops_on_the_first_build_failure(self):
        # A failed test stops no other test of any run: Bazel's --test_keep_going stays on.
        for mode in ("required", "larger", ""):
            with self.subTest(mode=mode):
                runner, ran = self.build_and_test(f"stop-{mode}", LEGION_PACKAGE_TESTS=mode, BAZEL_EXIT_test="3")
                self.assertEqual(ran.returncode, 3, ran.stderr)
                arguments = (runner / "test.args").read_text().splitlines()
                self.assertEqual(mode == "required", "--nokeep_going" in arguments, arguments)
                self.assertEqual([], [flag for flag in arguments if "test_keep_going" in flag])

    def test_required_runs_only_tests_and_preserves_their_exit(self):
        for status in (0, 1, 3, 4):
            runner, ran = self.build_and_test(f"required-{status}", LEGION_PACKAGE_TESTS="required", BAZEL_EXIT_test=str(status),
                                              BAZEL_EVENTS_test=package_events(*package_test()) if not status else "")
            self.assertEqual(ran.returncode, status, ran.stderr)
            self.assertEqual(["test.exit"], [path.name for path in (runner / "ci-build-and-test").glob("*.exit")])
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
                    ran = self.step(step, runner, **self.collector_base)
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
            ran = self.step(step, runner, GITHUB_WORKSPACE=str(old), **self.collector_bootstrap)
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
             {"ci-failed-targets": ("test", "timed_out", None, "incomplete", [TESTED], None),
              "ci-failed-targets-build": not_started}, "while the tests ran"),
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
        ready = watcher_after_stand_in(self.temp / "ready watcher")
        for client, step_exit in (("stops-on-term", 143), ("bazelisk", 8)):
            with self.subTest(client):
                runner, ran = self.build_and_test(f"disk floor {client}", BAZEL_EXIT_test_build=client,
                                                  CI_DISK_FLOOR_BYTES=str(1 << 62),
                                                  PATH=f"{ready}:{self.environment['PATH']}")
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
        late = watcher_after_stand_in(self.temp / "late-reason", """exec "$python" -I -c '
import os, runpy, signal, sys, time
write = os.write
os.write = lambda *args: os.kill(0, signal.SIGTERM) or time.sleep(1) or write(*args)
del sys.argv[0]
runpy.run_path(sys.argv[0], run_name="__main__")' "${@:2}"
""")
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
        no_test_time = '[[ ${ci_bazel_phase:-$1} != test ]] || ci_bazel_deadline=$SECONDS; '
        ran = self.builds((
            ("the first build ignores TERM", 6, dict(BAZEL_EXIT_test_build="ignores-term")),
            ("the build after failed tests", 3, dict(BAZEL_EXIT_test="3", BAZEL_EXIT_build="stops-on-term")),
            ("no time left for the build after failed tests", 3590, dict(before=no_time, BAZEL_EXIT_test="3")),
            ("no time left for the tests", 3590, dict(before=no_test_time)),
        ))
        # Before this change: 137, 3 and 3.
        for name, step in ran.items():
            with self.subTest(name):
                self.assertEqual(step.returncode, 124, step.stderr)
        self.assertNotIn("timeout: sending signal", ran["no time left for the build after failed tests"].stderr)
        # Tests that never started were not judged, so the message must not say that the budget ended them.
        self.assertNotIn("timeout: sending signal", ran["no time left for the tests"].stderr)
        self.assertEqual(budget(ran["no time left for the tests"]), ["with no tests judged"])
        self.assertFalse((self.temp / "no time left for the tests" / "test.args").exists(),
                         "the tests started with no time left")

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
