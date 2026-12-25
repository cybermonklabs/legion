import { join } from "node:path";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { systemGit } from "./mirror";

const signal = new AbortController().signal;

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
  const run = async (...args: string[]) => {
    const result = await git(["-C", work, ...args], signal);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const commit = async (message: string) => {
    await run("commit", "--allow-empty", "-q", "-m", message);
    return run("rev-parse", "HEAD");
  };
  const init = await git(["init", "-q", "-b", "main", work], signal);
  if (init.code !== 0) throw new Error(init.stderr);
  await run("config", "user.name", "Legion Test");
  await run("config", "user.email", "legion-test@example.invalid");
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  // Allowing any object to be asked for lets a lazy fetch succeed, so a test can see one happen.
  await run("config", "uploadpack.allowFilter", "true");
  await run("config", "uploadpack.allowAnySHA1InWant", "true");
  const first = await commit("first");
  await run("switch", "-q", "-c", "feature");
  const feature = await commit("feature");
  await run("switch", "-q", "main");
  const second = await commit("second");
  await run("merge", "-q", "--no-ff", "-m", "merge feature", "feature");
  const merged = await run("rev-parse", "HEAD");
  await run("switch", "-q", "-c", "pull", second);
  const pull = await commit("pull request head");
  await run("update-ref", "refs/pull/7/head", pull);
  await run("switch", "-q", "-c", "lost", first);
  const lost = await commit("never pushed anywhere the mirror reads");
  await run("switch", "-q", "-c", "sync", first);
  await commit("sync work");
  await run("merge", "-q", "--no-ff", "-m", "merge main", "main");
  const synced = await run("rev-parse", "HEAD");
  await run("update-ref", "refs/pull/8/head", synced);
  await run("switch", "-q", "main");
  await run("branch", "-q", "-D", "pull", "lost", "feature", "sync");
  const remote = `file://${work}`;
  return {
    root,
    env,
    work,
    remote,
    git,
    run,
    commit,
    first,
    second,
    feature,
    merged,
    pull,
    lost,
    synced,
  };
}
