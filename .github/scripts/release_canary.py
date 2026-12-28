"""Validate the reviewed command-worker image handoff without registry credentials."""

import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tarfile
import tempfile
import zipfile

RELEASE_WORKFLOW = ".github/workflows/release.yaml"
SEED_REPOSITORY = "theorem-labs/agent-infra"
SEED_PATH = ".github/workflows/dispatch-canary-seed.yaml"
SEED_WORKFLOW = f"{SEED_REPOSITORY}/{SEED_PATH}@refs/heads/main"
SOURCE_ARTIFACT = "dispatch-command-worker-canary-{source_run}-{source_attempt}.tar"
JOB = "Stage command worker canary"
TITLE = "Command worker preview · "
PLATFORM = "linux/amd64"
PROBE_PATH = "/opt/s7a/dispatch-command-worker-boundary.sh"
CHECKSUM = r"[a-f0-9]{64}"
DIGEST = "sha256:" + CHECKSUM
COMMIT = r"[a-f0-9]{40}"
DECIMAL = r"[1-9][0-9]{0,19}"
KUBE_NAME = r"[a-z0-9][a-z0-9-]{0,62}"
CANARY_FIELDS = {
    "base_image", "archive_sha256", "platform", "probe_path", "probe_sha256", "client_path", "client_sha256",
}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def matches(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def action_id(value):
    return type(value) is int and 0 < value < 2**53


def json_object(pairs):
    result = dict(pairs)
    require(len(pairs) == len(result), "duplicate JSON key")
    return result


def decode(data):
    return json.loads(data, object_pairs_hook=json_object)


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False)


def read_approval(text, candidate):
    require(text, "missing COMMAND_WORKER_CANARY_APPROVAL: supply the reviewed archive handoff and checked seed receipt")
    approval = decode(text)
    require(isinstance(approval, dict) and approval.keys() == {
        "source_run", "source_attempt", "source_head", "source_workflow", "source_job", "source_job_name", "source_artifact",
        "oci_sha256", "manifest_digest", "seed_workflow", "seed_job", "seed_artifact", "seed_artifact_sha256",
        "seed", "receipt", "build",
    }, "invalid reviewed command-worker handoff")
    require(all(action_id(approval[key]) for key in ("source_run", "source_attempt", "source_job", "source_artifact"))
            and matches(COMMIT, approval["source_head"])
            and matches(r"\.github/workflows/[a-zA-Z0-9_.-]+\.ya?ml", approval["source_workflow"])
            and approval["source_workflow"] not in (RELEASE_WORKFLOW, ".github/workflows/release-envoy-listener.yaml")
            and isinstance(approval["source_job_name"], str) and approval["source_job_name"]
            and matches(CHECKSUM, approval["oci_sha256"]) and matches(DIGEST, approval["manifest_digest"]),
            "invalid source artifact identity or OCI digest")

    seed = approval["seed"]
    require(approval["seed_workflow"] == SEED_WORKFLOW and action_id(approval["seed_job"])
            and action_id(approval["seed_artifact"]) and matches(CHECKSUM, approval["seed_artifact_sha256"])
            and type(seed["v"]) is int and seed["v"] == 1 and seed["repository"] == SEED_REPOSITORY
            and matches(COMMIT, seed["workflow_sha"]) and seed["job"] == "seed-0"
            and all(matches(DECIMAL, seed[key]) for key in ("run_id", "attempt", "generation", "size"))
            and matches(r"ci-route-" + KUBE_NAME, seed["job_name"]) and matches(KUBE_NAME, seed["pod_name"])
            and seed["pod_name"].startswith(seed["job_name"] + "-")
            and matches(r"[a-zA-Z0-9-]{1,63}", seed["pod_uid"]) and matches(CHECKSUM, seed["sha256"])
            and matches(r"[a-z0-9][a-z0-9._-]+", seed["bucket"]), "invalid ci-route checked seed receipt")
    object_name = "ci/out/{run_id}/{job}/{attempt}/{pod_name}/outputs/runtime.tar.gz".format_map(seed)
    require(seed["object"] == object_name, "the seed object is outside the exact ci-route run, attempt and pod")

    receipt = approval["receipt"]
    expected = {
        "head": candidate, "object": f"gs://{seed['bucket']}/{object_name}", "generation": seed["generation"],
        "sha256": seed["sha256"], "job": seed["job_name"], "pod": seed["pod_name"], "pod_uid": seed["pod_uid"],
        "runtime_root": "/work/runtime", "closure_manifest": ".preview/contents.sha256",
    }
    require(matches(COMMIT, candidate) and type(receipt["schema"]) is int and receipt["schema"] == 1
            and "command_worker_canary" not in receipt and all(receipt.get(key) == value for key, value in expected.items()),
            "the full build receipt does not match the candidate and checked seed generation")
    base = receipt["runtime_images"]["serve"]
    require(matches(r"[a-z0-9][a-z0-9./_-]*(?::[0-9]+)?/[a-z0-9][a-z0-9./_-]*@" + DIGEST, base),
            "the seeded serve image must be pinned by digest")
    build = approval["build"]
    require(build.keys() == CANARY_FIELDS | {"probe_head", "client_head", "target", "contents_manifest_sha256"}
            and build["base_image"] == base and build["archive_sha256"] == seed["sha256"]
            and build["platform"] == PLATFORM and build["probe_path"] == PROBE_PATH
            and matches(r"/opt/s7a/[a-z0-9][a-z0-9_.-]*", build["client_path"]) and build["client_path"] != PROBE_PATH
            and all(matches(CHECKSUM, build[key]) for key in ("probe_sha256", "client_sha256", "contents_manifest_sha256"))
            and all(matches(COMMIT, build[key]) for key in ("probe_head", "client_head"))
            and matches(r"[a-zA-Z0-9_./:+-]+", build["target"]), "invalid reviewed proof or runtime manifest inputs")
    return approval


