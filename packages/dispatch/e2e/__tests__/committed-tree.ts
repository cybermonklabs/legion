/** Job: bun test hands a census row no committed repository, so this module writes the few files
 *  a row's claim needs into a git repository of its own and commits them, for
 *  `check-programs.test.ts`, `census-names.test.ts` and `census-structure.test.ts`, whose census
 *  lists the tracked files through `git ls-files`. `bun test` collects only files with a `test`
 *  or `spec` token in their names, so this module runs nowhere of its own. */

import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

export type Tree = Readonly<Record<string, string>>;

export const json = (value: unknown): string => `${JSON.stringify(value, null, 2)}\n`;

/** A repository of its own holding `tree`, committed, so `git ls-files` lists every file. Git
 *  stands in it, with none of this process's `GIT_*` variables and none of the host's
 *  configuration (`versionControlEnvironment`), and commits under an identity of the command's.
 *  `scratch` is the test file's own maker of temporary directories. */
export function committed(scratch: () => string, tree: Tree): string {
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
    const ran = Bun.spawnSync(["git", ...args], { cwd: repo, env, stderr: "pipe" });
    if (!ran.success) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
  }
  return repo;
}
