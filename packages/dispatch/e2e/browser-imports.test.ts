import { afterEach, expect, test } from "bun:test";
import { globSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const generator = fileURLToPath(new URL("./browser-imports.ts", import.meta.url));
const roots: string[] = [];

afterEach(() => {
  for (const root of roots.splice(0)) rmSync(root, { recursive: true, force: true });
});

function walk(tests: Record<string, string>) {
  const root = mkdtempSync(join(tmpdir(), "import-walk-"));
  roots.push(root);
  mkdirSync(join(root, "web"));
  const shared: Record<string, string> = {
    "web/reader.ts": "export const load = (path: string) => import(path);",
    "web/shared.ts": "export const shared = 1;",
  };
  const named = (names: string[]) => Object.fromEntries(names.map((name) => [name, name]));
  const names = Object.keys(tests);
  for (const [name, source] of Object.entries({ ...shared, ...tests }))
    writeFileSync(join(root, name), source);
  const request = {
    directory: "web",
    stack: "none",
    files: named(Object.keys(shared)),
    specs: named(names),
    groups: Object.fromEntries(
      names.map((name, group) => [
        `group_${group + 1}`,
        { specs: [name.slice("web/".length)], out: `out/${group + 1}` },
      ])
    ),
    reads: {},
    unit_reads: { "reader.ts": ["./"] },
    dynamic_readers: ["reader.ts"],
  };
  writeFileSync(join(root, "request.json"), JSON.stringify(request));
  const { exitCode, stderr } = Bun.spawnSync([process.execPath, generator, "request.json"], {
    cwd: root,
  });
  return {
    exitCode,
    stderr: stderr.toString(),
    written: globSync("out/*/web/*", { cwd: root }).sort(),
  };
}

test("groups that share a reader of the directory each get their own test alone", () => {
  const { exitCode, stderr, written } = walk({
    "web/one.test.ts": 'import "./reader";',
    "web/two.test.ts": 'import "./reader";',
  });
  expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
  expect(written).toEqual([
    "out/1/web/one.test.ts",
    "out/1/web/reader.ts",
    "out/1/web/shared.ts",
    "out/2/web/reader.ts",
    "out/2/web/shared.ts",
    "out/2/web/two.test.ts",
  ]);
});

test("a group that imports another group's test is refused by name", () => {
  const { exitCode, stderr } = walk({
    "web/one.test.ts": 'import "./two.test";',
    "web/two.test.ts": 'import "./shared";',
  });
  expect(exitCode).toBe(1);
  expect(stderr).toContain(
    "group_1: web/two.test.ts is read by the closure but is not among the group's declared files"
  );
  expect(stderr).not.toContain("group_2: ");
});