def build_binding(approval):
    # The builder knows these inputs before the image digest and artifact ID exist.
    fields = (
        "source_run", "source_attempt", "source_head", "source_workflow", "source_job", "source_job_name",
        "seed_workflow", "seed_job", "seed_artifact", "seed_artifact_sha256", "seed", "receipt", "build",
    )
    return hashlib.sha256(canonical({key: approval[key] for key in fields}).encode()).hexdigest()


def release_artifact_name(approval, run, attempt):
    pin = hashlib.sha256(canonical(approval).encode()).hexdigest()
    return f"dispatch-command-worker-canary-{run}-{attempt}-{pin}.tar"


def github_json(repo, endpoint):
    return decode(subprocess.check_output(["gh", "api", f"repos/{repo}/actions/{endpoint}"], timeout=30))


def read_artifact(repo, run, name, sha, expected_id=None):
    listing = github_json(repo, f"runs/{run}/artifacts?name={name}&per_page=100")
    require(listing["total_count"] == 1 and len(listing["artifacts"]) == 1,
            "expected exactly one named command-worker artifact in the run")
    artifact, = listing["artifacts"]
    identity = artifact["id"]
    require(action_id(identity) and (expected_id is None or identity == expected_id)
            and artifact["name"] == name and artifact["expired"] is False
            and artifact["digest"] == "sha256:" + sha
            and type(artifact["size_in_bytes"]) is int and artifact["size_in_bytes"] > 0,
            "artifact ID, name or checksum differs from the reviewed archive, or the artifact expired")
    return identity


def checked_job(repo, run, attempt, head, name):
    listing = github_json(repo, f"runs/{run}/attempts/{attempt}/jobs?per_page=100")
    require(listing["total_count"] == len(listing["jobs"]), "could not read every job in the attempt")
    successful = [job for job in listing["jobs"] if job["conclusion"] == "success"]
    require(len(successful) == 1, "the dispatch must have exactly one successful job")
    job, = successful
    require(action_id(job["id"]) and job.get("run_attempt", attempt) == attempt
            and all(job.get(key) == value for key, value in {
                "name": name, "run_id": run, "head_sha": head, "status": "completed",
            }.items()), "the attempt does not contain the exact successful job")
    return job["id"]


def check_dispatch_job(repo, run, attempt, workflow, head, job_id, job_name):
    detail = github_json(repo, f"runs/{run}")
    require(all(detail.get(key) == value for key, value in {
        "id": run, "run_attempt": attempt, "head_sha": head, "path": workflow, "head_branch": "main",
        "event": "workflow_dispatch", "status": "completed", "conclusion": "success",
    }.items()) and detail["repository"]["full_name"] == repo and detail["head_repository"]["full_name"] == repo,
        "the handoff does not come from the exact current successful main workflow dispatch")
    require(checked_job(repo, run, attempt, head, job_name) == job_id, "wrong job ID in the reviewed handoff")


