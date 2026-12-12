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
from unittest.mock import patch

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
                        GITHUB_REF="refs/heads/scratch/infra-8856-baseline-protocol-control",
                        GITHUB_SHA=head, GITHUB_RUN_ID="4242", GITHUB_RUN_ATTEMPT="1",
                        GITHUB_EVENT_PATH=str(event), GITHUB_OUTPUT=str(self.directory / "outputs"),
                        RUNNER_TEMP=str(self.directory), PI_OWNERSHIP_OUT=str(self.out),
                        BUILD_WORKSPACE_DIRECTORY=str(ROOT))
        self.original = self.directory / "unmasked/configured-plan.json"
        self.original.parent.mkdir()
        entries = []
        for caller, labels in (("pi-legion", ["//packages/contracts:build", pilot.LABEL]),
                               ("pi-envoy", ["//packages/pi-envoy:bun_test"])):
            name = f"configured-plan-labels/{caller}.txt"
            body = ("\n".join(sorted(labels)) + "\n").encode()
            path = self.original.parent / name
            path.parent.mkdir(exist_ok=True)
            path.write_bytes(body)
            entries.append({"entry": caller + "-1", "caller": caller, "unit": caller, "leg": 1,
                            "architecture": "x86-64", "workflow": f".github/workflows/ci-job-{caller}.yaml",
                            "job": caller, "matrix": {}, "deadline_minutes": 40 if caller == "pi-legion" else 15,
                            "selected": True, "groups": [{"configuration": caller, "execution": "bazel",
                            "command": "test", "startup_flags": ["--host_jvm_args=-Dpilot=a b"],
                            "flags": ["--run_under=//bazel/tools:with_tools", "--test_env=PIOWN_WORD=a 'b' $c"],
                            "labels_file": name, "labels_sha256": hashlib.sha256(body).hexdigest(), "count": len(labels)}]})
        self.document = {"schema": 1, "selection_complete": True, "head": head, "event": "workflow_dispatch",
                         "profile": "full", "run_id": "4242", "run_attempt": "1", "ci_base_sha": pilot.SOURCE,
                         "registry_mode": "head", "entries": entries,
                         "outputs": {"pi_legion": "true", "pi_envoy": "true", "planner_failed": "false"},
                         "requested": {"pi-legion": {"pi-legion": [1]}, "pi-envoy": {"pi-envoy": [1]}}}
        self.original.write_text(json.dumps(self.document))
        self.planner_outputs = self.original.parent / "outputs"
        self.planner_outputs.write_text("pi_legion=true\npi_envoy=true\n")
        self.plan = self.directory / "admitted/configured-plan.json"

    def admit(self):
        with patch.dict(os.environ, self.env, clear=True):
            pilot.admit(argparse.Namespace(unmasked=str(self.original), outputs=str(self.planner_outputs), out=str(self.plan)))

    def native(self, operation="list", extra=(), env=None):
        return subprocess.run([NATIVE, operation, "--plan", str(self.plan),
                               "--workflow", ".github/workflows/ci-job-pi-legion.yaml",
                               "--source", "pi-legion/pi-legion", *extra],
                              cwd=ROOT, env=env or self.env, capture_output=True, text=True, timeout=20)

    def test_admission_and_real_native_selection(self):
        self.admit()
        admitted = json.loads(self.plan.read_text())
        self.assertEqual(admitted["requested"], pilot.REQUESTED)
        self.assertEqual(admitted["outputs"]["pi_envoy"], "false")
        self.assertEqual(admitted["entries"][0]["groups"][0]["flags"], self.document["entries"][0]["groups"][0]["flags"])
        self.assertEqual((self.plan.parent / "configured-plan-labels/pi-envoy.txt").read_bytes(), b"")
        selected = self.native()
        self.assertEqual(selected.returncode, 0, selected.stderr)
        selection = json.loads(selected.stdout)
        self.assertEqual(selection["labels"], [pilot.LABEL])
        self.assertEqual(selection["selection"], hashlib.sha256(self.plan.read_bytes()).hexdigest())
        self.assertNotEqual(self.native(extra=["--selection", "0" * 64]).returncode, 0)
        self.assertNotEqual(self.native(env=dict(self.env, GITHUB_RUN_ID="another")).returncode, 0)
        labels = self.plan.parent / "configured-plan-labels/pi-legion.txt"
        labels.chmod(0o644)
        labels.write_text("//packages/pi-legion:bun_test_score\n")
        self.assertNotEqual(self.native().returncode, 0)

    def test_absent_pi_is_not_manufactured(self):
        document = copy.deepcopy(self.document)
        document["entries"] = document["entries"][1:]
        self.original.write_text(json.dumps(document))
        with self.assertRaises(ValueError):
            self.admit()
        self.assertFalse(self.plan.exists())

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
        document["outputs"].update(pi_legion="false", pi_envoy="false")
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
            "--plan", str(self.plan), "--workflow", ".github/workflows/ci-job-pi-legion.yaml",
            "--source", "pi-legion/pi-legion", "--selection", selection["selection"],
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
                   "--plan", str(self.plan), "--workflow", ".github/workflows/ci-job-pi-legion.yaml",
                   "--source", "pi-legion/pi-legion", "--selection", selection["selection"],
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
        self.assertEqual(captured["env"]["CI_BASE_SHA"], pilot.SOURCE)
        self.assertEqual(captured["env"]["REGISTRY_HEAD_SHA"], self.env["GITHUB_SHA"])
        self.assertNotIn("ACTIONS_ID_TOKEN_REQUEST_TOKEN", captured["env"])
        self.assertNotIn("ACTIONS_ID_TOKEN_REQUEST_URL", captured["env"])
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
        self.assertEqual(json.loads(report.with_name("test.xml.exit").read_text()), {"status": 0, "errors": 0})

    def test_real_native_argv_environment_and_terminal_incomplete(self):
        self.transport()

    def test_cancellation_waits_for_verified_direct_child_cleanup(self):
        self.transport(cancel=True)

    def test_nested_native_transport_preserves_argv_and_cancellation(self):
        self.transport(cancel=True, nested=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--native", required=True)
    parser.add_argument("--reader", required=True)
    parser.add_argument("--bun", required=True)
    options, remaining = parser.parse_known_args()
    NATIVE, READER = str(Path(options.native).resolve()), str(Path(options.reader).resolve())
    BUN = str(Path(options.bun).absolute())
    unittest.main(argv=[sys.argv[0], *remaining])
