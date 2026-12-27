#!/usr/bin/env python3
import base64
import json
import os
from pathlib import Path
import re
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
SERVE_JOB = "example-preview-serve-abcde"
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
PLACEMENT = {"PREVIEW_COMPUTE_LABEL": "scheduling.example/class", "PREVIEW_STORAGE_CLASS": "example-work"}
MODE_INPUTS = {
    "build": {**METADATA, **PLACEMENT, "PREVIEW_BUILD_JOB_PREFIX": "example-preview-build-",
              "PREVIEW_BUILD_CLASS": "example-build", "PREVIEW_BUILD_RUNTIME": "example-sandbox"},
    "serve": {**METADATA, **PLACEMENT, "PREVIEW_SERVE_JOB_PREFIX": "example-preview-serve-", "PREVIEW_TAILSCALE_TAG": "tag:example-preview",
              "PREVIEW_SERVE_CLASS": "example-serve"},
    "finish": {"PREVIEW_NAMESPACE": "example-runtime", "PREVIEW_FINISH_JOB_PREFIX": "example-preview-"},
}


class PreviewWrapperTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR"))
        self.addCleanup(scratch.cleanup)
        self.work = Path(scratch.name)
        self.ownership_state = self.work / "state/legion/dispatch-preview"
        self.ownership_state.mkdir(mode=0o700, parents=True)
        self.receipt = self.work / "build.json"
        self.receipt.write_text(json.dumps(ARCHIVE))
        payload = base64.urlsafe_b64encode(json.dumps({"iss": ISSUER}).encode()).decode().rstrip("=")
        (self.work / "token").write_text(f"stand-in.{payload}.unused\n")
        self.env = {
            "PATH": f"{self.work}:{os.environ['PATH']}",
            "TMPDIR": scratch.name,
            "KUBECONFIG": str(self.work / "unused-kubeconfig"),
            "XDG_STATE_HOME": str(self.work / "state"),
            "PYTHONPATH": os.environ.get("PYTHONPATH", ""),
            "PYTHONDONTWRITEBYTECODE": "1",
            "STATE": scratch.name,
            "OMP_SESSION_ID": "example-session",
            "PREVIEW_TITLE": "Example preview",
            "PREVIEW_HOSTNAME": "example-preview",
            "PREVIEW_BUCKET": "example-preview-bucket",
            "PREVIEW_ARCHIVE_PREFIX": "run",
            "PREVIEW_SERVICE_ACCOUNT": "example-service-account",
            "PREVIEW_TAILNET_TOKEN_AUDIENCE": "https://identity.example/preview",
            "PREVIEW_TAILSCALE_CLIENT_IDS": json.dumps({ISSUER: "example-client"}),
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
      return-job create
    fi ;;
  get)
    case $2 in
      job)
        if [[ ${3:-} == -o ]]; then return-job lookup; fi ;;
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
        self.stand_in("return-job", """#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys
import yaml

state = Path(os.environ["STATE"])
if sys.argv[1] == "create":
    obj = yaml.safe_load((state / "created.yaml").read_text())
    obj["metadata"].update(name=os.environ["JOB"], uid=os.environ["JOB_UID"])
else:
    obj = json.loads((state / "lookup.json").read_text())
    if os.environ["USE_CREATED_TOKEN"] and (state / "created.yaml").is_file():
        annotations = yaml.safe_load((state / "created.yaml").read_text())["metadata"]["annotations"]
        obj["metadata"]["annotations"] = annotations
print(json.dumps(obj))
""")
        self.stand_in("tailscale", """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STATE/tailscale.calls"
""")

    def stand_in(self, name, source):
        path = self.work / name
        path.write_text(source)
        path.chmod(0o700)

    def run_wrapper(self, mode, omit=None, empty=None, managed_by=None, finish_job=None,
                    overrides=None, lookup=None, replacement_uid="", run_id="c" * 64):
        env = {**self.env, **MODE_INPUTS[mode], **(overrides or {}), "REPLACEMENT_UID": replacement_uid}
        env["USE_CREATED_TOKEN"] = "" if "annotations" in (lookup or {}) else "1"
        job = env.get("JOB", f"example-preview-{mode}-abcde")
        env["JOB"] = job
        if mode == "finish":
            job = finish_job or SERVE_JOB
        metadata = {
            "name": job, "namespace": env["PREVIEW_NAMESPACE"], "uid": JOB_UID,
            "annotations": {OWNERSHIP_KEY: "a" * 64},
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
            "finish": [job] if run_id is None else [job, run_id],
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
        token = meta["annotations"][OWNERSHIP_KEY]
        self.assertRegex(token, r"\A[0-9a-f]{64}\Z")
        self.assertNotIn(token, result.stdout + result.stderr)
        self.assertEqual(meta["annotations"], {
            OWNERSHIP_KEY: token,
            "metadata.example/session-title": "Example preview",
            "metadata.example/commit": COMMIT,
        })
        pod = job["spec"]["template"]
        self.assertEqual(pod["metadata"]["labels"], {**labels, "metadata.example/kind": pod_kind})
        self.assertEqual(pod["metadata"]["annotations"], {"metadata.example/session-title": "Example preview", "metadata.example/size-source": "placeholder"})
        spec = pod["spec"]
        inputs = MODE_INPUTS[mode]
        selector_value = inputs["PREVIEW_BUILD_CLASS" if mode == "build" else "PREVIEW_SERVE_CLASS"]
        self.assertEqual(spec["nodeSelector"], {inputs["PREVIEW_COMPUTE_LABEL"]: selector_value})
        self.assertEqual(spec.get("runtimeClassName"), inputs.get("PREVIEW_BUILD_RUNTIME"))
        claims = [volume["ephemeral"]["volumeClaimTemplate"]["spec"]["storageClassName"]
                  for volume in spec["volumes"] if "ephemeral" in volume]
        self.assertEqual(claims, [inputs["PREVIEW_STORAGE_CLASS"]])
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
        self.assertEqual(list(self.ownership_state.iterdir()), [])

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
        self.assertIn("--client-id=example-client?ephemeral=true&preauthorized=true", self.calls("tailscale"))

    def run_join(self, env):
        return subprocess.run(
            ["bash", "-euo", "pipefail", "-c", '. "$1"; tailnet_join', "join", HERE / "tailnet-join.sh"],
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

    def test_join_uses_the_client_of_the_tokens_issuer(self):
        # The token's issuer is listed second, so a join that took the first entry would fail here.
        clients = {"https://other.example/issuer": "example-other-client", ISSUER: "example-client"}
        result = self.run_join({"PREVIEW_TAILSCALE_TAG": "tag:example-preview", "PREVIEW_TAILSCALE_CLIENT_IDS": json.dumps(clients)})
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn("--client-id=example-client?ephemeral=true&preauthorized=true", self.calls("tailscale"))

    def test_join_refuses_a_token_issuer_missing_from_the_map(self):
        clients = {"https://other.example/issuer": "example-other-client"}
        result = self.run_join({"PREVIEW_TAILSCALE_TAG": "tag:example-preview", "PREVIEW_TAILSCALE_CLIENT_IDS": json.dumps(clients)})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"step=issuer: the token's issuer \"{ISSUER}\" is not configured", result.stdout)
        self.assertEqual(self.calls("tailscale"), [])

    def test_join_refuses_a_missing_or_malformed_client_map(self):
        for clients in ("", "not json", "[]", "{}", json.dumps({ISSUER: ""}), json.dumps({ISSUER: "bad client"}), json.dumps({ISSUER: 7})):
            with self.subTest(clients=clients):
                result = self.run_join({"PREVIEW_TAILSCALE_TAG": "tag:example-preview", "PREVIEW_TAILSCALE_CLIENT_IDS": clients})
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("step=client-id", result.stdout)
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

    def start_serving(self, uid=JOB_UID, job=SERVE_JOB, session="example-session"):
        result = self.run_wrapper("serve", overrides={
            "JOB_UID": uid, "JOB": job, "OMP_SESSION_ID": session,
            "PREVIEW_SERVE_JOB_PREFIX": job.removesuffix("abcde"),
        })
        self.assertEqual(result.returncode, 0, result.stderr)
        (self.work / "kube.calls").unlink()
        match = re.search(r"^PREVIEW-READY .* run-id=([0-9a-f]{64})$", result.stdout, re.M)
        self.assertIsNotNone(match, result.stdout)
        run_id = match.group(1)
        record = self.ownership_state / f"{run_id}.json"
        self.assertEqual(record.stat().st_mode & 0o777, 0o600)
        saved = json.loads(record.read_text())
        manifest = (self.work / "created.yaml").read_text()
        token = yaml.safe_load(manifest)["metadata"]["annotations"][OWNERSHIP_KEY]
        self.assertNotIn(run_id, manifest)
        self.assertEqual(saved, {
            "name": job, "namespace": "example-runtime", "context": "manager", "uid": uid,
            "token": token, "run_id": run_id,
        })
        return record, token

    def test_finish_uses_profile_prefix_and_namespace(self):
        result = self.run_wrapper("finish", finish_job="elsewhere-abcde")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls("kube"), [])
        record, _ = self.start_serving()
        result = self.run_wrapper("finish", run_id=record.stem)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.calls("kube"), [
            "config current-context", *self.cleanup_calls(SERVE_JOB),
        ])
        self.check_delete_options()
        self.assertFalse(record.exists())

    def test_finish_rejects_another_runs_job_in_shared_state(self):
        first, _ = self.start_serving(session="run-a")
        second_job = "example-preview-serve-b-abcde"
        second, annotation = self.start_serving(REPLACEMENT_UID, second_job, "run-b")
        self.assertNotEqual(first.stem, second.stem)
        from_a = {"finish_job": second_job, "overrides": {"OMP_SESSION_ID": "run-a"},
                  "lookup": {"uid": REPLACEMENT_UID}}
        for wrong_id in (first.stem, annotation, REPLACEMENT_UID):
            with self.subTest(using_launch_id=wrong_id == first.stem):
                result = self.run_wrapper("finish", run_id=wrong_id, **from_a)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((self.work / "delete-options.json").exists())
                self.assertTrue(first.is_file())
                self.assertTrue(second.is_file())
        result = self.run_wrapper("finish", finish_job=second_job, run_id=second.stem,
                                  overrides={"OMP_SESSION_ID": "run-b"}, lookup={"uid": REPLACEMENT_UID})
        self.assertEqual(result.returncode, 0, result.stderr)
        options = json.loads((self.work / "delete-options.json").read_text())
        self.assertEqual(options["preconditions"], {"uid": REPLACEMENT_UID})
        self.assertEqual(sum(" delete " in call for call in self.calls("kube")), 1)
        self.assertTrue(first.is_file())
        self.assertFalse(second.exists())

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

    def test_hand_set_and_cronjob_inherited_tokens_cannot_authorize_deletion(self):
        record, copied = self.start_serving()
        for token in ("v1", copied):
            for inherited in (False, True):
                with self.subTest(legacy=token == "v1", inherited=inherited):
                    metadata = {"uid": REPLACEMENT_UID, "annotations": {OWNERSHIP_KEY: token}}
                    if inherited:
                        metadata["ownerReferences"] = [{"kind": "CronJob", "name": "daily-database"}]
                    result = self.run_wrapper("finish", finish_job="daily-database-backup",
                                              overrides={"PREVIEW_FINISH_JOB_PREFIX": "daily-"},
                                              lookup=metadata, run_id=record.stem)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("ownership", result.stderr)
                    self.assertFalse((self.work / "delete-options.json").exists())
                    self.assertTrue(record.is_file())

    def test_stale_and_other_preview_tokens_do_not_match_the_record(self):
        consumed, stale = self.start_serving()
        result = self.run_wrapper("finish", run_id=consumed.stem)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(consumed.exists())
        (self.work / "delete-options.json").unlink()
        record, minted = self.start_serving(REPLACEMENT_UID)
        other_uid = "3c333333-3333-4333-8333-333333333333"
        other_record, other = self.start_serving(other_uid)
        self.assertEqual(len({stale, minted, other}), 3)
        for token in (stale, other):
            with self.subTest(other_run=token == other):
                result = self.run_wrapper("finish", lookup={
                    "uid": REPLACEMENT_UID, "annotations": {OWNERSHIP_KEY: token},
                }, run_id=record.stem)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("does not match", result.stderr)
                self.assertFalse((self.work / "delete-options.json").exists())
                self.assertTrue(record.is_file())
                self.assertTrue(other_record.is_file())

    def test_run_id_cannot_equal_the_job_annotation_token(self):
        self.stand_in("od", "#!/usr/bin/env bash\nprintf '%064d\\n' 1\n")
        result = self.run_wrapper("serve")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("run ID must differ", result.stderr)
        self.assertFalse(any(" create " in call for call in self.calls("kube")))

    def test_cannot_follow_if_the_job_record_cannot_be_created(self):
        self.stand_in("od", """#!/usr/bin/env bash
if [[ -f "$STATE/entropy-called" ]]; then
  printf '%064d\\n' 2
else
  : > "$STATE/entropy-called"
  printf '%064d\\n' 1
fi
""")
        record = self.ownership_state / f"{1:064d}.json"
        record.write_text("existing record\n")
        result = self.run_wrapper("serve")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("could not record ownership", result.stderr)
        self.assertEqual(record.read_text(), "existing record\n")
        self.assertFalse(any(" get " in call or " delete " in call for call in self.calls("kube")))

    def test_finish_refuses_untrusted_state_or_record(self):
        record, _ = self.start_serving()
        self.ownership_state.chmod(0o770)
        result = self.run_wrapper("finish", run_id=record.stem)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("writable by other accounts", result.stderr)
        self.assertEqual(self.calls("kube"), [])
        self.ownership_state.chmod(0o700)
        saved = record.read_bytes()
        record.unlink()
        record.symlink_to(self.work / "absent")
        result = self.run_wrapper("finish", run_id=record.stem)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no private preview ownership record", result.stderr)
        record.unlink()
        record.write_bytes(saved)
        record.chmod(0o640)
        result = self.run_wrapper("finish", run_id=record.stem)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no private preview ownership record", result.stderr)
        self.assertFalse((self.work / "delete-options.json").exists())

    def test_invalid_delete_inputs_refuse_before_kubectl(self):
        for field, value in (
            ("PREVIEW_NAMESPACE", "example/runtime"),
            ("PREVIEW_FINISH_JOB_PREFIX", "example-preview-*"),
            ("job", "example-preview-../backup"),
            ("run_id", "../preview-record"),
            ("run_id", None),
        ):
            with self.subTest(field=field):
                if field == "job":
                    kwargs = {"finish_job": value}
                elif field == "run_id":
                    kwargs = {"run_id": value}
                else:
                    kwargs = {"overrides": {field: value}}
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
        record, _ = self.start_serving()
        result = self.run_wrapper("finish", run_id=record.stem, replacement_uid=REPLACEMENT_UID)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Conflict: UID precondition failed", result.stderr)
        self.assertEqual(self.calls("kube"), [
            "config current-context", *self.cleanup_calls(SERVE_JOB),
        ])
        self.check_delete_options()
        self.assertTrue(record.is_file())

    def test_finish_refuses_when_delete_options_cannot_be_serialized(self):
        record, _ = self.start_serving()
        self.env["REAL_JQ"] = shutil.which("jq")
        self.stand_in("jq", """#!/usr/bin/env bash
if [[ $1 == -nce ]]; then exit 95; fi
exec "$REAL_JQ" "$@"
""")
        result = self.run_wrapper("finish", run_id=record.stem)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("UID-preconditioned deletion", result.stderr)
        self.assertFalse(any(" delete " in call for call in self.calls("kube")))
        self.assertTrue(record.is_file())


if __name__ == "__main__":
    unittest.main(verbosity=2)
