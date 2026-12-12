#!/usr/bin/env python3
"""Parent-only native selection/transport controls; never an ownership verdict.

Uses the built, unchanged native selector and verdict reader. The transport hook
records argv and selected nonsecret environment fields and runs one disposable
process. A separate smoke runs the pinned Bun on one scratch case. None invokes
the real ownership hook, Bazel tests, Docker, servers, or firewall commands.
Actual catalog enumeration and ownership run separately in the existing CI job.
"""
import argparse
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from xml.etree import ElementTree

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
spec = importlib.util.spec_from_file_location("pilot", HERE / "pi-ownership-pilot.py")
pilot = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pilot)
NATIVE = READER = BUN = None


class Protocol(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="pi-protocol-", dir=os.environ["TMPDIR"])
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.out = self.directory / "out"
        self.out.mkdir()
        event = self.directory / "event.json"
        event.write_text(json.dumps({"inputs": {"every-job": "false"}}))
        head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        self.env = dict(os.environ, GITHUB_EVENT_NAME="workflow_dispatch",
                        GITHUB_REF="refs/heads/scratch/infra-8856-baseline-envoy-client-3b28f13c",
                        GITHUB_SHA=head, GITHUB_RUN_ID="4242", GITHUB_RUN_ATTEMPT="1",
                        GITHUB_EVENT_PATH=str(event), GITHUB_OUTPUT=str(self.directory / "outputs"),
                        RUNNER_TEMP=str(self.directory), PI_OWNERSHIP_OUT=str(self.out),
                        BUILD_WORKSPACE_DIRECTORY=str(ROOT))
        self.fixture_root = self.directory / "catalog-root"
        workflows = self.fixture_root / ".github/workflows"
        workflows.mkdir(parents=True)
        self.catalog_path = self.fixture_root / "configurations.json"
        self.catalog_document = {"configurations": []}
        self.query_labels = {
            "envoy-client": ["//packages/contracts:build", pilot.LABEL],
            "text-checks": [
                "//tools/bazelci/cmd/runtime-inputs:runtime-inputs_test",
                "//tools/bazelci/inputidentity:inputidentity_test",
                "//tools/bazelci/runtimeinputs:runtimeinputs_test",
            ],
            "pi-legion": ["//packages/pi-legion:bun_test"],
        }
        router = {"jobs": {}}
        for caller in self.query_labels:
            arm = caller in ("envoy-client", "text-checks")
            deadline = 10 if caller == "envoy-client" else 15
            workflow = f".github/workflows/ci-job-{caller}.yaml"
            runner = "ubuntu-24.04-arm" if arm else "ubuntu-24.04"
            router["jobs"][caller] = {"uses": "./" + workflow}
            (self.fixture_root / workflow).write_text(json.dumps({"jobs": {caller: {
                "runs-on": runner, "timeout-minutes": deadline,
                "env": {"CONFIGURED_GROUP": f"{caller}/{caller}"},
                "steps": [{"uses": "./.github/actions/bazel-test", "with": {"job": caller, "unit": caller}}],
            }}}))
            self.catalog_document["configurations"].append({
                "name": caller, "architecture": "arm64" if arm else "x86-64",
                "execution": "bazel", "command": "test",
                "startup_flags": ["--host_jvm_args=-Dpilot=a b", "--host_jvm_args=-Dpilot=a 'b' $c"],
                "flags": ["--test_timeout=900"] if caller == "text-checks" else [],
                "executor": {"workflow": workflow, "job": caller, "matrix": [{}],
                             "deadline_minutes": deadline, "runner": runner},
                "pattern_sets": [{"from": f"{caller}/{caller}", "patterns": [f"//{caller}/..."]}],
            })
        self.workflow = workflows / "ci.yaml"
        self.workflow.write_text(json.dumps(router))
        self.query_data = self.directory / "query-labels.json"
        self.query = self.directory / "query"
        self.query.write_text(f'''#!{sys.executable}
import json,sys
from pathlib import Path
expression=Path(next(word.split("=",1)[1] for word in sys.argv if word.startswith("--query_file="))).read_text()
labels=json.loads(Path({str(self.query_data)!r}).read_text())
matches=[values for name,values in labels.items() if "//"+name+"/" in expression]
assert len(matches)==1
for label in matches[0]:
    print(json.dumps({{"type":"RULE","rule":{{"name":label}}}}))
''')
        self.query.chmod(0o755)
        self.plan = self.directory / "admitted/configured-plan.json"
        self.plan.parent.mkdir()

    def admit(self, succeeds=True):
        self.catalog_path.write_text(json.dumps(self.catalog_document))
        self.query_data.write_text(json.dumps(self.query_labels))
        done = subprocess.run([
            NATIVE, "plan", "--configurations", str(self.catalog_path), "--workflow", str(self.workflow),
            "--root", str(ROOT), "--registry-mode", "head", "--base", self.env["GITHUB_SHA"],
            "--event-name", "workflow_dispatch", "--event-path", self.env["GITHUB_EVENT_PATH"],
            "--out", str(self.plan), "--bazel", str(self.query),
        ], cwd=ROOT, env=self.env, capture_output=True, text=True, timeout=30)
        if succeeds:
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            self.document = json.loads(self.plan.read_text())
        else:
            self.assertNotEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    def native(self, operation="list", extra=(), env=None):
        return subprocess.run([NATIVE, operation, "--plan", str(self.plan),
                               "--workflow", ".github/workflows/ci-job-envoy-client.yaml",
                               "--source", "envoy-client/envoy-client", *extra],
                              cwd=ROOT, env=env or self.env, capture_output=True, text=True, timeout=20)

    def test_admission_and_real_native_selection(self):
        self.admit()
        admitted = json.loads(self.plan.read_text())
        self.assertEqual(admitted["requested"], pilot.REQUESTED)
        self.assertEqual(admitted["outputs"]["pi_legion"], "false")
        self.assertEqual(admitted["outputs"]["text_checks"], "false")
        self.assertEqual((self.plan.parent / "configured-plan-labels/text-checks-1-text-checks.txt").read_bytes(), b"")
        self.assertEqual(admitted["entries"][0]["groups"][0]["flags"], pilot.CONTROLS)
        self.assertEqual((self.plan.parent / "configured-plan-labels/pi-legion-1-pi-legion.txt").read_bytes(), b"")
        raw = json.loads((self.directory / "configured-plan-unmasked/configured-plan.json").read_text())
        self.assertIn("pi-legion", raw["requested"])
        self.assertIn("text-checks", raw["requested"])
        selected = self.native()
        self.assertEqual(selected.returncode, 0, selected.stderr)
        selection = json.loads(selected.stdout)
        self.assertEqual(selection["labels"], [pilot.LABEL])
        self.assertEqual(selection["selection"], hashlib.sha256(self.plan.read_bytes()).hexdigest())
        self.assertNotEqual(self.native(extra=["--selection", "0" * 64]).returncode, 0)
        self.assertNotEqual(self.native(env=dict(self.env, GITHUB_RUN_ID="another")).returncode, 0)
        labels = self.plan.parent / "configured-plan-labels/envoy-client-1-envoy-client.txt"
        labels.chmod(0o644)
        labels.write_text("//packages/envoy-client:typecheck\n")
        self.assertNotEqual(self.native().returncode, 0)

    def test_absent_client_is_not_manufactured(self):
        self.catalog_document["configurations"] = self.catalog_document["configurations"][1:]
        self.admit(succeeds=False)
        self.assertFalse(self.plan.exists())

    def test_absent_label_is_not_manufactured(self):
        self.query_labels["envoy-client"] = ["//packages/contracts:build"]
        self.admit(succeeds=False)
        self.assertFalse(self.plan.exists())

    def test_nonpilot_dispatch_keeps_full_native_population(self):
        for index, ref in enumerate((
                "refs/heads/scratch/infra-8856-baseline-pi-envoy-3b28f13c",
                "refs/heads/scratch/infra-8856-baseline-envoy-client-3b28f13c-other",
                "refs/heads/scratch/infra-8856-baseline-Envoy-client-3b28f13c",
                "refs/heads/scratch/infra-8856-baseline-envoy-client-2d5097e6",
                "refs/heads/scratch/infra-8856-baseline-envoy-client-1bc4efa8")):
            with self.subTest(ref=ref):
                self.env["GITHUB_REF"] = ref
                self.plan = self.directory / f"ordinary-{index}/configured-plan.json"
                self.plan.parent.mkdir()
                self.admit()
                self.assertEqual(set(self.document["requested"]), set(self.query_labels))
                self.assertEqual(self.document["outputs"]["text_checks"], "true")
                self.assertEqual(self.document["entries"][0]["groups"][0]["flags"], [])


    def test_native_refuses_missing_plan_labels_source_workflow_and_selection(self):
        self.admit()
        self.assertNotEqual(self.native(extra=["--workflow", ".github/workflows/wrong.yaml"]).returncode, 0)
        self.assertNotEqual(self.native(extra=["--workflow", ""]).returncode, 0)
        self.assertNotEqual(self.native(extra=["--source", "absent/absent"]).returncode, 0)
        self.assertNotEqual(self.native(extra=["--leg", "2"]).returncode, 0)
        self.assertNotEqual(self.native(extra=["--selection", "0" * 64]).returncode, 0)
        label_file = self.plan.parent / self.document["entries"][0]["groups"][0]["labels_file"]
        label_file.unlink()
        self.assertNotEqual(self.native().returncode, 0)
        self.plan.unlink()
        self.assertNotEqual(self.native().returncode, 0)

    def test_real_native_success_without_hook_is_incomplete(self):
        self.admit()
        document = json.loads(self.plan.read_text())
        for entry in document["entries"]:
            entry["selected"] = False
            for group in entry["groups"]:
                labels = self.plan.parent / group["labels_file"]
                labels.chmod(0o644)
                labels.write_bytes(b"")
                group["count"] = 0
                group["labels_sha256"] = hashlib.sha256(b"").hexdigest()
        document["requested"] = {}
        document["outputs"].update(pi_legion="false", envoy_client="false", text_checks="false")
        self.plan.chmod(0o644)
        self.plan.write_text(json.dumps(document))
        listed = self.native()
        self.assertEqual(listed.returncode, 0, listed.stderr)
        selection = json.loads(listed.stdout)
        self.assertFalse(selection["selected"])
        self.assertEqual(selection["labels"], [])
        self.assertEqual(selection["selection"], hashlib.sha256(self.plan.read_bytes()).hexdigest())
        done = subprocess.run([
            sys.executable, str(HERE / "pi-ownership-invocation.py"), "launch", "--", NATIVE, "run",
            "--plan", str(self.plan), "--workflow", ".github/workflows/ci-job-envoy-client.yaml",
            "--source", "envoy-client/envoy-client", "--selection", selection["selection"],
            "--keep", str(self.out), "--verdict-reader", READER,
            "--bazel", str(self.directory / "must-not-be-invoked"),
        ], cwd=ROOT, env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
        self.assertIn("complete manifest requests no work", done.stdout)
        receipt = json.loads((self.out / "ownership/native-transport.json").read_text())
        self.assertEqual(receipt["native_status"], 0)
        self.assertIsNone(receipt["hook"])
        self.assertFalse(receipt["hook_exited"])
        self.assertEqual(receipt["incomplete_reason"], "native executor ended without invoking the ownership hook")
        self.assertIn(receipt["incomplete_reason"], done.stderr)
        self.assertFalse((self.out / "ownership/pilot-status.json").exists())
        self.assertFalse((self.out / "invocation.json").exists())

    def transport(self, cancel=False, nested=False):
        self.admit()
        selection = json.loads(self.native().stdout)
        (self.out / "selection.json").write_text(json.dumps(selection))
        resource = self.directory / "resource"
        resource.mkdir()
        owner = resource / "pi-ownership-bazel.sh"
        owner.write_text('''#!/usr/bin/env bash
set -euo pipefail
python3 -c 'import json,os,sys; json.dump({"argv":sys.argv[1:],"env":{name:os.environ[name] for name in ("CI_BASE_SHA","REGISTRY_HEAD_SHA","ACTIONS_ID_TOKEN_REQUEST_TOKEN","ACTIONS_ID_TOKEN_REQUEST_URL") if name in os.environ}},open(os.environ["PROTOCOL_RESULT"],"w"))' "$@"
if [ "$PROTOCOL_CANCEL" = true ]; then
  source scripts/e2e/lib/process-tree.sh
  proof="$PI_OWNERSHIP_OUT/ownership"
  finish() {
    trap '' INT TERM
    read -r pid ticks <"$proof/control-child.identity"
    python3 .github/scripts/pi-ownership-receipts.py pidfd-stop --out "$proof" --pid "$pid" --incarnation "$pid:$ticks"
    wait "$pid" || :
    printf 'finished\\n' >"$PROTOCOL_CLEANUP"
    exit 143
  }
  trap finish TERM INT
  sh -c "$record_pid_sh" record-pid "$proof/control-child.identity" python3 -c 'import time; time.sleep(30)' &
  child=$!
  while [ ! -f "$proof/control-child.identity" ]; do sleep 0.01; done
  touch "$PROTOCOL_READY"
  wait "$child"
else
  exit 9
fi
''')
        hook = self.directory / "hook"
        hook.write_text(f'''#!/usr/bin/env python3
import importlib.util,sys
from pathlib import Path
spec=importlib.util.spec_from_file_location("transport",{str(HERE / "pi-ownership-invocation.py")!r})
module=importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
module.HERE=Path({str(resource)!r})
sys.exit(module.hook(sys.argv[1:]))
''')
        hook.chmod(0o755)
        result, cleanup, ready = (self.directory / name for name in ("result.json", "cleanup", "ready"))
        env = dict(self.env, PROTOCOL_RESULT=str(result), PROTOCOL_CLEANUP=str(cleanup),
                   PROTOCOL_READY=str(ready), PROTOCOL_CANCEL="true" if cancel else "false",
                   ACTIONS_ID_TOKEN_REQUEST_TOKEN="must-not-reach-hook", ACTIONS_ID_TOKEN_REQUEST_URL="must-not-reach-hook")
        command = [sys.executable, str(HERE / "pi-ownership-invocation.py"), "launch", "--", NATIVE, "run",
                   "--plan", str(self.plan), "--workflow", ".github/workflows/ci-job-envoy-client.yaml",
                   "--source", "envoy-client/envoy-client", "--selection", selection["selection"],
                   "--keep", str(self.out), "--verdict-reader", READER, "--bazel", str(hook)]
        if nested:
            # Model an outer command transport without replacing the actual
            # native selector/executor or exercising any runner restrictions.
            command = [*command[:4], sys.executable, "-c",
                       "import subprocess,sys; sys.exit(subprocess.call(sys.argv[1:]))", *command[4:]]
        process = subprocess.Popen(command, cwd=ROOT, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        try:
            if cancel:
                deadline = time.monotonic() + 10
                while not ready.exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.025)
                self.assertTrue(ready.exists(), "transport hook did not become ready")
                process.send_signal(signal.SIGTERM)
            stdout, stderr = process.communicate(timeout=20)
        finally:
            if process.poll() is None:
                process.send_signal(signal.SIGTERM)
                process.communicate(timeout=20)
        self.assertEqual(process.returncode, 143 if cancel else 3, stdout + stderr)
        captured = json.loads(result.read_text())
        group = self.document["entries"][0]["groups"][0]
        evidence = self.out
        self.assertEqual(captured["argv"], [
            *group["startup_flags"], "test", "--config=ci", *group["flags"], "--nozip_undeclared_test_outputs",
            "--build_event_json_file=" + str(evidence / "bep.json"), "--nobuild_event_json_file_path_conversion",
            "--execution_log_compact_file=" + str(evidence / "execution-log.binpb.zst"),
            "--target_pattern_file=" + str(self.plan.parent / group["labels_file"])])
        self.assertEqual(captured["env"]["CI_BASE_SHA"], self.env["GITHUB_SHA"])
        self.assertEqual(captured["env"]["REGISTRY_HEAD_SHA"], self.env["GITHUB_SHA"])
        self.assertNotIn("ACTIONS_ID_TOKEN_REQUEST_TOKEN", captured["env"])
        self.assertNotIn("ACTIONS_ID_TOKEN_REQUEST_URL", captured["env"])
        invocation = json.loads((self.out / "invocation.json").read_text())
        self.assertEqual(invocation["plan_sha256"], hashlib.sha256(self.plan.read_bytes()).hexdigest())
        self.assertEqual(invocation["plan_sha256"], selection["selection"])
        if cancel:
            self.assertEqual(cleanup.read_text(), "finished\n")
            stopped = json.loads((self.out / "ownership/pidfd-test-shutdown.json").read_text())
            self.assertTrue(stopped["identity_matched"])
            self.assertTrue(stopped["exited"])
        receipt = json.loads((self.out / "ownership/native-transport.json").read_text())
        self.assertTrue(receipt["hook_exited"])
        self.assertEqual(receipt["hook_ancestry"][0], receipt["hook"])
        self.assertEqual(receipt["hook_ancestry"][-1], receipt["native"])
        self.assertEqual(len(receipt["hook_ancestry"]), 3 if nested else 2)

    def test_real_pinned_bun_capture_receipts(self):
        from bun_test_record import read_run

        version = subprocess.check_output([BUN, "--version"], text=True).strip()
        self.assertEqual(version, (ROOT / ".bun-version").read_text().strip())
        fixture = self.directory / "capture.test.ts"
        fixture.write_text('import { expect, test } from "bun:test";\n'
                           'test("recorder control", () => expect(2 + 2).toBe(4));\n')
        bun = self.directory / "bun"
        bun.symlink_to(BUN)
        report = self.directory / "bun-receipts/test.xml"
        done = subprocess.run([sys.executable, str(HERE / "bun_test_run.py"), "--bazel-report", str(report),
                               "native", str(bun), "test", str(fixture)],
                              cwd=self.directory, env=dict(self.env, TEST_TARGET="//scratch:recorder_control"),
                              capture_output=True, text=True, timeout=20)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        rows, reasons = read_run(report, "capture.test.ts")
        self.assertEqual(reasons, [])
        self.assertEqual([row["status"] for row in rows], ["pass"])
        marker = json.loads(report.with_name("test.xml.run").read_text())
        self.assertEqual(marker["label"], "//scratch:recorder_control")
        self.assertEqual(marker["recorder_sha256"], hashlib.sha256((HERE / "bun_test_run.py").read_bytes()).hexdigest())
        with Path(BUN).open("rb") as binary:
            bun_sha256 = hashlib.file_digest(binary, "sha256").hexdigest()
        executable = marker["executable"]
        self.assertIsNone(executable["error_type"])
        self.assertEqual(executable["sha256"], bun_sha256)
        self.assertEqual(executable["bytes"], Path(BUN).stat().st_size)
        for field, value in (("argv0", str(bun)), ("resolved_path", str(Path(BUN).resolve()))):
            raw = os.fsencode(value)
            self.assertEqual(executable[field], {"sha256": hashlib.sha256(raw).hexdigest(), "bytes": len(raw)})
        self.assertEqual(marker["native_argv"][0],
                         {"carrier": "argv", "position": 0, "type": "argument", "present": True, **executable["argv0"]})
        self.assertEqual(marker["executed_argv"][:len(marker["native_argv"])], marker["native_argv"])
        self.assertEqual(json.loads(report.with_name("test.xml.exit").read_text()), {"status": 0, "errors": 0})

    def test_recorder_missing_and_invalid_executable_keep_start_failure(self):
        from bun_test_record import EXIT, MARKER, beside, read_exit, read_run

        for fault in ("missing", "not-executable", "invalid-format"):
            with self.subTest(fault=fault):
                directory = self.directory / fault
                directory.mkdir()
                bun = directory / "bun"
                if fault != "missing":
                    bun.write_bytes(b"not an executable format\n")
                    bun.chmod(0o755 if fault == "invalid-format" else 0o644)
                report = directory / "test.xml"
                done = subprocess.run([
                    sys.executable, str(HERE / "bun_test_run.py"), "--bazel-report", str(report),
                    "native", str(bun), "test"],
                    cwd=directory, env=self.env, capture_output=True, text=True, timeout=20)
                self.assertEqual(done.returncode, 127, done.stdout + done.stderr)
                ended, why = read_exit(beside(report, EXIT))
                self.assertIsNone(why)
                self.assertEqual(ended["status"], 127)
                self.assertIsNone(ended["errors"])
                self.assertRegex(ended["start"], r"^[A-Za-z]+Error:[0-9a-f]{64}$")
                self.assertNotIn(str(bun), beside(report, MARKER).read_text())
                self.assertFalse(report.exists())
                rows, reasons = read_run(report, report.name)
                self.assertEqual(rows, [])
                self.assertTrue(any("bun could not start" in reason for reason in reasons))
                observation = json.loads(beside(report, MARKER).read_text())["executable"]
                if fault != "invalid-format":
                    self.assertIsNone(observation["sha256"])
                    self.assertIsNotNone(observation["error_type"])

    def test_real_native_argv_environment_and_terminal_incomplete(self):
        self.transport()

    def test_cancellation_waits_for_verified_direct_child_cleanup(self):
        self.transport(cancel=True)

    def test_nested_native_transport_preserves_argv_and_cancellation(self):
        self.transport(cancel=True, nested=True)


class EvidenceControls(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location("pi_receipts_controls", HERE / "pi-ownership-receipts.py")
        cls.receipts = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.receipts)

    def lifecycle(self):
        rows, timings = [], []
        for pid in (12001, 12002, 12003):
            base = {"service": "nats", "label": pilot.LABEL, "mode": "jetstream", "pid": pid,
                    "start_ticks": "43210", "incarnation": f"{pid}:43210", "executable": "/declared/natsd",
                    "sha256": "a" * 64, "state_root": f"/owned/state-{pid}",
                    "endpoint": f"127.23.45.67:{pid}", "client": f"127.23.45.67:{pid}",
                    "monitor": f"127.23.45.67:{pid + 10}"}
            base["fixture"] = f"legion-nats-test-11111111-2222-4333-8444-{pid:012d}"
            launch = dict(base, part="launch", readiness="pending", endpoint=None, client=None, monitor=None)
            healthy = dict(base, part="healthy", readiness="passed")
            stop = dict(base, part="stop", readiness="passed", exit_code=0, wrapper_exit_code=0)
            rows.extend((launch, healthy, stop))
            timings.append(dict(launch))
        return rows, timings

    def test_native_launch_unknowns_bind_claimed_loopback_endpoints(self):
        rows, timings = self.lifecycle()
        self.assertEqual(self.receipts.validate_lifecycles(rows, timings), [])
        self.assertEqual(len({row["incarnation"] for row in rows}), 3)
        self.assertEqual(len({row["fixture"] for row in rows}), 3)
        self.assertTrue(self.receipts.loopback_endpoint("127.255.1.2:65535"))
        for endpoint in (None, 1, "", "localhost:4222", "10.0.0.1:4222", "128.0.0.1:4222",
                         "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:word"):
            self.assertFalse(self.receipts.loopback_endpoint(endpoint), endpoint)

    def test_native_launch_and_terminal_receipt_negative_controls(self):
        for fault in ("missing-null", "string-null", "early-endpoint", "non-loopback",
                      "changed-endpoint", "wrong-owner", "wrong-incarnation", "missing-stop",
                      "duplicate-healthy", "wrong-topology", "failed-stop", "missing-start",
                      "missing-third", "fourth-fixture", "duplicate-fixture", "macro-server",
                      "missing-fixture", "bad-digest", "relative-executable", "relative-state"):
            with self.subTest(fault=fault):
                rows, timings = self.lifecycle()
                if fault == "missing-null":
                    del rows[3]["endpoint"]
                elif fault == "string-null":
                    rows[3]["endpoint"] = "null"
                elif fault == "early-endpoint":
                    rows[3]["endpoint"] = rows[4]["endpoint"]
                elif fault == "non-loopback":
                    rows[4]["client"] = rows[5]["client"] = "10.23.45.67:12002"
                elif fault == "changed-endpoint":
                    rows[5]["monitor"] = "127.23.45.68:12012"
                elif fault == "wrong-owner":
                    rows[4]["label"] = "//packages/pi-legion:bun_test"
                elif fault == "wrong-incarnation":
                    rows[4]["start_ticks"] = "43211"
                elif fault == "missing-stop":
                    rows.pop()
                elif fault == "duplicate-healthy":
                    rows.insert(5, dict(rows[4]))
                elif fault == "wrong-topology":
                    rows[0]["mode"] = "core"
                elif fault == "failed-stop":
                    rows[5]["wrapper_exit_code"] = 1
                elif fault == "missing-start":
                    timings = []
                elif fault == "missing-third":
                    rows = rows[:6]
                elif fault == "fourth-fixture":
                    extra, launches = self.lifecycle()
                    for row in [*extra[:3], launches[0]]:
                        row["pid"], row["incarnation"] = 12004, "12004:43210"
                        row["fixture"] = "legion-nats-test-11111111-2222-4333-8444-000000012004"
                    rows.extend(extra[:3])
                    timings.append(launches[0])
                elif fault == "duplicate-fixture":
                    for row in rows[6:]:
                        row["fixture"] = rows[0]["fixture"]
                elif fault == "macro-server":
                    for row in rows[:3]:
                        del row["fixture"]
                        row["mode"] = "core"
                    rows[2]["wrapper_exit_code"] = 143
                elif fault == "missing-fixture":
                    del rows[3]["fixture"]
                elif fault == "bad-digest":
                    rows[4]["sha256"] = "not-a-digest"
                elif fault == "relative-executable":
                    rows[4]["executable"] = "natsd"
                else:
                    rows[4]["state_root"] = "relative"
                self.assertTrue(self.receipts.validate_lifecycles(rows, timings), fault)
        for service, stop_index in (("open", 2), ("authorized", 5), ("grant", 8)):
            for field in ("wrapper_exit_code", "exit_code"):
                rejected = (1, 143, False, True, 0.0, "0", None)
                for status in rejected:
                    with self.subTest(service=service, field=field, status=repr(status)):
                        rows, timings = self.lifecycle()
                        if status is None:
                            del rows[stop_index][field]
                        else:
                            rows[stop_index][field] = status
                        self.assertTrue(self.receipts.validate_lifecycles(rows, timings))

    def native_rows(self):
        return [{"file": file, "name": name, "status": "pass", "seconds": 0.01, "line": 1}
                for file, name in self.receipts.REQUIRED_ROWS]

    def test_all_four_source_bound_auth_grant_rows_must_pass(self):
        rows = self.native_rows()
        rows.append({"file": "packages/envoy-client/src/__tests__/other.test.ts",
                     "name": "another native case", "status": "pass", "seconds": 0.01, "line": 1})
        self.assertEqual(self.receipts.validate_native_rows(rows), [])
        self.assertTrue(self.receipts.validate_native_rows([]))
        for index in range(4):
            for fault in ("missing", "skip", "fail", "todo", "unselected", "duplicate", "wrong-file", "wrong-name"):
                with self.subTest(index=index, fault=fault):
                    changed = copy.deepcopy(rows)
                    if fault == "missing":
                        del changed[index]
                    elif fault == "duplicate":
                        changed.append(dict(changed[index]))
                    elif fault == "wrong-file":
                        changed[index]["file"] = "packages/pi-envoy/src/__tests__/same-name.test.ts"
                    elif fault == "wrong-name":
                        changed[index]["name"] += " extra"
                    else:
                        changed[index]["status"] = fault
                    self.assertTrue(self.receipts.validate_native_rows(changed))
        for status in ("fail", "todo", "unselected"):
            with self.subTest(other_case_status=status):
                changed = copy.deepcopy(rows)
                changed[-1]["status"] = status
                self.assertTrue(self.receipts.validate_native_rows(changed))

    def test_complete_native_report_and_recording_negative_controls(self):
        for fault in ("complete", "missing-report", "empty-report", "count-mismatch",
                      "required-skipped", "duplicate-required", "wrong-file", "failed-unrelated",
                      "filtered", "wrong-owner", "wrong-recorder", "wrong-command", "extra-argument",
                      "nonzero-status", "unknown-errors", "boolean-status", "boolean-errors",
                      "missing-marker", "missing-exit", "malformed-exit",
                      "missing-executable", "null-executable", "malformed-executable", "unreadable-executable",
                      "executable-digest", "executable-path", "executable-bytes", "boolean-executable-bytes",
                      "missing-executable-field", "boolean-declared-bytes",
                      "missing-argv0", "malformed-argv0", "wrong-argv0", "wrong-executed-argv0", "wrong-reporter",
                      "missing-declared", "malformed-declared", "wrong-declared-target"):
            with self.subTest(fault=fault), tempfile.TemporaryDirectory(
                    prefix="client-report-", dir=os.environ["TMPDIR"]) as temporary:
                report = Path(temporary) / "test.xml"
                document = ElementTree.Element("testsuites", tests="5")
                cases = []
                for row in self.native_rows():
                    describe, title = row["name"].rsplit(" > ", 1)
                    suite = ElementTree.SubElement(document, "testsuite", name=row["file"])
                    scope = ElementTree.SubElement(suite, "testsuite", name=describe)
                    cases.append(ElementTree.SubElement(
                        scope, "testcase", name=title, time="0.01", line="1",
                        file=row["file"].removeprefix("packages/envoy-client/")))
                other = ElementTree.SubElement(document, "testsuite", name="other")
                unrelated = ElementTree.SubElement(other, "testcase", name="another native case",
                                                   time="0.01", line="1", file="src/__tests__/other.test.ts")
                marker = {
                    "schema": 1, "capture_version": "infra-8856-baseline-capture-2", "label": pilot.LABEL,
                    "recorder_sha256": hashlib.sha256((HERE / "bun_test_run.py").read_bytes()).hexdigest(),
                    "native_argv": [
                        {"carrier": "argv", "position": position, "type": "argument",
                         "present": True, **self.receipts.hashed(word)}
                        for position, word in enumerate((BUN, "run", "test:main"))],
                }
                declared = {"target": "@bun//:bun", "path": "/declared/bun", "sha256": "a" * 64, "bytes": 12345}
                marker["executable"] = {
                    "argv0": self.receipts.hashed(BUN), "resolved_path": self.receipts.hashed(declared["path"]),
                    "sha256": declared["sha256"], "bytes": declared["bytes"], "error_type": None,
                }
                marker["executed_argv"] = [
                    *copy.deepcopy(marker["native_argv"]),
                    *({"carrier": "argv", "position": position, "type": "argument",
                       "present": True, **self.receipts.hashed(word)}
                      for position, word in ((3, "--reporter=junit"), (4, f"--reporter-outfile={report}"))),
                ]
                ended = {"status": 0, "errors": 0}
                if fault == "count-mismatch":
                    document.set("tests", "6")
                elif fault == "required-skipped":
                    ElementTree.SubElement(cases[0], "skipped")
                elif fault == "duplicate-required":
                    scope = list(list(document)[0])[0]
                    scope.append(copy.deepcopy(cases[0]))
                    document.set("tests", "6")
                elif fault == "wrong-file":
                    cases[0].set("file", "src/__tests__/other.test.ts")
                elif fault == "failed-unrelated":
                    ElementTree.SubElement(unrelated, "failure")
                elif fault == "wrong-owner":
                    marker["label"] = "//packages/pi-envoy:bun_test"
                elif fault == "wrong-recorder":
                    marker["recorder_sha256"] = "0" * 64
                elif fault == "wrong-command":
                    marker["native_argv"][2].update(self.receipts.hashed("test:long"))
                elif fault == "extra-argument":
                    marker["native_argv"].append({"position": 3, **self.receipts.hashed("-t=one")})
                elif fault == "nonzero-status":
                    ended["status"] = 1
                elif fault == "unknown-errors":
                    ended["errors"] = None
                elif fault == "boolean-status":
                    ended["status"] = False
                elif fault == "boolean-errors":
                    ended["errors"] = False
                elif fault == "missing-executable":
                    del marker["executable"]
                elif fault == "null-executable":
                    marker["executable"] = None
                elif fault == "malformed-executable":
                    marker["executable"] = []
                elif fault == "unreadable-executable":
                    marker["executable"].update(sha256=None, bytes=None, error_type="PermissionError")
                elif fault == "executable-digest":
                    marker["executable"]["sha256"] = "b" * 64
                elif fault == "missing-executable-field":
                    del marker["executable"]["error_type"]
                elif fault == "boolean-declared-bytes":
                    declared["bytes"] = True
                elif fault == "executable-path":
                    marker["executable"]["resolved_path"] = self.receipts.hashed("/unrelated/bun")
                elif fault == "executable-bytes":
                    marker["executable"]["bytes"] = declared["bytes"] + 1
                elif fault == "boolean-executable-bytes":
                    marker["executable"]["bytes"] = True
                elif fault == "missing-argv0":
                    del marker["executable"]["argv0"]
                elif fault == "malformed-argv0":
                    marker["executable"]["argv0"] = {"sha256": None, "bytes": "unknown"}
                elif fault == "wrong-argv0":
                    marker["native_argv"][0].update(self.receipts.hashed("/another/bun"))
                elif fault == "wrong-executed-argv0":
                    marker["executed_argv"][0].update(self.receipts.hashed("/another/bun"))
                elif fault == "wrong-reporter":
                    marker["executed_argv"][3].update(self.receipts.hashed("--reporter=other"))
                elif fault == "missing-declared":
                    declared = None
                elif fault == "malformed-declared":
                    declared["sha256"] = "not-a-digest"
                elif fault == "wrong-declared-target":
                    declared["target"] = "//unrelated:bun"
                report.write_text(ElementTree.tostring(document, encoding="unicode"))
                report.with_name("test.xml.run").write_text(json.dumps(marker))
                report.with_name("test.xml.exit").write_text(json.dumps(ended))
                if fault == "filtered":
                    report.with_name("test.xml.t").write_text("with no seed")
                elif fault == "missing-report":
                    report.unlink()
                elif fault == "empty-report":
                    report.write_text("")
                elif fault == "missing-marker":
                    report.with_name("test.xml.run").unlink()
                elif fault == "missing-exit":
                    report.with_name("test.xml.exit").unlink()
                elif fault == "malformed-exit":
                    report.with_name("test.xml.exit").write_text("not-json")
                if fault == "missing-marker":
                    with self.assertRaises(OSError):
                        self.receipts.read_native_recording(report, declared)
                else:
                    rows, reasons = self.receipts.read_native_recording(report, declared)
                    if fault == "complete":
                        self.assertEqual(reasons, [])
                        self.assertEqual(len(rows), 5)
                    else:
                        self.assertTrue(reasons)
                        if fault in ("missing-exit", "malformed-exit", "boolean-status", "boolean-errors"):
                            self.assertTrue(any(reason.startswith("clause 1:") for reason in reasons))

    def test_malformed_receipt_keeps_all_usable_incarnations_for_survival_checks(self):
        with tempfile.TemporaryDirectory(prefix="client-receipts-", dir=os.environ["TMPDIR"]) as temporary:
            out = Path(temporary)
            proof = out / "ownership"
            proof.mkdir()
            logs = out / "native"
            logs.mkdir()
            log = logs / "test.log"
            log.write_text("native execution log\n")
            rows, timings = self.lifecycle()
            rows[0]["sha256"] = "malformed"
            (logs / "services-lifecycle.jsonl").write_text(
                json.dumps(rows[0]) + "\nnot-json\n" + "".join(json.dumps(row) + "\n" for row in rows[1:]))
            (logs / "services-start.jsonl").write_text("".join(json.dumps(row) + "\n" for row in timings))
            events = [
                {"id": {"started": {}}, "started": {"command": "test"}},
                {"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": ["--client_env=CI=true"]}},
                {"id": {"testResult": {"label": pilot.LABEL}}, "testResult": {
                    "status": "PASSED", "executionInfo": {"strategy": "local"},
                    "testActionOutput": [{"name": "test.log", "uri": log.as_uri()}]}},
                {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True},
            ]
            (out / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
            self.assertEqual(self.receipts.services(argparse.Namespace(out=str(out))), 1)
            self.assertEqual((proof / "service-identities.tsv").read_text().splitlines(),
                             ["12001:43210", "12002:43210", "12003:43210"])


    def test_a_canary_label_alone_cannot_classify_a_native_container(self):
        canary = self.receipts.canary
        image = "source-owned-image"
        image_record = {"Id": "sha256:" + "b" * 64, "Config": {"Env": ["PATH=/usr/bin"]}}
        value = {"Image": image_record["Id"], "Mounts": [], "Config": {
            "Image": image, "Entrypoint": ["bash"],
            "Cmd": ["-c", canary.PROBE_SCRIPT, "-", canary.ENDPOINTS[4], str(canary.PORT)],
            "Env": image_record["Config"]["Env"], "User": "0:0",
            "Labels": {"org.legion.pi-ownership": "canary"}},
            "HostConfig": {"NetworkMode": "bridge", "NanoCpus": 250000000, "Memory": 134217728,
                           "ReadonlyRootfs": True, "PidsLimit": 32, "Privileged": False,
                           "CapDrop": ["ALL"], "SecurityOpt": ["no-new-privileges"]}}
        self.assertTrue(canary.is_canary(value, image, image_record))
        for fault in ("command", "image", "environment", "resources", "mount", "privileged"):
            changed = copy.deepcopy(value)
            if fault == "command":
                changed["Config"]["Cmd"] = ["-c", "run a judge"]
            elif fault == "image":
                changed["Image"] = "sha256:" + "c" * 64
            elif fault == "environment":
                changed["Config"]["Env"] = ["PATH=/unbound"]
            elif fault == "resources":
                changed["HostConfig"]["Memory"] *= 2
            elif fault == "mount":
                changed["Mounts"] = [{"Destination": "/opt/key"}]
            else:
                changed["HostConfig"]["Privileged"] = True
            self.assertFalse(canary.is_canary(changed, image, image_record), fault)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--native", required=True)
    parser.add_argument("--reader", required=True)
    parser.add_argument("--bun", required=True)
    options, remaining = parser.parse_known_args()
    NATIVE, READER = str(Path(options.native).resolve()), str(Path(options.reader).resolve())
    BUN = str(Path(options.bun).absolute())
    unittest.main(argv=[sys.argv[0], *remaining])
