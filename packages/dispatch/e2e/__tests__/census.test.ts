/** Job: bun test cannot say what the census command does with a tree, its baselines and its base,
 *  so these rows run `e2e/tools/census/census.ts` in scratch git repositories this file writes.
 *
 *  Each repository holds one spec file and the `spec-choices` baseline, and each row runs the
 *  command against a base commit of its own (`--base`), so no row reaches the network. A planted
 *  spec is a string here, since a `.e2e.ts` file in this tree would join the browser suite's
 *  listings.
 */

import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

import { compareRule, updateRuleBaseline } from "../tools/census/items";
import { rule as specChoices } from "../tools/census/rules/spec-choices";
import { rowLimit, runBounded } from "./bounded-subprocess";

const censusScript = fileURLToPath(new URL("../tools/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-command");
// The git binary `git` on PATH runs, never a wrapper (docs/testing/bun-tests.md), linked as `git`
// into a directory of this file's own: the rows run it by that path, and the directory goes first
// on the census's PATH, so the census's own `git` is that binary too.
const withoutGit = skipWithout("git");
const gitDirectory = temporaryDirectory("census-command-git");
const git = join(gitDirectory, "git");
beforeAll(async () => {
  if (!withoutGit) symlinkSync(await gitBinary(gitDirectory), git);
});
const bun = process.execPath;

const baselineFile = "packages/dispatch/e2e/census-baselines/spec-choices.txt";
const cleanSpec = "packages/dispatch/e2e/clean.e2e.ts";
const plantedSpec = "packages/dispatch/e2e/planted.e2e.ts";
const cleanText =
  "/** A spec of the scratch tree.\n *  @stack real the server decides what the row reads */\nexport const clean = true;\n";
const noDeclaration = "export const planted = true;\n";
const noBehaviour = "/** A spec of the scratch tree.\n *  @stack real */\nexport const p = true;\n";

const noDeclarationItem = `${plantedSpec}: Start the file with a /** JSDoc comment at the first byte.`;
const noBehaviourItem = `${plantedSpec}: The @stack real tag has no text; name the server behaviour its rows need.`;

/** The environment of every child a row starts: a home of the row's own with no git configuration
 *  in it, no Bun transpiler cache written into that home, an identity for `git commit`, and this
 *  process's `PATH` behind git's own directory. */
function rowEnvironment(): Record<string, string> {
  return {
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    GIT_AUTHOR_NAME: "Census Test",
    GIT_AUTHOR_EMAIL: "census-test@example.invalid",
    GIT_COMMITTER_NAME: "Census Test",
    GIT_COMMITTER_EMAIL: "census-test@example.invalid",
    PATH: [dirname(git), process.env.PATH ?? ""].join(delimiter),
  };
}

function writeFiles(root: string, files: Readonly<Record<string, string>>): void {
  for (const [path, text] of Object.entries(files)) {
    const full = join(root, path);
    mkdirSync(dirname(full), { recursive: true });
    writeFileSync(full, text, "utf8");
  }
}

type Repo = { readonly root: string; readonly env: Record<string, string> };

/** One bounded git command in `repo`, whose output the caller reads; a non-zero exit fails the
 *  row, naming the child. */
async function inRepo(repo: Repo, args: readonly string[]): Promise<string> {
  const { code, named, stderr, stdout } = await runBounded({
    argv: [git, ...args],
    bound: "short",
    cwd: repo.root,
    env: repo.env,
    from: import.meta.url,
  });
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  return stdout.trim();
}

/** A git repository of the row's own holding `files`, committed, and the commit's sha. */
async function committed(
  files: Readonly<Record<string, string>>
): Promise<{ readonly repo: Repo; readonly base: string }> {
  const repo: Repo = { root: scratch("repo"), env: rowEnvironment() };
  writeFiles(repo.root, files);
  await inRepo(repo, ["init", "-q", "-b", "main"]);
  await inRepo(repo, ["add", "-A"]);
  await inRepo(repo, ["commit", "-q", "-m", "the scratch tree"]);
  return { repo, base: await inRepo(repo, ["rev-parse", "HEAD"]) };
}

/** The census over `repo`, run from its `packages/dispatch` as a person runs `census:tests`. */
async function census(
  repo: Repo,
  args: readonly string[]
): Promise<{ readonly code: number; readonly out: string }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [bun, censusScript, ...args],
    bound: "short",
    cwd: join(repo.root, "packages", "dispatch"),
    env: repo.env,
    from: import.meta.url,
  });
  return { code, out: `${stdout}${stderr}` };
}

