/** The small repository a row builds and commits: `check-programs.test.ts`,
 *  `census-names.test.ts` and `census-structure.test.ts` each write the few files a row's claim
 *  needs and run their census over it, and `carry-timing-fixtures.ts` lays out c04d7c22's checkout
 *  in one for the carry timing rows and runs git there itself (`gitIn`). `bun test` collects only
 *  files with a `test` or `spec` token in their names, so this module runs nowhere of its own. */

import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

export type Tree = Readonly<Record<string, string>>;

export const json = (value: unknown): string => `${JSON.stringify(value, null, 2)}\n`;

/** git in `repo`, a repository `committed` made: `git` runs it standing in `repo`, with none of
 *  this process's `GIT_*` variables and none of the host's configuration
 *  (`versionControlEnvironment`, under a home beside the repository), committing under an identity
 *  of the command's; it answers git's stdout, trimmed, and throws with git's stderr where git
 *  fails. `env` is that environment, for code under test that runs git there itself. */
export function gitIn(repo: string): {
  readonly env: Record<string, string>;
  readonly git: (...args: string[]) => string;
} {
  const env = {
    PATH: process.env.PATH ?? "",
    ...versionControlEnvironment(join(dirname(repo), "home")),
  };
  const identity = ["-c", "user.name=Legion Test", "-c", "user.email=legion-test@example.invalid"];
  const git = (...args: string[]): string => {
    const ran = Bun.spawnSync(["git", ...identity, ...args], { cwd: repo, env, stderr: "pipe" });
    if (!ran.success) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
    return ran.stdout.toString().trim();
  };
  return { env, git };
}

/** A repository of its own holding `tree`, committed (`gitIn`), so `git ls-files` lists every
 *  file. `scratch` is the test file's own maker of temporary directories. */
export function committed(scratch: () => string, tree: Tree): string {
  const repo = join(scratch(), "repo");
  for (const [path, text] of Object.entries(tree)) {
    mkdirSync(dirname(join(repo, path)), { recursive: true });
    writeFileSync(join(repo, path), text);
  }
  const { git } = gitIn(repo);
  git("init", "-q");
  git("add", "-A");
  git("commit", "-qm", "tree");
  return repo;
}
