import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import ts from "typescript";
import { runCensus } from "../web/scripts/census/census";
import { withoutGitVariables } from "../web/scripts/census/git";
import shims, { isReExport } from "../web/scripts/census/groups/shims";

const GROUPS = join(import.meta.dir, "../web/scripts/census/groups");
const SRC = "packages/dispatch/web/src";

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function scratch(): string {
  const directory = mkdtempSync(join(tmpdir(), "census-test-"));
  made.push(directory);
  return directory;
}

// The file that the shims group passes with its owner while INFRA-7737 moves its importers.
const API_TYPES = `${SRC}/api/types.ts`;

// A git repository whose index holds files, each at its path from the root. It holds API_TYPES,
// declaring a name, unless files gives that path null.
function repository(files: Record<string, string | null>): string {
  const root = scratch();
  for (const [path, text] of Object.entries({ [API_TYPES]: "export type Zz = 1;\n", ...files })) {
    if (text === null) continue;
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  const env = withoutGitVariables(process.env);
  for (const args of [
    ["init", "-q"],
    ["add", "-A"],
  ]) {
    const run = Bun.spawnSync(["git", ...args], { cwd: root, env });
    expect(run.exitCode).toBe(0);
  }
  return root;
}

function statement(text: string): ts.Statement {
  const [first] = ts.createSourceFile("zz.ts", text, ts.ScriptTarget.Latest).statements;
  if (first === undefined) throw new Error(`no statement in ${text}`);
  return first;
}

describe("isReExport", () => {
  test.each([
    'export { api } from "./api/client";',
    'export type { Api } from "./api/client";',
    'export * from "./api/client";',
    'export * as zz from "./api/client";',
    'export import zz = require("./api/client");',
    'export = require("./api/client");',
    'module.exports = require("./api/client");',
    'module.exports.zz = require("./api/client");',
    'exports.zz = require("./api/client");',
  ])("%s forwards another module", (text) => {
    expect(isReExport(statement(text))).toBe(true);
  });

  test.each([
    "export const zz = 1;",
    'import { api } from "./api/client";',
    "export { zz };",
    'module.exports = require("./a", "./b");',
    'module.exports = load("./api/client");',
    "export = zz;",
  ])("%s does not", (text) => {
    expect(isReExport(statement(text))).toBe(false);
  });
});

describe("the shims group", () => {
  const FORWARD = 'export { api } from "./api/client";\n';

  test("a re-export-only file is a hit, and a file that also declares a name is none", async () => {
    const root = repository({
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/zz-shim.ts`]: FORWARD,
      [`${SRC}/zz-mixed.ts`]: `${FORWARD}export const zz = 1;\n`,
      [`${SRC}/zz-cjs.cts`]: 'module.exports = require("./api/client");\n',
    });
    const result = await shims.run(root);
    expect(result.filesRead).toBe(5);
    expect(result.hits.map((hit) => hit.path).sort()).toEqual([
      `${SRC}/zz-cjs.cts`,
      `${SRC}/zz-shim.ts`,
    ]);
    expect(result.counts).toEqual({
      "re-export-only files": 2,
      "chunk facades": 0,
      "passes with an owner": 0,
    });
  });

  test("a file that production code loads only with import() is a chunk facade, not a hit", async () => {
    const root = repository({
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/zz-parts.ts`]: FORWARD,
      [`${SRC}/zz-loader.ts`]: 'export const load = () => import("./zz-parts");\n',
      // A test's static import keeps no file from being a facade.
      [`${SRC}/zz-loader.test.ts`]: 'import { api } from "./zz-parts";\nexport const zz = api;\n',
    });
    const result = await shims.run(root);
    expect(result.hits).toEqual([]);
    expect(result.notes?.map((note) => note.path)).toEqual([`${SRC}/zz-parts.ts`]);
    expect(result.counts).toEqual({
      "re-export-only files": 0,
      "chunk facades": 1,
      "passes with an owner": 0,
    });
  });

  test("a file that a production file imports statically is a hit, even where another loads it with import()", async () => {
    const root = repository({
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/zz-parts.ts`]: FORWARD,
      [`${SRC}/zz-loader.ts`]: 'export const load = () => import("./zz-parts");\n',
      [`${SRC}/zz-user.ts`]: 'import { api } from "./zz-parts";\nexport const zz = api;\n',
    });
    const result = await shims.run(root);
    expect(result.hits.map((hit) => hit.path)).toEqual([`${SRC}/zz-parts.ts`]);
  });

  test("a file that another package loads with import() is a hit", async () => {
    const root = repository({
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/zz-parts.ts`]: FORWARD,
      "packages/proof-editor/src/zz-loader.ts":
        'export const load = () => import("../../dispatch/web/src/zz-parts");\n',
    });
    const result = await shims.run(root);
    expect(result.hits.map((hit) => hit.path)).toEqual([`${SRC}/zz-parts.ts`]);
  });

  test("a name resolves to one file in TypeScript's order, so a sibling .ts takes the import() from a .tsx", async () => {
    const root = repository({
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/zz-parts.ts`]: "export const parts = 1;\n",
      [`${SRC}/zz-parts.tsx`]: FORWARD,
      [`${SRC}/zz-loader.ts`]: 'export const load = () => import("./zz-parts");\n',
    });
    const result = await shims.run(root);
    expect(result.hits.map((hit) => hit.path)).toEqual([`${SRC}/zz-parts.tsx`]);
    expect(result.notes).toEqual([]);
  });

  const PARTS = {
    [`${SRC}/api/client.ts`]: "export const api = 1;\n",
    [`${SRC}/zz-parts.ts`]: FORWARD,
  };

  for (const loader of [
    'export const load = () => import ("./zz-parts");\n',
    'export const load = () => import /* chunk */ ("./zz-parts");\n',
    "export const load = () => import(`./zz-parts`);\n",
  ]) {
    test(`each form of import() loads: ${loader.trim()}`, async () => {
      const loaded = await shims.run(repository({ ...PARTS, [`${SRC}/zz-loader.ts`]: loader }));
      expect(loaded.hits).toEqual([]);
      expect(loaded.notes?.map((note) => note.path)).toEqual([`${SRC}/zz-parts.ts`]);
    });
  }

  const importers: [string, string][] = [
    [`${SRC}/zz-user.js`, 'import { api } from "./zz-parts.js";\nexport const zz = api;\n'],
    [`${SRC}/zz-user.ts`, 'export const zz = () => require("./zz-parts");\n'],
    [`${SRC}/zz-user.ts`, "export const zz = () => require(`./zz-parts`);\n"],
  ];
  for (const [path, text] of importers) {
    test(`a JavaScript importer or a require() call is a static import: ${text.trim()}`, async () => {
      const result = await shims.run(
        repository({
          ...PARTS,
          [`${SRC}/zz-loader.ts`]: 'export const load = () => import("./zz-parts");\n',
          [path]: text,
        })
      );
      expect(result.hits.map((hit) => hit.path)).toEqual([`${SRC}/zz-parts.ts`]);
    });
  }

  test("an entry file of an exports map is none, and a pattern key is a hit that names the manifest and the key", async () => {
    const manifest = {
      name: "@legion/proof-editor",
      exports: {
        ".": { types: "./src/index.ts", default: null },
        "./zz/*": "./src/zz/*.ts",
      },
    };
    const root = repository({
      "packages/proof-editor/package.json": JSON.stringify(manifest),
      "packages/proof-editor/src/index.ts": 'export * from "./lib";\n',
      "packages/proof-editor/src/lib.ts": "export const zz = 1;\n",
    });
    const result = await shims.run(root);
    expect(result.hits).toHaveLength(1);
    expect(result.hits[0]?.path).toBe("packages/proof-editor/package.json");
    expect(result.hits[0]?.detail).toContain('"./zz/*"');
  });

  test("web/src/api/types.ts passes with its owner, and a re-export-only file at another path is still a hit", async () => {
    const root = repository({
      [API_TYPES]: 'export type { Issue } from "@legion/contracts";\n',
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
      [`${SRC}/api/zz-types.ts`]: 'export type { Issue } from "@legion/contracts";\n',
    });
    const result = await shims.run(root);
    expect(result.hits.map((hit) => hit.path)).toEqual([`${SRC}/api/zz-types.ts`]);
    expect(result.notes).toEqual([
      {
        path: API_TYPES,
        detail:
          "re-exports only; it passes with the owner INFRA-7737 while that issue's parts move its importers",
      },
    ]);
    expect(result.counts).toEqual({
      "re-export-only files": 1,
      "chunk facades": 0,
      "passes with an owner": 1,
    });
  });

  test("the pass of web/src/api/types.ts is a hit when that file does not exist", async () => {
    const root = repository({
      [API_TYPES]: null,
      [`${SRC}/api/client.ts`]: "export const api = 1;\n",
    });
    const result = await shims.run(root);
    expect(result.hits).toEqual([
      {
        path: API_TYPES,
        detail:
          "the pass with the owner INFRA-7737 names a file that does not exist: remove the pass from census/groups/shims.ts",
      },
    ]);
  });
});

describe("runCensus", () => {
  function probe(filesRead: number, hits: number): string {
    const groups = scratch();
    writeFileSync(
      join(groups, "zz-probe.ts"),
      `export default { name: "zz-probe", async run() { return { filesRead: ${filesRead}, hits: ${JSON.stringify(
        Array.from({ length: hits }, (_, i) => ({ path: `zz${i}`, detail: "probe" }))
      )}, counts: {} }; } };\n`
    );
    return groups;
  }

  async function census(groups: string, names: string[], skip: string[] = []) {
    const lines: string[] = [];
    const status = await runCensus(groups, scratch(), names, skip, (line) => lines.push(line));
    return { status, output: lines.join("\n") };
  }

  test("every group in the directory runs, and a hit fails the run", async () => {
    const { status, output } = await census(probe(1, 1), []);
    expect(status).toBe(1);
    expect(output).toContain("group zz-probe");
    expect(output).toContain("hit zz0: probe");
  });

  test("a group with no hit passes, and one that read 0 files is UNKNOWN and fails", async () => {
    expect((await census(probe(1, 0), [])).status).toBe(0);
    const { status, output } = await census(probe(0, 0), ["zz-probe"]);
    expect(status).toBe(1);
    expect(output).toContain("UNKNOWN: group zz-probe read 0 files");
  });

  test("a --group or --skip name with no group file fails and is printed", async () => {
    for (const run of [census(GROUPS, ["shims", "zz-none"]), census(GROUPS, [], ["zz-none"])]) {
      const { status, output } = await run;
      expect(status).toBe(1);
      expect(output).toContain("no census group named zz-none");
    }
  });

  test("--skip with --group fails and names --skip, and a skip of every group fails", async () => {
    const both = await census(probe(1, 0), ["zz-probe"], ["zz-probe"]);
    expect(both.status).toBe(2);
    expect(both.output).toContain("--skip");
    const none = await census(probe(1, 0), [], ["zz-probe"]);
    expect(none.status).toBe(1);
    expect(none.output).toContain("UNKNOWN: no census group runs");
  });
});
