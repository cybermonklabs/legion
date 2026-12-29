"""The fonts a browser launcher of bazel/chromium.bzl gives the browser it runs."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SOURCE = Path("chromium.bzl")
MARK = '_LAUNCHER = """\\\n'
PROGRAM = "chromium-1248/chrome-linux64/chrome"
STUB = """\
#!/bin/sh
printf 'FONTCONFIG_FILE=%s\\n' "${FONTCONFIG_FILE-<unset>}"
printf 'FONTCONFIG_PATH=%s\\n' "${FONTCONFIG_PATH-<unset>}"
printf 'FONTCONFIG_SYSROOT=%s\\n' "${FONTCONFIG_SYSROOT-<unset>}"
printf 'ARGUMENTS=%s\\n' "$*"
"""
HOST = {
    "FONTCONFIG_FILE": "/host/host.conf",
    "FONTCONFIG_PATH": "/host/fontconfig",
    "FONTCONFIG_SYSROOT": "/host/sysroot",
    "PATH": "/usr/bin:/bin",
}


def template():
    text = SOURCE.read_text()
    start = text.index(MARK) + len(MARK)
    return text[start:text.index('"""', start)]


class Fonts(unittest.TestCase):
    def setUp(self):
        body = template()
        for part in ("#!/bin/sh", "FONTCONFIG_FILE", "{binary}", "{env}"):
            self.assertIn(part, body, "chromium.bzl's _LAUNCHER is not the launcher template")
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name) / "playwright_chromium_linux_amd64"
        self.program = self.root / PROGRAM
        self.program.parent.mkdir(parents=True)
        self.program.write_text(body.format(binary=self.program.name, env=""))
        self.program.chmod(0o755)
        stub = self.program.with_name(self.program.name + ".real")
        stub.write_text(STUB)
        stub.chmod(0o755)
        self.bundled = self.root / "fonts.conf"
        self.bundled.write_text("<fontconfig/>\n")
        self.named = self.root / "own.conf"
        self.named.write_text("<fontconfig/>\n")

    def launch(self, **environment):
        done = subprocess.run([str(self.program), "--headless"], env={**HOST, **environment},
                              capture_output=True, text=True, check=True)
        read = dict(line.split("=", 1) for line in done.stdout.splitlines())
        self.assertEqual(read["ARGUMENTS"], "--headless", "the launcher did not run the program")
        return read

    def test_an_inherited_fontconfig_file_reaches_no_browser(self):
        read = self.launch()
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.bundled))
        self.assertEqual(read["FONTCONFIG_PATH"], "<unset>")
        self.assertEqual(read["FONTCONFIG_SYSROOT"], "<unset>")

    def test_the_file_a_test_names_replaces_the_declared_fonts(self):
        read = self.launch(LEGION_TEST_FONTCONFIG_FILE=str(self.named))
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.named))
        self.assertEqual(read["FONTCONFIG_PATH"], "<unset>")
        self.assertEqual(read["FONTCONFIG_SYSROOT"], "<unset>")

    def test_an_empty_name_keeps_the_declared_fonts(self):
        read = self.launch(LEGION_TEST_FONTCONFIG_FILE="")
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.bundled))


if __name__ == "__main__":
    os.umask(0o022)
    unittest.main()
