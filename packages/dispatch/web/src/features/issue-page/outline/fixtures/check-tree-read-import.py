#!/usr/bin/env python3
"""Check one tree-read import against its private capture inputs; not a CI test."""

import argparse
from contextlib import ExitStack
import gzip
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tarfile


PRIVATE_PATTERNS = (
    b"/work/", b"/tmp/", b".internal", b"ts.net", b"svc.cluster",
    b"authorization", b"cookie", b"gs://", b"kubeconfig",
)
REQUEST_CREDENTIAL = re.compile(
    rb"(?im)^\s*(?:proxy-authorization|(?:x[-_])?(?:api[-_]?key|auth[-_]?token|access[-_]?token|token))\s*:"
    rb"|(?:[?&\"'\s])(?:access[_-]?token|auth[_-]?token|api[_-]?key|token)\s*[=:]"
    rb"|\bbearer\s+[A-Za-z0-9._~+/-]+"
)


def sha256(raw):
    return hashlib.sha256(raw).hexdigest()


def http_body(raw):
    for separator in (b"\r\n\r\n", b"\n\n"):
        if separator in raw:
            return raw.split(separator, 1)[1]
    raise ValueError("HTTP response has no header separator")


class Archive:
    def __init__(self, stack, path):
        self.tar = stack.enter_context(tarfile.open(path))
        self.members = {
            member.name.removeprefix("./"): member
            for member in self.tar.getmembers() if member.isfile()
        }

    def read(self, name):
        member = self.members[name]
        with self.tar.extractfile(member) as stream:
            return stream.read()

    def json(self, name):
        return json.loads(self.read(name))


