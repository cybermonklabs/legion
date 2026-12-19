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

import { type CensusHit, type CensusResult, runCensus } from "../../web/scripts/census/census";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed } from "./committed-tree";

// The runner of `web/scripts/census/census.ts`, run in this process over a directory of group
// files each row writes, each of which answers a fixed result: the rows hold what the runner does
// with the groups it finds and the results they give. CS7 runs the command over its own groups,
// for what it does with its arguments before any group runs, and the `names` group's own rows
// (`census-names.test.ts`) hold the command as CI runs it.

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-structure");

/** A group file named `name` whose run answers `result`, with the repository it was handed as
 *  the name of one more count, so a row reads that the runner hands each group the root. */
function group(name: string, result: CensusResult): string {
  return (
    `export default {\n  name: ${JSON.stringify(name)},\n  async run(root) {\n` +
    `    const result = ${JSON.stringify(result)};\n` +
    '    return { ...result, counts: { ...result.counts, ["root " + root]: 1 } };\n  },\n};\n'
  );
}

/** A directory of the group files `groups`, by name, and the repository the rows hand the runner,
 *  which no group reads. */
function directory(groups: Readonly<Record<string, CensusResult>>): {
  groups: string;
  root: string;
} {
  const dir = scratch();
  const groupsDirectory = join(dir, "groups");
  mkdirSync(groupsDirectory);
  for (const [name, result] of Object.entries(groups)) {
    writeFileSync(join(groupsDirectory, `${name}.ts`), group(name, result));
  }
  return { groups: groupsDirectory, root: join(dir, "repo") };
}

/** The runner over `groups` with the flags `names` and the `--skip` flags `skip`: its exit status
 *  and the lines it printed, the repository's path in them written `<repo>`. */
async function census(
  { groups, root }: { groups: string; root: string },
  names: readonly string[],
  skip: readonly string[] = []
): Promise<{ code: number; lines: string[] }> {
  const lines: string[] = [];
  const code = await runCensus(groups, root, names, {
    print: (line) => lines.push(line),
    skip,
  });
  return { code, lines: lines.map((line) => line.replaceAll(root, "<repo>")) };
}

/** A group file named `name`, scoped or not, whose run counts each prefix its options hand it. */
function pathsGroup(name: string, scoped: boolean): string {
  return (
    `export default {\n  name: ${JSON.stringify(name)},\n  scoped: ${scoped},\n` +
    "  async run(_root, options) {\n" +
    '    const counts = Object.fromEntries(options.paths.map((path) => ["path " + path, 1]));\n' +
    "    return { filesRead: 1, hits: [], counts };\n  },\n};\n"
  );
}

/** A directory of the group files `scoped` and `plain`, made by `pathsGroup`. */
function pathsDirectory(): string {
  const groupsDirectory = join(scratch(), "groups");
  mkdirSync(groupsDirectory);
  writeFileSync(join(groupsDirectory, "scoped.ts"), pathsGroup("scoped", true));
  writeFileSync(join(groupsDirectory, "plain.ts"), pathsGroup("plain", false));
  return groupsDirectory;
}

/** The runner over `groups` with the flags `names` and the prefixes `paths`. */
async function scopedCensus(
  groups: string,
  names: readonly string[],
  paths: readonly string[]
): Promise<{ code: number; lines: string[] }> {
  const lines: string[] = [];
  const code = await runCensus(groups, "/repo", names, {
    print: (line) => lines.push(line),
    paths,
  });
  return { code, lines };
}

const clean = (filesRead: number, kind: string): CensusResult => ({
  filesRead,
  hits: [],
  counts: { [kind]: filesRead },
});

/** What the runner prints of a group made by `clean`. */
const cleanLines = (name: string, filesRead: number, kind: string): string[] => [
  `group ${name}`,
  `files read: ${filesRead}`,
  `count ${kind}: ${filesRead}`,
  "count root <repo>: 1",
];

// Two group files, written in the other order than their names', each run in the order of the
// names.
test("CS1: with no --group the runner runs every group file of the directory", async () => {
  const groups = directory({ beta: clean(2, "bees"), alpha: clean(1, "apples") });
  expect(await census(groups, [])).toEqual({
    code: 0,
    lines: [...cleanLines("alpha", 1, "apples"), ...cleanLines("beta", 2, "bees")],
  });
});

test("CS2: --group runs only the named groups, in the order of the flags", async () => {
  const groups = directory({
    alpha: clean(1, "apples"),
    beta: clean(2, "bees"),
    gamma: clean(3, "grapes"),
  });
  expect(await census(groups, ["gamma", "alpha"])).toEqual({
    code: 0,
    lines: [...cleanLines("gamma", 3, "grapes"), ...cleanLines("alpha", 1, "apples")],
  });
});

