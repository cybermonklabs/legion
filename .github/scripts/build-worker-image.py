#!/usr/bin/env python3
"""Build the worker image target, or prove a staged NATS source in its final runtime binaries.

usage: build-worker-image.py --file DOCKERFILE

With NATS_IMAGE_SOURCE_JSON empty or unset, this execs the target's build unchanged. Otherwise it
stages the candidate, builds and loads the candidate image, and inspects its runtime binaries.
"""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


BUILD_ARGS = (
    "LEGION_REVISION",
    "LEGION_CONTRACT_ORDER",
    "PI_LEGION_VERSION",
    "PI_ENVOY_VERSION",
)
# The final runtime COPY destinations of worker.Dockerfile's three checkout-built Go programs.
BINARIES = (
    "/opt/legion/bin/legion",
    "/opt/legion/bin/agent-secrets",
    "/opt/legion/bin/legion-carry",
)


class ProofFailure(Exception):
    def __init__(self, message, exit_code=1):
        super().__init__(message)
        self.exit_code = exit_code


def build_command(dockerfile):
    command = [
        "docker", "buildx", "build",
        "--file", dockerfile,
        "--platform", "linux/amd64",
        "--provenance=false",
    ]
    for argument in BUILD_ARGS:
        command.extend(("--build-arg", argument))
    return command


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def run_logged(command, log):
    log.parent.mkdir(parents=True, exist_ok=True)
    with log.open("wb") as output:
        with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT) as process:
            for line in process.stdout:
                output.write(line)
                sys.stdout.buffer.write(line)
                sys.stdout.buffer.flush()
            return process.wait()


def source_proof(candidate, dockerfile):
    root = Path.cwd()
    helper = root / ".github/scripts/nats-image-source.py"
    out = Path(os.environ["TEST_UNDECLARED_OUTPUTS_DIR"]).resolve()
    out.mkdir(parents=True, exist_ok=True)
    temp_root = os.environ.get("TMPDIR") or os.environ["TEST_TMPDIR"]
    write_json(out / "build-inputs.json", {
        "candidate_json_sha256": hashlib.sha256(candidate.encode()).hexdigest(),
        "dockerfile": dockerfile,
        "dockerfile_sha256": hashlib.sha256((root / dockerfile).read_bytes()).hexdigest(),
        "platform": "linux/amd64",
        "build_arguments": {name: os.environ.get(name, "") for name in BUILD_ARGS},
        "binaries": BINARIES,
    })
    os.environ["BUILDX_METADATA_PROVENANCE"] = "disabled"
    os.environ["DOCKER_BUILD_SUMMARY"] = "false"
    image = None
    receipt = {"status": "error", "binaries": BINARIES}
    result = 1
    with tempfile.TemporaryDirectory(prefix="worker-image-source-", dir=temp_root) as scratch:
        scratch = Path(scratch)
        context = scratch / "context"
        evidence = out / "candidate"
        try:
            status = run_logged([
                sys.executable, str(helper), "stage",
                "--candidate-json", candidate,
                "--source", str(root),
                "--dest", str(context),
                "--out", str(out / "stage"),
            ], out / "stage.log")
            if status:
                raise ProofFailure("candidate staging failed", status)
            evidence.mkdir()
            tag = f"legion-worker-source:{scratch.name}"
            image_id_file = evidence / "image.id"
            command = build_command(str(context / dockerfile)) + [
                "--load", "--tag", tag,
                "--iidfile", str(image_id_file),
                "--metadata-file", str(evidence / "build-metadata.json"),
                str(context),
            ]
            write_json(evidence / "build-command.json", command)
            image = tag
            status = run_logged(command, evidence / "build.log")
            if status:
                raise ProofFailure(f"candidate worker image build failed (exit {status})")
            receipt["image"] = {"tag": tag, "id": image_id_file.read_text(encoding="utf-8").strip()}
            inspect = [
                sys.executable, str(helper), "inspect",
                "--candidate-json", candidate,
                "--image", receipt["image"]["id"],
                "--out", str(evidence / "inspect"),
            ]
            for binary in BINARIES:
                inspect.extend(("--binary", binary))
            inspect.extend(("--require-sdk", BINARIES[0], "--no-sdk", BINARIES[2]))
            status = run_logged(inspect, evidence / "inspector.log")
            (evidence / "inspector.exit").write_text(f"{status}\n", encoding="utf-8")
            receipt["inspector_exit"] = status
            if status:
                raise ProofFailure("candidate worker image source inspection failed", status)
            receipt["status"] = "success"
            result = 0
        except Exception as error:
            result = error.exit_code if isinstance(error, ProofFailure) else 1
            receipt["error"] = f"{type(error).__name__}: {error}"
            print(f"worker-image-source: {receipt['error']}", file=sys.stderr)
        finally:
            if image is not None:
                try:
                    status = run_logged(["docker", "image", "rm", image], out / "cleanup.log")
                except OSError as error:
                    status = 1
                    print(f"worker-image-source: image cleanup failed: {error}", file=sys.stderr)
                receipt["cleanup"] = {"image": image, "exit_code": status}
                if status and result == 0:
                    result = 1
                    receipt["status"] = "error"
                    receipt["error"] = "worker image cleanup failed"
            receipt["exit_code"] = result
            write_json(out / "proof.json", receipt)
    return result


def main():
    if len(sys.argv) != 3 or sys.argv[1] != "--file":
        print("usage: build-worker-image.py --file DOCKERFILE", file=sys.stderr)
        return 64
    dockerfile = sys.argv[2]
    candidate = os.environ.get("NATS_IMAGE_SOURCE_JSON", "")
    if not candidate:
        command = build_command(dockerfile) + ["."]
        os.execvp(command[0], command)
    return source_proof(candidate, dockerfile)


if __name__ == "__main__":
    sys.exit(main())
