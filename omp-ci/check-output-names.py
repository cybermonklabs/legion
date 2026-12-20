#!/usr/bin/env python3
"""Runs cybermonklabs/legion's private-names check over a run's downloaded outputs, archives opened, without running
anything they hold.

    check-output-names.py --check <check-private-names.sh> --record <file> <zip>...
    check-output-names.py --verify --record <file> <zip>...

Each <zip> is an outer archive as GitHub serves it: an Actions artifact, or a run attempt's logs. Every ZIP inside one,
at any depth, is opened too (the Bun ZIPs inside a build artifact). A member that is another kind of archive or
compressed stream (gzip, xz, bzip2, zstd, 7z, tar), or a ZIP that cannot be read whole (a bad CRC, encryption, an
unsupported method), fails the check: content that cannot be read is never left out.

The scan root that the check reads holds names.txt, one line per archive and member with its name, byte count and
SHA-256, and each member's payload under a numeric alias, twice: <alias>.raw holds its bytes, and <alias>.view the same
bytes with each byte that is not valid UTF-8 replaced by a space, since GNU grep in a UTF-8 locale matches no bracket
expression at such a byte, so a name beside one would not be found in the raw bytes. A numeric alias is never one of
the check's lockfile names, which it skips.

<check-private-names.sh> must be legion main's copy (its SHA-256 is pinned below). The check runs as a scratch copy
with two changes: the content search's -I, which skips binary files, made -a, so a payload holding NUL bytes is read;
and the whole matches that Bun's runner writes as its JUnit suite and class names, which allowed() passes since the
third rule's host pattern matches them but they name no host; the fourth rule's terms still apply to them. Its other
rules and its masking are unchanged, and the copy's SHA-256 is pinned too. It runs in C.UTF-8, as on GitHub's
Ubuntu runners, with PRIVATE_NAME_TERMS from this process's environment, so under
`agent-secrets PRIVATE_NAME_TERMS -- …` it reads the deployment's terms.

<file> gets the coverage record, JSON. On a pass it binds each archive's SHA-256 to every member's name, byte count,
SHA-256 and alias, and holds the check's output, its terms line among it. On a finding it holds only the check's own
masked output, and on an error only the error, which names archives by position and members by alias, never by name.
Exit 0 on a pass, 1 on a finding, 2 on an error.

--verify reads <file> and each <zip> again and scans nothing: it exits 0 only when <file> is a passing record of the
pinned copy with the deployment's terms read, and lists each <zip> under its name and SHA-256 with every member, nested
member, byte count and SHA-256 that the ZIP holds now. publish.sh runs it before it stages anything.
"""
import argparse
import codecs
import difflib
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import zipfile

CHECK_SHA256 = "2f144700f317b3349c48f2f0d2ad2b8e61a1d8cd7d9913edab8fae761bc5c755"
CHECK_SOURCE = "cybermonklabs/legion b13e819d57758044a6879fb02979b07cb6a8e333 .github/scripts/check-private-names.sh"
CONTENT_GREP = 'search -n -o -H -Z -I "$@" -- < "$files"'
PATCH_SHA256 = "05da73644930c7037e458e98a6fcb5e547b3a6be0bce0647c1f8b905a938a2bc"
ALLOWED_HEAD = "allowed() {\n  local match=${2,,}\n"
# Bun's runner names its JUnit suite with its package name and each case with that name, a dot and the test path with
# each / as a dot (scripts/runner.node.ts:3193 at BUN-REL). Only the committed rules consult allowed(), so the term
# rule still reads these names: an internal host needs no delegated top-level domain.
BUN_JUNIT_ALLOW = (
    "  # Bun's runner's JUnit suite name and its suite.<test path> class names (scripts/runner.node.ts:3193 at"
    " BUN-REL); the term rule still applies.\n"
    "  [[ $2 =~ ^bun[.]internal[.]tests([.]test[.][[:alnum:].-]+[.](js|mjs|cjs|ts|mts|cts|jsx|tsx))?$ ]] && return\n"
)
LOCALE = "C.UTF-8"
CHUNK = 1 << 20
# Leading bytes of the archive and compressed-stream kinds this check does not open.
UNSUPPORTED = [
    (b"\x1f\x8b", "gzip"),
    (b"\xfd7zXZ\x00", "xz"),
    (b"BZh", "bzip2"),
    (b"\x28\xb5\x2f\xfd", "zstd"),
    (b"7z\xbc\xaf\x27\x1c", "7z"),
    (b"Rar!", "rar"),
]
ZIP_MAGIC = (b"PK\x03\x04", b"PK\x05\x06")


