#!/usr/bin/env python3
"""Run the release job's steps up to its archive on a read-only OCI layout, then extract in header
order. An index that the image's own test refuses, one that testnats.HubImage does not name among
them, leaves no archive and no digest to publish.

Run with GNU tar, jq, Python 3.12 and PyYAML as a non-root user. Pass a downloaded nats-hub.oci.tar
as the optional argument to use that release's layout instead of the small fixture.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory

import yaml


def contents(root):
    hashes = {}
    for path in root.rglob("*"):
        if path.is_file():
            with path.open("rb") as stream:
                hashes[path.relative_to(root)] = hashlib.file_digest(stream, "sha256").hexdigest()
    return hashes


def stage_layout(layout, archive):
    if archive:
        with tarfile.open(archive) as source:
            source.extractall(layout, filter="data")
    else:
        manifest = b'{"schemaVersion":2,"manifests":[]}\n'
        digest = hashlib.sha256(manifest).hexdigest()
        blobs = layout / "blobs/sha256"
        blobs.mkdir(parents=True)
        (blobs / digest).write_bytes(manifest)
        (layout / "index.json").write_text(json.dumps({"manifests": [{"digest": f"sha256:{digest}"}]}))
        (layout / "oci-layout").write_text('{"imageLayoutVersion":"1.0.0"}\n')
    for path in (layout / "blobs/sha256", layout / "blobs", layout):
        path.chmod(0o555)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", nargs="?", type=Path)
    args = parser.parse_args()
    if os.geteuid() == 0:
        parser.error("run as a non-root user so unwritable directory modes cause extraction to fail")
    workflow = Path(__file__).absolute().parents[2] / ".github/workflows/release.yaml"
    steps = yaml.safe_load(workflow.read_text())["jobs"]["nats_hub_build"]["steps"]
    commands = [step for step in steps if "run" in step]
    [archived] = [at for at, step in enumerate(commands) if step.get("id") == "archive"]
    script = "\n".join(f"( {step['run']}\n)" for step in commands[: archived + 1])

    with TemporaryDirectory(prefix="release-nats-hub.", dir=os.environ.get("TEST_TMPDIR")) as directory:
        work = Path(directory)
        layout = work / "layout"
        stage_layout(layout, args.archive)
        expected = contents(layout)
        digest = json.loads((layout / "index.json").read_text())["manifests"][0]["digest"]
        bazel = work / "bazel"
        # Supply the fixture as Bazel's output; run the workflow's actual steps.
        bazel.write_text('''#!/bin/bash
case "$1" in
  test) [[ " $* " = *' //bazel/images/nats-hub:nats_hub_image_test '* ]] && exit "$IMAGE_TEST_EXIT" ;;
  build) ;;
  info) printf '%s\\n' "$RUNNER_TEMP" ;;
  cquery) echo layout ;;
  *) exit 2 ;;
esac
''')
        bazel.chmod(0o755)
        github_output, archive = work / "output", work / "nats-hub.oci.tar"

        def job(image_test_exit):
            env = {
                **os.environ,
                "PATH": f"{work}:{os.environ['PATH']}",
                "RUNNER_TEMP": directory,
                "GITHUB_OUTPUT": str(github_output),
                "IMAGE_TEST_EXIT": str(image_test_exit),
            }
            return subprocess.run(["bash", "-eo", "pipefail", "-c", script], env=env).returncode

        assert job(image_test_exit=3) == 3, "the job went on past the image's failed test"
        assert not archive.exists() and not github_output.exists(), "a refused index was handed on for publication"
        assert job(image_test_exit=0) == 0
        extracted = work / "extracted"
        extracted.mkdir()
        with tarfile.open(archive) as packed:
            # Like skopeo, leave the extraction root writable but apply subdirectory modes immediately.
            for member in packed:
                if member.isdir() and Path(member.name) == Path("."):
                    continue
                packed.extract(member, extracted, filter="tar")

        assert expected and contents(extracted) == expected, "the archive changed OCI file bytes"
        assert github_output.read_text() == f"digest={digest}\n"
        hex_digest = digest.removeprefix("sha256:")
        assert expected[Path("blobs/sha256") / hex_digest] == hex_digest
        print(f"Extracted {len(expected)} unchanged OCI files; image index digest: {digest}")


if __name__ == "__main__":
    main()
