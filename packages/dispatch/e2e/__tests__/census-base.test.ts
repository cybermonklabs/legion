/** Job: bun test cannot say which commits the census compares when CI runs it, so these rows run
 *  `e2e/tools/census/census.ts` in scratch git repositories with the environment of a CI run.
 *
 *  `CENSUS_BASE` names the base. On a `pull_request` run the checkout is GitHub's merge ref, the
 *  base is the merge base of the pull request's head with `main`, and the baselines compared with
 *  it are the head commit's, not the merge ref's. One row clones one commit deep, as CI checks a
 *  repository out, so the merge base is read the way `mergeBaseWithMain` reads it there.
 */

import { beforeAll, expect, test } from "bun:test";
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

import { rowLimit, runBounded } from "./bounded-subprocess";

const censusScript = fileURLToPath(new URL("../tools/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-base");
// The git binary `git` on PATH runs, never a wrapper (docs/testing/bun-tests.md), linked as `git`
// into a directory of this file's own: the rows run it by that path, and the directory goes first
// on the census's PATH, so the census's own `git` is that binary too.
const withoutGit = skipWithout("git");
const gitDirectory = temporaryDirectory("census-base-git");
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
const plantedLine = `${plantedSpec}\tStart the file with a /** JSDoc comment at the first byte.\n`;

type Repo = { readonly root: string; readonly env: Record<string, string> };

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

/** One bounded git command in `cwd`, whose output the caller reads. */
async function runGit(cwd: string, env: Repo["env"], args: readonly string[]): Promise<string> {
  const { code, named, stderr, stdout } = await runBounded({
    argv: [git, ...args],
    bound: "short",
    cwd,
    env,
    from: import.meta.url,
  });
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  return stdout.trim();
}

/** Writes `files` and commits them, answering the commit's sha. */
async function commit(repo: Repo, files: Readonly<Record<string, string>>): Promise<string> {
  writeFiles(repo.root, files);
  await runGit(repo.root, repo.env, ["add", "-A"]);
  await runGit(repo.root, repo.env, ["commit", "-q", "--allow-empty", "-m", "a commit"]);
  return runGit(repo.root, repo.env, ["rev-parse", "HEAD"]);
}

/** A git repository of the row's own, on `main`, holding one spec that declares its choice. */
async function started(): Promise<Repo> {
  const repo: Repo = { root: scratch("repo"), env: rowEnvironment() };
  await runGit(repo.root, repo.env, ["init", "-q", "-b", "main"]);
  await commit(repo, { [cleanSpec]: cleanText, [baselineFile]: "" });
  return repo;
}

async function census(
  root: string,
  env: Repo["env"],
  args: readonly string[]
): Promise<{ readonly code: number; readonly out: string }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [bun, censusScript, ...args],
    bound: "short",
    cwd: join(root, "packages", "dispatch"),
    env,
    from: import.meta.url,
  });
  return { code, out: `${stdout}${stderr}` };
}

test.skipIf(withoutGit)(
  "CENSUS_BASE names the commit the head's baseline is compared with",
  async () => {
    const repo = await started();
    const first = await runGit(repo.root, repo.env, ["rev-parse", "HEAD"]);
    await commit(repo, { [plantedSpec]: noDeclaration, [baselineFile]: plantedLine });

    const against = await census(repo.root, { ...repo.env, CENSUS_BASE: first }, []);
    expect(against.out).toContain("added entry");
    expect(against.out).toContain(plantedSpec);
    expect(against.code).toBe(1);

    const itself = await census(repo.root, repo.env, [
      "--base",
      await runGit(repo.root, repo.env, ["rev-parse", "HEAD"]),
    ]);
    expect(itself.out).not.toContain("added entry");
  },
  rowLimit("short", "short", "short", "short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a pull_request run reads the merge base with main, and the pull request head's baselines",
  async () => {
    const source = await started();
    const forkBase = await runGit(source.root, source.env, ["rev-parse", "HEAD"]);

    // The pull request adds the planted spec and its baseline line.
    await runGit(source.root, source.env, ["checkout", "-q", "-b", "pull-request", forkBase]);
    const prHead = await commit(source, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: plantedLine,
    });

    // Main moves on, with a spec of its own and no baseline line.
    await runGit(source.root, source.env, ["checkout", "-q", "main"]);
    const mainTip = await commit(source, { "packages/dispatch/e2e/later.e2e.ts": cleanText });

    // GitHub's merge ref: main's tip with the pull request merged into it.
    await runGit(source.root, source.env, ["checkout", "-q", "-b", "merge-ref"]);
    await runGit(source.root, source.env, ["merge", "--no-ff", "-q", "-m", "merge", prHead]);

    const origin = join(scratch("origin"), "origin.git");
    await runGit(source.root, source.env, ["clone", "-q", "--bare", source.root, origin]);

    // A clone one commit deep of the merge ref, as CI checks a pull request out.
    const checkout = scratch("checkout");
    const env = rowEnvironment();
    await runGit(checkout, env, [
      "clone",
      "-q",
      "--depth=1",
      "--branch",
      "merge-ref",
      `file://${origin}`,
      "work",
    ]);
    const root = join(checkout, "work");
    const eventPath = join(checkout, "event.json");
    writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: prHead } } }), "utf8");

    // With no event, the base is the merge base of the checked-out merge ref with main, which is
    // main's tip: the merge ref holds the pull request's baseline line, so the line is an entry
    // added against it.
    const noEvent = await census(root, env, []);
    expect(noEvent.out).toContain(`base: ${mainTip} `);
    expect(noEvent.out).toContain("head: the checked tree ");

    // With the event, the base is where the pull request forked from main, and the baselines
    // compared with it are the pull request head's.
    const asPullRequest = await census(
      root,
      { ...env, GITHUB_EVENT_NAME: "pull_request", GITHUB_EVENT_PATH: eventPath },
      []
    );
    expect(asPullRequest.out).toContain(`head: ${prHead} `);
    expect(asPullRequest.out).toContain("added entry");
    expect(asPullRequest.code).toBe(1);
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);
