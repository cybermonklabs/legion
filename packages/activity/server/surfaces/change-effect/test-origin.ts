import { join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { systemGit } from "./mirror";

const signal = new AbortController().signal;

const author = "Legion Test";
const email = "legion-test@example.invalid";
type EmptyCommit = readonly [ref: string, subject: string, parent?: string, merge?: string];

function importStream(commits: readonly EmptyCommit[], drop?: string): string {
  const time = Math.floor(Date.now() / 1000);
  const records = commits.map(([ref, subject, parent, merge], index) => {
    const message = `${subject}\n`;
    return (
      `commit ${ref}\nmark :${index + 1}\ncommitter ${author} <${email}> ${time} +0000\n` +
      `data ${Buffer.byteLength(message)}\n${message}\n` +
      (parent === undefined ? "" : `from ${parent}\n`) +
      (merge === undefined ? "" : `merge ${merge}\n`) +
      "\n"
    );
  });
  if (drop !== undefined) records.push(`reset ${drop}\n\n`);
  records.push(...commits.map((_, index) => `get-mark :${index + 1}\n`), "done\n");
  return records.join("");
}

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
  const runGit = async (args: readonly string[], input?: string) => {
    const result = await git(["-C", work, ...args], signal, input);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const run = (...args: string[]) => runGit(args);
  const importEmptyCommits = async (commits: readonly EmptyCommit[], drop?: string) => {
    const result = await runGit(["fast-import", "--quiet", "--done"], importStream(commits, drop));
    const ids = result.split("\n");
    if (ids.length !== commits.length || ids.some((id) => !/^[0-9a-f]{40}$/.test(id)))
      throw new Error(`git fast-import returned unexpected commit IDs: ${result}`);
    return ids;
  };
  const commitEmptySeries = (
    ref: string,
    parent: string | undefined,
    subjects: readonly string[]
  ) =>
    importEmptyCommits(
      subjects.map((subject, index) => [ref, subject, index === 0 ? parent : `:${index}`])
    );
  const commit = async (message: string) => {
    await run("commit", "--allow-empty", "-q", "-m", message);
    return run("rev-parse", "HEAD");
  };
  const init = await git(["init", "-q", "-b", "main", work], signal);
  if (init.code !== 0) throw new Error(init.stderr);
  await run("config", "user.name", author);
  await run("config", "user.email", email);
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  // Allowing any object to be asked for lets a lazy fetch succeed, so a test can see one happen.
  await run("config", "uploadpack.allowFilter", "true");
  await run("config", "uploadpack.allowAnySHA1InWant", "true");
  const main = "refs/heads/main";
  const transient = "refs/heads/fixture";
  const [first, feature, second, merged, pull, lost, , synced] = await importEmptyCommits(
    [
      [main, "first"],
      [transient, "feature", ":1"],
      [main, "second", ":1"],
      [main, "merge feature", ":3", ":2"],
      ["refs/pull/7/head", "pull request head", ":3"],
      [transient, "never pushed anywhere the mirror reads", ":1"],
      [transient, "sync work", ":1"],
      ["refs/pull/8/head", "merge main", ":7", ":4"],
    ],
    transient
  );
  if (!first || !feature || !second || !merged || !pull || !lost || !synced)
    throw new Error("git fast-import did not return the origin commits");
  const remote = `file://${work}`;
  return {
    root,
    env,
    work,
    remote,
    git,
    run,
    commit,
    commitEmptySeries,
    first,
    second,
    feature,
    merged,
    pull,
    lost,
    synced,
  };
}