class Sources:
    def __init__(self, stack, args):
        self.ru2 = Archive(stack, args.ru2_evidence)
        self.ru1 = Archive(stack, args.ru1_evidence)
        self.index = json.loads(args.ru2_index.read_bytes())
        if self.index != self.ru2.json("compact-index.json"):
            raise ValueError("the supplied compact index differs from the captured index")
        self.manifests = {}
        for form in self.index["forms"]:
            if form.get("test") and form["test"] not in self.manifests:
                directory = str(PurePosixPath(form["http_file"]).parent.parent)
                self.manifests[form["test"]] = (directory, self.ru2.json(directory + "/manifest.json"))
        rollout = [
            name for name in self.ru1.members
            if "/roll/" in name and name.endswith("/manifest.json")
        ]
        if len(rollout) != 1:
            raise ValueError("expected one recorded rollout manifest")
        self.rollout_dir = str(PurePosixPath(rollout[0]).parent)
        self.rollout = self.ru1.json(rollout[0])
        self.client_forms = [
            form for form in self.index["forms"]
            if form["http_file"].startswith("fixtures/attempt2/supplemental/")
        ]
        self.client_dir = str(PurePosixPath(self.client_forms[0]["http_file"]).parent)
        self.client = self.ru2.json(self.client_dir + "/manifest.json")
        self.supplement = Archive(stack, args.supplement_evidence) if args.supplement_evidence else None
        self.supplement_manifest = self.supplement.json("evidence/supplement/manifest.json") if self.supplement else None
        self.task29 = Archive(stack, args.task29_evidence) if args.task29_evidence else None
        self.task29_manifests = {}
        if self.task29 is not None:
            for name in self.task29.members:
                if name.endswith("/manifest.json"):
                    manifest = self.task29.json(name)
                    test_name = manifest.get("test")
                    if test_name:
                        self.task29_manifests[test_name] = (str(PurePosixPath(name).parent), manifest)
        self.health_seen = set()

    def original(self, entry):
        capture = entry["capture"]
        if capture == "ru2-provider":
            directory, manifest = self.manifests[entry["run"]]
            archive = self.ru2
            forms = manifest["answers"]
            build = next(item for item in manifest["builds"] if item["role"] == entry["build_role"])
            health = next(item for item in forms if item["path"] == "/healthz" and item["role"] == entry["build_role"])
            health_path = directory + "/" + health["file"]
        elif capture == "ru1-rollout":
            directory, manifest, archive = self.rollout_dir, self.rollout, self.ru1
            if entry["run"] != manifest["test"]:
                raise ValueError("producer test differs from the run")
            forms = manifest["answers"]
            build = next(item for item in manifest["builds"] if item["role"] == entry["build_role"])
            health = next(item for item in forms if item["path"] == "/healthz" and item["role"] == entry["build_role"])
            health_path = directory + "/" + health["file"]
        elif capture == "ru2-client":
            directory, archive, forms = self.client_dir, self.ru2, self.client_forms
            build = self.client
            health = next(item for item in forms if item["path"] == "/healthz" and item["phase"] == entry["phase"])
            health_path = health["http_file"]
            if entry["build_role"] != "head":
                raise ValueError("client capture has no baseline build")
        elif capture == "legacy-supplement":
            if self.supplement is None:
                raise ValueError("--supplement-evidence is required for the supplement files")
            directory, archive = "evidence/supplement", self.supplement
            build = self.supplement_manifest
            forms = build["responses"]
            health = next(item for item in forms if item["path"] == "/healthz")
            health_path = directory + "/" + health["http_file"]
            if entry["build_role"] != "head":
                raise ValueError("supplement capture has no baseline build")
        elif capture == "task29-scopes":
            if self.task29 is None:
                raise ValueError("--task29-evidence is required for the task29 files")
            directory, manifest = self.task29_manifests[entry["run"]]
            archive = self.task29
            forms = manifest["answers"]
            build = next(item for item in manifest["builds"] if item["role"] == entry["build_role"])
            health = next(item for item in forms if item["path"] == "/healthz" and item["role"] == entry["build_role"])
            health_path = directory + "/" + health["file"]
        else:
            raise ValueError("unknown capture")

        health_key = (entry["capture"], health_path, entry["build_role"])
        if health_key not in self.health_seen:
            raw_health = http_body(archive.read(health_path))
            if sha256(raw_health) != health["body_sha256"]:
                raise ValueError("recorded health body differs from its run record")
            if json.loads(raw_health)["commit"] != build["commit"]:
                raise ValueError("health answer differs from the build commit")
            if build.get("health_commit", build["commit"]) != build["commit"]:
                raise ValueError("run did not record health for this build")
            self.health_seen.add(health_key)

        if entry["head"] != build["commit"]:
            raise ValueError("provenance head differs from the health-recorded build")
        if entry["sequence"] is None:
            original = archive.read(directory + "/" + entry["source_name"])
            return original, None, build

        form = next(
            item for item in forms
            if item["sequence"] == entry["sequence"]
            and item.get("role", "head") == entry["build_role"]
        )
        if form["commit"] != entry["head"]:
            raise ValueError("answer commit differs from its provenance head")
        if capture == "ru2-client" and (form["label"] != entry["run"] or form["phase"] != entry["phase"]):
            raise ValueError("client step differs from its captured label or phase")
        if capture == "legacy-supplement" and (form["label"] != entry["run"] or form["seeding"] != entry["seeding"]):
            raise ValueError("supplement label or seeding differs from its run record")
        if capture == "ru2-client":
            source_path = form["http_file"]
        elif capture == "legacy-supplement":
            source_path = directory + "/" + form["http_file"]
        else:
            source_path = directory + "/" + form["file"]
        if capture == "ru2-provider":
            indexed = next(
                item for item in self.index["forms"]
                if item.get("test") == entry["run"] and item["sequence"] == entry["sequence"]
                and item["role"] == entry["build_role"]
            )
            if indexed["body_sha256"] != form["body_sha256"]:
                raise ValueError("compact index differs from provider body record")
        if entry["kind"] == "request":
            source_path = source_path.removesuffix(".http") + ".request.http"
        return archive.read(source_path), form, build