class CheckError(Exception):
    pass


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(CHUNK), b""):
            digest.update(chunk)
    return digest.hexdigest()


def kind(path):
    with open(path, "rb") as f:
        head = f.read(512)
    if head.startswith(ZIP_MAGIC):
        return "zip"
    for magic, name in UNSUPPORTED:
        if head.startswith(magic):
            return name
    if len(head) >= 262 and head[257:262] == b"ustar":
        return "tar"
    return None


def scratch_check(source, root):
    """The pinned check with its content search made -a and Bun's JUnit names allowed; returns the copy and the diff."""
    if sha256_file(source) != CHECK_SHA256:
        raise CheckError(f"the check is not legion main's copy (SHA-256 {CHECK_SHA256})")
    with open(source, encoding="utf-8") as f:
        original = f.read()
    if original.count(CONTENT_GREP) != 1:
        raise CheckError("the check's content search is not where the pinned copy has it")
    if original.count(ALLOWED_HEAD) != 1:
        raise CheckError("the check's allowed() is not where the pinned copy has it")
    patched = original.replace(CONTENT_GREP, CONTENT_GREP.replace(" -I ", " -a "))
    patched = patched.replace(ALLOWED_HEAD, ALLOWED_HEAD + BUN_JUNIT_ALLOW)
    copy = os.path.join(root, "check-private-names.sh")
    with open(copy, "w", encoding="utf-8") as f:
        f.write(patched)
    diff = list(difflib.unified_diff(original.splitlines(), patched.splitlines(), "check-private-names.sh",
                                     "check-private-names.sh (scratch copy)", lineterm="", n=0))
    return copy, diff


class Inventory:
    def __init__(self, scan_root):
        self.scan_root = scan_root
        self.payloads = os.path.join(scan_root, "p")
        os.makedirs(self.payloads)
        self.count = 0
        self.lines = []

    def alias(self):
        self.count += 1
        return f"{self.count:06d}"

    def write_payload(self, source):
        """Copies a member's bytes to <alias>.raw and <alias>.view; returns the alias, byte count and SHA-256."""
        alias = self.alias()
        raw = os.path.join(self.payloads, alias + ".raw")
        digest = hashlib.sha256()
        size = 0
        decoder = codecs.getincrementaldecoder("utf-8")("surrogateescape")
        with open(raw, "wb") as out_raw, open(os.path.join(self.payloads, alias + ".view"), "wb") as out_view:
            for chunk in iter(lambda: source.read(CHUNK), b""):
                digest.update(chunk)
                size += len(chunk)
                out_raw.write(chunk)
                out_view.write(view(decoder.decode(chunk)))
            out_view.write(view(decoder.decode(b"", final=True)))
        return alias, size, digest.hexdigest(), raw

    def archive(self, path, where):
        """Inventories the ZIP at path; where names it by position or alias in an error."""
        try:
            archive = zipfile.ZipFile(path)
        except (zipfile.BadZipFile, OSError) as error:
            raise CheckError(f"{where} is not a readable ZIP ({type(error).__name__})")
        members = []
        with archive:
            for number, info in enumerate(archive.infolist(), 1):
                at = f"member {number} of {where}"
                try:
                    with archive.open(info) as source:
                        alias, size, digest, raw = self.write_payload(source)
                except (zipfile.BadZipFile, NotImplementedError, RuntimeError, EOFError, OSError, ValueError) as error:
                    raise CheckError(f"{at} cannot be read ({type(error).__name__})")
                if size != info.file_size:
                    raise CheckError(f"{at} gave {size} bytes, and its header says {info.file_size}")
                member = {"name": info.filename, "bytes": size, "sha256": digest, "alias": alias}
                self.lines.append(f"member {alias}: {info.filename} ({size} bytes, sha256 {digest})")
                found = kind(raw)
                suffix = info.filename.lower()
                if suffix.endswith(".zip"):
                    found = "zip"
                elif not found and suffix.endswith((".tar", ".tgz", ".gz", ".xz", ".bz2", ".zst", ".7z", ".rar")):
                    found = "unsupported"
                if found == "zip":
                    member["archive"] = self.archive(raw, f"payload {alias}")
                elif found:
                    raise CheckError(f"payload {alias} ({at}) is a {found} archive or stream, which this check does not open")
                members.append(member)
        return members


def view(text):
    return re.sub("[\udc80-\udcff]", " ", text).encode("utf-8")


