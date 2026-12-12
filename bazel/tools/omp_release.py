#!/usr/bin/env python3
"""Declare install-omp's retained release bytes without downloading or repacking them."""

import argparse
import hashlib
from pathlib import Path
import re
import shutil


def materialize(archive, pin_file, dockerfile, output):
    pin = Path(pin_file).read_text().strip()
    match = re.fullmatch(r"github:([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+)", pin)
    if match is None or ".." in pin:
        raise ValueError(".omp-pin must hold github:<owner>/<repo>@<version> without '..'")
    digests = re.findall(r"^ARG OMP_SHA256=(.*)$", Path(dockerfile).read_text(), re.MULTILINE)
    if len(digests) != 1 or re.fullmatch(r"[0-9a-f]{64}", digests[0]) is None:
        raise ValueError("worker.Dockerfile must hold one ARG OMP_SHA256=<64 lowercase hex>")
    source = Path(archive)
    if not source.is_absolute() or not source.is_file():
        raise ValueError("LEGION_OMP_RELEASE_ARCHIVE must name the existing absolute archive retained by install-omp")
    owner, repo, version = match.groups()
    relative = Path(owner) / repo / "releases" / "download" / f"v{version}" / f"omp-v{version}-linux-x64.tar.gz"
    destination = Path(output) / relative
    destination.parent.mkdir(parents=True, exist_ok=True)
    # Hash the copied bytes, so even a source replaced during the copy cannot publish a wrong input.
    shutil.copyfile(source, destination)
    with destination.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    if digest != digests[0]:
        destination.unlink()
        raise ValueError(f"retained OMP archive has sha256 {digest}, but worker.Dockerfile pins {digests[0]}")
    (Path(output) / "ROOT").write_text("")
    return relative


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True)
    parser.add_argument("--pin", required=True)
    parser.add_argument("--dockerfile", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    try:
        materialize(args.archive, args.pin, args.dockerfile, args.output)
    except (OSError, ValueError) as error:
        parser.error(str(error))


if __name__ == "__main__":
    main()
