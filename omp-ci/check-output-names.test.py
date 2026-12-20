#!/usr/bin/env python3
"""Tests check-output-names.py on small fixture archives, with a placeholder term in PRIVATE_NAME_TERMS.

    OMP_PRIVATE_NAMES_CHECK=<legion main's check-private-names.sh> python3 omp-ci/check-output-names.test.py

Each fixture is an outer artifact ZIP holding a nested Bun-style ZIP. A finding fixture must make the check exit 1 and
leave a record with no member name in it; an unreadable or unsupported archive must make it exit 2; the clean fixture
must pass with a record that covers every archive and member.
"""
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "check-output-names.py")
CHECK = os.environ.get("OMP_PRIVATE_NAMES_CHECK", "")
TERM = "quokkaharbor"
# The first rule's token and the third rule's host, put together here so that no line of this file holds either.
RULE_ONE = "agent" + "-" + "c"
RULE_THREE = "build" + ".internal" + ".zz"
# Bun's runner's JUnit suite name, which the third rule's pattern matches, put together the same way.
BUN_SUITE = "bun" + ".internal" + ".tests"
BUN_CASE = BUN_SUITE + ".test.js.node.test.parallel.test-module-wrap.js"
HOST_LABEL = "names a private internal host"
TERM_LABEL = "names a term of the deployment's own list"


def zip_bytes(members):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, data in members:
            archive.writestr(name, data)
    return buffer.getvalue()


def artifact(nested_members, outer_extra=()):
    """An artifact ZIP holding bun-linux-x64.zip, which holds nested_members, and build-info.txt."""
    nested = zip_bytes(nested_members)
    return zip_bytes([("bun-linux-x64.zip", nested), ("build-info.txt", b"triplet=bun-linux-x64\n"), *outer_extra])


CLEAN = [("bun-linux-x64/bun", b"\x7fELF\x02\x01\x00\x00binary\x00\xff\xfe payload"), ("bun-linux-x64/LICENSE", b"MIT\n")]


