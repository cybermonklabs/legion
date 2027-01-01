import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const OUTLINE = [
  /(^|\/)issue-tree$/,
  /(^|\/)IssueTree$/,
  /(^|\/)outline-reads$/,
  /(^|\/)presets$/,
  /(^|\/)plan-order$/,
  /(^|\/)plan-filter\//,
  /(^|\/)useTreeKeymap$/,
  /(^|\/)slots\/view-plan$/,
];

test("the timeline's folder imports nothing of the outline, which goes away", () => {
  const files = readdirSync(import.meta.dir).filter((name) => /\.tsx?$/.test(name));
  const imports = files.flatMap((name) =>
    [
      ...readFileSync(join(import.meta.dir, name), "utf8").matchAll(/(?:from |import\()"([^"]+)"/g),
    ].map(([, path]) => [name, path ?? ""] as const)
  );
  expect(imports.filter(([, path]) => path.startsWith(".")).length).toBeGreaterThan(files.length);
  expect(
    imports
      .filter(([, path]) => OUTLINE.some((pattern) => pattern.test(path)))
      .map(([name, path]) => `${name} imports ${path}`)
  ).toEqual([]);
});