def scan(copy, scan_root):
    env = {key: value for key, value in os.environ.items() if key != "GITHUB_EVENT_NAME"}
    env.update(LC_ALL=LOCALE, PRIVATE_NAME_SCAN_ROOT=scan_root)
    result = subprocess.run(["bash", copy, "."], cwd=scan_root, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, text=True, errors="replace")
    return result.returncode, result.stdout.splitlines()


def covered_members(members):
    return [
        {key: (covered_members(value) if key == "archive" else value)
         for key, value in member.items() if key != "alias"}
        for member in members
    ]


def verify_record(record_path, paths):
    with open(record_path, encoding="utf-8") as f:
        record = json.load(f)
    check = record.get("check", {})
    terms = check.get("terms") or ""
    if (record.get("result") != "pass" or check.get("exit") != 0
            or check.get("source_sha256") != CHECK_SHA256 or check.get("copy_sha256") != PATCH_SHA256
            or check.get("locale") != LOCALE
            or not re.fullmatch(r"check-private-names: PRIVATE_NAME_TERMS: [1-9][0-9]* terms? read", terms)
            or terms not in check.get("output", [])):
        raise CheckError("the coverage record has no successful pinned scanner result with the term rule")
    with tempfile.TemporaryDirectory(prefix="verify-output-names-") as work:
        inventory = Inventory(work)
        for number, path in enumerate(paths, 1):
            digest = sha256_file(path)
            matches = [a for a in record.get("archives", [])
                       if a.get("name") == os.path.basename(path) and a.get("sha256") == digest]
            if len(matches) != 1:
                raise CheckError(f"archive {number} has no unique coverage record for its digest")
            actual = inventory.archive(path, f"archive {number}")
            if (matches[0].get("bytes") != os.path.getsize(path)
                    or covered_members(matches[0].get("members", [])) != covered_members(actual)):
                raise CheckError(f"archive {number}'s coverage leaves out or changes a member")
    print(f"check-output-names.py: verified complete coverage of {len(paths)} archive(s)")


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--check")
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--record", required=True)
    parser.add_argument("zips", nargs="+")
    args = parser.parse_args()
    if args.verify:
        try:
            verify_record(args.record, args.zips)
        except (CheckError, OSError, ValueError, KeyError, TypeError) as error:
            print(f"check-output-names.py: coverage refused ({type(error).__name__}): {error}", file=sys.stderr)
            return 2
        return 0
    if not args.check:
        parser.error("--check is required unless --verify is given")
    work = tempfile.mkdtemp(prefix="check-output-names-")
    record = {"check": {"source": CHECK_SOURCE, "source_sha256": CHECK_SHA256, "locale": LOCALE}}
    status = 2
    try:
        copy, diff = scratch_check(args.check, work)
        record["check"].update(copy_sha256=sha256_file(copy), diff=diff)
        scan_root = os.path.join(work, "scan")
        os.makedirs(scan_root)
        inventory = Inventory(scan_root)
        archives = []
        for number, path in enumerate(args.zips, 1):
            name = os.path.basename(path)
            if not os.path.isfile(path):
                raise CheckError(f"archive {number} is no file")
            digest, size = sha256_file(path), os.path.getsize(path)
            inventory.lines.append(f"archive {number}: {name} ({size} bytes, sha256 {digest})")
            archives.append({"name": name, "bytes": size, "sha256": digest,
                             "members": inventory.archive(path, f"archive {number}")})
        with open(os.path.join(scan_root, "names.txt"), "w", encoding="utf-8", errors="surrogateescape") as f:
            f.write("\n".join(inventory.lines) + "\n")
        exit_code, output = scan(copy, scan_root)
        record["check"].update(exit=exit_code, output=output,
                               terms=next((line for line in output if "PRIVATE_NAME_TERMS: " in line), None))
        if exit_code == 0:
            record.update(result="pass", aliases=inventory.count, archives=archives)
            status = 0
        elif exit_code == 1:
            record["result"] = "finding"
            status = 1
        else:
            record["result"] = "error"
            record["error"] = f"the check exited {exit_code}"
    except CheckError as error:
        record.update(result="error", error=str(error))
    finally:
        shutil.rmtree(work, ignore_errors=True)
    with open(args.record, "w", encoding="utf-8") as f:
        json.dump(record, f, indent=1, ensure_ascii=False)
        f.write("\n")
    for line in record["check"].get("output", []):
        print(line)
    print(f"check-output-names.py: {record['result']}" + (f": {record['error']}" if "error" in record else "")
          + f"; record {args.record}", file=sys.stderr)
    return status


if __name__ == "__main__":
    sys.exit(main())
