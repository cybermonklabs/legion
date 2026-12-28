import copy
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import yaml

import release_canary as canary

WORKFLOWS = Path(__file__).resolve().parents[1] / "workflows"
REPO = "example/legion"
CANDIDATE = "a" * 40
WORKFLOW_SHA = "b" * 40
OCI = b"reviewed OCI bytes"
MANIFEST = (
    b'{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",'
    b'"config":{},"layers":[{}]}'
)
OCI_SHA = hashlib.sha256(OCI).hexdigest()
DIGEST = "sha256:" + hashlib.sha256(MANIFEST).hexdigest()


def approval_fixture():
    base = "docker.io/library/golang@sha256:" + "1" * 64
    seed = {
        "v": 1, "repository": "theorem-labs/agent-infra", "workflow_sha": "c" * 40,
        "run_id": "52", "attempt": "3", "job": "seed-0", "job_name": "ci-route-x",
        "pod_name": "ci-route-x-abcde", "pod_uid": "11111111-2222-3333-4444-555555555555",
        "bucket": "example-preview", "object": "ci/out/52/seed-0/3/ci-route-x-abcde/outputs/runtime.tar.gz",
        "generation": "743", "size": "16384", "sha256": "2" * 64,
    }
    return {
        "source_run": 71, "source_attempt": 2, "source_head": "f" * 40,
        "source_workflow": ".github/workflows/build-canary.yaml", "source_job": 872, "source_job_name": "Build canary",
        "source_artifact": 175, "oci_sha256": OCI_SHA, "manifest_digest": DIGEST,
        "seed_workflow": "theorem-labs/agent-infra/.github/workflows/dispatch-canary-seed.yaml@refs/heads/main",
        "seed_job": 95, "seed_artifact": 814, "seed_artifact_sha256": "6" * 64,
        "seed": seed,
        "receipt": {
            "schema": 1, "head": CANDIDATE, "object": "gs://example-preview/" + seed["object"],
            "generation": "743", "sha256": "2" * 64, "runtime_root": "/work/runtime",
            "closure_manifest": ".preview/contents.sha256", "job": "ci-route-x", "pod": "ci-route-x-abcde",
            "pod_uid": seed["pod_uid"], "runtime_images": {"serve": base, "browser": "value to keep"},
            "native_binding": None, "opaque": ["also keep this field"],
        },
        "build": {
            "base_image": base, "archive_sha256": "2" * 64, "platform": "linux/amd64",
            "probe_path": "/opt/s7a/dispatch-command-worker-boundary.sh", "probe_sha256": "3" * 64,
            "client_path": "/opt/s7a/dispatch-client", "client_sha256": "4" * 64,
            "probe_head": "d" * 40, "client_head": "e" * 40, "target": "command-worker",
            "contents_manifest_sha256": "5" * 64,
        },
    }