class CheckOutputNames(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)

    def run_check(self, archives):
        paths = []
        for name, data in archives:
            path = os.path.join(self.dir.name, name)
            with open(path, "wb") as f:
                f.write(data)
            paths.append(path)
        record = os.path.join(self.dir.name, "record.json")
        env = {k: v for k, v in os.environ.items() if k != "GITHUB_EVENT_NAME"}
        env["PRIVATE_NAME_TERMS"] = TERM
        result = subprocess.run([sys.executable, SCRIPT, "--check", CHECK, "--record", record, *paths], env=env,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
        with open(record, encoding="utf-8") as f:
            text = f.read()
        return result.returncode, json.loads(text), text, result.stdout

    def finding(self, nested_members, outer_extra=()):
        status, record, text, output = self.run_check([("bun-linux-x64.zip", artifact(nested_members, outer_extra))])
        self.assertEqual(status, 1, output)
        self.assertEqual(record["result"], "finding")
        self.assertNotIn("archives", record)
        self.assertNotIn(TERM, text.lower())
        self.assertNotIn(TERM, output.lower())
        self.assertIn("check-private-names: PRIVATE_NAME_TERMS: 1 term read", record["check"]["output"])
        return record

    def test_clean_passes_and_covers_every_member(self):
        outer = artifact(CLEAN)
        logs = zip_bytes([("0_build linux-x64.txt", b"2026-12-20T13:00:00Z tree is at a7733435\n")])
        status, record, _, output = self.run_check([("bun-linux-x64.zip", outer), ("logs-attempt-1.zip", logs)])
        self.assertEqual(status, 0, output)
        self.assertEqual(record["result"], "pass")
        self.assertEqual(record["check"]["terms"], "check-private-names: PRIVATE_NAME_TERMS: 1 term read")
        self.assertEqual(record["check"]["exit"], 0)
        changed = [line for line in record["check"]["diff"] if line[:1] in "+-" and line[:3] not in ("+++", "---")]
        removed = [line[1:] for line in changed if line[:1] == "-"]
        added = [line[1:] for line in changed if line[:1] == "+"]
        self.assertEqual(len(removed), 1, changed)
        self.assertIn(" -I ", removed[0])
        self.assertEqual(len(added), 3, changed)
        self.assertIn(removed[0].replace(" -I ", " -a "), added)
        allow = [line for line in added if line.lstrip().startswith("[[ $2 =~ ")]
        self.assertEqual(len(allow), 1, changed)
        self.assertTrue(allow[0].endswith(" ]] && return"), allow)
        first, second = record["archives"]
        self.assertEqual(first["sha256"], hashlib.sha256(outer).hexdigest())
        self.assertEqual(second["name"], "logs-attempt-1.zip")
        nested = next(m for m in first["members"] if m["name"] == "bun-linux-x64.zip")
        self.assertEqual([m["name"] for m in nested["archive"]], [name for name, _ in CLEAN])
        for member, (_, data) in zip(nested["archive"], CLEAN):
            self.assertEqual(member["bytes"], len(data))
            self.assertEqual(member["sha256"], hashlib.sha256(data).hexdigest())
        self.assertEqual(record["aliases"], 5)

    def test_term_in_a_nested_member_name(self):
        self.finding([*CLEAN, (f"bun-linux-x64/{TERM}.txt", b"nothing here\n")])

    def test_term_in_an_outer_member_name(self):
        self.finding(CLEAN, [(f"{TERM}/verdict.json", b"{}\n")])

    def test_term_in_an_artifact_name(self):
        status, record, text, output = self.run_check([(f"test-{TERM}-attempt-1.zip", artifact(CLEAN))])
        self.assertEqual(status, 1, output)
        self.assertNotIn(TERM, text.lower())

    def test_term_in_nul_bearing_binary_content(self):
        self.finding([("bun-linux-x64/bun", b"\x7fELF\x00\x00\x01" + TERM.encode() + b"\x00\x00\x02")])

    def test_term_beside_invalid_utf8(self):
        self.finding([("bun-linux-x64/bun", b"\x7fELF\xff" + TERM.encode() + b"\xfe\xfd")])

    def test_rule_one_beside_invalid_utf8(self):
        self.finding([("bun-linux-x64/bun", b"text\xff" + RULE_ONE.encode() + b"\xfftext\n")])

    def test_rule_three_in_the_outer_artifact(self):
        self.finding(CLEAN, [("notes.txt", f"from {RULE_THREE}\n".encode())])

    def test_term_in_a_member_named_like_a_lockfile(self):
        self.finding([*CLEAN, ("bun-linux-x64/bun.lock", f"{TERM}\n".encode())])

    def junit(self, line):
        """The check's run over a test artifact whose JUnit file holds line."""
        xml = f'<testsuites name="x">\n  <testcase name="a" classname="{line}" time="0.1"/>\n</testsuites>\n'
        return self.run_check([("test-linux-x64-attempt-1.zip",
                                zip_bytes([("comparison/build.junit/non-bun-test-results.xml", xml.encode())]))])

    def test_bun_runner_junit_names_pass(self):
        for line in (BUN_SUITE, BUN_CASE, BUN_SUITE + ".test.js.bun.loader.keyed-load.test.ts"):
            with self.subTest(line=line):
                status, record, _, output = self.junit(line)
                self.assertEqual(status, 0, output)
                self.assertEqual(record["result"], "pass")

    def test_names_near_bun_runner_junit_names_are_hosts(self):
        near = ("B" + BUN_SUITE[1:], BUN_SUITE + ".corp", "x-" + BUN_SUITE, BUN_SUITE + "x", BUN_SUITE + ".test.corp",
                BUN_SUITE + ".test.js.node.example.com", "B" + BUN_SUITE[1:] + ".test.a.js", BUN_SUITE + ".tests.a.js")
        for line in near:
            with self.subTest(line=line):
                status, record, _, output = self.junit(line)
                self.assertEqual(status, 1, output)
                self.assertTrue(any(HOST_LABEL in out for out in record["check"]["output"]), output)

    def test_a_host_beside_bun_runner_junit_names_is_found(self):
        status, record, _, output = self.junit(f"{BUN_CASE} {RULE_THREE}")
        self.assertEqual(status, 1, output)
        self.assertTrue(any(HOST_LABEL in out for out in record["check"]["output"]), output)

    def test_a_term_beside_bun_runner_junit_names_is_found(self):
        status, record, text, output = self.junit(f"{BUN_CASE} {TERM}")
        self.assertEqual(status, 1, output)
        self.assertTrue(any(TERM_LABEL in out for out in record["check"]["output"]), output)
        self.assertNotIn(TERM, text.lower())

    def test_a_term_inside_a_bun_runner_class_name_is_found(self):
        status, record, text, output = self.junit(f"{BUN_SUITE}.test.{TERM}.js")
        self.assertEqual(status, 1, output)
        self.assertTrue(any(TERM_LABEL in out for out in record["check"]["output"]), output)
        self.assertNotIn(TERM, text.lower())

    def test_unreadable_archive_fails(self):
        outer = bytearray(artifact(CLEAN))
        outer[40:60] = b"\x00" * 20
        status, record, text, output = self.run_check([("bun-linux-x64.zip", bytes(outer))])
        self.assertEqual(status, 2, output)
        self.assertEqual(record["result"], "error")
        self.assertNotIn("archives", record)

    def test_truncated_archive_fails(self):
        status, record, _, output = self.run_check([("bun-linux-x64.zip", artifact(CLEAN)[:100])])
        self.assertEqual(status, 2, output)
        self.assertEqual(record["result"], "error")

    def test_unsupported_nested_archive_fails(self):
        import gzip

        status, record, text, output = self.run_check(
            [("bun-linux-x64.zip", artifact([*CLEAN, ("bun-linux-x64/extra.gz", gzip.compress(TERM.encode()))]))])
        self.assertEqual(status, 2, output)
        self.assertIn("gzip", record["error"])
        self.assertNotIn(TERM, text.lower())

    def test_unreadable_nested_zip_fails(self):
        status, record, _, output = self.run_check(
            [("bun-linux-x64.zip", artifact([("broken.zip", b"not a ZIP")]))])
        self.assertEqual(status, 2, output)

    def test_a_directory_name_is_scanned(self):
        self.finding([*CLEAN, (f"{TERM}/", b"")])

    def test_a_check_other_than_the_pinned_copy_fails(self):
        global CHECK
        changed = os.path.join(self.dir.name, "check-private-names.sh")
        with open(CHECK, "rb") as f, open(changed, "wb") as out:
            out.write(f.read() + b"\n# changed\n")
        saved, CHECK = CHECK, changed
        try:
            status, record, _, output = self.run_check([("bun-linux-x64.zip", artifact(CLEAN))])
        finally:
            CHECK = saved
        self.assertEqual(status, 2, output)
        self.assertIn("not legion main's copy", record["error"])


if __name__ == "__main__":
    if not os.path.isfile(CHECK):
        sys.exit("OMP_PRIVATE_NAMES_CHECK names no copy of legion main's check-private-names.sh")
    unittest.main(verbosity=2)
