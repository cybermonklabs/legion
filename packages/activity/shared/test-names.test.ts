import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunTestExtensions, bunTestForms, root } from "./package-files.fixture";

const build = readFileSync(join(root, "BUILD.bazel"), "utf8");

function list(name: string): string[] | undefined {
  const items = new RegExp(`^${name} = \\[([^\\]]*)\\]`, "m").exec(build)?.[1];
  return items === undefined
    ? undefined
    : Array.from(items.matchAll(/"([^"]*)"/g), ([, item]) => item ?? "");
}

test("BUILD.bazel gives a bun_test target each file name that bun test runs", () => {
  expect(list("_BUN_TEST_FORMS")).toEqual(bunTestForms);
  expect(list("_BUN_TEST_EXTENSIONS")).toEqual(bunTestExtensions);
  expect(build).not.toMatch(/"\*\*\/\*\.test\.tsx?"/);
});