class ReleaseCanaryTest(unittest.TestCase):
    def test_checked_seed_matches_the_full_receipt(self):
        approved = approval_fixture()
        self.assertEqual(canary.read_approval(json.dumps(approved), CANDIDATE), approved)
        cases = (
            ("seed", "generation", "744"), ("seed", "attempt", "2"), ("seed", "job", "other-0"),
            ("seed", "repository", "fork/agent-infra"), ("seed", "pod_uid", "another-uid"),
            ("seed", "sha256", "9" * 64), ("receipt", "head", "f" * 40),
            ("receipt", "runtime_images", {"serve": "docker.io/library/golang:latest"}),
            ("receipt", "command_worker_canary", {}), ("build", "archive_sha256", "9" * 64),
            ("build", "platform", "linux/arm64"), ("build", "probe_sha256", None),
            ("build", "client_sha256", None), ("build", "contents_manifest_sha256", None),
        )
        for group, field, value in cases:
            with self.subTest(field=field), self.assertRaises(ValueError):
                altered = copy.deepcopy(approved)
                altered[group][field] = value
                canary.read_approval(json.dumps(altered), CANDIDATE)
        with self.assertRaisesRegex(ValueError, "COMMAND_WORKER_CANARY_APPROVAL"):
            canary.read_approval("", CANDIDATE)
        with self.assertRaisesRegex(ValueError, "duplicate JSON key"):
            canary.read_approval('{"source_run":71,"source_run":72}', CANDIDATE)
        with self.assertRaisesRegex(ValueError, "invalid ci-route checked seed receipt"):
            canary.read_approval(json.dumps(approved | {
                "seed_workflow": "theorem-labs/agent-infra/.github/workflows/legion-worker.yaml@refs/heads/main",
            }), CANDIDATE)

    def test_only_successful_current_main_release_attempt_and_exact_artifact_are_admitted(self):
        approval = approval_fixture()
        event = {
            "id": 91, "run_attempt": 2, "event": "workflow_dispatch", "status": "completed",
            "conclusion": "success", "path": ".github/workflows/release.yaml", "head_branch": "main",
            "head_sha": WORKFLOW_SHA, "display_title": f"Command worker preview · {CANDIDATE}",
            "repository": {"full_name": REPO}, "head_repository": {"full_name": REPO},
        }
        job = {
            "id": 822, "name": "Stage command worker canary", "run_id": 91, "run_attempt": 2,
            "head_sha": WORKFLOW_SHA, "status": "completed", "conclusion": "success",
        }
        name = canary.release_artifact_name(approval, 91, 2)
        artifact = {"id": 510, "name": name, "expired": False, "size_in_bytes": len(OCI), "digest": "sha256:" + OCI_SHA}
        jobs = {"total_count": 1, "jobs": [job]}
        artifacts = {"total_count": 1, "artifacts": [artifact]}
        endpoints = {
            "runs/91": event,
            "runs/91/attempts/2/jobs?per_page=100": jobs,
            f"runs/91/artifacts?name={name}&per_page=100": artifacts,
        }
        with patch.object(canary, "github_json", side_effect=lambda repo, path: endpoints[path]):
            self.assertEqual(canary.admit_release(approval, REPO, event, CANDIDATE), (822, 510, name))
            with self.assertRaisesRegex(ValueError, "artifact ID"):
                canary.read_artifact(REPO, 91, name, OCI_SHA, expected_id=511)
            for field, replacement in (
                ("run_attempt", 3), ("path", ".github/workflows/other.yaml"), ("head_branch", "Main"),
                ("head_repository", {"full_name": "fork/legion"}), ("conclusion", "failure"),
                ("head_sha", "f" * 40), ("display_title", "Command worker preview · " + "f" * 40),
            ):
                with self.subTest(field=field), self.assertRaises(ValueError):
                    endpoints["runs/91"] = event | {field: replacement}
                    canary.admit_release(approval, REPO, event, CANDIDATE)
            endpoints["runs/91"] = event
            for field, replacement in (("run_attempt", 1), ("run_id", 90), ("conclusion", "skipped"), ("name", "other job")):
                with self.subTest(job=field), self.assertRaises(ValueError):
                    jobs["jobs"] = [job | {field: replacement}]
                    canary.admit_release(approval, REPO, event, CANDIDATE)
            jobs["jobs"] = [job]
            for replacements in ({"name": name.replace("-91-2-", "-91-1-")}, {"id": 0}, {"expired": True}, {"digest": "sha256:" + "0" * 64}):
                with self.subTest(artifact=replacements), self.assertRaises(ValueError):
                    artifacts["artifacts"] = [artifact | replacements]
                    canary.admit_release(approval, REPO, event, CANDIDATE)
            artifacts.update(total_count=2, artifacts=[artifact, artifact | {"id": 511}])
            with self.assertRaises(ValueError):
                canary.admit_release(approval, REPO, event, CANDIDATE)
        self.assertNotEqual(canary.release_artifact_name(approval, 91, 1), name)
        different = approval_fixture()
        different["seed"]["generation"] = different["receipt"]["generation"] = "744"
        self.assertNotEqual(canary.release_artifact_name(different, 91, 2), name)

    def test_independent_builder_and_seed_reads_bind_the_reviewed_handoff(self):
        approval = approval_fixture()
        seed_repo = "theorem-labs/agent-infra"
        seed_data = io.BytesIO()
        with zipfile.ZipFile(seed_data, "w") as archive:
            archive.writestr("checked-output-receipt.json", json.dumps(approval["seed"]))
        seed_bytes = seed_data.getvalue()
        approval["seed_artifact_sha256"] = hashlib.sha256(seed_bytes).hexdigest()
        endpoints = {}

        def install(repo, run, attempt, sha, path, job, name, artifact_id, artifact_name, artifact_sha):
            endpoints[repo, f"runs/{run}"] = {
                "id": run, "run_attempt": attempt, "head_sha": sha, "path": path, "head_branch": "main",
                "event": "workflow_dispatch", "status": "completed", "conclusion": "success",
                "repository": {"full_name": repo}, "head_repository": {"full_name": repo},
            }
            endpoints[repo, f"runs/{run}/attempts/{attempt}/jobs?per_page=100"] = {"total_count": 1, "jobs": [{
                "id": job, "name": name, "run_id": run, "run_attempt": attempt, "head_sha": sha,
                "status": "completed", "conclusion": "success",
            }]}
            endpoints[repo, f"runs/{run}/artifacts?name={artifact_name}&per_page=100"] = {
                "total_count": 1, "artifacts": [{
                    "id": artifact_id, "name": artifact_name, "size_in_bytes": 1200,
                    "digest": "sha256:" + artifact_sha, "expired": False,
                }],
            }

        install(REPO, 71, 2, "f" * 40, ".github/workflows/build-canary.yaml", 872, "Build canary", 175,
                "dispatch-command-worker-canary-71-2.tar", OCI_SHA)
        install(seed_repo, 52, 3, "c" * 40, ".github/workflows/dispatch-canary-seed.yaml", 95, "seed", 814,
                "ci-route-seed-0-3", approval["seed_artifact_sha256"])

        def download(command, *, stdout, **options):
            self.assertEqual(command, ["gh", "api", "repos/theorem-labs/agent-infra/actions/artifacts/814/zip"])
            stdout.write(seed_bytes)

        with (patch.object(canary, "github_json", side_effect=lambda repo, path: endpoints[repo, path]),
              patch.object(canary.subprocess, "run", side_effect=download)):
            self.assertEqual(canary.admit_source(REPO, approval), 175)
            canary.verify_seed(approval)
            for key, value in (("source_attempt", 1), ("source_head", "7" * 40),
                               ("source_workflow", ".github/workflows/elsewhere.yaml"), ("source_job", 873)):
                with self.subTest(field=key), self.assertRaises(ValueError):
                    canary.admit_source(REPO, approval | {key: value})
            different_seed = approval["seed"] | {"generation": "744", "sha256": "7" * 64}
            with self.assertRaisesRegex(ValueError, "differs from the action-checked receipt"):
                canary.verify_seed(approval | {"seed": different_seed})
            seed_bytes += b"changed after GitHub metadata was read"
            with self.assertRaisesRegex(ValueError, "downloaded seed artifact SHA-256 differs"):
                canary.verify_seed(approval)

    def test_missing_pin_or_wrong_destination_stops_before_source_artifact_lookup(self):
        env = {"GITHUB_REPOSITORY": REPO, "CANDIDATE": CANDIDATE}
        with patch.object(canary, "github_json") as lookup:
            with patch.dict(os.environ, env | {"APPROVED_CANARY_DESTINATION": "ghcr.io/example/legion/other"}, clear=True):
                with self.assertRaisesRegex(ValueError, "COMMAND_WORKER_CANARY_DESTINATION"):
                    canary.main("source")
            with patch.dict(os.environ, env | {"APPROVED_CANARY_DESTINATION": f"ghcr.io/{REPO}/envoy"}, clear=True):
                with self.assertRaisesRegex(ValueError, "COMMAND_WORKER_CANARY_APPROVAL"):
                    canary.main("source")
            lookup.assert_not_called()

    def test_archive_must_have_one_reviewed_manifest_and_no_linked_entries(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "candidate.tar"
            approval = approval_fixture()
            descriptor = {
                "digest": DIGEST, "mediaType": "application/vnd.oci.image.manifest.v1+json",
                "platform": {"os": "linux", "architecture": "amd64"},
            }

            def pack(manifests, *, linked=False):
                index = json.dumps({"schemaVersion": 2, "manifests": manifests}).encode()
                with tarfile.open(archive, "w") as bundle:
                    member = tarfile.TarInfo("index.json")
                    member.size = len(index)
                    bundle.addfile(member, io.BytesIO(index))
                    if linked:
                        link = tarfile.TarInfo("blobs/sha256/" + "0" * 64)
                        link.type = tarfile.SYMTYPE
                        link.linkname = "/etc/passwd"
                        bundle.addfile(link)
                return approval | {"oci_sha256": hashlib.sha256(archive.read_bytes()).hexdigest()}

            for manifests, linked in (
                ([descriptor, descriptor], False),
                ([descriptor | {"digest": "sha256:" + "0" * 64}], False),
                ([descriptor | {"platform": {"os": "linux", "architecture": "arm64"}}], False),
                ([descriptor], True),
            ):
                with self.subTest(manifests=manifests, linked=linked), self.assertRaises(ValueError):
                    canary.check_archive(archive, pack(manifests, linked=linked))
            approved = pack([descriptor])
            canary.check_archive(archive, approved)
            with archive.open("ab") as data:
                data.write(b"modified archive")
            with self.assertRaisesRegex(ValueError, "reviewed archive"):
                canary.check_archive(archive, approved)

    def test_writer_never_tags_and_only_emits_image_after_exact_registry_readback(self):
        workflow = yaml.safe_load((WORKFLOWS / "release-envoy-listener.yaml").read_text())
        steps = workflow["jobs"]["publish_test_images"]["steps"]
        [publish] = [step["run"] for step in steps if step.get("id") == "canary_publish"]
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            archive = work / "dispatch-command-worker-canary" / "preview.tar"
            archive.parent.mkdir()
            archive.write_bytes(OCI)
            output, calls = work / "output", work / "calls"
            output.touch()
            calls.touch()
            skopeo = work / "skopeo"
            skopeo.write_text('''#!/bin/bash
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2 $3" in
  'inspect --raw docker://'* ) cat "$REMOTE_MANIFEST" ;;
  'inspect --raw oci-archive:'* ) cat "$LOCAL_MANIFEST" ;;
  'inspect --config oci-archive:'* ) printf '{"os":"linux","architecture":"%s"}' "$ARCH" ;;
  'copy --all --preserve-digests') exit 0 ;;
  *) exit 50 ;;
esac
''')
            skopeo.chmod(0o755)
            # The writer may use Skopeo alone. A tag command, even one that would fail, is a test failure.
            docker = work / "docker"
            docker.write_text('#!/bin/bash\nprintf "docker %s\\n" "$*" >> "$CALLS"\nexit 51\n')
            docker.chmod(0o755)
            local, remote = work / "manifest", work / "remote"
            local.write_bytes(MANIFEST)
            remote.write_bytes(b"different registry manifest")
            env = {
                "PATH": f"{work}:{os.environ['PATH']}", "RUNNER_TEMP": str(work), "GITHUB_OUTPUT": str(output),
                "GITHUB_REPOSITORY": REPO, "CANARY_ARTIFACT_NAME": archive.name, "CANARY_ARCHIVE_SHA": OCI_SHA,
                "CANARY_DIGEST": DIGEST, "CANARY_PLATFORM": "linux/amd64", "BUILD_RUN": "91", "BUILD_ATTEMPT": "2",
                "CALLS": str(calls), "LOCAL_MANIFEST": str(local), "REMOTE_MANIFEST": str(remote), "ARCH": "amd64",
            }
            gh = work / "gh"
            gh.write_text('#!/bin/bash\nprintf \'{"run_attempt":2,"status":"completed","conclusion":"success"}\\n\'\n')
            gh.chmod(0o755)

            def invoke(**changes):
                calls.write_text("")
                output.write_text("")
                return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", publish], env=env | changes,
                                      text=True, capture_output=True, check=False)

            for changes in ({"CANARY_ARCHIVE_SHA": "0" * 64}, {"ARCH": "arm64"}, {"BUILD_ATTEMPT": "1"}):
                with self.subTest(changes=changes):
                    result = invoke(**changes)
                    self.assertNotEqual(result.returncode, 0, result)
                    self.assertNotIn("copy --", calls.read_text())
                    self.assertEqual(output.read_text(), "")
            self.assertNotEqual(invoke().returncode, 0)
            self.assertEqual(output.read_text(), "")
            remote.write_bytes(MANIFEST)
            result = invoke()
            self.assertEqual(result.returncode, 0, result)
            image = f"ghcr.io/example/legion/envoy@{DIGEST}"
            self.assertEqual(output.read_text(), f"image={image}\n")
            self.assertEqual(calls.read_text().splitlines(), [
                f"inspect --raw oci-archive:{archive}", f"inspect --config oci-archive:{archive}",
                f"copy --all --preserve-digests oci-archive:{archive} docker://{image}",
                f"inspect --raw docker://{image}",
            ])

    def test_receipt_adds_only_the_canary_and_requires_the_registry_digest(self):
        workflow = yaml.safe_load((WORKFLOWS / "release-envoy-listener.yaml").read_text())
        job = workflow["jobs"]["record_command_worker_canary"]
        [render] = [step["run"] for step in job["steps"] if "run" in step]
        approval = approval_fixture()
        original = approval["receipt"]
        image = f"ghcr.io/{REPO}/envoy@{DIGEST}"
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            env = os.environ | {
                "RUNNER_TEMP": directory, "GITHUB_REPOSITORY": REPO, "CANARY_IMAGE": image, "CANARY_DIGEST": DIGEST,
                "CANARY_RECEIPT": json.dumps(original), "CANARY_BUILD": json.dumps(approval["build"]),
                "CANARY_RESULT": json.dumps({"job": 822, "artifact": 510}),
            }
            for other in ("", f"ghcr.io/{REPO}/envoy:latest", f"ghcr.io/{REPO}/other@{DIGEST}"):
                result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", render], env=env | {"CANARY_IMAGE": other},
                                        capture_output=True, check=False)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((work / "published-receipt.json").exists())
            subprocess.run(["bash", "-e", "-o", "pipefail", "-c", render], env=env, check=True)
            receipt = json.loads((work / "published-receipt.json").read_text())
            self.assertEqual(receipt.pop("command_worker_canary"), {
                "image": image, "platform": "linux/amd64", "base_image": original["runtime_images"]["serve"],
                "archive_sha256": "2" * 64, "probe_path": "/opt/s7a/dispatch-command-worker-boundary.sh",
                "probe_sha256": "3" * 64, "client_path": "/opt/s7a/dispatch-client", "client_sha256": "4" * 64,
            })
            self.assertEqual(receipt, original)
            self.assertEqual(json.loads((work / "build-result.json").read_text()), {"job": 822, "artifact": 510})


if __name__ == "__main__":
    unittest.main()
