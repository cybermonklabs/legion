#!/usr/bin/env python3
import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

import yaml


HERE = Path(__file__).absolute().parent
COMMIT = "a" * 40
ISSUER = "https://worker.example/issuer"
JOB_UID = "1a111111-1111-4111-8111-111111111111"
REPLACEMENT_UID = "2b222222-2222-4222-8222-222222222222"
OWNERSHIP_KEY = "legion.cybermonklabs.github.io/dispatch-preview"
OWNERSHIP_VALUE = "v1"
ARCHIVE = {
    "commit": COMMIT,
    "object": "gs://example-preview-bucket/run/runtime.tar.zst",
    "generation": "123",
    "sha256": "b" * 64,
}
METADATA = {
    "PREVIEW_NAMESPACE": "example-runtime",
    "PREVIEW_MANAGED_BY": "scheduler.example/multiqueue",
    "PREVIEW_OWNER": "example-owner",
    "PREVIEW_PROJECT": "example-project",
    "PREVIEW_SESSION_LABEL": "metadata.example/session",
    "PREVIEW_SESSION_TITLE_ANNOTATION": "metadata.example/session-title",
    "PREVIEW_COMMIT_ANNOTATION": "metadata.example/commit",
    "PREVIEW_KIND_LABEL": "metadata.example/kind",
    "PREVIEW_SIZE_ANNOTATION": "metadata.example/size-source",
}
MODE_INPUTS = {
    "build": {**METADATA, "PREVIEW_BUILD_JOB_PREFIX": "example-preview-build-"},
    "serve": {**METADATA, "PREVIEW_SERVE_JOB_PREFIX": "example-preview-serve-", "PREVIEW_TAILSCALE_TAG": "tag:example-preview"},
    "finish": {"PREVIEW_NAMESPACE": "example-runtime", "PREVIEW_FINISH_JOB_PREFIX": "example-preview-"},
}


class PreviewWrapperTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR"))
        self.addCleanup(scratch.cleanup)
        self.work = Path(scratch.name)
        self.receipt = self.work / "build.json"
        self.receipt.write_text(json.dumps(ARCHIVE))
        payload = base64.urlsafe_b64encode(json.dumps({"iss": ISSUER}).encode()).decode().rstrip("=")
        (self.work / "token").write_text(f"stand-in.{payload}.unused\n")
        self.env = {
            "PATH": f"{self.work}:{os.environ['PATH']}",
            "TMPDIR": scratch.name,
            "KUBECONFIG": str(self.work / "unused-kubeconfig"),
            "STATE": scratch.name,
            "OMP_SESSION_ID": "example-session",
            "PREVIEW_TITLE": "Example preview",
            "PREVIEW_HOSTNAME": "example-preview",
            "PREVIEW_BUCKET": "example-preview-bucket",
            "PREVIEW_ARCHIVE_PREFIX": "run",
            "PREVIEW_SERVICE_ACCOUNT": "example-service-account",
            "PREVIEW_TAILNET_TOKEN_AUDIENCE": "https://identity.example/preview",
            "PREVIEW_TAILSCALE_CLIENT_IDS": json.dumps({ISSUER: "example-client"}),
            "PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH": "example-client",
            "PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL": "example-other-client",
            "MANAGED_BY": "scheduler.example/multiqueue",
            "RECEIPT": json.dumps(ARCHIVE),
            "JOB_UID": JOB_UID,
            "REPLACEMENT_UID": "",
        }
        self.stand_in("kubectl", """#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "$STATE/kube.calls"
if [[ $1 == config ]]; then
  case $2 in
    current-context) echo manager ;;
    get-contexts) printf 'manager\\nworker\\n' ;;
    *) exit 91 ;;
  esac
  exit
fi
while [[ $1 == --context || $1 == -n ]]; do shift 2; done
case $1 in
  create)
    if [[ $2 == --dry-run=server ]]; then
      cp -- "$4" "$STATE/dry-run.yaml"
      printf '%s' "$MANAGED_BY"
    else
      cp -- "$3" "$STATE/created.yaml"
      printf '%s' "$JOB"
      if [[ $5 == *metadata.uid* ]]; then printf ' %s' "$JOB_UID"; fi
    fi ;;
  get)
    case $2 in
      job)
        if [[ ${3:-} == -o ]]; then cat "$STATE/lookup.json"; fi ;;
      pods) echo example-pod ;;
      pod) echo Running ;;
      *) exit 92 ;;
    esac ;;
  logs)
    case $JOB in
      *-build-*) printf 'PREVIEW-BUILT %s\\n' "$RECEIPT" ;;
      *-serve-*) echo 'PREVIEW-OPEN https://example-preview.example/' ;;
      *) exit 93 ;;
    esac ;;
  delete)
    if [[ $2 == --raw ]]; then
      cat > "$STATE/delete-options.json"
      if [[ -n $REPLACEMENT_UID ]] &&
        [[ $(jq -r '.preconditions.uid' "$STATE/delete-options.json") != "$REPLACEMENT_UID" ]]; then
        echo 'Conflict: UID precondition failed' >&2
        exit 1
      fi
    fi ;;
  *) exit 94 ;;
esac
""")
        self.stand_in("tailscale", """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STATE/tailscale.calls"
""")

    def stand_in(self, name, source):
        path = self.work / name
        path.write_text(source)
        path.chmod(0o700)

    def run_wrapper(self, mode, omit=None, empty=None, managed_by=None, finish_job=None,
                    overrides=None, lookup=None, replacement_uid=""):
        env = {**self.env, **MODE_INPUTS[mode], **(overrides or {}), "REPLACEMENT_UID": replacement_uid}
        job = f"example-preview-{mode}-abcde"
        env["JOB"] = job
        if mode == "finish":
            job = finish_job or "example-preview-legacy-abcde"
        metadata = {
            "name": job, "namespace": env["PREVIEW_NAMESPACE"], "uid": JOB_UID,
            "annotations": {OWNERSHIP_KEY: OWNERSHIP_VALUE},
        }
        metadata.update(lookup or {})
        (self.work / "lookup.json").write_text(json.dumps({
            "apiVersion": "batch/v1", "kind": "Job", "metadata": metadata,
        }))
        if omit:
            env.pop(omit)
        if empty:
            env[empty] = ""
        if managed_by is not None:
            env["MANAGED_BY"] = managed_by
        args = {
            "build": [COMMIT, self.receipt],
            "serve": [self.receipt],
            "finish": [finish_job or "example-preview-legacy-abcde"],
        }[mode]
        return subprocess.run(["bash", HERE / "serve.sh", mode, *args], env=env, capture_output=True, text=True, timeout=15)

    def calls(self, tool):
        log = self.work / f"{tool}.calls"
        return log.read_text().splitlines() if log.exists() else []

    def test_required_inputs_refuse_before_kubectl(self):
        for mode, inputs in MODE_INPUTS.items():
            for name in inputs:
                for fault in ("omit", "empty"):
                    with self.subTest(mode=mode, input=name, fault=fault):
                        (self.work / "kube.calls").unlink(missing_ok=True)
                        result = self.run_wrapper(mode, **{fault: name})
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn(name, result.stderr)
                        self.assertEqual(self.calls("kube"), [])

    def check_job(self, mode, pod_kind):
        result = self.run_wrapper(mode)
        self.assertEqual(result.returncode, 0, result.stderr)
        manifest = (self.work / "created.yaml").read_text()
        self.assertEqual((self.work / "dry-run.yaml").read_text(), manifest)
        job = yaml.safe_load(manifest)
        meta = job["metadata"]
        labels = {"owner": "example-owner", "project": "example-project", "metadata.example/session": "example-session"}
        self.assertEqual(meta["namespace"], "example-runtime")
        self.assertEqual(meta["generateName"], f"example-preview-{mode}-")
        self.assertEqual(meta["labels"], labels)
        self.assertEqual(meta["annotations"], {
            OWNERSHIP_KEY: OWNERSHIP_VALUE,
            "metadata.example/session-title": "Example preview",
            "metadata.example/commit": COMMIT,
        })
        pod = job["spec"]["template"]
        self.assertEqual(pod["metadata"]["labels"], {**labels, "metadata.example/kind": pod_kind})
        self.assertEqual(pod["metadata"]["annotations"], {"metadata.example/session-title": "Example preview", "metadata.example/size-source": "placeholder"})
        calls = [call for call in self.calls("kube") if not call.startswith("config ")]
        submitted = f"example-preview-{mode}-abcde"
        self.assertTrue(calls[0].startswith("--context manager -n example-runtime create --dry-run=server "), calls)
        self.assertTrue(calls[1].startswith("--context manager -n example-runtime create -f "), calls)
        self.assertEqual(calls[2:], [
            f"--context worker -n example-runtime get job {submitted}",
            f"--context worker -n example-runtime get pods -l batch.kubernetes.io/job-name={submitted} --sort-by=.metadata.creationTimestamp -o jsonpath={{.items[-1:].metadata.name}}",
            "--context worker -n example-runtime get pod example-pod -o jsonpath={.status.phase}",
            "--context worker -n example-runtime logs -f pod/example-pod",
        ] + (self.cleanup_calls(submitted) if mode == "build" else []))
        return result.stdout, pod["spec"]["containers"][0]["env"]

    def test_build_renders_follows_and_deletes_in_profile_namespace(self):
        self.receipt.unlink()
        stdout, _ = self.check_job("build", "dispatch-preview-build")
        self.assertIn("PREVIEW-BUILT job=example-preview-build-abcde", stdout)
        self.assertEqual(json.loads(self.receipt.read_text()), ARCHIVE)
        self.check_delete_options()

    def test_build_cleanup_refuses_a_replacement_seen_before_delete(self):
        result = self.run_wrapper("build", lookup={"uid": REPLACEMENT_UID})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("UID", result.stderr)
        self.assertFalse((self.work / "delete-options.json").exists())

    def test_invalid_created_uid_refuses_before_following(self):
        result = self.run_wrapper("build", overrides={"JOB_UID": "not-a-uid"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("UID", result.stderr)
        self.assertFalse(any(" get " in call for call in self.calls("kube")))
        self.assertFalse((self.work / "delete-options.json").exists())

    def test_profile_cannot_write_over_the_preview_ownership_marker(self):
        result = self.run_wrapper("build", overrides={"PREVIEW_COMMIT_ANNOTATION": OWNERSHIP_KEY})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("reserved", result.stderr)
        self.assertEqual(self.calls("kube"), [])

    def test_unexpected_manager_refuses_before_create(self):
        result = self.run_wrapper("build", managed_by="somewhere.example/other")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("somewhere.example/other", result.stderr)
        self.assertTrue((self.work / "dry-run.yaml").exists())
        self.assertFalse((self.work / "created.yaml").exists())

    def test_serve_renders_follows_and_passes_tag_to_tailscale(self):
        stdout, container_env = self.check_job("serve", "dispatch-preview")
        self.assertIn("PREVIEW-READY job=example-preview-serve-abcde https://example-preview.example/", stdout)
        env = {entry["name"]: entry["value"] for entry in container_env}
        result = self.run_join(env)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn("--advertise-tags=tag:example-preview", self.calls("tailscale"))
        self.assertIn(f"--id-token=file:{self.work / 'token'}", self.calls("tailscale"))

    def run_join(self, env):
        return subprocess.run(
            ["bash", "-euo", "pipefail", "-c", '. "$1"; PREVIEW_DISPATCH_ISSUER=$2; tailnet_join', "join", HERE / "tailnet-join.sh", ISSUER],
            env={**self.env, **env, "PREVIEW_TAILNET_TOKEN": str(self.work / "token"), "LOGS": str(self.work), "TAILSCALE_SOCKET": str(self.work / "socket")},
            capture_output=True, text=True, timeout=15,
        )

    def test_join_refuses_a_missing_or_empty_tag(self):
        for env in ({}, {"PREVIEW_TAILSCALE_TAG": ""}):
            with self.subTest(env=env):
                result = self.run_join(env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("PREVIEW_TAILSCALE_TAG", result.stderr + result.stdout)
                self.assertEqual(self.calls("tailscale"), [])

    def cleanup_calls(self, job):
        return [
            f"--context manager -n example-runtime get job -o json -- {job}",
            f"--context manager delete --raw /apis/batch/v1/namespaces/example-runtime/jobs/{job} -f -",
        ]

    def check_delete_options(self):
        self.assertEqual(json.loads((self.work / "delete-options.json").read_text()), {
            "apiVersion": "v1",
            "kind": "DeleteOptions",
            "preconditions": {"uid": JOB_UID},
            "propagationPolicy": "Background",
        })

    def test_finish_uses_profile_prefix_and_namespace(self):
        result = self.run_wrapper("finish", finish_job="elsewhere-abcde")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls("kube"), [])
        result = self.run_wrapper("finish")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.calls("kube"), [
            "config current-context", *self.cleanup_calls("example-preview-legacy-abcde"),
        ])
        self.check_delete_options()

    def test_broad_prefix_cannot_delete_an_unmarked_job(self):
        result = self.run_wrapper("finish", finish_job="daily-database-backup",
                                  overrides={"PREVIEW_FINISH_JOB_PREFIX": "daily-"},
                                  lookup={"annotations": {}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("ownership", result.stderr)
        self.assertEqual(self.calls("kube"), [
            "config current-context",
            "--context manager -n example-runtime get job -o json -- daily-database-backup",
        ])

    def test_invalid_delete_inputs_refuse_before_kubectl(self):
        for field, value in (
            ("PREVIEW_NAMESPACE", "example/runtime"),
            ("PREVIEW_FINISH_JOB_PREFIX", "example-preview-*"),
            ("job", "example-preview-../backup"),
        ):
            with self.subTest(field=field):
                kwargs = {"finish_job": value} if field == "job" else {"overrides": {field: value}}
                result = self.run_wrapper("finish", **kwargs)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.calls("kube"), [])

    def test_finish_refuses_an_invalid_or_missing_uid(self):
        for uid in (None, "", "not-a-uid", JOB_UID + "\n"):
            with self.subTest(uid=uid):
                result = self.run_wrapper("finish", lookup={"uid": uid})
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("UID", result.stderr)
                self.assertFalse((self.work / "delete-options.json").exists())

    def test_finish_does_not_retry_without_precondition_on_conflict(self):
        result = self.run_wrapper("finish", replacement_uid=REPLACEMENT_UID)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Conflict: UID precondition failed", result.stderr)
        self.assertEqual(self.calls("kube"), [
            "config current-context", *self.cleanup_calls("example-preview-legacy-abcde"),
        ])
        self.check_delete_options()

    def test_finish_refuses_when_delete_options_cannot_be_serialized(self):
        self.env["REAL_JQ"] = shutil.which("jq")
        self.stand_in("jq", """#!/usr/bin/env bash
if [[ $1 == -nce ]]; then exit 95; fi
exec "$REAL_JQ" "$@"
""")
        result = self.run_wrapper("finish")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("UID-preconditioned deletion", result.stderr)
        self.assertFalse(any(" delete " in call for call in self.calls("kube")))


if __name__ == "__main__":
    unittest.main(verbosity=2)
