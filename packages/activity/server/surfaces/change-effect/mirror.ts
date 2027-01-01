import { existsSync } from "node:fs";
import { mkdir, readdir, stat } from "node:fs/promises";
import { dirname, join } from "node:path";

export type Git = (
  args: readonly string[],
  signal: AbortSignal,
  input?: string
) => Promise<GitResult>;
type GitResult = { code: number; stdout: string; stderr: string };

export type HeadAncestry = {
  head: string;
  /** How many commits of the default branch's first-parent history the head contains, from the
   * root; null when the mirror does not hold the head after the fetch. */
  contained: number | null;
  /** Length of that history when `contained` was computed. */
  checked: number;
  /** The commit at position `checked` of that history, which ties the answer to it: after a
   * rewrite of the default branch the stored position no longer names the same commits. */
  tip: string | null;
  /** The checked changes off that history that the head contains. */
  targets: string[];
};

export type MirrorSnapshot = {
  repository: string;
  branch: string;
  chain: string[];
  bytes: number;
  fetchedAt: number;
  heads: HeadAncestry[];
  /** Changes off the default branch's first-parent history that the mirror holds, checked
   * against every head it holds. */
  targets: string[];
  /** Each branch's tip at the fetch, with `tipsAt`, when the fetch began: the fetch read the tips
   * at some moment after that, so each branch is known to have held its tip up to `tipsAt`. */
  tips?: { branch: string; tip: string }[];
  tipsAt?: number;
};

const sha = /^[0-9a-f]{40}$/;
const word = 32;

