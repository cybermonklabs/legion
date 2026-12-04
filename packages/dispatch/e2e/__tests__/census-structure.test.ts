import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { type CensusResult, runCensus } from "../../web/scripts/census/census";

// The runner of `web/scripts/census/census.ts`, run in this process over a directory of group
// files each row writes, each of which answers a fixed result: the rows hold what the runner does
// with the groups it finds and the results they give, and the `names` group's own rows
// (`census-names.test.ts`) hold the command as CI runs it.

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
  const code = await runCensus(groups, root, names, (line) => lines.push(line));
  return { code, lines: lines.map((line) => line.replaceAll(root, "<repo>")) };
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
