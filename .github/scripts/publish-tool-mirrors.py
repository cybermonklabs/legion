#!/usr/bin/env python3
"""Fill the registry copy of every `second_source: ghcr-mirror` row of the tool manifests.

Each row's copy is one blob in the package the manifest's `registry:` names, addressed by the
row's own `digest`. `.github/scripts/ci-tools.sh` and `bazel/ci_tools.bzl` read that blob when the
row's primary does not serve the bytes, and hold it to the same digest. This script writes it:
`oras push` stores a file as one layer under the sha256 of its bytes, so the blob's address is the
row's digest. A tag `tool-<name>-<version>-<first eight hex of the digest>` names each copy, so the
package keeps it.

For each row it reads the tag, then the blob, then:

  tag names the blob       held: nothing is pushed.
  blob present, and no     tagged: the package's own blob is read back, held to the digest and
  tag or a tag that        pushed again under the tag, and read back.
  names other bytes
  tag present, no blob     refused: the package held the copy and lost it. Filling it again
                           would hide that. The blob is asked for again after each wait of
                           READ_BACK_WAITS first, since ghcr.io can answer 404 just after a write.
  neither present          filled: `mirror_from` is fetched, `mirror_member` is taken out of it
                           where the row names one, the bytes are held to the digest and pushed,
                           and the blob and the tag are read back.
  neither, upstream down   cold: a warning, and no push. A later run fills it. The download is
                           ci_tools_curl of .github/scripts/ci-tools.sh, the one every reader of a
                           copy makes: it retries any failure for about a minute and bounds each
                           attempt to the row's max_time, and a row it cannot fetch is cold. A wrong
                           address is cold too, as it was for the copier this replaces.

The tag is read first because ORAS stores a copy's blob before its tag: a run that overlaps
another run's push and sees the tag also sees the blob, so it does not take a copy in flight for
a lost one.

A registry error, a digest mismatch, a member the archive does not hold, a failed push or a failed
read-back fails the row. Every row is tried, WORKERS at a time; the run fails at the end if any
row failed.

ORAS reads the registry login from the Docker configuration (docker/login-action writes it in
CI). This script passes no credential. With --check it pushes nothing: it reads the package,
fetches and verifies what a run would fill, and says what it would do.

Usage: publish-tool-mirrors.py [--check] [--plain-http] [--root DIR] [--ref REF] [MANIFEST ...]
MANIFEST defaults to MANIFESTS, relative to --root (default: this checkout's root). With --ref,
each manifest is read as `git show REF:MANIFEST` in that checkout, so a pull request's new pins
get their copies before it merges.
"""

import argparse
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import zipfile
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from pathlib import Path

import yaml

# Every manifest whose ghcr-mirror rows a reader fetches. .github/scripts/tool_mirrors_test.py
# fails when a manifest a reader names holds a ghcr-mirror row and is not listed here.
MANIFESTS = (".github/ci-tools.yaml", "bazel/tools/pins.yaml")
ROOT = Path(__file__).resolve().parents[2]
# OCI's tag grammar (distribution-spec, "Pulling manifests").
TAG = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._-]{0,127}")
# What mirror_from may be. curl reads an argument that starts with `-` as an option, so a value it
# could take for one (`--config=...`) never reaches it.
SOURCE = re.compile(r"https?://[^\s]+")
MEDIA_TYPE = "application/octet-stream"
# The download every reader of a copy makes, so a row this script calls cold is one a reader could
# not fetch either.
CI_TOOLS = ROOT / ".github/scripts/ci-tools.sh"
# More curl arguments for ci_tools_curl, after its own: a later --retry replaces its ladder of a
# minute. The tests shorten it here.
CURL_ARGS = ()
# Exits of the download that are this run's fault, not the upstream's.
OWN_EXITS = {23: "could not write the download (curl exit 23)", 125: "could not load .github/scripts/ci-tools.sh",
             126: "could not run curl", 127: "found no curl"}
READ_BACK_WAITS = (1, 2, 4, 8)
# Rows tried at once. Each row is two registry reads and, for a missing copy, one download.
WORKERS = 8


class RowError(Exception):
    """The row cannot be published; the message says why."""


class Unavailable(Exception):
    """The upstream did not serve the bytes."""


@dataclass(frozen=True)
class Row:
    manifest: str
    name: str
    version: str
    digest: str
    registry: str
    source: str
    member: str
    max_time: int

    @property
    def tag(self):
        return f"tool-{self.name}-{self.version}-{self.digest[:8]}"

    @property
    def blob_ref(self):
        return f"{self.registry}@sha256:{self.digest}"

    @property
    def tag_ref(self):
        return f"{self.registry}:{self.tag}"

    @property
    def title(self):
        return Path(self.member or self.source).name


def read_manifest(root, manifest, ref=None):
    if not ref:
        return (Path(root) / manifest).read_text()
    shown = subprocess.run(["git", "-C", str(root), "show", f"{ref}:{manifest}"],
                           check=False, capture_output=True, text=True)
    if shown.returncode != 0:
        raise RowError(f"git show {ref}:{manifest} failed: {shown.stderr.strip()}")
    return shown.stdout


