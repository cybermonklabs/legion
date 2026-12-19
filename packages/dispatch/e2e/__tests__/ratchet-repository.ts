/** The fixture repository that the rows of `ratchets.test.ts` and the `ratchets` rows of
 *  `lint-ratchet-readers.test.ts` run the `ratchets` command in
 *  (`web/scripts/ratchets/ratchets.ts`).
 *
 *  A repository is a git repository in a temporary directory of the row's own. Its first commit,
 *  the base, holds the files the row gives, reader files under `readersDirectory` among them. The
 *  row then changes the working tree, which is the head the command reads, and stages with git
 *  what must be tracked there, and runs the command from the repository's root with `--base` at
 *  the base commit, as `process.execPath` runs it.
 *
 *  The commit, each git run of a row and each run of the command is a bounded child
 *  (`bounded-subprocess.ts`), and a `short` one, so a row states `rowLimit` with one `short` for
 *  each. Each child runs under an environment of the repository's own and nothing of this
 *  process's but its `PATH`: `versionControlEnvironment`'s home and no git configuration, the
 *  identity git commits as, Bun's transpiler cache off (`bunCacheOff`), the git of `hostTool` first
 *  on `PATH`, and a `TMPDIR` of its own, where the command makes its base tree, so a row reads what
 *  a run left there.
 */

import { mkdirSync, readdirSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";

import { runBounded } from "./bounded-subprocess";

/** The directory the command loads its readers from, from the repository's root. */
export const readersDirectory = "packages/dispatch/web/scripts/ratchets/readers";

/** The command under test, this checkout's. */
const command = fileURLToPath(new URL("../../web/scripts/ratchets/ratchets.ts", import.meta.url));

/** The real git, read before any row replaces a HOME. */
const git = hostTool("git");

/** Files by path from the repository's root: a text to write, or null to remove the file. */
export type Files = Readonly<Record<string, string | null>>;

/** What one run of the command did. */
interface RatchetsRun {
  readonly code: number;
  readonly stdout: string;
  /** The standard output, then the standard error. */
  readonly output: string;
  /** The entries of the run's `TMPDIR` once it ended. */
  readonly left: readonly string[];
}

/** One fixture repository, and what a row does with it. */
interface RatchetRepository {
  /** The repository's root, its real path, as git prints it. */
  readonly root: string;
  /** The base commit. */
  readonly base: string;
  /** The `TMPDIR` every run is given. */
  readonly temporary: string;
  /** Writes `files` into the working tree. */
  write(files: Files): void;
  /** Runs git with `args` at the root, and answers what it printed; throws where it fails. */
  git(...args: string[]): Promise<string>;
  /** Runs the command with `args`, `--base <base>` unless given. */
  ratchets(args?: readonly string[]): Promise<RatchetsRun>;
}

/** Writes `files` under `root`: each text at its path, its directories made; each null removed. */
export function writeInto(root: string, files: Files): void {
  for (const [path, text] of Object.entries(files)) {
    const file = join(root, path);
    if (text === null) {
      rmSync(file, { force: true });
      continue;
    }
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  }
}

/** A repository whose base commit holds `files`, for the test file at `from` (its
 *  `import.meta.url`), in directories `scratch` makes. */
export async function ratchetRepository(
  from: string,
  scratch: TemporaryDirectoryMaker,
  files: Files
): Promise<RatchetRepository> {
  if (git === null) throw new Error("no git on PATH");
  const root = realpathSync(scratch("repository"));
  const temporary = realpathSync(scratch("tmp"));
  const env = {
    PATH: `${dirname(git)}${delimiter}${process.env.PATH ?? ""}`,
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
    GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
    GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
    GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
    TMPDIR: temporary,
  };
  const run = (argv: readonly string[]) =>
    runBounded({ argv, bound: "short", cwd: root, env, from });
  const succeeded = async (argv: readonly string[]): Promise<string> => {
    const ran = await run(argv);
    if (ran.code !== 0) throw new Error(`${ran.named} exited ${ran.code}:\n${ran.stderr}`);
    return ran.stdout;
  };
  writeInto(root, files);
  const commit =
    'set -e; "$0" init -q -b main --template=; "$0" add -A; "$0" commit -q -m base; "$0" rev-parse HEAD';
  const base = (await succeeded(["/bin/sh", "-c", commit, git])).trim();
  return {
    root,
    base,
    temporary,
    write: (changed) => writeInto(root, changed),
    git: (...args) => succeeded([git, ...args]),
    ratchets: async (args = ["--base", base]) => {
      const ran = await run([process.execPath, command, ...args]);
      const left = readdirSync(temporary);
      return { code: ran.code, stdout: ran.stdout, output: `${ran.stdout}${ran.stderr}`, left };
    },
  };
}

/** The rows of the table a run printed, each as its six cells. */
export function tableOf(stdout: string): string[][] {
  return stdout
    .split("\n")
    .filter((line) => line.startsWith("| ") && !/^\| (reader|---) \|/.test(line))
    .map((line) => line.slice(2, -2).split(" | "));
}

/** The failure lines a run printed. */
export function failuresOf(stdout: string): string[] {
  return stdout.split("\n").filter((line) => line.startsWith("fail "));
}
