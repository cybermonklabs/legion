import { expect, test } from "bun:test";
import path from "node:path";

// The row of //bazel/bun:git_index_ids_test, a `git_index = "ids"` target (runner.sh
// --git-index-ids): its copy's index lists the declared source files with their object ids, what
// census_structure reads from it (ls-files -s, a work-tree grep) answers, and the repository holds
// no object, which is what makes the index cheap for a large tree.
const root = path.resolve(import.meta.dir, "../..");
const payload = "bazel/bun/testdata/git-index-payload.txt";

test("the index records the declared data file with its object id", () => {
  const listed = Bun.spawnSync(["git", "ls-files", "-z", "-s"], { cwd: root });
  expect(listed.exitCode).toBe(0);
  const entries = listed.stdout.toString().split("\0").filter(Boolean);
  const indexed = entries.find((entry) => entry.endsWith(`\t${payload}`));
  expect(indexed).toBeDefined();
  const hashed = Bun.spawnSync(["git", "hash-object", payload], { cwd: root });
  expect(hashed.exitCode).toBe(0);
  expect(indexed?.split(" ")[1]).toBe(hashed.stdout.toString().trim());
  expect(entries.some((entry) => entry.endsWith("\tbazel/bun/runner.sh"))).toBe(true);
});

test("Git searches the bytes of the declared data file", () => {
  const grep = Bun.spawnSync(
    ["git", "grep", "-l", "-z", "-F", "-e", "contributes these bytes", "--", payload],
    { cwd: root }
  );
  expect(grep.exitCode).toBe(0);
  expect(grep.stdout.toString()).toBe(`${payload}\0`);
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
