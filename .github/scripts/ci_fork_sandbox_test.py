from io import StringIO
from itertools import chain, count, repeat
import json
import os
from pathlib import Path
import runpy
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import yaml


SCRIPT = Path(__file__).with_name("ci-fork.py")
ROOT = Path(__file__).absolute().parents[2]
LAUNCHER = runpy.run_path(str(SCRIPT))
WORKFLOW = Path(".github/workflows/ci.yaml")
SETUP = Path(".github/actions/setup-bazel/action.yml")


class ForkSandboxProcessTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.marker = self.directory / "actions"
        docker = self.directory / "docker"
        docker.write_text(f"#!{sys.executable}\n" + '''
import io
import os
from pathlib import Path
import signal
import subprocess
import sys
import tarfile

marker = Path(os.environ["RUNNER_TEMP"]) / "actions"
operation, *args = sys.argv[1:]
if operation == "inspect":
    runtime = os.environ["FIXTURE_RUNTIME"]
    if not runtime:
        raise SystemExit(1)
    print(runtime)
elif operation == "create":
    network = args[args.index("--network") + 1]
    runtime = args[args.index("--runtime") + 1]
    if runtime in ("", "runc") or network == "host":
        raise SystemExit("the guest does not have an isolated runtime and network")
    if any(arg in ("--privileged", "--pid", "--ipc", "--uts", "--device", "--env-file", "-v",
                   "--volume", "--volumes-from") or arg.startswith(("--pid=", "--ipc=", "--uts=", "--device="))
           for arg in args):
        raise SystemExit("the guest can access host resources")
    allowed_files = {Path(os.environ["FIXTURE_HELPER"]), marker.parent / "legion-runsc/resolv.conf"}
    writable = []
    for index, arg in enumerate(args):
        if arg != "--mount":
            continue
        options = dict((item.split("=", 1) + [True])[:2] for item in args[index + 1].split(","))
        if options["type"] == "bind":
            source = Path(options["source"])
            if source not in allowed_files or source.is_socket() or not options.get("readonly"):
                raise SystemExit("an unsafe host path is mounted")
        elif not options.get("readonly"):
            writable.append(options)
    if len(writable) != 1 or writable[0]["type"] != "volume" or "/" in writable[0]["source"]:
        raise SystemExit("guest state must use a named volume")
    passed = {args[index + 1] for index, arg in enumerate(args) if arg == "--env"}
    if network == "none":
        if passed:
            raise SystemExit("the offline guest must receive no host environment")
        marker.with_name("offline-created").touch()
    elif "GITHUB_REPOSITORY=fork-ci/example" not in passed or any("host-only" in item for item in passed):
        raise SystemExit("the connected guest must receive public context only")
elif operation == "exec":
    guest_index = next((i for i, arg in enumerate(args) if arg.startswith("guest-")), len(args) - 1)
    guest, *phase_args = args[guest_index:]
    if guest == "/proc/gvisor/kernel_is_gvisor":
        raise SystemExit(int(os.environ["FIXTURE_NO_MARKER"]))
    with marker.open("a") as output:
        print(guest, file=output)
    with marker.with_name("phases").open("a") as output:
        print(guest, *phase_args, file=output)
    for arg in args[:guest_index]:
        if arg.startswith("LEGION_FORK_BAZEL_BUDGET="):
            with marker.with_name("budgets").open("a") as output:
                print(guest, arg.partition("=")[2], file=output)
    if guest == "guest-warm":
        env = "FIXTURE_WARM_EXIT" if phase_args[0] == "affected.txt" else "FIXTURE_PACKAGE_WARM_EXIT"
        raise SystemExit(int(os.environ[env]))
    if guest == "guest-report" and phase_args[0] == "Collect test reports":
        raise SystemExit(int(os.environ["FIXTURE_COLLECT_EXIT"]))
    if guest == "guest-shutdown":
        raise SystemExit(int(os.environ["FIXTURE_SHUTDOWN_EXIT"]))
    if guest == "guest-test":
        if phase_args[0] == "selected-tests.txt":
            status = int(os.environ["FIXTURE_PACKAGE_EXIT"])
            if status == -signal.SIGTERM:
                os.kill(os.getpid(), signal.SIGTERM)
            raise SystemExit(status)
        result = subprocess.run([sys.executable, "-c", "import sys; assert sys.argv[1] == 'pass'", os.environ["FIXTURE_TEST"]])
        raise SystemExit(int(os.environ["FIXTURE_TEST_EXIT"]) if result.returncode else 0)
    if guest == "guest-build":
        raise SystemExit(int(os.environ["FIXTURE_BUILD_EXIT"]))
elif operation == "cp":
    marker.with_name("copy-attempted").touch()
    if os.environ["FIXTURE_REPORT"] == "unavailable":
        raise SystemExit(1)
    with tarfile.open(fileobj=sys.stdout.buffer, mode="w|") as stream:
        if os.environ["FIXTURE_REPORT"] in ("regular", "empty"):
            contents = b"{}\\n" if os.environ["FIXTURE_REPORT"] == "regular" else b""
            report = tarfile.TarInfo("event.json")
            report.size = len(contents)
            stream.addfile(report, io.BytesIO(contents))
        else:
            report = tarfile.TarInfo("event.json")
            report.type = tarfile.SYMTYPE
            report.linkname = str(marker)
            stream.addfile(report)
elif operation == "stop":
    raise SystemExit(int(os.environ["FIXTURE_STOP_EXIT"]))
elif operation == "start":
    with marker.with_name("started").open("a") as output:
        print(args[0], file=output)
else:
    raise SystemExit("unexpected docker command: " + operation)
''')
        docker.chmod(0o755)

    def environment(self, runtime=LAUNCHER["RUNTIME"], verdict="pass", report="regular", marker=True,
                    test_exit=1, build_exit=0, package_exit=0, warm_exit=0, package_warm_exit=0,
                    collect_exit=0, stop_exit=0, shutdown_exit=0, mode="required"):
        return os.environ | {
            "PATH": f"{self.directory}:{os.environ['PATH']}",
            "RUNNER_TEMP": str(self.directory),
            "FIXTURE_RUNTIME": runtime,
            "FIXTURE_TEST": verdict,
            "FIXTURE_TEST_EXIT": str(test_exit),
            "FIXTURE_BUILD_EXIT": str(build_exit),
            "FIXTURE_PACKAGE_EXIT": str(package_exit),
            "FIXTURE_WARM_EXIT": str(warm_exit),
            "FIXTURE_PACKAGE_WARM_EXIT": str(package_warm_exit),
            "FIXTURE_COLLECT_EXIT": str(collect_exit),
            "FIXTURE_STOP_EXIT": str(stop_exit),
            "FIXTURE_SHUTDOWN_EXIT": str(shutdown_exit),
            "LEGION_FORK_SELECTION": mode,
            "LEGION_FORK_TIMEOUT_MINUTES": "60",
            "FIXTURE_REPORT": report,
            "FIXTURE_NO_MARKER": "0" if marker else "1",
            "FIXTURE_HELPER": str(SCRIPT.resolve()),
            "GITHUB_REPOSITORY": "fork-ci/example",
            "GITHUB_ENV": "host-only-command-file",
            "GITHUB_OUTPUT": "host-only-output-file",
            "GITHUB_TOKEN": "host-only-token",
            "ACTIONS_ID_TOKEN_REQUEST_TOKEN": "host-only-id-token",
            "ACTIONS_RUNTIME_TOKEN": "host-only-artifact-token",
            "ACTIONS_CACHE_URL": "host-only-cache-endpoint",
            "ACTIONS_RESULTS_URL": "host-only-results-endpoint",
            "BUILD_SERVICE": "host-only-service",
            "DOCKER_HOST": "host-only-socket",
        }

    def launch(self, command="build-and-test", **options):
        return subprocess.run([sys.executable, "-I", SCRIPT, command],
                              capture_output=True, text=True, env=self.environment(**options))

    def test_connected_guest_receives_only_public_context_and_read_only_files(self):
        command = """
import os
import runpy
import sys
launcher = runpy.run_path(sys.argv[1])
for name in launcher["CONTEXT"]:
    os.environ.setdefault(name, "public-context")
launcher["start_guest"](launcher["ONLINE"], launcher["NETWORK"])
"""
        result = subprocess.run([sys.executable, "-I", "-c", command, SCRIPT],
                                capture_output=True, text=True, env=self.environment())
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)

    def test_absent_or_wrong_runtime_refuses_to_start_the_guest(self):
        for runtime in ("", "runc"):
            with self.subTest(runtime=runtime):
                result = self.launch(runtime=runtime)
                self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertFalse(self.marker.exists())

    def test_a_runtime_without_the_kernel_marker_refuses_to_run_offline_tests(self):
        result = self.launch(marker=False)
        self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertNotIn("guest-test", self.marker.read_text().splitlines())

    def test_a_failing_guest_test_fails_ci_and_the_affected_build_still_runs(self):
        result = self.launch(verdict="fail")
        self.assertEqual(1, result.returncode, result.stdout + result.stderr)
        self.assertIn("AssertionError", result.stdout)
        actions = self.marker.read_text().splitlines()
        self.assertLess(actions.index("guest-test"), actions.index("guest-build"))

    def test_the_test_error_survives_a_later_affected_build_error(self):
        result = self.launch(verdict="fail", test_exit=3, build_exit=5)
        actions = self.marker.read_text().splitlines()
        self.assertLess(actions.index("guest-test"), actions.index("guest-build"))
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)

    def test_a_later_bazel_interruption_preserves_the_test_error(self):
        result = self.launch(verdict="fail", test_exit=3, build_exit=8)
        actions = self.marker.read_text().splitlines()
        self.assertLess(actions.index("guest-test"), actions.index("guest-build"))
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)

    def test_a_later_deadline_exits_with_the_timeout_status(self):
        result = self.launch(verdict="fail", test_exit=3, build_exit=124)
        self.assertEqual(124, result.returncode, result.stdout + result.stderr)

    def test_a_build_failure_fails_ci_after_passing_tests(self):
        result = self.launch(build_exit=5)
        self.assertEqual(5, result.returncode, result.stdout + result.stderr)
        self.assertIn("guest-build", self.marker.read_text().splitlines())

    def test_an_interrupted_guest_test_prevents_the_affected_build(self):
        result = self.launch(verdict="fail", test_exit=8)
        self.assertEqual(8, result.returncode, result.stdout + result.stderr)
        self.assertNotIn("guest-build", self.marker.read_text().splitlines())

    def test_a_package_test_interruption_preserves_the_earlier_test_failure_and_collects_reports(self):
        result = self.launch(verdict="fail", test_exit=3, package_exit=8)
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertIn("guest-test selected-tests.txt required", phases)
        self.assertTrue(any(phase.startswith("guest-report Collect test reports ") for phase in phases), phases)
        self.assertNotIn("guest-build", phases)

    def test_a_later_signal_preserves_the_earlier_test_error_and_collects_reports(self):
        result = self.launch(verdict="fail", test_exit=3, package_exit=-signal.SIGTERM)
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertIn("guest-test selected-tests.txt required", phases)
        self.assertTrue(any(phase.startswith("guest-report Collect test reports ") for phase in phases), phases)
        self.assertNotIn("guest-build", phases)

    def test_an_interrupted_shutdown_stops_later_bazel_work_and_preserves_the_warm_failure(self):
        result = self.launch(warm_exit=5, shutdown_exit=137)
        self.assertEqual(5, result.returncode, result.stdout + result.stderr)
        actions = self.marker.read_text().splitlines()
        self.assertIn("guest-shutdown", actions)
        self.assertNotIn("guest-test", actions)
        self.assertNotIn("guest-build", actions)

    def test_a_late_warm_interruption_preserves_the_earlier_failure_and_stops_before_tests(self):
        result = self.launch(warm_exit=5, package_warm_exit=8)
        self.assertEqual(5, result.returncode, result.stdout + result.stderr)
        self.assertEqual(["guest-warm", "guest-warm"], self.marker.read_text().splitlines())

    def test_a_report_timeout_does_not_replace_the_test_failure_or_stop_the_build(self):
        result = self.launch(verdict="fail", test_exit=3, collect_exit=124)
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertTrue(any(phase.startswith("guest-report Check for slow test cases ") for phase in phases), phases)
        self.assertIn("guest-build", phases)

    def test_a_docker_teardown_failure_does_not_replace_an_earlier_build_failure(self):
        result = self.launch(warm_exit=5, stop_exit=125)
        self.assertEqual(5, result.returncode, result.stdout + result.stderr)
        self.assertNotIn("guest-test", self.marker.read_text().splitlines())

    def test_report_copy_runs_separately_from_the_build_verdict(self):
        result = self.launch(verdict="fail", test_exit=3, report="unavailable")
        self.assertEqual(3, result.returncode, result.stdout + result.stderr)
        self.assertFalse(self.marker.with_name("copy-attempted").exists())
        copied = self.launch("save-reports", report="unavailable")
        self.assertNotEqual(0, copied.returncode, copied.stdout + copied.stderr)
        self.assertTrue(self.marker.with_name("copy-attempted").is_file())
        self.assertFalse((self.directory / "fork-reports/event.json").exists())

    def test_an_earlier_infrastructure_failure_survives_a_later_bazel_deadline(self):
        result = self.launch(warm_exit=36, package_exit=124)
        self.assertEqual(36, result.returncode, result.stdout + result.stderr)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertIn("guest-test selected-tests.txt required", phases)
        self.assertNotIn("guest-build", phases)

    def test_later_bazel_phases_receive_less_time_when_the_clock_advances(self):
        launch = LAUNCHER["build_and_test"]
        clock = mock.Mock(side_effect=count(0, 7))
        with (mock.patch.dict(os.environ, self.environment(), clear=True),
              mock.patch.dict(launch.__globals__, monotonic=clock),
              mock.patch("sys.stdout", new_callable=StringIO)):
            launch()
        trace = self.marker.with_name("budgets")
        self.assertTrue(trace.is_file(), "the guest received no Bazel budget")
        budgets = [(phase, int(seconds)) for phase, seconds in
                   (line.split() for line in trace.read_text().splitlines())]
        warm = [seconds for phase, seconds in budgets if phase == "guest-warm"]
        tests = [seconds for phase, seconds in budgets if phase == "guest-test"]
        build, = [seconds for phase, seconds in budgets if phase == "guest-build"]
        self.assertEqual((len(warm), len(tests)), (2, 2))
        self.assertGreater(warm[0], tests[0])
        self.assertGreater(tests[-1], build)
        self.assertGreater(build, 0)

    def test_a_spent_budget_prevents_starting_the_offline_guest(self):
        launch = LAUNCHER["build_and_test"]
        clock = mock.Mock(side_effect=chain((0, 1, 2, 3), repeat(3560)))
        with (mock.patch.dict(os.environ, self.environment(), clear=True),
              mock.patch.dict(launch.__globals__, monotonic=clock),
              mock.patch("sys.stdout", new_callable=StringIO),
              mock.patch("sys.stderr", new_callable=StringIO)):
            with self.assertRaises(subprocess.CalledProcessError) as deadline:
                launch()
        self.assertEqual(124, deadline.exception.returncode)
        self.assertFalse(self.marker.with_name("offline-created").exists())

    def test_a_spent_budget_stops_later_bazel_work_and_preserves_time_to_copy_reports(self):
        launch = LAUNCHER["build_and_test"]
        path = self.marker.with_name("phases")

        def clock():
            if path.exists() and "guest-test affected.txt " in path.read_text():
                return 3560
            return 0

        with (mock.patch.dict(os.environ, self.environment(), clear=True),
              mock.patch.dict(launch.__globals__, monotonic=clock),
              mock.patch("sys.stdout", new_callable=StringIO),
              mock.patch("sys.stderr", new_callable=StringIO)):
            with self.assertRaises(subprocess.CalledProcessError) as deadline:
                launch()
        self.assertEqual(124, deadline.exception.returncode)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertIn("guest-test affected.txt ", phases)
        self.assertNotIn("guest-test selected-tests.txt required", phases)
        self.assertNotIn("guest-build", phases)
        reports = [int(line.rsplit(" ", 1)[-1]) for line in phases if line.startswith((
            f"guest-report {LAUNCHER['WorkflowStep'].COLLECT_REPORTS} ",
            f"guest-report {LAUNCHER['WorkflowStep'].SLOW_CASES} ",
        ))]
        self.assertEqual(len(reports), 2)
        self.assertEqual([5, 5], reports)
        copied = self.launch("save-reports")
        self.assertEqual(0, copied.returncode, copied.stdout + copied.stderr)
        self.assertTrue((self.directory / "fork-reports/event.json").is_file())

    def test_a_spent_report_window_skips_later_reports_and_the_online_restart(self):
        launch = LAUNCHER["build_and_test"]
        path = self.marker.with_name("phases")
        collect = LAUNCHER["WorkflowStep"].COLLECT_REPORTS
        slow_cases = LAUNCHER["WorkflowStep"].SLOW_CASES

        def clock():
            if path.exists() and f"guest-report {collect} " in path.read_text():
                return 3571
            return 0

        with (mock.patch.dict(os.environ, self.environment(), clear=True),
              mock.patch.dict(launch.__globals__, monotonic=clock),
              mock.patch("sys.stdout", new_callable=StringIO),
              mock.patch("sys.stderr", new_callable=StringIO)):
            with self.assertRaises(subprocess.CalledProcessError) as deadline:
                launch()
        self.assertEqual(124, deadline.exception.returncode)
        self.assertNotIn(f"guest-report {slow_cases} ", path.read_text())
        starts = self.marker.with_name("started").read_text().splitlines()
        self.assertEqual([LAUNCHER["OFFLINE"]], starts)

    def test_larger_runs_test_only_the_selected_packages(self):
        result = self.launch(mode="larger")
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        phases = self.marker.with_name("phases").read_text().splitlines()
        self.assertEqual(["guest-test selected-tests.txt larger"], [line for line in phases if line.startswith("guest-test ")])
        self.assertNotIn("guest-build", phases)

    def test_a_spent_report_window_fails_the_larger_run_but_preserves_copy(self):
        launch = LAUNCHER["build_and_test"]
        path = self.marker.with_name("phases")

        def clock():
            if path.exists() and any(line.startswith("guest-test ") for line in path.read_text().splitlines()):
                return 3571
            return 0

        with (mock.patch.dict(os.environ, self.environment(mode="larger"), clear=True),
              mock.patch.dict(launch.__globals__, monotonic=clock),
              mock.patch("sys.stdout", new_callable=StringIO),
              mock.patch("sys.stderr", new_callable=StringIO)):
            with self.assertRaises(subprocess.CalledProcessError) as deadline:
                launch()
        self.assertEqual(124, deadline.exception.returncode)
        phases = path.read_text().splitlines()
        test, = (index for index, line in enumerate(phases) if line.startswith("guest-test "))
        self.assertFalse(any(line.startswith("guest-report ") for line in phases[test + 1:]), phases)
        copied = self.launch("save-reports", mode="larger")
        self.assertEqual(0, copied.returncode, copied.stdout + copied.stderr)
        self.assertTrue((self.directory / "fork-reports/event.json").is_file())

    def test_a_passing_guest_produces_a_report(self):
        reserve = self.directory / "ci-report-disk-reserve"
        reserve.touch()
        result = self.launch()
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        copied = self.launch("save-reports")
        self.assertEqual(0, copied.returncode, copied.stdout + copied.stderr)
        self.assertFalse(reserve.exists())
        self.assertIn("guest-test", self.marker.read_text().splitlines())
        self.assertEqual("{}\n", (self.directory / "fork-reports/event.json").read_text())

    def test_empty_and_symlink_reports_do_not_count_as_evidence(self):
        for report in ("empty", "symlink"):
            with self.subTest(report=report), tempfile.TemporaryDirectory(dir=self.directory) as directory:
                result = subprocess.run([sys.executable, "-I", SCRIPT, "save-reports"],
                                        capture_output=True, text=True,
                                        env=self.environment(report=report) | {"RUNNER_TEMP": directory})
                self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
                receipt = Path(directory) / "fork-reports/event.json"
                self.assertFalse(receipt.is_file() and receipt.stat().st_size)


class GuestReplayTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.workflow = self.directory / WORKFLOW
        self.workflow.parent.mkdir(parents=True)
        self.workflow.write_bytes((ROOT / WORKFLOW).read_bytes())
        self.globals = LAUNCHER["guest_phase"].__globals__
        self.enterContext(mock.patch.dict(self.globals, BASE=self.directory, SOURCE=self.directory,
                                          STATE=self.directory))

    def test_report_collection_reads_saved_affected_results_when_package_tests_wrote_none(self):
        scripts = self.workflow.parent.parent / "scripts"
        scripts.mkdir()
        for name in ("ci-build-and-test.sh", "build-service.sh"):
            shutil.copyfile(ROOT / ".github/scripts" / name, scripts / name)
        events = self.directory / "bazel-bep"
        events.mkdir()
        testlogs = self.directory / "bazel-out/k8-fastbuild/testlogs"
        log = testlogs / "fixture/failed/test.log"
        log.parent.mkdir(parents=True)
        log.write_text("affected test failed\n")
        (self.directory / "testlogs-path").write_text(f"{testlogs}\n")
        source = events / "bep.json"
        source.write_text(json.dumps({
            "id": {"testResult": {"label": "//fixture:failed"}},
            "testResult": {"status": "FAILED", "testActionOutput": [{"name": log.name, "uri": log.as_uri()}]},
        }) + "\n")
        environment = {"GITHUB_WORKSPACE": str(self.directory), "RUNNER_TEMP": str(self.directory),
                       "BEP_DIR": str(events), "PATH": os.environ["PATH"]}
        with mock.patch.dict(self.globals, BEP=events, guest_environment=lambda: environment):
            LAUNCHER["guest_save_affected"]()
            self.assertFalse(source.exists())
            step = LAUNCHER["WorkflowStep"].COLLECT_REPORTS
            LAUNCHER["guest_report"](step, "10")
        self.assertFalse(source.exists())
        self.assertEqual(log.read_text(), (events / "failed-tests/fixture/failed/test.log").read_text())

    def test_every_replayed_step_has_an_executable_body(self):
        workflow = LAUNCHER["load_steps"](self.workflow, LAUNCHER["WorkflowStep"], "jobs", "ci", "steps")
        setup = LAUNCHER["load_steps"](ROOT / SETUP, LAUNCHER["SetupStep"], "runs", "steps")
        self.assertTrue(workflow and setup)

    def test_replay_rejects_a_renamed_or_duplicated_step(self):
        load = LAUNCHER["load_steps"]
        names = LAUNCHER["WorkflowStep"]
        path = ("jobs", "ci", "steps")
        document = yaml.safe_load(self.workflow.read_text())
        steps = document["jobs"]["ci"]["steps"]
        step, = (step for step in steps if step.get("name") == names.BUILD_AND_TEST)
        steps.remove(step)
        for count in (0, 2):
            with self.subTest(count=count):
                steps.extend([step] * count)
                self.workflow.write_text(yaml.safe_dump(document))
                with self.assertRaises(RuntimeError):
                    load(self.workflow, names, *path)

    def test_proposed_go_reads_the_proposed_workspace_and_clears_the_base_goroot(self):
        source = self.directory / "proposed"
        source.mkdir()
        (self.directory / "go.work").write_text("go 1.24.4\n")
        (source / "go.work").write_text("go 1.24.5\n")
        self.enterContext(mock.patch.dict(self.globals, SOURCE=source))
        action = ROOT / SETUP.parent
        setup = LAUNCHER["load_steps"](ROOT / SETUP, LAUNCHER["SetupStep"], "runs", "steps")
        output_base = self.directory / "bazel-output"
        sdk = output_base / "external/sdk"
        (sdk / "bin").mkdir(parents=True)
        label = output_base / "external/label"
        label.mkdir()
        (label / "defs.bzl").write_text(
            'HOST_COMPATIBLE_SDK = Label("@host_sdk//:host_compatible_root_file")\n')
        go = sdk / "bin/go"
        go.write_text("""#!/bin/bash
set -eu
case "$2" in
    GOVERSION) [[ -z ${GOROOT:-} ]]; echo go1.24.5 ;;
    GOROOT) echo "$FIXTURE_SDK" ;;
    GOPATH|GOCACHE|GOMODCACHE) echo "$FIXTURE_SDK/$2" ;;
    *) exit 1 ;;
esac
""")
        go.chmod(0o755)
        bazel = self.directory / "bazel"
        bazel.write_text("""#!/bin/bash
set -eu
[[ "$PWD" == "$FIXTURE_SOURCE" ]]
case "$1:${4:-}" in
    mod:) echo '{"rules_go":"rules_go_base"}' ;;
    mod:rules_go_base) echo '{"go_host_compatible_sdk_label":"label"}' ;;
    mod:label) echo '{"host_sdk":"sdk"}' ;;
    info:) echo "$FIXTURE_OUTPUT_BASE" ;;
    fetch:) ;;
    *) exit 1 ;;
esac
""")
        bazel.chmod(0o755)
        record = self.directory / "env"
        path_file = self.directory / "path"
        path_file.touch()
        env = {"PATH": os.environ["PATH"], "GITHUB_WORKSPACE": str(self.directory),
               "GITHUB_ENV": str(record), "GITHUB_PATH": str(path_file), "BAZEL": str(bazel),
               "GOROOT": "/base/go", "LEGION_BUILD_GO_VERSION": "1.24.5", "FIXTURE_SOURCE": str(source),
               "FIXTURE_OUTPUT_BASE": str(output_base), "FIXTURE_SDK": str(sdk)}

        def environment():
            paths = path_file.read_text().splitlines()
            return env | {"PATH": ":".join([*reversed(paths), env["PATH"]])}

        with mock.patch.dict(self.globals, guest_environment=environment):
            LAUNCHER["use_proposed_go"](setup, str(action))
        self.assertIn(f"GOROOT={sdk}", record.read_text().splitlines())
        self.assertIn(f"GOCACHE={sdk}/GOCACHE", record.read_text().splitlines())

    def test_guest_phases_use_the_native_test_policy(self):
        self.enterContext(mock.patch.dict(self.globals, ROOT=self.directory))
        scripts = self.directory / ".github/scripts"
        scripts.mkdir()
        for name in ("build-service.sh", "ci-build-and-test.sh", "ci-disk-floor.py",
                     "ci-failed-targets.py", "ci-oom-kills.sh"):
            shutil.copy2(ROOT / ".github/scripts" / name, scripts / name)
        bazel = self.directory / "bazel"
        bazel.write_text(f"#!{sys.executable}\n" + '''
import json
import os
from pathlib import Path
import sys
import time

args = sys.argv[1:]
assert "BUILD_SERVICE" not in os.environ
assert "ACTIONS_RUNTIME_TOKEN" not in os.environ
options = dict(arg.split("=", 1) for arg in args[1:] if arg.startswith("--") and "=" in arg)
selected = Path(options["--target_pattern_file"]).read_text()
with (Path(os.environ["RUNNER_TEMP"]) / "bazel-calls").open("a") as stream:
    print(json.dumps([args[0], selected, options, os.environ.get("CI_DISK_FLOOR_PATH")]), file=stream)
if "BAZEL_DELAY" in os.environ:
    time.sleep(int(os.environ["BAZEL_DELAY"]))
status = int(os.environ["BAZEL_TEST_STATUS"]) if args[0] == "test" else 0
Path(options["--build_event_json_file"]).write_text(json.dumps(
    {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": status}}, "lastMessage": True}) + "\\n")
raise SystemExit(status)
''')
        bazel.chmod(0o755)
        (self.directory / ".bazelrc").write_text("test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-abcdef123456\n")
        (self.directory / "selection.txt").write_text("//fixture:unit\n")
        bep = self.directory / "bep"
        bep.mkdir()
        base, head = "a" * 40, "b" * 40
        env = dict(PATH=f"{self.directory}:{os.environ['PATH']}", HOME=str(self.directory), GITHUB_EVENT_NAME="pull_request",
                   RUNNER_TEMP=str(self.directory), GITHUB_WORKSPACE=str(self.directory), BEP_DIR=str(bep),
                   LEGION_BASE_SHA=base, LEGION_BASE_KIND="pull-request", REGISTRY_MODE="head",
                   REGISTRY_BASE_SHA=base, REGISTRY_HEAD_SHA=head, BAZEL_REPOSITORY_CACHE=str(self.directory / "cache"),
                   TESTED_SHA=head, LEGION_SELECTION_COMPLETE=head,
                   CI_DISK_FLOOR_BYTES="0", CI_DISK_FLOOR_INODES_PERCENT="0",
                   GITHUB_JOB="ci", GITHUB_REPOSITORY="fixture/legion", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="1")
        self.enterContext(mock.patch.dict(self.globals, guest_environment=lambda: env))
        step = LAUNCHER["WorkflowStep"].BUILD_AND_TEST
        selected = self.directory / "affected-targets.txt"
        calls = self.directory / "bazel-calls"
        for mode in ("", "required", "larger"):
            with self.subTest(mode=mode or "affected"):
                # Exit 4 passes in affected mode only. Stop package runs before receipt validation.
                status = 3 if mode else 4
                env.update(BAZEL_TEST_STATUS=str(status))
                selected.write_bytes((self.directory / "selection.txt").read_bytes())
                if mode:
                    with self.assertRaises(subprocess.CalledProcessError) as native:
                        self.globals["workflow_step"](step, LEGION_PACKAGE_TESTS=mode)
                    self.assertEqual(status, native.exception.returncode)
                else:
                    self.globals["workflow_step"](step)
                native_test, = (row for row in map(json.loads, calls.read_text().splitlines()) if row[0] == "test")
                calls.unlink()
                self.globals["guest_phase"]("test-build", "selection.txt", mode)
                if mode:
                    with self.assertRaises(subprocess.CalledProcessError) as guest:
                        self.globals["guest_phase"]("test", "selection.txt", mode)
                    self.assertEqual(status, guest.exception.returncode)
                else:
                    self.globals["guest_phase"]("test", "selection.txt", mode)
                warm, tested = map(json.loads, calls.read_text().splitlines())
                calls.unlink()
                self.assertEqual(native_test[:2], tested[:2])
                self.assertIsNone(native_test[3])
                self.assertEqual(str(self.directory), warm[3])
                self.assertEqual(str(self.directory), tested[3])
                for option in ("--test_timeout", "--test_size_filters", "--test_tag_filters",
                               "--flaky_test_attempts", "--jobs"):
                    self.assertEqual(native_test[2][option], tested[2][option], option)
                self.assertEqual(native_test[2]["--test_size_filters"], warm[2]["--test_size_filters"])
                for option in ("--remote_cache", "--remote_executor", "--bes_backend"):
                    self.assertNotIn(option, native_test[2])
                    self.assertEqual("", warm[2][option], option)
                    self.assertEqual("", tested[2][option], option)

        env["BAZEL_DELAY"] = "30"
        with mock.patch.dict(os.environ, LEGION_FORK_BAZEL_BUDGET="3"):
            with self.assertRaises(subprocess.CalledProcessError) as deadline:
                self.globals["guest_phase"]("test", "selection.txt")
        self.assertEqual(124, deadline.exception.returncode)
        self.assertTrue(calls.is_file(), "the Bazel command never started")
        calls.unlink()
        del env["BAZEL_DELAY"]

        (scripts / "ci-build-and-test.sh").unlink()
        with self.assertRaises(subprocess.CalledProcessError):
            self.globals["guest_phase"]("test", "selection.txt")
        self.assertFalse(calls.exists(), "the guest must not run Bazel without the wrapper")


if __name__ == "__main__":
    unittest.main()