def mirror_rows(root, manifests, ref=None):
    """Every ghcr-mirror row of the manifests, in their order."""
    rows = []
    for manifest in manifests:
        document = yaml.safe_load(read_manifest(root, manifest, ref)) or {}
        registry = document.get("registry") or ""
        for entry in document.get("tools") or []:
            if entry.get("second_source") != "ghcr-mirror":
                continue
            name = entry.get("name", "")
            if not registry:
                raise RowError(f"{manifest}: row {name} is ghcr-mirror, and the file names no registry:")
            row = Row(
                manifest=manifest,
                name=name,
                version=str(entry.get("version", "")),
                digest=str(entry.get("digest", "")),
                registry=registry,
                source=str(entry.get("mirror_from") or ""),
                member=str(entry.get("mirror_member") or ""),
                max_time=int(entry.get("max_time") or 60),
            )
            if not re.fullmatch(r"[0-9a-f]{64}", row.digest):
                raise RowError(f"{manifest}: row {name} has digest {row.digest!r}, not 64 lowercase hex")
            if not SOURCE.fullmatch(row.source):
                raise RowError(f"{manifest}: row {name} has mirror_from {row.source!r}, not an http or https URL")
            if not TAG.fullmatch(row.tag):
                raise RowError(f"{manifest}: row {name} gives the tag {row.tag!r}, which OCI does not allow")
            rows.append(row)
    return rows


class Registry:
    """The ORAS calls this script makes. ORAS finds the login itself."""

    def __init__(self, plain_http):
        self.flags = ["--plain-http"] if plain_http else []

    def run(self, *args, cwd=None):
        return subprocess.run(["oras", *args, *self.flags], cwd=cwd, stdin=subprocess.DEVNULL,
                              check=False, capture_output=True, text=True)

    def answer(self, result, ref):
        """True for a result that read ref, False for a 404, or RowError for any other answer."""
        if result.returncode == 0:
            return True
        last = (result.stderr.strip().splitlines() or [""])[-1]
        # ORAS ends a 404 with ": not found" (oras-go errdef.ErrNotFound).
        if last.endswith(": not found"):
            return False
        raise RowError(f"oras could not read {ref} (exit {result.returncode}): {last}")

    def blob_present(self, ref):
        return self.answer(self.run("blob", "fetch", "--descriptor", ref), ref)

    def tag_layers(self, ref):
        """The layer digests of the manifest the tag names, or None when the tag does not resolve."""
        result = self.run("manifest", "fetch", ref)
        if not self.answer(result, ref):
            return None
        try:
            return {layer.get("digest") for layer in json.loads(result.stdout).get("layers") or []}
        except (ValueError, AttributeError) as error:
            raise RowError(f"{ref} names a manifest this script cannot read ({error})") from None

    def fetch_blob(self, ref, dest):
        result = self.run("blob", "fetch", "--output", str(dest), ref)
        if result.returncode != 0:
            raise RowError(f"oras could not read back {ref}: {result.stderr.strip()}")

    def push(self, row, path):
        result = self.run("push", "--no-tty", row.tag_ref, f"{path.name}:{MEDIA_TYPE}", cwd=path.parent)
        if result.returncode != 0:
            raise RowError(f"oras push {row.tag_ref} failed (exit {result.returncode}): {result.stderr.strip()}")