export function systemGit(env: Record<string, string | undefined>): Git {
  return async (args, signal, input) => {
    // A partial clone fetches a missing object from the remote on demand; asking whether the
    // mirror holds a head must not turn into one network call per head. A transfer slower than
    // 1 kB/s for a minute is abandoned, so a stalled connection cannot hold the refresh.
    const child = Bun.spawn(["git", ...args], {
      env: {
        ...env,
        GIT_TERMINAL_PROMPT: "0",
        GIT_NO_LAZY_FETCH: "1",
        GIT_HTTP_LOW_SPEED_LIMIT: "1000",
        GIT_HTTP_LOW_SPEED_TIME: "60",
      },
      stdin: input === undefined ? "ignore" : new Blob([input]),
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

// The race ends the wait even when a git function ignores the signal.
async function must(git: Git, args: readonly string[], signal: AbortSignal, input?: string) {
  signal.throwIfAborted();
  const aborted = new Promise<never>((_, reject) =>
    signal.addEventListener("abort", () => reject(signal.reason), { once: true })
  );
  aborted.catch(() => undefined);
  const result = await Promise.race([git(args, signal, input), aborted]);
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

/** The whole refresh of one repository, first clone included, must finish within this time. */
export const mirrorDeadlineMs = 15 * 60_000;

// A treeless bare clone holds commits but no trees or files, which is all that ancestry needs.
// Pull request heads come from refs/pull, so a head stays reachable after its branch is deleted.
export async function refreshMirror(
  git: Git,
  {
    root,
    repository,
    remote,
    heads,
    targets = [],
    deadlineMs = mirrorDeadlineMs,
  }: {
    root: string;
    repository: string;
    remote: string;
    heads: readonly string[];
    targets?: readonly string[];
    deadlineMs?: number;
  },
  signal: AbortSignal
): Promise<MirrorSnapshot> {
  const deadline = AbortSignal.timeout(deadlineMs);
  const bounded = AbortSignal.any([signal, deadline]);
  try {
    return await refreshWithin(git, { root, repository, remote, heads, targets }, bounded);
  } catch (cause) {
    signal.throwIfAborted();
    if (deadline.aborted) {
      throw new Error(
        `The refresh of ${repository}'s mirror did not finish within ${Math.ceil(deadlineMs / 60_000)} minutes.`
      );
    }
    throw cause;
  }
}

async function refreshWithin(
  git: Git,
  {
    root,
    repository,
    remote,
    heads,
    targets,
  }: {
    root: string;
    repository: string;
    remote: string;
    heads: readonly string[];
    targets: readonly string[];
  },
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
  // The fetch reads the remote's refs at some moment after it starts, so each tip it stores is
  // known to have held up to this moment; a push while the fetch runs may already be in them, so
  // no later moment is credited.
  const tipsAt = Date.now();
  await must(git, [...at, "fetch", "--prune", "--no-tags", "--filter=tree:0", "origin"], signal);
  // A head that no ref names any more, such as an old branch tip, may still be in the mirror's
  // objects; the walk starts from those heads too. rev-list fails on a commit it cannot find,
  // so the heads and changes the mirror lacks are left out first.
  const wanted = [...new Set(heads)].filter((head) => sha.test(head));
  const asked = [...new Set([...wanted, ...targets])].filter((commit) => sha.test(commit));
  // Each read below needs only the fetched mirror, so they run at once: on a busy machine each git
  // process waits hundreds of milliseconds to start, and one after another they took most of a
  // refresh. HEAD names the default branch, so its first-parent history needs no branch name.
  const [fetchedAt, branch, chain, held, tips] = await Promise.all([
    must(git, [...at, "commit-graph", "write", "--reachable"], signal).then(() => Date.now()),
    must(git, [...at, "symbolic-ref", "--short", "HEAD"], signal).then((out) => out.trim()),
    must(git, [...at, "rev-list", "--first-parent", "--reverse", "HEAD"], signal).then((out) =>
      out.split("\n").filter((line) => line !== "")
    ),
    must(
      git,
      [...at, "cat-file", "--batch-check=%(objectname) %(objecttype)"],
      signal,
      asked.map((commit) => `${commit}\n`).join("")
    ).then(
      (out) =>
        new Set(
          out
            .split("\n")
            .filter((line) => line.endsWith(" commit"))
            .map((line) => line.slice(0, 40))
        )
    ),
    must(
      git,
      [...at, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads"],
      signal
    ).then((out) =>
      out.split("\n").flatMap((line) => {
        const [commit = "", ref = ""] = line.split(" ");
        return sha.test(commit) && ref.startsWith("refs/heads/")
          ? [{ branch: ref.slice("refs/heads/".length), tip: commit }]
          : [];
      })
    ),
  ]);
  // The default branch's first-parent commits that a commit contains form a prefix of that
  // history, so one number holds the answer for every change on it: the deepest such commit.
  // A change off that history, such as a merge into a release branch, gets its own bit, and a
  // commit holds the bits of everything it contains. A walk of every reachable commit with
  // parents first gives both for each commit.
  const depth = new Map(chain.map((commit, index) => [commit, index + 1]));
  const offChain = [...new Set(targets)].filter((target) => held.has(target) && !depth.has(target));
  const bitOf = new Map(offChain.map((target, index) => [target, index]));
  const words = Math.ceil(offChain.length / word);
  const deepest = new Map<string, number>();
  const bits = new Map<string, Uint32Array>();
  const graph = await must(
    git,
    [...at, "rev-list", "--all", "--stdin", "--topo-order", "--reverse", "--parents"],
    signal,
    wanted
      .filter((head) => held.has(head))
      .map((head) => `${head}\n`)
      .join("")
  );
  for (const line of graph.split("\n")) {
    if (line === "") continue;
    const [commit = "", ...parents] = line.split(" ");
    let value = depth.get(commit) ?? 0;
    if (value === 0) {
      for (const parent of parents) value = Math.max(value, deepest.get(parent) ?? 0);
    }
    deepest.set(commit, value);
    if (words === 0) continue;
    // A set is never changed once stored, so a commit that adds nothing to a single parent's
    // set shares it; that keeps the long runs of commits after a merge cheap.
    const index = bitOf.get(commit);
    const inherited = parents
      .map((parent) => bits.get(parent))
      .filter((set): set is Uint32Array => set !== undefined);
    if (index === undefined && inherited.length <= 1) {
      if (inherited[0]) bits.set(commit, inherited[0]);
      continue;
    }
    const own = new Uint32Array(words);
    for (const set of inherited) {
      for (let at = 0; at < words; at++) own[at] = (own[at] ?? 0) | (set[at] ?? 0);
    }
    if (index !== undefined) {
      const at = Math.floor(index / word);
      own[at] = (own[at] ?? 0) | (1 << (index % word));
    }
    bits.set(commit, own);
  }
  const tip = chain.at(-1) ?? null;
  const results: HeadAncestry[] = wanted.map((head) => {
    const owned = bits.get(head);
    return {
      head,
      contained: deepest.get(head) ?? null,
      checked: chain.length,
      tip,
      targets: owned
        ? offChain.filter(
            (_, index) => ((owned[Math.floor(index / word)] ?? 0) >>> (index % word)) & 1
          )
        : [],
    };
  });
  return {
    repository,
    branch,
    chain,
    bytes: await size(directory),
    fetchedAt,
    heads: results,
    targets: offChain,
    tips,
    tipsAt,
  };
}