def admit_source(repo, approval):
    check_dispatch_job(repo, approval["source_run"], approval["source_attempt"], approval["source_workflow"],
                       approval["source_head"], approval["source_job"], approval["source_job_name"])
    return read_artifact(repo, approval["source_run"], SOURCE_ARTIFACT.format_map(approval),
                         approval["oci_sha256"], expected_id=approval["source_artifact"])


def read_checked_seed(artifact, digest):
    endpoint = f"repos/{SEED_REPOSITORY}/actions/artifacts/{artifact}/zip"
    with tempfile.TemporaryFile() as archive:
        subprocess.run(["gh", "api", endpoint], stdout=archive, check=True, timeout=120)
        archive.seek(0)
        require(hashlib.file_digest(archive, "sha256").hexdigest() == digest,
                "the downloaded seed artifact SHA-256 differs from the reviewed artifact")
        with zipfile.ZipFile(archive) as bundle:
            entries = [entry for entry in bundle.infolist() if entry.filename == "checked-output-receipt.json"]
            require(len(entries) == 1, "the seed artifact must contain one checked-output-receipt.json")
            receipt, = entries
            require(0 < receipt.file_size <= 65536 and stat.S_IFMT(receipt.external_attr >> 16) in (0, stat.S_IFREG),
                    "the checked output receipt must be a regular file of at most 64 KiB")
            return decode(bundle.read(receipt))


def verify_seed(approval):
    seed = approval["seed"]
    run, attempt = int(seed["run_id"]), int(seed["attempt"])
    try:
        check_dispatch_job(SEED_REPOSITORY, run, attempt, SEED_PATH, seed["workflow_sha"], approval["seed_job"], "seed")
        artifact = read_artifact(SEED_REPOSITORY, run, f"ci-route-seed-0-{attempt}", approval["seed_artifact_sha256"],
                                 expected_id=approval["seed_artifact"])
        checked = read_checked_seed(artifact, approval["seed_artifact_sha256"])
    except (OSError, subprocess.SubprocessError) as error:
        raise ValueError("the existing Actions reader could not retrieve the exact checked seed invocation and receipt") from error
    require(canonical(checked) == canonical(seed), "the approved seed differs from the action-checked receipt")


def admit_release(approval, repo, event, candidate):
    run, attempt, commit = (event[key] for key in ("id", "run_attempt", "head_sha"))
    require(action_id(run) and action_id(attempt) and matches(COMMIT, commit), "invalid release run, attempt or workflow commit")
    expected = {
        "id": run, "run_attempt": attempt, "head_sha": commit, "path": RELEASE_WORKFLOW, "head_branch": "main",
        "event": "workflow_dispatch", "status": "completed", "conclusion": "success", "display_title": TITLE + candidate,
    }
    current = github_json(repo, f"runs/{run}")
    require(all(all(row.get(key) == value for key, value in expected.items())
                and row["repository"]["full_name"] == repo and row["head_repository"]["full_name"] == repo
                for row in (event, current)), "not the current successful same-repository main release dispatch for the candidate")
    job = checked_job(repo, run, attempt, commit, JOB)
    name = release_artifact_name(approval, run, attempt)
    artifact = read_artifact(repo, run, name, approval["oci_sha256"])
    logs = subprocess.check_output(["gh", "api", f"repos/{repo}/actions/jobs/{job}/logs"], timeout=30)
    uploads = re.findall(rb"(?:^|[ \t])COMMAND-WORKER-RELEASE-ARTIFACT ([0-9]+) ([a-f0-9]{64})\r?$", logs, re.M)
    require(uploads == [(str(artifact).encode(), approval["oci_sha256"].encode())],
            "the exact release job did not record this artifact ID and SHA-256")
    return job, artifact, name


