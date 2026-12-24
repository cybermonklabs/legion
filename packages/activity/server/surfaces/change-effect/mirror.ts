import { existsSync } from "node:fs";
import { mkdir, readdir, stat } from "node:fs/promises";
import { dirname, join } from "node:path";

export type Git = (args: readonly string[], signal: AbortSignal) => Promise<GitResult>;
type GitResult = { code: number; stdout: string; stderr: string };

export type HeadAncestry = {
  head: string;
  /** How many commits of the default branch's first-parent history the head contains, from the
   * root; null when the mirror does not hold the head after the fetch. */
  contained: number | null;
  /** Length of that history when `contained` was computed. */
  checked: number;
};

export type MirrorSnapshot = {
  repository: string;
  branch: string;
  chain: string[];
  bytes: number;
  fetchedAt: number;
  heads: HeadAncestry[];
};

const sha = /^[0-9a-f]{40}$/;

export function systemGit(env: Record<string, string | undefined>): Git {
  return async (args, signal) => {
    // A partial clone fetches a missing object from the remote on demand; asking whether the
    // mirror holds a head must not turn into one network call per head.
    const child = Bun.spawn(["git", ...args], {
      env: { ...env, GIT_TERMINAL_PROMPT: "0", GIT_NO_LAZY_FETCH: "1" },
      stdout: "pipe",
      stderr: "pipe",
      signal,
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { code, stdout, stderr };
  };
}

async function must(git: Git, args: readonly string[], signal: AbortSignal) {
  const result = await git(args, signal);
  if (result.code !== 0) {
    throw new Error(`git ${args.join(" ")} exited ${result.code}: ${result.stderr.trim()}`);
  }
  return result.stdout;
}

async function size(path: string): Promise<number> {
  const entries = await readdir(path, { withFileTypes: true });
  let total = 0;
  for (const entry of entries) {
    const full = join(path, entry.name);
    total += entry.isDirectory() ? await size(full) : (await stat(full)).size;
  }
  return total;
}

export function mirrorPath(root: string, repository: string) {
  return `${join(root, ...repository.split("/"))}.git`;
}

// A treeless bare clone holds commits but no trees or files, which is all that ancestry needs.
// Pull request heads come from refs/pull, so a head stays reachable after its branch is deleted.
export async function refreshMirror(
  git: Git,
  {
    root,
    repository,
    remote,
    heads,
  }: { root: string; repository: string; remote: string; heads: readonly string[] },
  signal: AbortSignal
): Promise<MirrorSnapshot> {
  const directory = mirrorPath(root, repository);
  const at = ["-C", directory];
  if (!existsSync(join(directory, "HEAD"))) {
    await mkdir(dirname(directory), { recursive: true, mode: 0o700 });
    await must(git, ["clone", "--bare", "--filter=tree:0", "--no-tags", remote, directory], signal);
  }
  await must(
    git,
    [...at, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/*:refs/heads/*"],
    signal
  );
  await must(
    git,
    [...at, "config", "--add", "remote.origin.fetch", "+refs/pull/*/head:refs/pull/*/head"],
    signal
  );
  await must(git, [...at, "fetch", "--prune", "--no-tags", "--filter=tree:0", "origin"], signal);
  await must(git, [...at, "commit-graph", "write", "--reachable"], signal);
  const fetchedAt = Date.now();
  const branch = (await must(git, [...at, "symbolic-ref", "--short", "HEAD"], signal)).trim();
  const chain = (
    await must(
      git,
      [...at, "rev-list", "--first-parent", "--reverse", `refs/heads/${branch}`],
      signal
    )
  )
    .split("\n")
    .filter((line) => line !== "");
  // The default branch's first-parent commits that a commit contains form a prefix of that
  // history, so one number holds the answer for every change on it: the deepest such commit.
  // A walk of every reachable commit with parents first gives that number for each of them.
  const depth = new Map(chain.map((commit, index) => [commit, index + 1]));
  const deepest = new Map<string, number>();
  const graph = await must(
    git,
    [...at, "rev-list", "--all", "--topo-order", "--reverse", "--parents"],
    signal
  );
  for (const line of graph.split("\n")) {
    if (line === "") continue;
    const [commit = "", ...parents] = line.split(" ");
    let value = depth.get(commit) ?? 0;
    if (value === 0) {
      for (const parent of parents) value = Math.max(value, deepest.get(parent) ?? 0);
    }
    deepest.set(commit, value);
  }
  const results: HeadAncestry[] = [...new Set(heads)]
    .filter((head) => sha.test(head))
    .map((head) => ({ head, contained: deepest.get(head) ?? null, checked: chain.length }));
  return { repository, branch, chain, bytes: await size(directory), fetchedAt, heads: results };
}
