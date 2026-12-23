import { beforeAll, expect } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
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

import { runBounded } from "./bounded-subprocess";

const censusScript = fileURLToPath(new URL("../tools/census/census.ts", import.meta.url));

export const baselineFile = "packages/dispatch/e2e/census-baselines/spec-choices.txt";
export const cleanSpec = "packages/dispatch/e2e/clean.e2e.ts";
export const plantedSpec = "packages/dispatch/e2e/planted.e2e.ts";
export const cleanText =
  "/** A spec of the scratch tree.\n *  @stack real the server decides what the row reads */\nexport const clean = true;\n";
export const noDeclaration = "export const planted = true;\n";
export const plantedLine = `${plantedSpec}\tStart the file with a /** JSDoc comment at the first byte.\n`;

export type Repo = { readonly root: string; readonly env: Record<string, string> };

export function writeFiles(root: string, files: Readonly<Record<string, string>>): void {
  for (const [path, text] of Object.entries(files)) {
    const full = join(root, path);
    mkdirSync(dirname(full), { recursive: true });
    writeFileSync(full, text, "utf8");
  }
}

export function censusCommand(prefix: string) {
  const scratch = temporaryDirectories(prefix);
  const withoutGit = skipWithout("git");
  const gitDirectory = temporaryDirectory(`${prefix}-git`);
  const git = join(gitDirectory, "git");
  beforeAll(async () => {
    if (!withoutGit) symlinkSync(await gitBinary(gitDirectory), git);
  });

  function rowEnvironment(): Record<string, string> {
    return {
      ...versionControlEnvironment(scratch("home")),
      ...bunCacheOff,
      GIT_AUTHOR_NAME: "Census Test",
      GIT_AUTHOR_EMAIL: "census-test@example.invalid",
      GIT_COMMITTER_NAME: "Census Test",
      GIT_COMMITTER_EMAIL: "census-test@example.invalid",
      PATH: [gitDirectory, process.env.PATH ?? ""].join(delimiter),
    };
  }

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

  async function started(files: Readonly<Record<string, string>>): Promise<Repo> {
    const repo: Repo = { root: scratch("repo"), env: rowEnvironment() };
    writeFiles(repo.root, files);
    await inRepo(repo, ["init", "-q", "-b", "main"]);
    return repo;
  }

  async function commit(repo: Repo, files: Readonly<Record<string, string>>): Promise<string> {
    writeFiles(repo.root, files);
    await inRepo(repo, ["add", "-A"]);
    await inRepo(repo, ["commit", "-q", "--allow-empty", "-m", "a commit"]);
    return inRepo(repo, ["rev-parse", "HEAD"]);
  }

  async function census(
    repo: Repo,
    args: readonly string[],
    env: Record<string, string> = repo.env
  ): Promise<{ readonly code: number; readonly out: string }> {
    const { code, stderr, stdout } = await runBounded({
      argv: [process.execPath, censusScript, ...args],
      bound: "short",
      cwd: join(repo.root, "packages", "dispatch"),
      env,
      from: import.meta.url,
    });
    return { code, out: `${stdout}${stderr}` };
  }

  return { scratch, withoutGit, git, rowEnvironment, inRepo, started, commit, census };
}
