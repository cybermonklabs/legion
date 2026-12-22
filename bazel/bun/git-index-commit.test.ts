import { expect, test } from "bun:test";
import path from "node:path";

// The row of //bazel/bun:git_index_commit_test, a `git_index = "objects"` target whose `before`
// commits its copy, as pi-legion's lanes do (packages/pi-legion/BUILD.bazel's _LANES_BEFORE): the
// runner's index wrote each file's object (git add), so the commit holds every file the index
// lists. An index of object ids alone (git_index = "ids") holds no object, and the commit then
// fails.
test("a before commits every file the copy's index lists", () => {
  const root = path.resolve(import.meta.dir, "../..");
  const git = (...args: string[]) => {
    const run = Bun.spawnSync(["git", ...args], { cwd: root });
    expect(run.exitCode).toBe(0);
    return run.stdout.toString().split("\0").filter(Boolean).sort();
  };
  const listed = git("ls-files", "-z");
  expect(listed).toContain("bazel/bun/git-index-commit.test.ts");
  expect(git("ls-tree", "-r", "-z", "--name-only", "HEAD")).toEqual(listed);
});
