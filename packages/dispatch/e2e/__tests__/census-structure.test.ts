import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";
import {
  type CensusGroup,
  type CensusHit,
  type CensusResult,
  runCensus,
} from "../../web/scripts/census/census";
import { rowLimit, runBounded } from "./bounded-subprocess";

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-structure");
const git = hostTool("git");
const dispatch = "packages/dispatch";
const proof = "packages/proof-editor";
const shim = 'export { a } from "./a";\n';
const declaration = "export const zz = 1;\n";

function writeFiles(root: string, files: Readonly<Record<string, string>>) {
  for (const [path, text] of Object.entries(files)) {
    const file = join(root, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  }
}

async function fixture(files: Readonly<Record<string, string>>) {
  if (git === null) throw new Error("no git on PATH");
  const gitPath = git;
  const root = scratch("repo");
  const cwd = join(root, dispatch);
  mkdirSync(cwd, { recursive: true });
  const env = {
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
    GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
    GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
    GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
    PATH: `${dirname(gitPath)}${delimiter}${process.env.PATH ?? ""}`,
    TMPDIR: scratch("tmp"),
  };
  const run = (argv: string[], cwd: string) =>
    runBounded({ argv, cwd, env, from: import.meta.url, bound: "short" });
  const gitRun = async (...args: string[]) => {
    const { code, stderr } = await run([gitPath, ...args], root);
    if (code !== 0) throw new Error(`git ${args.join(" ")} exited ${code}: ${stderr}`);
  };
  await gitRun("init", "-q", "--template=");
  writeFiles(root, files);
  await gitRun("add", "--all");
  return {
    write: (path: string, text: string) => writeFiles(root, { [path]: text }),
    stage: (...paths: string[]) => gitRun("add", "--", ...paths),
    command: async (...args: string[]): Promise<Run> => {
      const { code, stdout, stderr } = await run([process.execPath, script, ...args], cwd);
      expect(stderr).toBe("");
      return { code, lines: stdout.trimEnd().split("\n") };
    },
  };
}

interface Run {
  code: number;
  lines: string[];
}

function expectShims(run: Run, filesRead: number, paths: readonly string[]) {
  expect(run.code).toBe(paths.length === 0 ? 0 : 1);
  expect(run.lines.slice(0, 2)).toEqual(["group shims", `files read: ${filesRead}`]);
  const hits = run.lines.filter((line) => line.startsWith("hit "));
  expect(hits.map((line) => line.slice(4, line.indexOf(": "))).sort()).toEqual([...paths].sort());
  expect(run.lines).toContain(`count hits: ${paths.length}`);
}

const forms = {
  "named.ts": shim,
  "type.ts": 'export type { A } from "./a";',
  "star.ts": 'export * from "./a";',
  "namespace.ts": 'export * as n from "./a";',
  "import-equals.cts": 'export import shapes = require("./shapes.cjs");',
  "export-equals.cts": 'export = require("./shapes.cjs");',
  "module-exports.cts": 'module.exports = require("./shapes.cjs");',
  "module-property.cts": 'module.exports.shapes = require("./shapes.cjs");',
  "exports-property.cts": 'exports.shapes = require("./shapes.cjs");',
  "jsx.tsx": shim,
  "two.ts": `${shim}export * from "./b";`,
};

const notShims = {
  "type-star.ts": 'export type * from "./a";',
  "type-namespace.ts": 'export type * as n from "./a";',
  "declaration.ts": declaration,
  "import-then-export.ts": 'import { a } from "./a"; export { a };',
  "qualified.cts": "export import N = Foo.Bar;",
  "no-export.cts": 'import shapes = require("./shapes.cjs");',
  "type-import-equals.cts": 'export import type shapes = require("./shapes.cjs");',
  "object.cts": "module.exports = { a: 1 };",
  "variable.cts": "module.exports = require(name);",
  "extra-argument.cts": 'module.exports = require("./a", "./b");',
  "brackets.cts": 'exports["shapes"] = require("./shapes.cjs");',
  "empty.ts": "",
  "comments.ts": `// ${shim}`,
};

test(
  "shims form table: only the listed re-exports, with no extra statement, are hits",
  async () => {
    const files: Record<string, string> = {};
    const paths: string[] = [];
    for (const [name, source] of Object.entries(forms)) {
      const path = `${dispatch}/src/${name}`;
      files[path] = source;
      files[`${dispatch}/controls/${name}`] = `${source}\n${declaration}`;
      paths.push(path);
    }
    for (const [name, source] of Object.entries(notShims)) {
      files[`${dispatch}/controls/${name}`] = source;
    }
    const repo = await fixture(files);
    expectShims(await repo.command("--group", "shims"), Object.keys(files).length, paths);
  },
  rowLimit("short", "short", "short")
);

function groupSource(name: string, result: CensusResult): string {
  return `export default { name: ${JSON.stringify(name)}, async run(root) {
    const result = ${JSON.stringify(result)};
    return { ...result, counts: { ...result.counts, ["repo " + root]: 1 } };
  } };`;
}

const result = (filesRead: number, counts: CensusResult["counts"] = {}): CensusResult => ({
  filesRead,
  hits: [],
  counts,
});

function runner(groups: Readonly<Record<string, CensusResult>>) {
  const groupDirectory = scratch("groups");
  const root = scratch("runner-repo");
  for (const [name, value] of Object.entries(groups)) {
    writeFileSync(join(groupDirectory, `${name}.ts`), groupSource(name, value));
  }
  return {
    groupDirectory,
    run: async (...names: string[]) => {
      const lines: string[] = [];
      const code = await runCensus(groupDirectory, root, names, (line) =>
        lines.push(line.replaceAll(root, "<repo>"))
      );
      return { code, lines };
    },
  };
}

const groupLines = (name: string, files: number, ...counts: string[]) => [
  `group ${name}`,
  `files read: ${files}`,
  ...counts,
  "count repo <repo>: 1",
];

test("the runner accepts groups, results and hits through its shared contract", async () => {
  const hit: CensusHit = { path: "web/src/api.ts", detail: "planted hit" };
  const group: CensusGroup = {
    name: "probe",
    async run(): Promise<CensusResult> {
      return { filesRead: 2, hits: [hit], counts: { hits: 1, other: 0 } };
    },
  };
  const probe = await group.run("<repo>");
  expect(await runner({ [group.name]: probe }).run()).toEqual({
    code: 1,
    lines: groupLines(
      "probe",
      2,
      "hit web/src/api.ts: planted hit",
      "count hits: 1",
      "count other: 0"
    ),
  });
});

test("no flags discovers a newly added group and runs every group in name order", async () => {
  const repo = runner({ c: result(3), b: result(2, { birds: 2 }) });
  const previous = [...groupLines("b", 2, "count birds: 2"), ...groupLines("c", 3)];
  expect(await repo.run()).toEqual({ code: 0, lines: previous });
  writeFileSync(join(repo.groupDirectory, "a.ts"), groupSource("a", result(1)));
  expect(await repo.run()).toEqual({
    code: 0,
    lines: [...groupLines("a", 1), ...previous],
  });
});

test("the runner runs only the selected groups, in either flag order", async () => {
  const repo = runner({ a: result(1), b: result(2), unselected: result(0) });
  const a = groupLines("a", 1);
  const b = groupLines("b", 2);
  expect(await repo.run("b", "a")).toEqual({ code: 0, lines: [...b, ...a] });
  expect(await repo.run("a", "b")).toEqual({ code: 0, lines: [...a, ...b] });
});

test("the runner reports every unknown name before running any group", async () => {
  const repo = runner({ a: result(1) });
  const unknown = "UNKNOWN: no census group named nope; the groups are: a";
  expect(await repo.run("nope")).toEqual({ code: 1, lines: [unknown] });
  expect(await repo.run("a", "nope", "also-nope")).toEqual({
    code: 1,
    lines: [unknown, "UNKNOWN: no census group named also-nope; the groups are: a"],
  });
});

test("a group that reads nothing fails even where another group passes", async () => {
  const repo = runner({ a: result(1), empty: result(0) });
  expect(await repo.run()).toEqual({
    code: 1,
    lines: [...groupLines("a", 1), ...groupLines("empty", 0, "UNKNOWN: group empty read 0 files")],
  });
});

test("the runner refuses a group whose name differs from its file name", async () => {
  const repo = runner({});
  writeFileSync(join(repo.groupDirectory, "a.ts"), groupSource("b", result(1)));
  expect(await repo.run()).toEqual({
    code: 1,
    lines: ["group a", "UNKNOWN: group a: groups/a.ts exports no census group named a"],
  });
});

test(
  "the command finds its groups beside the script and reads the repository at cwd",
  async () => {
    const repo = await fixture({ [`${dispatch}/src/file.ts`]: declaration });
    expect(await repo.command("--group", "shims")).toEqual({
      code: 0,
      lines: ["group shims", "files read: 1", "count hits: 0"],
    });
  },
  rowLimit("short", "short", "short")
);

test(
  "malformed flags name the fault and list groups without running them",
  async () => {
    const repo = await fixture({ "README.md": "No census group directory here.\n" });
    const unknown = await repo.command("--group", "nope");
    const prefix = "UNKNOWN: no census group named nope; the groups are: ";
    const names = unknown.lines[0]?.slice(prefix.length);
    expect(names?.split(", ")).toContain("shims");
    expect(unknown).toEqual({ code: 1, lines: [`${prefix}${names}`] });
    for (const [args, fault] of [
      [["--group", "names", "--group"], "Option '--group <value>' argument missing"],
      [["--group="], "Option '--group <value>' argument is empty"],
      [["--group", ""], "Option '--group <value>' argument is empty"],
      [["--bogus"], "Unknown option '--bogus'"],
    ] as const) {
      expect(await repo.command(...args), JSON.stringify(args)).toEqual({
        code: 2,
        lines: [`UNKNOWN: ${fault}; each argument is --group <name>, and the groups are: ${names}`],
      });
    }
  },
  rowLimit("short", "short", "short", "short", "short", "short", "short")
);

test(
  "shims reads all tracked TypeScript file kinds in both packages, including tests and upstream",
  async () => {
    const hits = [
      `${dispatch}/web/src/shim.ts`,
      `${dispatch}/e2e/__tests__/shim.tsx`,
      `${proof}/src/shim.mts`,
      `${proof}/upstream/shim.cts`,
      `${proof}/upstream/shim.d.ts`,
    ];
    const repo = await fixture({
      ...Object.fromEntries(hits.map((path) => [path, shim])),
      [`${dispatch}/package.json`]: JSON.stringify({
        exports: { ".": "./api.ts", "./types": "./api.d.ts" },
      }),
      [`${dispatch}/api.ts`]: shim,
      [`${dispatch}/api.d.ts`]: shim,
      [`${dispatch}/non-shim.ts`]: declaration,
      [`${dispatch}/shim.js`]: shim,
      "packages/outside/shim.ts": shim,
    });
    expectShims(await repo.command("--group", "shims"), 6, hits);
  },
  rowLimit("short", "short", "short")
);

test(
  "a tracked nested manifest exempts its own entry file but an untracked one does not",
  async () => {
    const e2e = `${dispatch}/e2e`;
    const api = `${e2e}/api.ts`;
    const other = `${e2e}/other.ts`;
    const manifest = `${e2e}/package.json`;
    const sameNameAtPackageRoot = `${dispatch}/api.ts`;
    const repo = await fixture({ [api]: shim, [other]: shim, [sameNameAtPackageRoot]: shim });
    repo.write(manifest, JSON.stringify({ exports: { ".": "./api.ts" } }));
    expectShims(await repo.command("--group", "shims"), 3, [api, other, sameNameAtPackageRoot]);
    await repo.stage(manifest);
    expectShims(await repo.command("--group", "shims"), 2, [other, sameNameAtPackageRoot]);
  },
  rowLimit("short", "short", "short", "short", "short")
);

for (const [label, target, remaining] of [
  ["literal target", "./src/a.ts", ["b.ts"]],
  ["one condition", { types: "./src/a.ts" }, ["b.ts"]],
  ["two conditions", { import: { types: "./src/a.ts" } }, ["b.ts"]],
  ["fallback array", ["./src/a.ts", "./src/b.ts"], []],
  ["null", null, ["a.ts", "b.ts"]],
] as const) {
  test(
    `shims exemptions from exports: ${label}`,
    async () => {
      const repo = await fixture({
        [`${proof}/package.json`]: JSON.stringify({ exports: { "./x": target } }),
        [`${proof}/src/a.ts`]: shim,
        [`${proof}/src/b.ts`]: shim,
        [`${proof}/src/neighbor.ts`]: shim,
      });
      const hits = [...remaining, "neighbor.ts"].map((file) => `${proof}/src/${file}`);
      expectShims(await repo.command("--group", "shims"), hits.length, hits);
    },
    rowLimit("short", "short", "short")
  );
}

for (const [key, target] of [
  ["./public/*", "./src/public/*.ts"],
  ["./public/*", "./src/entry.ts"],
  ["./x", "./src/*.ts"],
  ["./x", { import: [null, "./src/*.ts"] }],
  ["./public/internal/*", null],
] as const) {
  test(
    `shims refuses an exports pattern (${key}: ${JSON.stringify(target)}) even without shims`,
    async () => {
      const manifest = `${proof}/package.json`;
      const repo = await fixture({
        [manifest]: JSON.stringify({ exports: { [key]: target } }),
        [`${proof}/src/entry.ts`]: declaration,
      });
      const run = await repo.command("--group", "shims");
      expect(run.code).toBe(1);
      expect(run.lines.slice(0, 2)).toEqual(["group shims", "files read: 1"]);
      const hits = run.lines.filter((line) => line.startsWith("hit "));
      expect(hits).toHaveLength(1);
      expect(hits[0]).toStartWith(`hit ${manifest}: `);
      expect(hits[0]).toContain(key);
      repo.write(manifest, JSON.stringify({ exports: {} }));
      expectShims(await repo.command("--group", "shims"), 1, []);
    },
    rowLimit("short", "short", "short", "short")
  );
}

test(
  "the census reads staged new files but not untracked files",
  async () => {
    const staged = `${dispatch}/staged.ts`;
    const repo = await fixture({ [`${dispatch}/already.ts`]: declaration });
    repo.write(staged, shim);
    repo.write(`${dispatch}/untracked.ts`, shim);
    await repo.stage(staged);
    expectShims(await repo.command("--group", "shims"), 2, [staged]);
  },
  rowLimit("short", "short", "short", "short")
);
