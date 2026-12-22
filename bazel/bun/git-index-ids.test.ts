import { expect, test } from "bun:test";
import path from "node:path";

// The row of //bazel/bun:git_index_ids_test, a `git_index = "ids"` target (runner.sh
// --git-index-ids): its copy's index lists the declared source files with their object ids, what
// census_structure reads from it (ls-files -s, a work-tree grep) answers, and the repository holds
// no object, which is what makes the index cheap for a large tree.
const root = path.resolve(import.meta.dir, "../..");
const self = "bazel/bun/git-index-ids.test.ts";

test("the index lists each declared file with its object id", () => {
  const listed = Bun.spawnSync(["git", "ls-files", "-z", "-s"], { cwd: root });
  expect(listed.exitCode).toBe(0);
  const entries = listed.stdout.toString().split("\0").filter(Boolean);
  const own = entries.find((entry) => entry.endsWith(`\t${self}`));
  expect(own).toBeDefined();
  const id = own?.split(" ")[1] ?? "";
  const hashed = Bun.spawnSync(["git", "hash-object", self], { cwd: root });
  expect(hashed.stdout.toString().trim()).toBe(id);
  expect(entries.some((entry) => entry.endsWith("\tbazel/bun/runner.sh"))).toBe(true);
});

test("a work-tree grep finds a declared file's text", () => {
  const grep = Bun.spawnSync(["git", "grep", "-l", "-F", "git_index_ids_test"], { cwd: root });
  expect(grep.exitCode).toBe(0);
  expect(grep.stdout.toString().split("\n")).toContain(self);
});

test("the repository holds no object", () => {
  const counted = Bun.spawnSync(["git", "count-objects", "-v"], { cwd: root });
  expect(counted.exitCode).toBe(0);
  const fields = Object.fromEntries(
    counted.stdout
      .toString()
      .trim()
      .split("\n")
      .map((line) => line.split(": "))
  );
  expect([fields.count, fields["in-pack"]]).toEqual(["0", "0"]);
});
