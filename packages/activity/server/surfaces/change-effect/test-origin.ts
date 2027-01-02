import assert from "node:assert/strict";
import { appendFile, cp } from "node:fs/promises";
import { delimiter, join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { type Git, systemGit } from "./mirror";

const signal = new AbortController().signal;

type FixtureCommit = {
  ref: string;
  message: string;
  /** The first parent: a mark such as `:1` (this import's first commit) or a commit ID. */
  from?: string;
  merge?: string;
};

type ImportOptions = {
  /** Refs to point at a mark or commit once the commits are made. */
  refs?: Readonly<Record<string, string>>;
  /** Refs to delete. */
  discard?: readonly string[];
  /** Let a ref move to a commit that does not contain its old one, as a force-push does. */
  force?: boolean;
};

async function execute(git: Git, args: readonly string[], input?: string) {
  const result = await git(args, signal, input);
  if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
  return result.stdout.trim();
}

/** Makes commits in the repository at `work` with one `git fast-import` run, whatever their number. */
function importer(git: Git, work: string) {
  return async (commits: readonly FixtureCommit[], options: ImportOptions = {}) => {
    const { refs = {}, discard = [], force = false } = options;
    const stream = commits.map(({ ref, message, from, merge }, index) => {
      const mark = `:${index + 1}`;
      const lines = [
        `commit ${ref}`,
        `mark ${mark}`,
        "committer Legion Test <legion-test@example.invalid> 0 +0000",
        `data ${Buffer.byteLength(message)}`,
        message,
      ];
      if (from !== undefined) lines.push(`from ${from}`);
      if (merge !== undefined) lines.push(`merge ${merge}`);
      return [...lines, "", `get-mark ${mark}\n`].join("\n");
    });
    for (const [ref, to] of Object.entries(refs)) stream.push(`reset ${ref}\nfrom ${to}\n\n`);
    // A reset from the null ID removes the ref, also one that an earlier import made.
    for (const ref of discard) stream.push(`reset ${ref}\nfrom ${"0".repeat(40)}\n\n`);
    stream.push("done\n");
    const args = ["-C", work, "fast-import", "--quiet", ...(force ? ["--force"] : [])];
    const ids = (await execute(git, args, stream.join(""))).split("\n");
    assert(
      ids.length === commits.length && ids.every((id) => /^[0-9a-f]{40}$/.test(id)),
      "git fast-import did not return an ID for each commit"
    );
    return ids;
  };
}

// The code under test runs the `git` that PATH names, as the server does. A machine may put a
// wrapper script first on PATH; git runs the binary in its own exec path for its child processes,
// and the tests run that one too, so no row pays a shell start before each git process.
async function gitSearchPath() {
  const execPath = await execute(systemGit(process.env), ["--exec-path"]);
  return [execPath, process.env.PATH].filter((part) => part).join(delimiter);
}

type Template = {
  /** PATH for the tests' git processes. */
  path: string;
  commits: Record<"first" | "second" | "feature" | "merged" | "pull" | "lost" | "synced", string>;
};

async function build(shared: string): Promise<Template> {
  const path = await gitSearchPath();
  const env = { ...process.env, ...versionControlEnvironment(join(shared, "home")), PATH: path };
  const work = join(shared, "origin");
  const git = systemGit(env);
  await execute(git, ["init", "-q", "-b", "main", work]);
  // The settings go straight into the repository's config file: each git process costs a row
  // hundreds of milliseconds on a busy machine.
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  // Allowing any object to be asked for lets a lazy fetch succeed, so a test can see one happen.
  // fast-import keeps even a small pack, instead of starting a second process to unpack it.
  await appendFile(
    join(work, ".git", "config"),
    [
      "[user]",
      "\tname = Legion Test",
      "\temail = legion-test@example.invalid",
      "[uploadpack]",
      "\tallowFilter = true",
      "\tallowAnySHA1InWant = true",
      "[fastimport]",
      "\tunpackLimit = 0",
      "",
    ].join("\n")
  );
  const main = "refs/heads/main";
  const featureRef = "refs/heads/feature";
  const lostRef = "refs/heads/lost";
  const syncRef = "refs/heads/sync";
  // Its name sorts before main, so a mirror that took the first branch it lists for the default
  // branch would read this one.
  const backportRef = "refs/heads/backport";
  const [first, feature, second, merged, pull, lost, , synced] = await importer(git, work)(
    [
      { ref: main, message: "first" },
      { ref: featureRef, message: "feature", from: ":1" },
      { ref: main, message: "second", from: ":1" },
      { ref: main, message: "merge feature", from: ":3", merge: ":2" },
      { ref: "refs/pull/7/head", message: "pull request head", from: ":3" },
      { ref: lostRef, message: "never pushed anywhere the mirror reads", from: ":1" },
      { ref: syncRef, message: "sync work", from: ":1" },
      { ref: "refs/pull/8/head", message: "merge main", from: ":7", merge: ":4" },
    ],
    { refs: { [backportRef]: ":1" }, discard: [featureRef, lostRef, syncRef] }
  );
  assert(first && feature && second && merged && pull && lost && synced);
  return { path, commits: { first, second, feature, merged, pull, lost, synced } };
}

/**
 * Makes small origin repositories for mirror tests; call it at the top level of a test file.
 * Each origin, in `root`, holds:
 *
 * - main: first, second, then `merged` (a merge of `feature`, which branched at first);
 * - backport: first, on a branch whose name sorts before main;
 * - refs/pull/7/head: `pull`, a commit on second;
 * - refs/pull/8/head: `synced`, which holds main only through its second parent;
 * - `lost`: a commit that no ref reaches.
 *
 * The first origin is built in a directory the file keeps, and each origin is a copy of it, so a
 * row starts no process for its origin and may change its own copy.
 */
export function origins() {
  const shared = temporaryDirectory("activity-change-effect-origin", {
    root: memoryRoot({ need: 16 * 1024 * 1024 }),
  });
  let built: Promise<Template> | undefined;
  return async (root: string) => {
    built ??= build(shared);
    const { path, commits } = await built;
    const work = join(root, "origin");
    await cp(join(shared, "origin"), work, { recursive: true });
    const env = { ...process.env, ...versionControlEnvironment(join(root, "home")), PATH: path };
    const git = systemGit(env);
    return {
      root,
      remote: `file://${work}`,
      path,
      git,
      importCommits: importer(git, work),
      ...commits,
    };
  };
}
