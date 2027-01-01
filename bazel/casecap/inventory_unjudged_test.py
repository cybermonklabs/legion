"""bazel/test-inventory.sh itself, run on a repository of one Bun target with a saved graph: the runner
of a command that files_run does not judge fails the inventory, which names the target."""

import json
import os
import shutil
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main

BAZEL = Path(__file__).resolve().parent.parent
# The inventory and every module it imports. bazel/go/testhooks_off.py reads the Go test files, and
# this repository holds none, so an empty stub stands for it.
FILES = ("test-inventory.sh", "bazel_patterns.py", "ratchet_moves.py", "size_ratchet.py", "slow_tests.py",
         "casecap/bun_timeouts.py", "casecap/graph.py", "casecap/stale.py", "go/go_build_tags.py",
         "go/go_name_lists.py")


def inventory(words):
    """(exit status, the last line, the ::error lines) of the inventory, where //pkg:t runs `bun test`
    with words."""
    with TemporaryDirectory() as root:
        for name in FILES:
            Path(root, "bazel", name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(BAZEL / name, Path(root, "bazel", name))
        files = {
            "bazel/go/testhooks_off.py": "",
            "package.json": json.dumps({"name": "root", "workspaces": ["pkg"]}),
            "bun.lock": "{}",
            "pkg/package.json": json.dumps({"name": "pkg"}),
            "pkg/BUILD.bazel": 'bun_test(name = "t")\n',
            "pkg/test/a.test.ts": 'import { test } from "bun:test";\ntest("a", () => {});\n',
        }
        for path, text in files.items():
            Path(root, path).parent.mkdir(parents=True, exist_ok=True)
            Path(root, path).write_text(text)
        args = ["$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--", "bun", "test", *words]
        attributes = {
            "srcs": ["//bazel/bun:runner.sh"],
            "data": ["//pkg:test/a.test.ts", "//:bun.lock", "//:package.json", "//pkg:package.json"],
            "tags": ["bun-runner", "bun-case-cap"],
            "args": args,
        }
        Path(root, "rules.jsonl").write_text(json.dumps({"type": "RULE", "rule": {
            "name": "//pkg:t", "ruleClass": "sh_test",
            "attribute": [{"name": key, "stringListValue": values} for key, values in attributes.items()],
        }}) + "\n")
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", root]
        subprocess.run([*git, "init", "-q"], check=True)
        subprocess.run([*git, "add", "-A"], check=True)
        subprocess.run([*git, "commit", "-qm", "one Bun target"], check=True)
        env = {key: value for key, value in os.environ.items()
               if key not in ("GITHUB_ACTIONS", "LEGION_BASE_SHA", "LEGION_INVENTORY_FINDINGS")}
        run = subprocess.run(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=root,
                             env={**env, "BAZEL": "/bin/false"}, capture_output=True, text=True, timeout=120)
        lines = run.stdout.splitlines()
        return run.returncode, lines[-1:], [line for line in lines if line.startswith("::error")], run.stderr


class InventoryTest(TestCase):
    def test_the_inventory_names_the_target_of_a_command_it_cannot_judge(self):
        named = ("::error:://pkg:t: the inventory cannot tell which files its Bun command runs: pkg/nope names no "
                 "declared file")
        status, last, errors, stderr = inventory(["./test/a.test.ts", "./nope", ".."])
        self.assertEqual(last, ["test inventory: complete"], stderr[-2000:])
        self.assertEqual(status, 1)
        self.assertEqual(len([line for line in errors if line.startswith(named)]), 1, errors)
        self.assertIn("::error file=pkg/test/a.test.ts::pkg/test/a.test.ts is in no Bazel test target: add it to a "
                      "test target, or name it in EXCLUDED of bazel/test-inventory.sh with the reason", errors)
        # Control: the same target with a command files_run judges holds its file, and no line names it.
        status, last, errors, stderr = inventory(["./test/a.test.ts"])
        self.assertEqual(last, ["test inventory: complete"], stderr[-2000:])
        self.assertEqual([line for line in errors if "pkg/test/a.test.ts" in line or "//pkg:t: the inventory" in line],
                         [])


if __name__ == "__main__":
    main()