function baselineLines(repo: Repo): string[] {
  const text = readFileSync(join(repo.root, baselineFile), "utf8");
  return text === "" ? [] : text.replace(/\n$/, "").split("\n");
}

test.skipIf(withoutGit)(
  "a tree whose specs all declare a choice passes, printing every spec's choice",
  async () => {
    const stubSpec = "packages/dispatch/e2e/second.stub.e2e.ts";
    const stubText =
      "/** A spec of the scratch tree.\n *  @stack stub a recording answers every read */\nexport const stub = true;\n";
    const { repo, base } = await committed({
      [cleanSpec]: cleanText,
      [stubSpec]: stubText,
      "packages/dispatch/e2e/support.ts": "export const support = true;\n",
      [baselineFile]: "",
    });
    const { code, out } = await census(repo, ["--base", base]);
    // Every spec the tree holds is printed once, and the file that is no spec is not.
    expect(out).toContain(`${cleanSpec}: @stack real the server decides what the row reads`);
    expect(out).toContain(`${stubSpec}: @stack stub a recording answers every read`);
    expect(out.split("\n").filter((line) => line.includes(".e2e.ts: @stack"))).toHaveLength(2);
    expect(out).not.toContain("support.ts: @stack");
    expect(code, out).toBe(0);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a spec with no declaration fails, naming the file and what to write",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, { [plantedSpec]: noDeclaration });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain(`spec-choices: new item: ${noDeclarationItem}`);
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a real-stack choice with no text fails, naming the file and the behaviour it owes",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, { [plantedSpec]: noBehaviour });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain(`spec-choices: new item: ${noBehaviourItem}`);
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "putting the planted file in the baseline fails too: the baseline cannot grow against its base",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: `${noDeclarationItem.replace(": ", "\t")}\n`,
    });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain(`spec-choices: added entry: ${noDeclarationItem.replace(": ", "\t")}`);
    expect(out).not.toContain("new item");
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "where the base holds no baseline of the rule, a line for an item the base lacks fails",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText });
    writeFiles(repo.root, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: `${noDeclarationItem.replace(": ", "\t")}\n`,
    });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain(
      `spec-choices: added entry: ${noDeclarationItem.replace(": ", "\t")} (not at base)`
    );
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a baseline line no item matches warns and passes, and --update drops it",
  async () => {
    const { repo, base } = await committed({
      [cleanSpec]: cleanText,
      [baselineFile]: `${noDeclarationItem.replace(": ", "\t")}\n`,
    });
    const check = await census(repo, ["--base", base]);
    expect(check.out).toContain(`spec-choices: stale: ${noDeclarationItem.replace(": ", "\t")}`);
    expect(check.code, check.out).toBe(0);

    const update = await census(repo, ["--update", "--base", base]);
    expect(update.code, update.out).toBe(0);
    expect(baselineLines(repo)).toEqual([]);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a tree with no file of the population, and one with no spec file, each print UNKNOWN",
  async () => {
    const { repo, base } = await committed({
      "packages/dispatch/package.json": '{ "name": "@legion/dispatch" }\n',
      [baselineFile]: "",
    });
    const empty = await census(repo, ["--base", base]);
    expect(empty.out).toContain("UNKNOWN: population e2e has 0 files");
    expect(empty.code).toBe(1);

    writeFiles(repo.root, { "packages/dispatch/e2e/support.ts": "export const s = true;\n" });
    const noSpec = await census(repo, ["--base", base]);
    expect(noSpec.out).toContain("UNKNOWN: spec-choices read no file");
    expect(noSpec.code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a baseline line the head adds for an item the base's baseline already holds is no error",
  async () => {
    const line = `${noDeclarationItem.replace(": ", "\t")}\n`;
    const { repo, base } = await committed({
      [cleanSpec]: cleanText,
      [plantedSpec]: noDeclaration,
      [baselineFile]: line,
    });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).not.toContain("error:");
    expect(code, out).toBe(0);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a tree the rule refuses stays refused after its spec is removed from the tree",
  async () => {
    const { repo, base } = await committed({
      [cleanSpec]: cleanText,
      [plantedSpec]: noDeclaration,
      [baselineFile]: "",
    });
    const before = await census(repo, ["--base", base]);
    expect(before.code).toBe(1);

    rmSync(join(repo.root, plantedSpec));
    const after = await census(repo, ["--base", base]);
    expect(after.out).not.toContain("new item");
    expect(after.code, after.out).toBe(0);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test("a first baseline cannot add stale entries or more copies than the base holds", () => {
  const item = { file: plantedSpec, content: "old fault" };
  const line = `${plantedSpec}\told fault\n`;
  for (const [text, treeItems, baseItems] of [
    [line, [], []],
    [line + line, [item], [item]],
  ] as const) {
    const comparison = compareRule({
      rule: specChoices,
      treeItems,
      treeBaselineText: text,
      headBaselineText: text,
      baseBaselineText: undefined,
      itemsAtBase: () => baseItems,
    });
    expect(comparison.errors.some((error) => error.includes("added entry:"))).toBe(true);
  }
});

test("an empty baseline is valid, but blank lines and lines with two tabs are not", () => {
  expect(updateRuleBaseline(specChoices, [], "")).toEqual([]);
  expect(() => updateRuleBaseline(specChoices, [], "\n")).toThrow("separated by one tab");
  expect(() => updateRuleBaseline(specChoices, [], `${plantedSpec}\tfault\textra\n`)).toThrow(
    "separated by one tab"
  );
});

test.skipIf(withoutGit)(
  "a head with no baseline directory does not permit the working baseline to grow",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText });
    writeFiles(repo.root, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: `${noDeclarationItem.replace(": ", "\t")}\n`,
    });
    const checked = await census(repo, ["--base", base, "--head", base]);
    expect(checked.out).toContain("added entry:");
    expect(checked.code, checked.out).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "--update fails on a new item instead of reporting a clean update",
  async () => {
    const { repo } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, { [plantedSpec]: noDeclaration });
    const updated = await census(repo, ["--update"]);
    expect(updated.out).toContain("new item:");
    expect(updated.code, updated.out).toBe(1);
    expect(baselineLines(repo)).toEqual([]);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "--update with no spec file reports UNKNOWN without removing baseline entries",
  async () => {
    const line = `${noDeclarationItem.replace(": ", "\t")}\n`;
    const { repo } = await committed({
      "packages/dispatch/e2e/support.ts": noDeclaration,
      [baselineFile]: line,
    });
    const updated = await census(repo, ["--update"]);
    expect(updated.out).toContain("UNKNOWN: spec-choices read no file");
    expect(updated.code, updated.out).toBe(1);
    expect(readFileSync(join(repo.root, baselineFile), "utf8")).toBe(line);
  },
  rowLimit("short", "short", "short", "short", "short")
);

for (const basePath of ["other.txt", "packages/dispatch/e2e/support.ts"]) {
  test.skipIf(withoutGit)(
    `a first baseline cannot use an unread ${basePath} base as a clean result`,
    async () => {
      const { repo, base } = await committed({ [basePath]: noDeclaration });
      writeFiles(repo.root, {
        [cleanSpec]: cleanText,
        [baselineFile]: `${noDeclarationItem.replace(": ", "\t")}\n`,
      });
      const checked = await census(repo, ["--base", base]);
      expect(checked.out).toContain("UNKNOWN:");
      expect(checked.code, checked.out).toBe(1);
    },
    rowLimit("short", "short", "short", "short", "short")
  );
}

test("a first baseline may preserve an item that the base already holds", () => {
  const item = { file: plantedSpec, content: "old fault" };
  const comparison = compareRule({
    rule: specChoices,
    treeItems: [item],
    treeBaselineText: `${plantedSpec}\told fault\n`,
    headBaselineText: `${plantedSpec}\told fault\n`,
    baseBaselineText: undefined,
    itemsAtBase: () => [item],
  });
  expect(comparison.errors).toEqual([]);
});

test("an item cannot insert a tab or a line break into the baseline format", () => {
  for (const item of [
    { file: `${plantedSpec}\tother.ts`, content: "fault" },
    { file: plantedSpec, content: "fault\nother.ts\tother fault" },
  ]) {
    expect(() =>
      compareRule({
        rule: specChoices,
        treeItems: [item],
        treeBaselineText: "",
        headBaselineText: "",
        baseBaselineText: "",
        itemsAtBase: () => [],
      })
    ).toThrow("invalid census item");
  }
});
