import { expect, test } from "bun:test";
import path from "node:path";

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
