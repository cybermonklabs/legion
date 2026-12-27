#!/usr/bin/env python3
import base64
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import yaml

HERE = Path(__file__).resolve().parent
SHA = "a" * 40

KUBECTL = """#!/usr/bin/env python3
import json, os, pathlib, sys
import base64, gzip
args = sys.argv[1:]
with open(os.environ['CALLS'], 'a') as calls:
    print(json.dumps(args), file=calls)
args = args[4:]
if args[:2] == ['create', '--dry-run=server']:
    print(os.environ.get('MANAGED_BY', 'kueue.x-k8s.io/multikueue'))
    pathlib.Path(os.environ['MANIFEST']).write_text(pathlib.Path(args[3]).read_text())
elif args[0] == 'create':
    print('coverage-job')
elif args[:2] == ['get', 'workloads.kueue.x-k8s.io']:
    print('example-worker')
elif args[:2] == ['get', 'job']:
    print('fixture-uid' if args[-1] == 'jsonpath={.metadata.uid}' else ' Complete=True')
elif args[:2] == ['get', 'pods']:
    print('coverage-pod')
elif args[:2] == ['get', 'pod']:
    print('terminated')
elif args[0] == 'logs':
    print('BS-RESULT-BEGIN')
    print(base64.b64encode(gzip.compress(b'{"covered":3}')).decode())
    print('BS-RESULT-END')
    print('BS-DONE')
elif args[:2] == ['delete', 'job']:
    pass
else:
    sys.exit(3)
"""


class BrowserCoverTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.calls = self.directory / "calls"
        self.manifest = self.directory / "manifest"
        commands = self.directory / "bin"
        commands.mkdir()
        for name, program in {
            "kubectl": KUBECTL.replace("#!/usr/bin/env python3", f"#!{sys.executable}", 1),
            "gh": "#!/bin/sh\nexit 99\n",
            "agent-secrets": "#!/bin/sh\nexit 99\n",
            "gcloud": "#!/bin/sh\nexit 99\n",
        }.items():
            command = commands / name
            command.write_text(program)
            command.chmod(0o755)
        self.env = {
            "PATH": f"{commands}:{os.environ['PATH']}",
            "HOME": str(self.directory),
            "TMPDIR": str(self.directory),
            "CALLS": str(self.calls),
            "MANIFEST": str(self.manifest),
            "RESULT_DIR": str(self.directory),
            "BS_DRY_RUN": "1",
            "BS_MANAGER_CONTEXT": "example-manager-read-write",
            "BS_WORKER_CONTEXTS": '{"example-worker":"example-worker-read-only"}',
            "BS_NAMESPACE": "example-sandbox",
            "BS_STORAGE_CLASS": "example-volume",
            "BS_LABEL_DOMAIN": "operator.example",
            "BS_JOB_OWNER": "example-owner",
            "BS_JOB_PROJECT": "example-project",
            "BS_RUNTIME_CLASS": "example-sandbox-runtime",
            "BS_NODE_SELECTOR": '{"capacity.example/type":"batch"}',
        }

    def run_shard(self):
        return subprocess.run(
            ["bash", HERE / "run.sh", SHA, "stub", "1", "1"],
            env=self.env, text=True, capture_output=True, check=False,
        )

    def test_operator_inputs_reach_server_dry_run_without_cloud_credentials(self):
        self.env.update(BS_NAMESPACE="off", BS_STORAGE_CLASS="null")
        result = self.run_shard()
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][:6], [
            "--context", "example-manager-read-write", "-n", self.env["BS_NAMESPACE"],
            "create", "--dry-run=server",
        ])
        job = yaml.safe_load(self.manifest.read_text())
        self.assertEqual(job["metadata"]["namespace"], self.env["BS_NAMESPACE"])
        template = job["spec"]["template"]
        labels = template["metadata"]["labels"]
        pod = template["spec"]
        self.assertEqual(labels["owner"], self.env["BS_JOB_OWNER"])
        self.assertEqual(labels["project"], self.env["BS_JOB_PROJECT"])
        self.assertEqual(labels["operator.example/kind"], "legion-browser-cover")
        self.assertEqual(pod["runtimeClassName"], self.env["BS_RUNTIME_CLASS"])
        self.assertEqual(pod["nodeSelector"], json.loads(self.env["BS_NODE_SELECTOR"]))
        volume = next(v for v in pod["volumes"] if v["name"] == "work")
        self.assertEqual(volume["ephemeral"]["volumeClaimTemplate"]["spec"]["storageClassName"],
                         self.env["BS_STORAGE_CLASS"])

    def test_rendered_payload_assembles_javascript_and_go_coverage_for_the_same_row(self):
        result = self.run_shard()
        self.assertEqual(result.returncode, 0, result.stderr)
        pod = yaml.safe_load(self.manifest.read_text())["spec"]["template"]["spec"]
        check = next(c for c in pod["containers"] if c["name"] == "check")
        payload = next(v["value"] for v in check["env"] if v["name"] == "BS_PLANTS")
        plants = self.directory / "plants"
        plants.mkdir()
        subprocess.run(["tar", "-xz", "-C", plants], input=base64.b64decode(payload), check=True)
        work = self.directory / "res"
        bucket = work / "gocover/c/server"
        bucket.mkdir(parents=True)
        (bucket / "both~row1.files").write_text("handler.go\n")
        (work / "meta.json").write_text("{}")
        (work / "js-map.json").write_text(json.dumps({
            "files": ["unused.ts", "view.ts"], "rows": [{"key": "row1", "jsFiles": [1]}],
            "chunks": {}, "unmatched": [], "mismatched": [], "distFiles": [],
        }))
        output = self.directory / "result.json"
        subprocess.run([sys.executable, plants / "assemble.py", work, output], check=True)
        report = json.loads(output.read_text())
        row, = report["rows"]
        self.assertEqual([report["files"][index] for index in row["js"]], ["view.ts"])
        self.assertEqual([report["files"][index] for index in row["goRow"]], ["handler.go"])

    def test_reads_coverage_on_the_assigned_worker_and_cleans_up_on_the_manager(self):
        del self.env["BS_DRY_RUN"]
        result = self.run_shard()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((self.directory / "result-stub-1.json").read_text()), {"covered": 3})
        calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
        log, = (call for call in calls if call[4] == "logs")
        self.assertEqual(log[1], "example-worker-read-only")
        self.assertEqual(calls[-1][:7], [
            "--context", "example-manager-read-write", "-n", "example-sandbox",
            "delete", "job", "coverage-job",
        ])

    def test_unmapped_worker_returns_unknown_and_cleans_up(self):
        del self.env["BS_DRY_RUN"]
        self.env["BS_WORKER_CONTEXTS"] = '{"different-worker":"different-context"}'
        result = self.run_shard()
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertFalse((self.directory / "result-stub-1.json").exists())
        calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual({call[1] for call in calls}, {"example-manager-read-write"})
        self.assertEqual(calls[-1][4:7], ["delete", "job", "coverage-job"])

    def test_missing_or_invalid_operator_input_refuses_before_calling_kubernetes(self):
        for name, bad in (("BS_MANAGER_CONTEXT", ""), ("BS_WORKER_CONTEXTS", "{}"),
                          ("BS_WORKER_CONTEXTS", '{"example-worker":""}'),
                          ("BS_WORKER_CONTEXTS", '{"example-worker":"worker\\ncontext"}'),
                          ("BS_JOB_OWNER", ""), ("BS_NODE_SELECTOR", '{"role":false}')):
            with self.subTest(name=name, bad=bad):
                original = self.env[name]
                self.env[name] = bad
                result = self.run_shard()
                self.env[name] = original
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(name, result.stderr)
                self.assertFalse(self.calls.exists())

    def test_refused_server_dry_run_propagates_through_all_shards(self):
        self.env["MANAGED_BY"] = "kubernetes.io/job-controller"
        del self.env["BS_DRY_RUN"]
        result = subprocess.run(
            ["bash", HERE / "all.sh", SHA, "1", self.directory / "results"],
            env=self.env, text=True, capture_output=True, check=False,
        )
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        calls = [json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual(len(calls), 2)
        self.assertTrue(all(call[4:6] == ["create", "--dry-run=server"] for call in calls))


if __name__ == "__main__":
    unittest.main()
