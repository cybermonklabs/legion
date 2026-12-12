"""Behavior tests for the retained, declared OMP release archive boundary."""

import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import omp_release


class OmpReleaseTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(
            prefix="omp-release-", dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        )
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.archive = self.root / "retained.tar.gz"
        self.archive.write_bytes(b"the original verified archive bytes")
        self.pin = self.root / ".omp-pin"
        self.pin.write_text("github:example/oh-my-pi@18.0.0-build\n")
        self.dockerfile = self.root / "worker.Dockerfile"
        self.dockerfile.write_text(
            "FROM example\nARG OMP_SHA256=" + hashlib.sha256(self.archive.read_bytes()).hexdigest() + "\n",
        )
        self.output = self.root / "releases"

    def materialize(self, archive=None):
        return omp_release.materialize(
            self.archive if archive is None else archive, self.pin, self.dockerfile, self.output,
        )

    def test_retains_exact_archive_bytes_at_the_rig_file_release_layout(self):
        relative = self.materialize()
        self.assertEqual(str(relative), "example/oh-my-pi/releases/download/v18.0.0-build/omp-v18.0.0-build-linux-x64.tar.gz")
        self.assertEqual((self.output / relative).read_bytes(), self.archive.read_bytes())
        self.assertTrue((self.output / "ROOT").is_file())
        self.archive.unlink()
        self.assertEqual((self.output / relative).read_bytes(), b"the original verified archive bytes")

    def test_declared_file_uri_reads_archive_beneath_reserved_and_unicode_path_bytes(self):
        runfiles = self.root / "runfiles with spaces #?% caf\u00e9\n"
        self.output = runfiles / "omp" / "releases"
        relative = self.materialize()
        (runfiles / "bash").symlink_to("/bin/bash")
        environment = {
            **os.environ,
            "TEST_SRCDIR": str(runfiles),
            "LEGION_TOOL_PATH": "",
            "LEGION_TOOL_FILES": "",
            "LEGION_TOOL_DIRS": "LEGION_OMP_RELEASES",
            "LEGION_OMP_RELEASES": "omp/releases/ROOT",
            "LEGION_CHECKOUT_STATE_TOOL": "",
            "LEGION_BUN_CHECKOUT_INSTALL": "",
            "LEGION_WRAPPED_TEST": "bash",
        }
        result = subprocess.run(
            [
                "bash", str(Path(__file__).with_name("with-tools.sh")), "-c",
                'exec curl --fail --silent --show-error "$SKILL_SCENARIOS_OMP_RELEASES/$1"',
                "archive-uri", str(relative),
            ],
            env=environment, capture_output=True, check=True, timeout=10,
        )
        self.assertEqual(result.stdout, self.archive.read_bytes())

    def test_missing_or_relative_archive_refuses_without_publishing(self):
        for archive in (self.root / "missing.tar.gz", Path("relative.tar.gz")):
            with self.subTest(archive=archive), self.assertRaisesRegex(ValueError, "LEGION_OMP_RELEASE_ARCHIVE"):
                self.materialize(archive)
            self.assertFalse(self.output.exists())

    def test_wrong_archive_bytes_refuse_without_a_release_input(self):
        self.archive.write_bytes(b"different archive")
        with self.assertRaisesRegex(ValueError, "retained OMP archive has sha256"):
            self.materialize()
        self.assertFalse((self.output / "ROOT").exists())
        self.assertEqual(list(self.output.rglob("*.tar.gz")), [])

    def test_changed_authoritative_digest_refuses_the_old_archive(self):
        self.dockerfile.write_text("ARG OMP_SHA256=" + "a" * 64 + "\n")
        with self.assertRaisesRegex(ValueError, "worker.Dockerfile pins " + "a" * 64):
            self.materialize()
        self.assertFalse((self.output / "ROOT").exists())

    def test_invalid_pin_or_digest_refuses_before_copying(self):
        for pin in ("github:../oh-my-pi@v1", "github:example/repo@../v1", "other:example/repo@v1"):
            with self.subTest(pin=pin):
                self.pin.write_text(pin)
                with self.assertRaisesRegex(ValueError, ".omp-pin"):
                    self.materialize()
                self.assertFalse(self.output.exists())
        self.pin.write_text("github:example/oh-my-pi@18.0.0-build")
        for digest in ("", "ARG OMP_SHA256=" + "A" * 64, self.dockerfile.read_text() * 2):
            with self.subTest(digest=digest):
                self.dockerfile.write_text(digest)
                with self.assertRaisesRegex(ValueError, "one ARG OMP_SHA256"):
                    self.materialize()
                self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
