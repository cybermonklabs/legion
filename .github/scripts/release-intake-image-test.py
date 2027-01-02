#!/usr/bin/env python3

import argparse
import os
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory

import yaml


CONFIG = "packages/envoy/intake_image_config_test.go"


def stage_checkout(root, checkout):
    for name in (
        ".github/ci-tools.yaml",
        ".github/scripts/ci-tools.sh",
        "packages/envoy/go.mod",
        "packages/envoy/go.sum",
        "packages/envoy/intake_inventory_test.go",
        CONFIG,
    ):
        destination = checkout / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(root / name, destination)
    shutil.copytree(root / "packages/envoy/internal/testimage", checkout / "packages/envoy/internal/testimage")
    git(checkout, "init", "-q", "--template=")
    git(checkout, "add", "-f", ".")
    git(checkout, "-c", "user.name=Release image test", "-c", "user.email=fixture@example.invalid",
        "commit", "-q", "-m", "Stage release checkout inputs")


def git(checkout, *args, **kwargs):
    return subprocess.run(
        ["git", "-C", str(checkout), "-c", "commit.gpgsign=false", *args],
        env={**os.environ, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull},
        check=True, text=True, **kwargs,
    )


def verify(step, checkout, env):
    result = subprocess.run(
        ["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step["run"]], cwd=checkout, env=env,
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
    )
    print(result.stdout, end="", flush=True)
    return result


def main():
    parser = argparse.ArgumentParser(description="Run the receiver archive step from release.yaml")
    parser.add_argument("amd64_archive", type=Path)
    parser.add_argument("arm64_archive", type=Path)
    args = parser.parse_args()
    crane = shutil.which("crane")
    if not crane:
        parser.error("crane must be on PATH")

    root = Path(__file__).absolute().parents[2]
    runfiles = Path(os.environ.get("TEST_SRCDIR", "."))
    steps = yaml.safe_load((root / ".github/workflows/release.yaml").read_text())["jobs"]["intake_receiver_docker"]["steps"]
    [step] = [step for step in steps if step.get("name") == "Check the receiver image archive"]
    [options] = [item["with"] for item in steps if item.get("with", {}).get("path") == step["working-directory"]]
    if options["ref"] != "${{ github.workflow_sha }}" or options["sparse-checkout-cone-mode"] is not False:
        raise SystemExit("Expected a non-cone checkout of the workflow revision for the archive check")
    if step["env"].get("INTAKE_IMAGE_ARCH") != "${{ matrix.arch }}":
        raise SystemExit("The release archive check must use the matrix architecture")
    patterns = options["sparse-checkout"]

    with TemporaryDirectory(prefix="release-intake-image.", dir=os.environ.get("TEST_TMPDIR")) as directory:
        work = Path(directory)
        checkout = work / options["path"]
        stage_checkout(root, checkout)
        for arch, archive in (("amd64", args.amd64_archive), ("arm64", args.arm64_archive)):
            temp = work / arch
            fixture = temp / "intake-image"
            fixture.mkdir(parents=True)
            (fixture / "crane").symlink_to(Path(crane).absolute())
            (fixture / "receiver.tar").symlink_to((runfiles / archive).resolve(strict=True))
            env = {
                **os.environ,
                "RUNNER_TEMP": str(temp),
                "INTAKE_IMAGE_ARCH": arch,
                "CGO_ENABLED": "0",
                "GOENV": "off",
                "GOFLAGS": "",
                "GOCACHE": str(work / "go-cache"),
                "GOMODCACHE": str(work / "go-modules"),
                "GOPATH": str(work / "go-path"),
            }
            if arch == "amd64":
                git(checkout, "sparse-checkout", "set", "--no-cone", "--stdin", input=f"{patterns}\n!/{CONFIG}\n")
                print(f"Control: remove {CONFIG} from the sparse checkout", flush=True)
                result = verify(step, checkout, env)
                if result.returncode == 0 or not any(
                    Path(CONFIG).name in line and "no such file or directory" in line
                    for line in result.stdout.splitlines()
                ):
                    raise SystemExit("The archive step did not reject the missing Go source")
                git(checkout, "sparse-checkout", "set", "--no-cone", "--stdin", input=patterns)
            print(f"Checking the real {arch} receiver archive", flush=True)
            result = verify(step, checkout, env)
            result.check_returncode()
            if "--- PASS: TestIntakeImageInventory (" not in result.stdout:
                raise SystemExit("The release archive step did not run TestIntakeImageInventory")


if __name__ == "__main__":
    main()