def sha256(path):
    digest = hashlib.sha256()
    with open(path, "rb") as handle:
        for block in iter(lambda: handle.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def fetch(url, dest, max_time):
    """The bytes url serves, at dest, fetched with ci_tools_curl; Unavailable when it gives up.

    Any exit of curl but its write error is the upstream's: a refused or hung connection, an attempt
    past max_time (28), a response cut short (18), or an HTTP error, 404 among them (22). A write
    error, or no helper or curl to run, is this run's own and fails the row."""
    ran = subprocess.run(["bash", "-c", '. "$1" || exit 125; shift; ci_tools_curl "$@"', "fetch",
                          str(CI_TOOLS), str(dest), str(max_time), url, *CURL_ARGS],
                         check=False, capture_output=True, text=True)
    if ran.returncode == 0:
        return
    said = (ran.stderr.strip().splitlines() or [""])[-1]
    if ran.returncode in OWN_EXITS:
        raise RowError(f"{OWN_EXITS[ran.returncode]} for {url}: {said}")
    raise Unavailable(f"{url} did not serve the bytes (curl exit {ran.returncode}: {said})")


def extract(archive, member, url, dest):
    """Copy one regular file out of a zip, wheel or tar archive, chosen by url's suffix."""
    try:
        if url.endswith((".zip", ".whl")):
            with zipfile.ZipFile(archive) as bundle, bundle.open(member) as data, open(dest, "wb") as out:
                shutil.copyfileobj(data, out, 1 << 20)
            return
        with tarfile.open(archive, "r:*") as bundle:
            entry = bundle.getmember(member)
            if not entry.isfile():
                raise RowError(f"{url}: the member {member} is not a regular file")
            with bundle.extractfile(entry) as data, open(dest, "wb") as out:
                shutil.copyfileobj(data, out, 1 << 20)
    except KeyError:
        raise RowError(f"{url} holds no member {member}") from None
    except (zipfile.BadZipFile, tarfile.TarError, EOFError, OSError) as error:
        raise RowError(f"{url}: cannot take {member} out of it ({error})") from None


def verify(row, path, what):
    found = sha256(path)
    if found != row.digest:
        raise RowError(f"{what} has sha256 {found}, and the row pins {row.digest}; nothing is pushed")


def settled(check):
    """Ask again after each wait of READ_BACK_WAITS while check() is false: ghcr.io can answer 404
    for a moment after a write. True once check() is true."""
    for wait in (*READ_BACK_WAITS, None):
        if check():
            return True
        if wait is None:
            return False
        time.sleep(wait)


def publish(registry, row, work, check):
    """One row's decision, as the word printed for it."""
    digest = f"sha256:{row.digest}"
    # The tag before the blob: ORAS stores a copy's blob before its tag, so a run that sees a tag
    # another run is still writing also sees that run's blob. A blob missing behind a tag is asked
    # for again before it counts as lost.
    layers = registry.tag_layers(row.tag_ref)
    blob = registry.blob_present(row.blob_ref)
    if layers is not None and not blob:
        if not settled(lambda: registry.blob_present(row.blob_ref)):
            raise RowError(f"{row.tag_ref} resolves and {row.blob_ref} is not found: the package lost "
                           "this copy. Find out why before you fill it again")
        blob = True
    if blob and layers is not None and digest in layers:
        return "held"
    path = work / "push" / row.title
    path.parent.mkdir()
    if blob:
        # No tag, or a tag that names other bytes: the tag is what keeps the blob in the package.
        if check:
            return "would-tag"
        registry.fetch_blob(row.blob_ref, path)
        verify(row, path, f"the package's blob {row.blob_ref}")
        registry.push(row, path)
        read_back(registry, row)
        return "tagged"
    archive = work / "download"
    try:
        fetch(row.source, archive, row.max_time)
    except Unavailable as error:
        print(f"::warning file={row.manifest}::{row.name}: no copy yet: {error}. "
              "Readers keep the primary alone until a later run fills it.", file=sys.stderr)
        return "cold"
    if row.member:
        extract(archive, row.member, row.source, path)
        archive.unlink()
    else:
        archive.rename(path)
    verify(row, path, row.source + (f" member {row.member}" if row.member else ""))
    if check:
        return "would-fill"
    registry.push(row, path)
    read_back(registry, row)
    return "filled"


def read_back(registry, row):
    """After a push: the blob is found and the tag names it, or the row fails."""
    digest = f"sha256:{row.digest}"
    if not settled(lambda: registry.blob_present(row.blob_ref)):
        raise RowError(f"pushed {row.tag_ref}, and {row.blob_ref} is still not found")
    if not settled(lambda: digest in (registry.tag_layers(row.tag_ref) or ())):
        raise RowError(f"pushed {row.tag_ref}, and it does not name {row.blob_ref}")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--check", action="store_true", help="push nothing; say what a run would do")
    parser.add_argument("--plain-http", action="store_true", help="talk to the registry over http")
    parser.add_argument("--root", default=str(ROOT), help="the directory the manifests are read from")
    parser.add_argument("--ref", help="read each manifest from this commit of the --root checkout")
    parser.add_argument("manifests", nargs="*", default=list(MANIFESTS))
    options = parser.parse_args(argv)

    try:
        rows = mirror_rows(options.root, options.manifests, options.ref)
    except (OSError, yaml.YAMLError, RowError) as error:
        print(f"::error::{error}", file=sys.stderr)
        return 1
    if not rows:
        print(f"::error::no ghcr-mirror row in {', '.join(options.manifests)}: nothing was checked",
              file=sys.stderr)
        return 1

    registry = Registry(options.plain_http)

    def attempt(row):
        with tempfile.TemporaryDirectory(prefix="tool-mirror-") as work:
            try:
                return publish(registry, row, Path(work), options.check), None
            except (RowError, OSError) as error:
                return "failed", error

    counts, failed = {}, 0
    # The rows share nothing: each has its own directory, and ORAS holds no state between calls.
    # map() gives the results in the rows' order, so the log reads the same whatever finishes first.
    with ThreadPoolExecutor(WORKERS) as pool:
        for row, (word, error) in zip(rows, pool.map(attempt, rows)):
            if error:
                print(f"::error file={row.manifest}::{row.name}: {error}", file=sys.stderr)
                failed += 1
            counts[word] = counts.get(word, 0) + 1
            print(f"{word} {row.manifest} {row.name} sha256:{row.digest} ({row.tag})", flush=True)
    print(f"{len(rows)} ghcr-mirror rows: " + ", ".join(f"{n} {w}" for w, n in sorted(counts.items())))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
