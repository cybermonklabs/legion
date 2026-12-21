import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import path from "node:path";

// The row of //bazel/bun:git_index_deadline_test, a git_index Bun target with a deadline and no
// services. Its test is deadline.sh's sh_test, so the copy runner.sh makes of its runfiles holds
// bazel/sh/deadline.sh, and the target's tracked list (bazel/bun/defs.bzl's <name>_tracked) must
// name it: git in the copy then reports no runner of the copy untracked.
test("the copy tracks every runner it holds, deadline.sh among them", () => {
  const root = path.resolve(import.meta.dir, "../..");
  expect(existsSync(path.join(root, "bazel/sh/deadline.sh"))).toBe(true);
  const listed = Bun.spawnSync(["git", "ls-files", "-z"], { cwd: root });
  const tracked = listed.stdout.toString().split("\0");
  expect(tracked).toContain("bazel/bun/runner.sh");
  expect(tracked).toContain("bazel/sh/deadline.sh");
  const others = Bun.spawnSync(["git", "ls-files", "--others", "-z"], { cwd: root });
  expect(others.exitCode).toBe(0);
  const runners = ["bazel/bun/runner.sh", "bazel/sh/deadline.sh"];
  const untracked = others.stdout.toString().split("\0");
  expect(untracked.filter((file) => runners.includes(file))).toEqual([]);
  const staged = Bun.spawnSync(["git", "cat-file", "-s", ":bazel/sh/deadline.sh"], { cwd: root });
  expect(staged.exitCode).toBe(0);
  expect(staged.stdout.toString().trim()).toBe("0");
  const working = Bun.spawnSync(
    ["git", "grep", "-l", "-F", "The hard outer deadline", "--", "bazel/sh/deadline.sh"],
    { cwd: root }
  );
  expect(working.exitCode).toBe(0);
  expect(working.stdout.toString().trim()).toBe("bazel/sh/deadline.sh");
});
