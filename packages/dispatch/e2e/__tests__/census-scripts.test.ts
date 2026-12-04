/** The `scripts` census group (`web/scripts/census/groups/scripts.ts`), run over repositories this
 *  file writes. It must credit a `bun run` invocation in a placed shell script that starts at the
 *  repository root and runs `cd` into its package before calling `bun run <name>`, as
 *  `e2e/tools/forced-bounded-diagnostic.sh` does for `test:harness`, and it must return on a
 *  command whose words hold a form feed, a vertical tab, a no-break space or a byte-order mark.
 */

import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const groupFile = fileURLToPath(
  new URL("../../web/scripts/census/groups/scripts.ts", import.meta.url)
);
const scratch = temporaryDirectories("census-scripts");
const childEnv = { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" };

/** A git repository in a directory of the row's own that holds `files`, each of them added. It
 *  waits for two short children: `git init` and `git add -A`. */
async function fixtureRepository(files: Record<string, string>): Promise<string> {
  const repo = scratch();
  for (const [relative, content] of Object.entries(files)) {
    const target = join(repo, relative);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, content);
  }
  for (const argv of [
    ["git", "init", "-q"],
    ["git", "add", "-A"],
  ]) {
    const { code, named, stderr } = await runBounded({
      argv,
      bound: "short",
      cwd: repo,
      env: childEnv,
      from: import.meta.url,
    });
    expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  }
  return repo;
}

/** The hits and the counts of the group over `repo`, run in a child of the row's own: a child
 *  inherits no git setting of this process, and its bound stops a group that never returns,
 *  which a synchronous loop in this process could not be. It waits for one short child. */
async function groupRun(
  repo: string
): Promise<{ hits: unknown[]; counts: Record<string, number> }> {
  const script =
    `import group from ${JSON.stringify(groupFile)};` +
    `const result = await group.run(${JSON.stringify(repo)});` +
    "console.log(JSON.stringify({ hits: result.hits, counts: result.counts }));";
  const { code, named, stderr, stdout } = await runBounded({
    argv: ["bun", "--eval", script],
    bound: "short",
    cwd: dispatchPackage,
    env: childEnv,
    from: import.meta.url,
  });
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  return JSON.parse(stdout.trimEnd().split("\n").at(-1) ?? "");
}

test(
  "a root-invoked shell script that cds into its package places the package script it runs",
  async () => {
    const repo = await fixtureRepository({
      "docs/testing.md": "",
      "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
      "packages/dispatch/package.json": JSON.stringify({
        scripts: { "root-called": "bun scripts/target.ts" },
      }),
      "packages/dispatch/scripts/target.ts": "export const ok = true;\n",
      "packages/dispatch/e2e/tools/root-caller.sh":
        "#!/usr/bin/env bash\ncd packages/dispatch || exit 2\nbun run root-called\n",
      "packages/dispatch/e2e/README.md":
        "Run from the repository root: `bash packages/dispatch/e2e/tools/root-caller.sh`.\n",
    });

    const result = await groupRun(repo);
    expect(result.hits).toEqual([]);
    expect(result.counts).toEqual({ items: 3, placed: 3, unplaced: 0 });
  },
  rowLimit("short", "short", "short")
);

test(
  "the group returns on a form feed, a vertical tab, a no-break space and a byte-order mark in a command",
  async () => {
    // Bash ends a word at none of these characters, so each is part of a word. A lexer that ends
    // a word at one and never moves past it loops for ever, which the child's bound stops.
    const scripts = {
      "no-break": "bun run\u00a0lint",
      "form-feed": "bun run a\fb",
      "vertical-tab": "bun\u000brun lint",
    };
    const repo = await fixtureRepository({
      "docs/testing.md": "",
      "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
      "packages/dispatch/package.json": JSON.stringify({ scripts }),
      "packages/dispatch/scripts/odd-blanks.sh": `\ufeff${Object.values(scripts).join("\n")}\n`,
    });

    const { counts } = await groupRun(repo);
    // The one file under a `scripts` directory, and the three package scripts.
    expect(counts.items).toBe(1 + Object.keys(scripts).length);
  },
  rowLimit("short", "short", "short")
);
