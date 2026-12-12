/** The small repository a census or comparison row builds and commits:
 *  `check-programs.test.ts`, `census-names.test.ts`, `census-structure.test.ts` and
 *  `tab-work-compare.test.ts` each write the few files a row's claim needs.
 *  `bun test` collects only files with a `test` or `spec` token in their names, so this module
 *  runs nowhere of its own. */

import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { runBounded } from "./bounded-subprocess";

export type Tree = Readonly<Record<string, string>>;

export const json = (value: unknown): string => `${JSON.stringify(value, null, 2)}\n`;

/** A repository of its own holding `tree`, committed, so `git ls-files` lists every file. Git
 *  stands in it, with none of this process's `GIT_*` variables and none of the host's
 *  configuration (`versionControlEnvironment`), and commits under an identity of the command's.
 *  `scratch` is the test file's own maker of temporary directories.
 *  Git init, add and commit run sequentially, each at the `short` bound.
 *  The caller's `rowLimit` includes three sequential `"short"` children for each call, plus its
 *  other waits. */
export async function committed(scratch: () => string, tree: Tree): Promise<string> {
  const dir = scratch();
  const repo = join(dir, "repo");
  for (const [path, text] of Object.entries(tree)) {
    mkdirSync(dirname(join(repo, path)), { recursive: true });
    writeFileSync(join(repo, path), text);
  }
  const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(dir, "home")) };
  for (const args of [
    ["init", "-q"],
    ["add", "-A"],
    [
      "-c",
      "user.name=Legion Test",
      "-c",
      "user.email=legion-test@example.invalid",
      "commit",
      "-qm",
      "tree",
    ],
  ]) {
    const ran = await runBounded({
      argv: ["git", ...args],
      bound: "short",
      cwd: repo,
      env,
      from: import.meta.url,
    });
    if (ran.code !== 0) throw new Error(`git ${args.join(" ")}: ${ran.stderr}`);
  }
  return repo;
}
