import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { type CensusHit, type CensusResult, runCensus } from "../../web/scripts/census/census";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed } from "./committed-tree";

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

/** The runner over `groups` with the flags `names`: its exit status and the lines it printed, the
 *  repository's path in them written `<repo>`. */
async function census(
  { groups, root }: { groups: string; root: string },
  names: readonly string[]
): Promise<{ code: number; lines: string[] }> {
  const lines: string[] = [];
  const code = await runCensus(groups, root, names, { print: (line) => lines.push(line) });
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
    expect(groups?.split(", ")).toContain("scripts");
    const malformed = (fault: string) => ({
      code: 2,
      lines: [
        `UNKNOWN: ${fault}; each argument is --group <name> or --paths <prefix>, and the groups are: ${groups}`,
      ],
    });
    expect(await command(repo, ["--group", "scripts", "--group"])).toEqual(
      malformed("Option '--group <value>' argument missing")
    );
    expect(await command(repo, ["--group="])).toEqual(
      malformed("Option '--group <value>' argument is empty")
    );
    expect(await command(repo, ["--bogus"])).toEqual(malformed("Unknown option '--bogus'"));
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "the manifests group allows the three Dispatch manifests and refuses a nested fourth",
  async () => {
    const allowed = {
      "package.json": "{}",
      "packages/dispatch/package.json": "{}",
      "packages/dispatch/e2e/package.json": "{}",
      "packages/dispatch/web/src/fonts/inter/package.json": "{}",
      "packages/dispatchish/package.json": "{}",
    };
    const clean = await command(committed(scratch, allowed), ["--group", "manifests"]);
    expect(clean.code).toBe(0);

    const stray = "packages/dispatch/foo/package.json";
    const dirty = await command(committed(scratch, { ...allowed, [stray]: "{}" }), [
      "--group",
      "manifests",
    ]);
    expect(dirty.code).toBe(1);
    expect(dirty.lines.filter((line) => line.startsWith("hit "))).toEqual([
      `hit ${stray}: a package.json under packages/dispatch beyond the three it holds`,
    ]);
  },
  rowLimit("short", "short")
);
