import assert from "node:assert/strict";
import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { systemGit } from "./mirror";

const signal = new AbortController().signal;

type FixtureCommit = {
  ref: string;
  message: string;
  from?: string;
  merge?: string;
};

/**
 * A small origin repository for mirror tests, in `root`:
 *
 * - main: first, second, then `merged` (a merge of `feature`, which branched at first);
 * - refs/pull/7/head: `pull`, a commit on second;
 * - refs/pull/8/head: `synced`, which holds main only through its second parent;
 * - `lost`: a commit that no ref reaches.
 */
export async function origin(root: string) {
  const env = { ...process.env, ...versionControlEnvironment(join(root, "home")) };
  const work = join(root, "origin");
  const git = systemGit(env);
  const execute = async (args: readonly string[], input?: string) => {
    const result = await git(args, signal, input);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const run = (...args: string[]) => execute(["-C", work, ...args]);
  const commit = async (message: string) => {
    await run("commit", "--allow-empty", "-q", "-m", message);
    return run("rev-parse", "HEAD");
  };
  const importCommits = async (
    commits: readonly FixtureCommit[],
    discard: readonly string[] = []
  ) => {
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
    for (const ref of discard) stream.push(`reset ${ref}\n\n`);
    stream.push("done\n");
    const ids = (await execute(["-C", work, "fast-import", "--quiet"], stream.join(""))).split(
      "\n"
    );
    assert(
      ids.length === commits.length && ids.every((id) => /^[0-9a-f]{40}$/.test(id)),
      "git fast-import did not return an ID for each commit"
    );
    return ids;
  };
  await execute(["init", "-q", "-b", "main", work]);
  // The settings go straight into the repository's config file: each git process costs a row
  // hundreds of milliseconds on a busy machine, and four `git config` runs added only these lines.
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  // Allowing any object to be asked for lets a lazy fetch succeed, so a test can see one happen.
  await appendFile(
    join(work, ".git", "config"),
    [
      "[user]",
      "\tname = Legion Test",
      "\temail = legion-test@example.invalid",
      "[uploadpack]",
      "\tallowFilter = true",
      "\tallowAnySHA1InWant = true",
      "",
    ].join("\n")
  );
  const main = "refs/heads/main";
  const featureRef = "refs/heads/feature";
  const lostRef = "refs/heads/lost";
  const syncRef = "refs/heads/sync";
  const [first, feature, second, merged, pull, lost, , synced] = await importCommits(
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
    [featureRef, lostRef, syncRef]
  );
  assert(first && feature && second && merged && pull && lost && synced);
  const remote = `file://${work}`;
  return {
    root,
    remote,
    git,
    run,
    commit,
    importCommits,
    first,
    second,
    feature,
    merged,
    pull,
    lost,
    synced,
  };
}
