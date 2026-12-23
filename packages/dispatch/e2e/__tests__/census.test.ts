/** Job: bun test cannot say what the census command does with a tree, its baselines and its base,
 *  so these rows run `e2e/tools/census/census.ts` in scratch git repositories this file writes.
 *
 *  Each repository holds one spec file and the `spec-choices` baseline, and each row runs the
 *  command against a base commit of its own (`--base`), so no row reaches the network. A planted
 *  spec is a string here, since a `.e2e.ts` file in this tree would join the browser suite's
 *  listings.
 */

import { expect, test } from "bun:test";
import { readFileSync, rmSync, symlinkSync } from "node:fs";
import { join } from "node:path";

import { withoutRepositoryVariables } from "../tools/census/base";
import { compareRule, updateRuleBaseline } from "../tools/census/items";
import { rule as specChoices } from "../tools/census/rules/spec-choices";
import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  baselineFile,
  censusCommand,
  cleanSpec,
  cleanText,
  noDeclaration,
  plantedSpec,
  type Repo,
  writeFiles,
} from "./census-command";

const { scratch, withoutGit, git, rowEnvironment, started, commit, census } =
  censusCommand("census-command");

const noBehaviour = "/** A spec of the scratch tree.\n *  @stack real */\nexport const p = true;\n";
const noDeclarationItem = `${plantedSpec}: Start the file with a /** JSDoc comment at the first byte.`;
const noBehaviourItem = `${plantedSpec}: The @stack real tag has no text; name the server behaviour its rows need.`;

/** A git repository of the row's own holding `files`, committed, and the commit's sha. */
async function committed(
  files: Readonly<Record<string, string>>
): Promise<{ readonly repo: Repo; readonly base: string }> {
  const repo = await started(files);
  return { repo, base: await commit(repo, {}) };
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
  "a baseline line the base already holds is no error",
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
  "a spec file deleted from the working tree is not read",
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

test.skipIf(withoutGit)(
  "a code file named like a spec that is no *.e2e.ts is refused, naming the name to use",
  async () => {
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, { "packages/dispatch/e2e/x.e2e.tsx": noDeclaration });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain(
      "spec-choices: new item: packages/dispatch/e2e/x.e2e.tsx: Name a browser spec `<name>.e2e.ts`"
    );
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a file under a directory named like a spec is no spec: the census passes it and lists nothing for it",
  async () => {
    // Playwright's patterns end at `.e2e.ts`, so `e2e/shell.e2e.ts/inner.ts` runs in no project
    // (the config row of census-spec-choices.test.ts holds that); the census reads it as no spec.
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    writeFiles(repo.root, { "packages/dispatch/e2e/shell.e2e.ts/inner.ts": noDeclaration });
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain("(0 items)");
    expect(out).not.toContain("shell.e2e.ts/inner.ts");
    expect(code, out).toBe(0);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a spec path git lists that is no regular file fails as UNKNOWN, naming the path",
  async () => {
    // A symlink named like a spec is listed by git and read as no file: dropping it would take a
    // spec out of the listing with no word, so the census stops on it instead.
    const { repo, base } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    symlinkSync("clean.e2e.ts", join(repo.root, plantedSpec));
    const { code, out } = await census(repo, ["--base", base]);
    expect(out).toContain("error: UNKNOWN: ");
    expect(out).toContain(`/${plantedSpec} is a path git lists and is no regular file`);
    expect(code, out).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a run that cannot read its base prints each spec's choice first, then names --base",
  async () => {
    const { repo } = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    // No origin: the merge base with origin/main cannot be read.
    const { code, out } = await census(repo, []);
    expect(out).toContain(`${cleanSpec}: @stack real the server decides what the row reads`);
    expect(out).toContain("name the base with --base <rev> or CENSUS_BASE=<rev>");
    expect(out.indexOf(`${cleanSpec}: @stack`)).toBeLessThan(out.indexOf("--base <rev>"));
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "the census reads its own checkout under GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE naming another",
  async () => {
    const { repo, base } = await committed({
      [cleanSpec]: cleanText,
      [plantedSpec]: noDeclaration,
      [baselineFile]: "",
    });
    // A decoy whose tree is clean: read in place of the checkout, it would pass.
    const decoy = await committed({ [cleanSpec]: cleanText, [baselineFile]: "" });
    const { code, out } = await census(repo, ["--base", base], {
      ...repo.env,
      GIT_DIR: join(decoy.repo.root, ".git"),
      GIT_WORK_TREE: decoy.repo.root,
      GIT_INDEX_FILE: join(scratch("index"), "index"),
    });
    expect(out).toContain(`spec-choices: new item: ${noDeclarationItem}`);
    expect(code).toBe(1);
  },
  rowLimit("short", "short", "short", "short", "short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "the census's git leaves out each variable git names as local to a repository, and keeps the settings git passes on",
  async () => {
    const listed = await runBounded({
      argv: [git, "rev-parse", "--local-env-vars"],
      bound: "short",
      cwd: scratch("variables"),
      env: rowEnvironment(),
      from: import.meta.url,
    });
    expect(listed.code, `${listed.named} exited ${listed.code}:\n${listed.stderr}`).toBe(0);
    const kept = {
      GIT_CONFIG_PARAMETERS: "'core.quotepath'='false'",
      GIT_CONFIG_COUNT: "1",
      GIT_CONFIG_KEY_0: "core.quotepath",
      GIT_CONFIG_VALUE_0: "false",
    };
    const env: Record<string, string> = { ...kept };
    for (const name of listed.stdout.split("\n")) {
      if (name !== "" && !(name in kept)) env[name] = "/another/repository";
    }
    expect(Object.keys(env)).toContain("GIT_SHALLOW_FILE");
    expect(withoutRepositoryVariables(env)).toEqual(kept);
  },
  rowLimit("short")
);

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