// The name it knows is not run either: a run that names a group with no file runs nothing.
test("CS3: a --group name with no group file fails and prints the name", async () => {
  const groups = directory({ alpha: clean(1, "apples"), beta: clean(2, "bees") });
  expect(await census(groups, ["alpha", "nope"])).toEqual({
    code: 1,
    lines: ["UNKNOWN: no census group named nope; the groups are: alpha, beta"],
  });
});

test("CS4: a group that reads 0 files prints UNKNOWN and fails", async () => {
  const groups = directory({ alpha: clean(1, "apples"), empty: clean(0, "nothing") });
  expect(await census(groups, [])).toEqual({
    code: 1,
    lines: [
      ...cleanLines("alpha", 1, "apples"),
      "group empty",
      "files read: 0",
      "UNKNOWN: group empty read 0 files",
      "count nothing: 0",
      "count root <repo>: 1",
    ],
  });
});

test("CS5: a group that reports a hit fails", async () => {
  const groups = directory({
    alpha: clean(1, "apples"),
    hits: {
      filesRead: 2,
      hits: [{ path: "web/src/app.ts", detail: "a planted hit" }],
      counts: { "planted hits": 1 },
    },
  });
  expect(await census(groups, [])).toEqual({
    code: 1,
    lines: [
      ...cleanLines("alpha", 1, "apples"),
      "group hits",
      "files read: 2",
      "hit web/src/app.ts: a planted hit",
      "count planted hits: 1",
      "count root <repo>: 1",
    ],
  });
});

// `CensusHit` is the type the groups build their hits in, so a result whose hits are written in
// it is a group's result. Two hits, so the order is read too.
test("CS6: a group's hits, each a CensusHit, print their path and detail in their order", async () => {
  const hits: CensusHit[] = [
    { path: "web/src/b.ts", detail: "the first hit" },
    { path: "web/src/a.ts", detail: "the second hit" },
  ];
  const typed: CensusResult = { filesRead: 2, hits, counts: {} };
  expect(await census(directory({ typed }), [])).toEqual({
    code: 1,
    lines: [
      "group typed",
      "files read: 2",
      "hit web/src/b.ts: the first hit",
      "hit web/src/a.ts: the second hit",
      "count root <repo>: 1",
    ],
  });
});

test("CS8: --paths with no --group exits 2 naming the flag, and runs no group", async () => {
  expect(await scopedCensus(pathsDirectory(), [], ["web/src/a/"])).toEqual({
    code: 2,
    lines: ["UNKNOWN: --paths takes exactly one --group, whose group is scoped; it names 0"],
  });
});

test("CS9: --paths with a group that is not scoped exits 2 naming the flag and the group", async () => {
  expect(await scopedCensus(pathsDirectory(), ["plain"], ["web/src/a/"])).toEqual({
    code: 2,
    lines: ["UNKNOWN: --paths takes a scoped group, and group plain is not scoped"],
  });
});

test("CS10: --paths with two groups exits 2 naming the flag, and runs no group", async () => {
  expect(await scopedCensus(pathsDirectory(), ["scoped", "plain"], ["web/src/a/"])).toEqual({
    code: 2,
    lines: ["UNKNOWN: --paths takes exactly one --group, whose group is scoped; it names 2"],
  });
});

test("CS11: a scoped group gets each --paths prefix, and with no --paths every group runs with none", async () => {
  const groups = pathsDirectory();
  expect(await scopedCensus(groups, ["scoped"], ["web/src/a/", "web/src/b.ts"])).toEqual({
    code: 0,
    lines: [
      "group scoped",
      "files read: 1",
      "count path web/src/a/: 1",
      "count path web/src/b.ts: 1",
    ],
  });
  expect(await scopedCensus(groups, [], [])).toEqual({
    code: 0,
    lines: ["group plain", "files read: 1", "group scoped", "files read: 1"],
  });
});

/** The census command with the arguments `args`, run in the repository `repo`: its exit status
 *  and the lines it printed. It prints nothing on stderr. */
async function command(
  repo: string,
  args: readonly string[]
): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, script, ...args],
    bound: "short",
    cwd: repo,
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.trimEnd().split("\n") };
}

