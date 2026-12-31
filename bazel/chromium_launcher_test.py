"""The fonts a browser launcher of bazel/chromium.bzl gives the browser it runs."""

import subprocess
import tempfile
import unittest
from pathlib import Path

SOURCE = Path("chromium.bzl")
MARK = '_LAUNCHER = """\\\n'
WRITES_IT = "rctx.file(program, _LAUNCHER.format("
PROGRAM = "chromium-1248/chrome-linux64/chrome"
WEBKIT_ENV = 'export LIBGL_DRIVERS_PATH="$root/runtime/usr/lib/x86_64-linux-gnu/dri"\n'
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
    if not any(line.strip().startswith(WRITES_IT) for line in text.splitlines()):
        raise AssertionError(f"chromium.bzl writes no launcher from _LAUNCHER: {WRITES_IT} is not in it")
    start = text.index(MARK) + len(MARK)
    return text[start:text.index('"""', start)]


class Fonts(unittest.TestCase):
    def setUp(self):
        self.body = template()
        for part in ("#!/bin/sh", "FONTCONFIG_FILE", "{binary}", "{env}"):
            self.assertIn(part, self.body, "chromium.bzl's _LAUNCHER is not the launcher template")
        self.write(env="")

    def write(self, env):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name) / "playwright_chromium_linux_amd64"
        self.program = self.root / PROGRAM
        self.program.parent.mkdir(parents=True)
        self.program.write_text(self.body.format(binary=self.program.name, env=env))
        self.program.chmod(0o755)
        stub = self.program.with_name(self.program.name + ".real")
        stub.write_text(STUB)
        stub.chmod(0o755)
        self.bundled = self.root / "fonts.conf"
        self.bundled.write_text("<fontconfig/>\n")
        self.named = self.root / "own.conf"
        self.named.write_text("<fontconfig/>\n")

    def start(self, **environment):
        return subprocess.run([str(self.program), "--headless"], env={**HOST, **environment},
                              cwd=self.root, capture_output=True, text=True, check=False)

    def launch(self, **environment):
        done = self.start(**environment)
        self.assertEqual(done.returncode, 0, done.stderr)
        read = dict(line.split("=", 1) for line in done.stdout.splitlines())
        self.assertEqual(read["ARGUMENTS"], "--headless", "the launcher did not run the program")
        return read

    def test_an_inherited_fontconfig_file_reaches_no_browser(self):
        read = self.launch()
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.bundled))
        self.assertEqual(read["FONTCONFIG_PATH"], "<unset>")
        self.assertEqual(read["FONTCONFIG_SYSROOT"], "<unset>")

    def test_the_file_a_test_names_replaces_the_declared_fonts(self):
        read = self.launch(LEGION_BROWSER_FONTCONFIG_FILE=str(self.named))
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.named))
        self.assertEqual(read["FONTCONFIG_PATH"], "<unset>")
        self.assertEqual(read["FONTCONFIG_SYSROOT"], "<unset>")

    def test_an_empty_name_keeps_the_declared_fonts(self):
        read = self.launch(LEGION_BROWSER_FONTCONFIG_FILE="")
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.bundled))

    def test_a_name_fontconfig_would_not_read_runs_no_browser(self):
        empty = self.root / "empty.conf"
        empty.write_text("")
        unusable = {
            "a missing file": str(self.root / "gone.conf"),
            "a path relative to the caller's directory": self.named.name,
            "an empty file": str(empty),
            "a directory": str(self.root),
        }
        for kind, name in unusable.items():
            with self.subTest(kind):
                done = self.start(LEGION_BROWSER_FONTCONFIG_FILE=name)
                self.assertEqual(done.returncode, 2, done.stdout)
                self.assertEqual(done.stdout, "", "the launcher ran the program")
                self.assertIn("LEGION_BROWSER_FONTCONFIG_FILE", done.stderr)
                self.assertIn(name, done.stderr)

    def test_a_launcher_that_sets_more_variables_reads_the_same_fonts(self):
        self.write(env=WEBKIT_ENV)
        self.assertEqual(self.launch()["FONTCONFIG_FILE"], str(self.bundled))
        read = self.launch(LEGION_BROWSER_FONTCONFIG_FILE=str(self.named))
        self.assertEqual(read["FONTCONFIG_FILE"], str(self.named))
        self.assertEqual(read["FONTCONFIG_PATH"], "<unset>")


if __name__ == "__main__":
    unittest.main()