def check_archive(archive, approval):
    require(archive.is_file() and not archive.is_symlink(), "the reviewed raw OCI archive was not downloaded")
    with archive.open("rb") as data:
        require(hashlib.file_digest(data, "sha256").hexdigest() == approval["oci_sha256"],
                "received OCI bytes do not match the reviewed archive")
    # Check the outer layout without unpacking or running the image.
    with tarfile.open(archive, mode="r:") as bundle:
        members = {}
        for member in bundle:
            name = member.name.removeprefix("./")
            require(name not in members and (
                (member.isdir() and name in ("", ".", "blobs", "blobs/sha256"))
                or (member.isreg() and not member.issparse()
                    and (name in ("index.json", "oci-layout") or matches("blobs/sha256/" + CHECKSUM, name)))
            ), "unexpected, duplicate or linked entry in the OCI layout")
            members[name] = member
        member = members.get("index.json")
        require(member and 0 < member.size <= 1024 * 1024, "missing or oversized OCI index")
        with bundle.extractfile(member) as entry:
            index = decode(entry.read())
    manifests = index["manifests"]
    require(index["schemaVersion"] == 2 and len(manifests) == 1, "expected one image in the OCI index")
    manifest, = manifests
    require(manifest["digest"] == approval["manifest_digest"]
            and manifest["mediaType"] == "application/vnd.oci.image.manifest.v1+json"
            and not ({"urls", "data", "artifactType"} & manifest.keys()), "OCI index names a different manifest")
    if "platform" in manifest:
        platform = manifest["platform"]
        require(f"{platform['os']}/{platform['architecture']}" == approval["build"]["platform"],
                "OCI index platform differs from the reviewed platform")


def outputs(**values):
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        for key, value in values.items():
            print(f"{key}={value if isinstance(value, str) else canonical(value)}", file=output)


def main(command):
    repo = os.environ["GITHUB_REPOSITORY"]
    require(os.environ.get("APPROVED_CANARY_DESTINATION") == f"ghcr.io/{repo}/envoy",
            "COMMAND_WORKER_CANARY_DESTINATION must approve the existing Envoy package by repository name")
    approval = read_approval(os.environ.get("CANARY_APPROVAL"), os.environ["CANDIDATE"])
    if command in ("source", "stage"):
        require(os.environ["GITHUB_EVENT_NAME"] == "workflow_dispatch" and os.environ["GITHUB_REF"] == "refs/heads/main"
                and os.environ["GITHUB_WORKFLOW_REF"] == f"{repo}/{RELEASE_WORKFLOW}@refs/heads/main",
                "dispatch Release Packages from main to stage one reviewed command-worker image")
        if command == "source":
            outputs(run=approval["source_run"], artifact=admit_source(repo, approval))
        else:
            work = Path(os.environ["RUNNER_TEMP"]) / "command-worker-handoff"
            archive = work / SOURCE_ARTIFACT.format_map(approval)
            check_archive(archive, approval)
            name = release_artifact_name(approval, int(os.environ["GITHUB_RUN_ID"]), int(os.environ["GITHUB_RUN_ATTEMPT"]))
            target = work / name
            archive.rename(target)
            outputs(path=str(target))
    elif command == "admit":
        event = decode(Path(os.environ["GITHUB_EVENT_PATH"]).read_bytes())["workflow_run"]
        job, artifact, name = admit_release(approval, repo, event, os.environ["CANDIDATE"])
        admit_source(repo, approval)
        verify_seed(approval)
        binding = build_binding(approval)
        outputs(artifact=artifact, name=name, oci_sha256=approval["oci_sha256"], digest=approval["manifest_digest"],
                platform=approval["build"]["platform"], binding=binding, candidate=approval["receipt"]["head"],
                source_run=approval["source_run"], source_attempt=approval["source_attempt"],
                seed_run=approval["seed"]["run_id"], seed_attempt=approval["seed"]["attempt"],
                receipt=approval["receipt"], build=approval["build"], result={
                    "candidate": approval["receipt"]["head"], "workflow": RELEASE_WORKFLOW, "workflow_sha": event["head_sha"],
                    "run": event["id"], "attempt": event["run_attempt"], "job": job, "artifact": artifact,
                    "artifact_sha256": approval["oci_sha256"], "manifest_digest": approval["manifest_digest"],
                    "build_binding_sha256": binding,
                    "source": {key: value for key, value in approval.items() if key.startswith("source_")},
                    "seed_workflow": approval["seed_workflow"], "seed_job": approval["seed_job"],
                    "seed_artifact": approval["seed_artifact"], "seed_artifact_sha256": approval["seed_artifact_sha256"],
                    "seed": approval["seed"], "build": approval["build"],
                })
    else:
        raise ValueError("unknown command-worker handoff step")


if __name__ == "__main__":
    try:
        main(sys.argv[1])
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError,
            tarfile.TarError, zipfile.BadZipFile) as error:
        sys.exit(f"Command-worker preview refused: {error}")