// The repository holds no group directory, so the groups each run lists are those beside
// `census.ts`, whichever groups are there. The name with no group file lists them through the
// runner, and each malformed flag through the command's own listing, so the two lists agree where
// the command hands the runner the directory it lists. The `--group` with no name follows one
// that names a group, which does not run.
test(
  "CS7: a --group with no name after it or an empty one, and an unknown flag, exit 2 naming the argument and the groups; a --group name with no group file exits 1",
  async () => {
    const repo = committed(scratch, { "README.md": "A repository with no census groups.\n" });
    const unknown = await command(repo, ["--group", "nope"]);
    const groups = /^UNKNOWN: no census group named nope; the groups are: (.+)$/.exec(
      unknown.lines.join("\n")
    )?.[1];
    expect(unknown).toEqual({
      code: 1,
      lines: [`UNKNOWN: no census group named nope; the groups are: ${groups}`],
    });
    expect(groups?.split(", ")).toContain("names");
    const malformed = (fault: string) => ({
      code: 2,
      lines: [
        `UNKNOWN: ${fault}; each argument is --group <name>, --skip <name> or --paths <prefix>, and the groups are: ${groups}`,
      ],
    });
    expect(await command(repo, ["--group", "names", "--group"])).toEqual(
      malformed("Option '--group <value>' argument missing")
    );
    expect(await command(repo, ["--group="])).toEqual(
      malformed("Option '--group <value>' argument is empty")
    );
    expect(await command(repo, ["--bogus"])).toEqual(malformed("Unknown option '--bogus'"));
    expect(await command(repo, ["--skip="])).toEqual(
      malformed("Option '--skip <value>' argument is empty")
    );
  },
  rowLimit("short", "short", "short", "short", "short")
);

test("CS8: a group file added after a run runs in the next run, in the order of the names", async () => {
  const groups = directory({ gamma: clean(3, "grapes"), beta: clean(2, "bees") });
  const before = [...cleanLines("beta", 2, "bees"), ...cleanLines("gamma", 3, "grapes")];
  expect(await census(groups, [])).toEqual({ code: 0, lines: before });
  writeFileSync(join(groups.groups, "alpha.ts"), group("alpha", clean(1, "apples")));
  expect(await census(groups, [])).toEqual({
    code: 0,
    lines: [...cleanLines("alpha", 1, "apples"), ...before],
  });
});

test("CS9: each --group name with no group file prints its line, and no group runs", async () => {
  const groups = directory({ alpha: clean(1, "apples") });
  expect(await census(groups, ["alpha", "nope", "also-nope"])).toEqual({
    code: 1,
    lines: [
      "UNKNOWN: no census group named nope; the groups are: alpha",
      "UNKNOWN: no census group named also-nope; the groups are: alpha",
    ],
  });
});

test("CS10: a group file whose default export names another group fails as UNKNOWN", async () => {
  const groups = directory({});
  writeFileSync(join(groups.groups, "alpha.ts"), group("beta", clean(1, "apples")));
  expect(await census(groups, [])).toEqual({
    code: 1,
    lines: [
      "group alpha",
      "UNKNOWN: group alpha: groups/alpha.ts exports no census group named alpha",
    ],
  });
});

test(
  "CS11: a --group whose value is an empty argument exits 2 as --group= does",
  async () => {
    const repo = committed(scratch, { "README.md": "A repository with no census groups.\n" });
    const equals = await command(repo, ["--group="]);
    expect(equals.code).toBe(2);
    expect(await command(repo, ["--group", ""])).toEqual(equals);
  },
  rowLimit("short", "short")
);

// CI's census_structure target runs `census:structure --skip design`, since census_design runs the
// design group. A group file added later runs there with no edit to the target, and its hit fails.
test("CS12: --skip runs every group file but the skipped ones, a group file added later among them", async () => {
  const groups = directory({ design: clean(4, "designs"), beta: clean(2, "bees") });
  expect(await census(groups, [], ["design"])).toEqual({
    code: 0,
    lines: cleanLines("beta", 2, "bees"),
  });
  const hit = { path: "web/src/zz.ts", detail: "zz-probe hit" };
  writeFileSync(
    join(groups.groups, "zz-probe.ts"),
    group("zz-probe", { filesRead: 1, hits: [hit], counts: {} })
  );
  expect(await census(groups, [], ["design"])).toEqual({
    code: 1,
    lines: [
      ...cleanLines("beta", 2, "bees"),
      "group zz-probe",
      "files read: 1",
      "hit web/src/zz.ts: zz-probe hit",
      "count root <repo>: 1",
    ],
  });
});

test("CS13: a --skip name with no group file fails, --skip with --group exits 2, and a --skip of every group fails", async () => {
  const groups = directory({ alpha: clean(1, "apples"), beta: clean(2, "bees") });
  expect(await census(groups, [], ["nope"])).toEqual({
    code: 1,
    lines: ["UNKNOWN: no census group named nope; the groups are: alpha, beta"],
  });
  expect(await census(groups, ["alpha"], ["beta"])).toEqual({
    code: 2,
    lines: ["UNKNOWN: --skip takes no --group; it names 1"],
  });
  expect(await census(groups, [], ["alpha", "beta"])).toEqual({
    code: 1,
    lines: ["UNKNOWN: no census group runs: the directory holds 2 group files, and --skip names 2"],
  });
});

// The `shims` group, run as `bun run census:structure --group shims` in `packages/dispatch` (the
// census_structure target runs it with the other groups), over a repository each row writes and
// stages: the group reads the tracked TypeScript files of the two packages, so a row can stage a
// file, or leave one untracked, between two runs.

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
