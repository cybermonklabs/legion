#!/usr/bin/env python3
"""wheel-lock.py <requirements.txt> <wheel dir> [--index <url>]: prints the wheels lock.

The capture step of `packages/daemon/docker/relock.sh wheels`. The wheel directory holds what
`python -m pip download --no-deps --only-binary=:all: --require-hashes -r requirements.txt` chose
for the worker image's CPython on its trixie base: one wheel for each requirement. This prints
packages/daemon/docker/azure-cli/wheels.lock, the lock bazel/oci/inputs.bzl's url_lock_files
reads into the pip-azure-cli context: a row `sha256<TAB>url<TAB>file` for each wheel, the URL read
from the index's JSON for that release (<index>/<name>/<version>/json) by matching the wheel's
sha256 in `digests.sha256`, so the row's bytes are the ones the requirement's hash allows.

It fails, naming each, on a requirement with no wheel or with two, on a wheel no requirement's
hash allows, and on a wheel the index's release lists under no URL or under another file name.
Exit 0 on a lock printed; 1 on a failure, each on stderr; 2 on a usage error.
"""

import argparse
import hashlib
import json
import os
import re
import sys
import urllib.request

HEADER = (
    "# wheels-lock: one wheel for each requirement of requirements.txt beside this file, which\n"
    "# packages/daemon/docker/relock.sh wheels writes. Rows: sha256, url and file, tab-separated.\n"
)
REQUIREMENT = re.compile(r"^([A-Za-z0-9][A-Za-z0-9._-]*)==([^\s\\;]+)")
HASH = re.compile(r"--hash=sha256:([0-9a-f]{64})")


def requirements(path):
    """[(name, version, {sha256, ...})] of a hashed requirements file, in its order."""
    found = []
    with open(path, encoding="utf-8") as text:
        for line in text:
            stripped = line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            match = REQUIREMENT.match(stripped)
            if match:
                found.append((match.group(1), match.group(2), set()))
            elif not stripped.startswith("--hash="):
                raise SystemExit(f"wheel-lock: {path}: cannot read the line {stripped!r}")
            if not found:
                raise SystemExit(f"wheel-lock: {path}: a hash comes before any requirement")
            found[-1][2].update(HASH.findall(stripped))
    if not found:
        raise SystemExit(f"wheel-lock: {path}: read no requirement")
    return found


def sha256(path):
    digest = hashlib.sha256()
    with open(path, "rb") as data:
        for block in iter(lambda: data.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("requirements")
    parser.add_argument("wheels")
    parser.add_argument("--index", default="https://pypi.org/pypi")
    args = parser.parse_args()

    wanted = requirements(args.requirements)
    wheels = {}
    for name in sorted(os.listdir(args.wheels)):
        if name.endswith(".whl"):
            wheels[sha256(os.path.join(args.wheels, name))] = name

    failures = []
    rows = []
    claimed = set()
    for name, version, hashes in wanted:
        mine = sorted(digest for digest in hashes if digest in wheels)
        if not mine:
            failures.append(f"{name}=={version}: no wheel in {args.wheels} has a sha256 its hashes allow")
            continue
        if len(mine) > 1:
            failures.append(f"{name}=={version}: {len(mine)} wheels match its hashes: {', '.join(wheels[d] for d in mine)}")
            continue
        digest = mine[0]
        claimed.add(digest)
        url = f"{args.index.rstrip('/')}/{name}/{version}/json"
        with urllib.request.urlopen(url) as answer:
            release = json.load(answer)
        listed = [entry for entry in release.get("urls", []) if entry.get("digests", {}).get("sha256") == digest]
        if not listed:
            failures.append(f"{name}=={version}: {url} lists no file with the sha256 of {wheels[digest]}, {digest}")
            continue
        if listed[0].get("filename") != wheels[digest]:
            failures.append(f"{name}=={version}: {url} lists sha256 {digest} as {listed[0].get('filename')}, not {wheels[digest]}")
            continue
        rows.append((wheels[digest], digest, listed[0]["url"]))
    for digest, file in sorted(wheels.items(), key=lambda item: item[1]):
        if digest not in claimed and not any(digest in hashes for _, _, hashes in wanted):
            failures.append(f"{file}: no requirement of {args.requirements} allows its sha256, {digest}")
    if failures:
        for failure in failures:
            print(f"wheel-lock: {failure}", file=sys.stderr)
        return 1
    sys.stdout.write(HEADER)
    for file, digest, url in sorted(rows):
        sys.stdout.write(f"{digest}\t{url}\t{file}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
