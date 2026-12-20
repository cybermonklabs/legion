import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[3]
POST = Path(__file__).with_name("post.mjs")
SCRIPTS = ROOT / ".github/scripts"
PARSER = SCRIPTS / "ci-log-parse.py"
ORDERS = ("per-stream", "stderr-first", "stdout-first", "stdout-in-block")


class PostCommandSafety(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="remote-cache-post-", dir=os.environ.get("TEST_TMPDIR"))
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.action = self.work / ".github/actions/remote-cache-drain"
        self.action.mkdir(parents=True)
        self.scripts = self.work / ".github/scripts"
        self.scripts.mkdir()
        self.helper = self.action.parent / "setup-bazel/remote-cache.sh"
        self.helper.parent.mkdir()
        self.helper.write_text("printf '\\r::warning::post-child-stdout\\n'\nprintf '\\t::error::post-child-stderr\\n' >&2\nexit 23\n")
        shutil.copyfile(POST, self.action / "post.mjs")
        for name in ("ci-log-command", "ci-log-templates.txt"):
            shutil.copyfile(SCRIPTS / name, self.scripts / name)
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith("CI_LOG_STEP_") and k not in ("BASH_ENV", "ENV", "NODE_OPTIONS")}
        self.env["RUNNER_TEMP"] = str(self.work)
        self.env["GITHUB_ACTIONS"] = "true"

    def post(self, *, env=None, node_args=()):
        return subprocess.run([shutil.which("node"), *node_args, str(self.action / "post.mjs")],
                              env=self.env if env is None else env, capture_output=True, timeout=20)

    def rows(self, result):
        stdout, stderr = self.work / "stdout", self.work / "stderr"
        stdout.write_bytes(result.stdout)
        stderr.write_bytes(result.stderr)
        parsed = subprocess.run([sys.executable, str(PARSER), str(stdout), str(stderr)],
                                capture_output=True, check=True, timeout=10)
        return [line.split("\t", 3) for line in parsed.stdout.decode().splitlines() if line]

    def test_child_commands_are_inert_and_drain_status_survives(self):
        result = self.post()
        self.assertEqual(result.returncode, 23, result.stderr)
        self.assertIn(b"post-child-stdout", result.stderr)
        self.assertIn(b"post-child-stderr", result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertFalse(any(row[2] in ("error", "warning") for row in self.rows(result)))
        control = subprocess.run(["bash", str(self.helper), "drain"], capture_output=True, env=self.env, timeout=10)
        for order in ORDERS:
            self.assertEqual(sum(row[0] == order and row[2] in ("error", "warning")
                                 for row in self.rows(control)), 2)

    def test_local_child_output_stays_plain(self):
        env = dict(self.env, GITHUB_ACTIONS="")
        result = self.post(env=env)
        self.assertEqual(result.returncode, 23, result.stderr)
        for order in ORDERS:
            self.assertEqual(sum(row[0] == order and row[2] in ("error", "warning")
                                 for row in self.rows(result)), 2)

    def test_checkout_path_is_literal_shell_data(self):
        planted = self.work / "checkout '$(touch injected)"
        planted.mkdir()
        self.work.joinpath(".github").rename(planted / ".github")
        result = subprocess.run([shutil.which("node"), str(planted / ".github/actions/remote-cache-drain/post.mjs")],
                                env=self.env, capture_output=True, cwd=self.work, timeout=20)
        self.assertEqual(result.returncode, 23, result.stderr)
        self.assertFalse(self.work.joinpath("injected").exists())
        self.assertFalse(any(row[2] in ("error", "warning") for row in self.rows(result)))

    def test_bootstrap_spawn_error_is_safe_and_never_runs_drain(self):
        hook = self.work / "bootstrap-error.mjs"
        hook.write_text('import child from "node:child_process";\n'
                        'import { syncBuiltinESMExports } from "node:module";\n'
                        'const original = child.spawnSync;\n'
                        'child.spawnSync = (command, args, options) => args?.[0] === "-pec"\n'
                        '  ? {error: new Error("planted bootstrap\\r\\n##[warning]post-bootstrap-injection")}\n'
                        '  : original(command, args, options);\n'
                        'syncBuiltinESMExports();\n')
        result = self.post(node_args=("--import", str(hook)))
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn(b"planted bootstrap", result.stderr)
        self.assertNotIn(b"post-child-stdout", result.stdout + result.stderr)
        self.assertFalse(any(row[2] in ("error", "warning") for row in self.rows(result)))

    def test_spawn_error_is_one_escaped_own_annotation(self):
        hook = self.work / "spawn-error.mjs"
        hook.write_text('import child from "node:child_process";\n'
                        'import { syncBuiltinESMExports } from "node:module";\n'
                        'const original = child.spawnSync;\n'
                        'child.spawnSync = (command, args, options) => args?.[1] === "drain"\n'
                        '  ? {error: new Error("planted spawn\\r\\n::warning::post-own-injection")}\n'
                        '  : original(command, args, options);\n'
                        'syncBuiltinESMExports();\n')
        result = self.post(node_args=("--import", str(hook)))
        self.assertEqual(result.returncode, 1, result.stderr)
        for order in ORDERS:
            own = [row for row in self.rows(result) if row[0] == order and row[2] == "error"]
            self.assertEqual(len(own), 1, result.stderr)
            self.assertIn("planted spawn%0D%0A::warning::post-own-injection", own[0][3])
            self.assertFalse(any(row[0] == order and row[2] == "warning" for row in self.rows(result)))

    def test_local_spawn_error_uses_plain_escaped_command(self):
        hook = self.work / "local-error.mjs"
        hook.write_text('import child from "node:child_process";\n'
                        'import { syncBuiltinESMExports } from "node:module";\n'
                        'const original = child.spawnSync;\n'
                        'child.spawnSync = (command, args, options) => args?.[1] === "drain"\n'
                        '  ? {error: new Error("local spawn\\r\\n::warning::post-local-injection")}\n'
                        '  : original(command, args, options);\n'
                        'syncBuiltinESMExports();\n')
        result = self.post(env=dict(self.env, GITHUB_ACTIONS=""), node_args=("--import", str(hook)))
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertNotIn(b"::stop-commands::", result.stderr)
        for order in ORDERS:
            own = [row for row in self.rows(result) if row[0] == order and row[2] == "error"]
            self.assertEqual(len(own), 1, result.stderr)
            self.assertIn("local spawn%0D%0A::warning::post-local-injection", own[0][3])
            self.assertFalse(any(row[0] == order and row[2] == "warning" for row in self.rows(result)))

    def test_stale_prior_step_guard_does_not_expose_child_output(self):
        token = self.work / "old-token"
        token.write_text("0123456789abcdef0123456789abcdef")
        env = dict(self.env, CI_LOG_STEP_TOKEN_FILE=str(token),
                   CI_LOG_STEP_SINK="/proc/2147483647/fd/9",
                   CI_LOG_STEP_WRITER=str(self.scripts / "ci-log-command"))
        result = self.post(env=env)
        self.assertEqual(result.returncode, 23, result.stderr)
        self.assertFalse(any(row[2] in ("error", "warning") for row in self.rows(result)))

    def test_bootstrap_failure_cannot_run_drain_or_inject_commands(self):
        self.scripts.joinpath("ci-log-templates.txt").unlink()
        planted = self.work / "checkout\n##[warning]post-bootstrap-injection"
        self.work.joinpath(".github").rename(planted)
        result = subprocess.run([shutil.which("node"), str(planted / "actions/remote-cache-drain/post.mjs")],
                                env=self.env, capture_output=True, timeout=10)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn(b"post-child-stdout", result.stdout + result.stderr)
        for order in ORDERS:
            self.assertFalse(any(row[0] == order and row[2] == "warning" for row in self.rows(result)))


if __name__ == "__main__":
    unittest.main()