def check(root, sources):
    provenance = json.loads((root / "provenance.json").read_bytes())
    entries = provenance["files"]
    errors = []
    paths = [entry["path"] for entry in entries]
    actual = {str(path.relative_to(root)) for path in root.rglob("*") if path.is_file()}
    if len(paths) != len(set(paths)):
        errors.append("inventory: repeated file path")
    if set(paths) != actual:
        errors.append(f"inventory: unlisted={sorted(actual - set(paths))}; missing={sorted(set(paths) - actual)}")
    heads_by_capture = {
        (head["commit"], head["capture"]): head
        for head in provenance["source_heads"]
        if head.get("capture")
    }
    heads_by_commit = {}
    for head in provenance["source_heads"]:
        heads_by_commit.setdefault(head["commit"], head)
    captured = responses = requests = compressed = 0
    for entry in entries:
        relative = entry["path"]
        path = root / relative
        if PurePosixPath(relative).is_absolute() or ".." in PurePosixPath(relative).parts or path.is_symlink():
            errors.append(f"{relative}: inventory path is not a regular file below the fixture root")
            continue
        if not path.is_file():
            continue
        stored = path.read_bytes()
        raw = gzip.decompress(stored) if path.suffix == ".gz" else stored
        compressed += path.suffix == ".gz"
        lowered = relative.lower().encode() + b"\n" + raw.lower()
        for pattern in PRIVATE_PATTERNS:
            if pattern in lowered:
                errors.append(f"{relative}: private pattern {pattern.decode()!r}")
        if relative == "provenance.json":
            if entry.get("kind") != "inventory" or entry.get("sha256") is not None or not entry.get("digest_note"):
                errors.append(f"{relative}: self metadata must explicitly omit a recursive digest")
            continue
        if sha256(raw) != entry["sha256"]:
            errors.append(f"{relative}: uncompressed file SHA-256 differs from provenance")
        if entry["class"] == "metadata":
            continue
        captured += 1
        if entry["kind"] == "request":
            requests += 1
            if REQUEST_CREDENTIAL.search(raw):
                errors.append(f"{relative}: request contains a credential")
        try:
            original, form, build = sources.original(entry)
            if raw != original:
                errors.append(f"{relative}: uncompressed bytes differ from captured file")
            source_head = heads_by_capture.get((entry["head"], entry["capture"])) or heads_by_commit[entry["head"]]
            if build["binary_sha256"] != source_head["binary_sha256"]:
                errors.append(f"{relative}: binary digest differs from recorded build")
            if entry["kind"] == "response":
                responses += 1
                body_digest = sha256(http_body(raw))
                if body_digest != form["body_sha256"] or body_digest != entry["body_sha256"]:
                    errors.append(f"{relative}: body SHA-256 differs from source index/run record")
        except (KeyError, StopIteration, ValueError) as error:
            errors.append(f"{relative}: source binding failed ({error})")
    if errors:
        return errors
    print(f"PASS: all {len(entries)} fixture-directory files are inventoried (self metadata has no recursive digest)")
    print(f"PASS: {captured} captured files match their original uncompressed bytes")
    print(f"PASS: {responses} response body SHA-256 values match the source index/run records")
    print(f"PASS: captured heads and binary digests match recorded health/build facts for {len(heads_by_commit)} commits ({len(provenance['source_heads'])} builds)")
    print(f"PASS: {requests} request files contain no credentials")
    print(f"PASS: all {len(entries)} files are free of the private patterns; {compressed} responses are gzip-compressed")
    representatives = sum(entry.get("kind") == "response" and entry["class"] == "fixture" for entry in entries)
    oracles = sum(entry.get("kind") in ("response", "json") and entry["class"] == "oracle" for entry in entries)
    catalog = (root / "README.md").read_text()
    catalog_rows = re.findall(r"^\| ([CW]-\d+) \| (.*)$", catalog, re.MULTILINE)
    captured_rows = sum("`answers/" in contents for _, contents in catalog_rows)
    waiting_rows = len(catalog_rows) - captured_rows
    print(f"PASS: {representatives} representative answers, {oracles} oracles; catalog has {captured_rows} captured and {waiting_rows} waiting rows")
    return []


def control(root, sources):
    if not os.environ.get("TMPDIR"):
        raise ValueError("TMPDIR is required for the control's private temporary copy")
    scratch = Path(subprocess.check_output(["mktemp", "-d", str(Path(os.environ["TMPDIR"]) / "tree-read-control.XXXXXX")], text=True).strip())
    try:
        copy = scratch / "tree-read"
        shutil.copytree(root, copy)
        entries = json.loads((copy / "provenance.json").read_bytes())["files"]
        target = next(entry["path"] for entry in entries if entry.get("kind") == "response" and entry["class"] == "fixture" and not entry["path"].endswith(".gz"))
        path = copy / target
        raw = path.read_bytes()
        offset = len(raw) - len(http_body(raw))
        changed = bytearray(raw)
        changed[offset] ^= 1
        path.write_bytes(changed)
        errors = check(copy, sources)
        for error in errors:
            print("EXPECTED FAIL: " + error)
        if not any(error.startswith(target + ": body SHA-256") for error in errors) or any(not error.startswith(target + ":") for error in errors):
            raise ValueError("one-byte control did not fail only the changed response's checks")
        print(f"CONTROL PASS: one byte changed in {target} at offset {offset}; import rejected the copy")
    finally:
        shutil.rmtree(scratch)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--ru2-evidence", type=Path, required=True)
    parser.add_argument("--ru2-index", type=Path, required=True)
    parser.add_argument("--ru1-evidence", type=Path, required=True)
    parser.add_argument("--supplement-evidence", type=Path)
    parser.add_argument("--task29-evidence", type=Path)
    parser.add_argument("--control", action="store_true")
    args = parser.parse_args()
    try:
        with ExitStack() as stack:
            sources = Sources(stack, args)
            if args.control:
                control(args.fixtures, sources)
                return 0
            errors = check(args.fixtures, sources)
            for error in errors:
                print("FAIL: " + error)
            return 1 if errors else 0
    except (OSError, KeyError, ValueError, tarfile.TarError) as error:
        print(f"FAIL: {error}")
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
