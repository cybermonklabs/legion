/** Job: bun test cannot determine a CI checkout's merge base with main or fetch missing commits
 *  without turning the checkout into a partial clone, so this module resolves and reads bases.
 */

import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

type GitResult = {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
};

function gitEnv(env?: NodeJS.ProcessEnv): Record<string, string> {
  const merged: Record<string, string> = {};
  for (const [key, value] of Object.entries(env ?? process.env)) {
    if (value !== undefined) merged[key] = value;
  }
  merged.GIT_TERMINAL_PROMPT = "0";
  return merged;
}

/** Runs git in `cwd` with the census's environment, its output as bytes. */
export function spawnGit(cwd: string, args: readonly string[], env?: NodeJS.ProcessEnv) {
  return Bun.spawnSync(["git", ...args], {
    cwd,
    env: gitEnv(env),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
}

function runGit(cwd: string, args: readonly string[], env?: NodeJS.ProcessEnv): GitResult {
  const result = spawnGit(cwd, args, env);
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString("utf8"),
    stderr: result.stderr.toString("utf8"),
  };
}

/** The error of a git command that failed: what the census could not do, and what git said, or
 *  its exit status where it said nothing. */
export function gitError(what: string, exitCode: number, stderr: string, stdout = ""): Error {
  const detail = stderr.trim() || stdout.trim() || `exit ${exitCode}`;
  return new Error(`could not ${what}: ${detail}`);
}

/** Runs git and returns its output trimmed; throws, naming `what`, where it fails. */
export function mustGit(
  cwd: string,
  args: readonly string[],
  what: string,
  env?: NodeJS.ProcessEnv
): string {
  const res = runGit(cwd, args, env);
  if (res.exitCode !== 0) throw gitError(what, res.exitCode, res.stderr, res.stdout);
  return res.stdout.trim();
}

/** Find the repository root from any directory inside it. */
export function findRepoRoot(cwd: string, env?: NodeJS.ProcessEnv): string {
  return mustGit(cwd, ["rev-parse", "--show-toplevel"], "find repository root", env);
}

/** Whether `repoRoot` is a shallow clone. */
function isShallowRepo(repoRoot: string, env?: NodeJS.ProcessEnv): boolean {
  return (
    mustGit(repoRoot, ["rev-parse", "--is-shallow-repository"], "check shallow state", env) ===
    "true"
  );
}

function verifyLocalCommit(
  repoRoot: string,
  rev: string,
  env?: NodeJS.ProcessEnv
): string | undefined {
  const res = runGit(
    repoRoot,
    ["rev-parse", "--verify", "--end-of-options", `${rev}^{commit}`],
    env
  );
  if (res.exitCode !== 0) return undefined;
  return res.stdout.trim();
}

function originUrl(repoRoot: string, env?: NodeJS.ProcessEnv): string {
  return mustGit(
    repoRoot,
    ["remote", "get-url", "origin"],
    "read origin remote URL for origin/main",
    env
  );
}

/** Ensure `rev` is present locally as a commit with its tree, fetching it from `origin` in ONE
 *  request, with no `--filter` of the census's own, when absent. The fetch brings its blobs too,
 *  but in a checkout that is already a partial clone (the lint job's daemon API contract step
 *  fetches its base with `--filter=blob:none`) git applies that clone's filter, and `git archive`
 *  then fetches the blobs it reads in one batch. For a pinned PR head, tries `refs/pull/<n>/head`
 *  first, then the commit SHA directly. */
export function ensureCommit(
  repoRoot: string,
  rev: string,
  options?: {
    readonly prNumber?: string;
    readonly label?: string;
    readonly env?: NodeJS.ProcessEnv;
  }
): string {
  const env = options?.env;
  const label = options?.label ?? rev;
  const existing = verifyLocalCommit(repoRoot, rev, env);
  if (existing !== undefined) return existing;

  const shallow = isShallowRepo(repoRoot, env);
  const depthArgs = shallow ? ["--depth=1"] : [];

  if (options?.prNumber !== undefined) {
    const digits = options.prNumber.replace(/^#/, "");
    const prFetch = runGit(
      repoRoot,
      ["fetch", "--no-tags", ...depthArgs, "origin", `refs/pull/${digits}/head`],
      env
    );
    if (prFetch.exitCode === 0) {
      const afterPr = verifyLocalCommit(repoRoot, rev, env);
      if (afterPr !== undefined) return afterPr;
    }
  }

  mustGit(
    repoRoot,
    ["fetch", "--no-tags", ...depthArgs, "origin", rev],
    `fetch ${label} from origin`,
    env
  );
  const resolved = verifyLocalCommit(repoRoot, rev, env);
  if (resolved === undefined) {
    throw new Error(`could not resolve ${label} after fetching from origin`);
  }
  return resolved;
}

/** Compute the merge base of `targetHeadSha` with `origin/main`.
 *  In a shallow checkout, fetches main and `targetHeadSha` treeless (`--filter=tree:0`) into a
 *  temporary bare repository so the checkout never becomes a partial clone, then ensures the
 *  resulting merge-base commit is fetched into `repoRoot` with its tree and blobs in one request. */
export function mergeBaseWithMain(
  repoRoot: string,
  targetHeadSha: string,
  env?: NodeJS.ProcessEnv
): string {
  if (!isShallowRepo(repoRoot, env)) {
    mustGit(
      repoRoot,
      ["fetch", "--no-tags", "origin", "+refs/heads/main:refs/remotes/origin/main"],
      "fetch origin/main",
      env
    );
    ensureCommit(repoRoot, targetHeadSha, { label: `head ${targetHeadSha}`, env });
    return mustGit(
      repoRoot,
      ["merge-base", targetHeadSha, "refs/remotes/origin/main"],
      `find merge base of ${targetHeadSha} with origin/main`,
      env
    );
  }

  const url = originUrl(repoRoot, env);
  const tempBare = mkdtempSync(join(tmpdir(), "census-mergebase-"));
  try {
    mustGit(tempBare, ["init", "--bare", "--quiet"], "initialize temporary bare repository", env);
    // Fetch main and the target head treeless into the temporary bare repository.
    const combined = runGit(
      tempBare,
      [
        "fetch",
        "--no-tags",
        "--filter=tree:0",
        url,
        "+refs/heads/main:refs/remotes/origin/main",
        targetHeadSha,
      ],
      env
    );
    if (combined.exitCode !== 0) {
      // Retry main alone first so an absent origin/main fails naming main clearly.
      mustGit(
        tempBare,
        ["fetch", "--no-tags", "--filter=tree:0", url, "+refs/heads/main:refs/remotes/origin/main"],
        `fetch origin/main from ${url}`,
        env
      );
      mustGit(
        tempBare,
        ["fetch", "--no-tags", "--filter=tree:0", url, targetHeadSha],
        `fetch head ${targetHeadSha} from ${url}`,
        env
      );
    }
    const baseSha = mustGit(
      tempBare,
      ["merge-base", targetHeadSha, "refs/remotes/origin/main"],
      `find merge base of ${targetHeadSha} with origin/main`,
      env
    );
    return ensureCommit(repoRoot, baseSha, { label: `base ${baseSha}`, env });
  } finally {
    rmSync(tempBare, { recursive: true, force: true });
  }
}

function readPullRequestHeadSha(eventPath: string | undefined): string {
  if (eventPath === undefined || eventPath.trim() === "") {
    throw new Error("GITHUB_EVENT_NAME is pull_request but GITHUB_EVENT_PATH is unset");
  }
  let raw: string;
  try {
    raw = readFileSync(eventPath, "utf8");
  } catch (error) {
    throw new Error(
      `could not read GITHUB_EVENT_PATH (${eventPath}): ${error instanceof Error ? error.message : String(error)}`
    );
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch (error) {
    throw new Error(
      `GITHUB_EVENT_PATH (${eventPath}) is not valid JSON: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (parsed !== null && typeof parsed === "object" && "pull_request" in parsed) {
    const pr = parsed.pull_request;
    if (pr !== null && typeof pr === "object" && "head" in pr) {
      const head = pr.head;
      if (
        head !== null &&
        typeof head === "object" &&
        "sha" in head &&
        typeof head.sha === "string" &&
        head.sha.trim() !== ""
      ) {
        return head.sha.trim();
      }
    }
  }
  throw new Error(`event payload at ${eventPath} has no non-empty pull_request.head.sha`);
}

type ResolvedBase = {
  readonly sha: string;
  readonly label: string;
};

/** Resolve the comparison base commit according to `--base`, `CENSUS_BASE`, or the event rule. */
export function resolveBase(
  repoRoot: string,
  options: { readonly cliBase?: string; readonly env?: NodeJS.ProcessEnv }
): ResolvedBase {
  const env = options.env ?? process.env;
  const explicit = options.cliBase ?? (env.CENSUS_BASE || undefined);
  if (explicit !== undefined) {
    const sha = ensureCommit(repoRoot, explicit, { label: `base ${explicit}`, env });
    return { sha, label: explicit };
  }

  const eventName = env.GITHUB_EVENT_NAME ?? "";
  if (eventName === "pull_request") {
    const prHead = readPullRequestHeadSha(env.GITHUB_EVENT_PATH);
    const sha = mergeBaseWithMain(repoRoot, prHead, env);
    return { sha, label: `merge-base(${prHead}, origin/main)` };
  }

  const headSha = mustGit(
    repoRoot,
    ["rev-parse", "--verify", "HEAD^{commit}"],
    "resolve HEAD",
    env
  );
  const sha = mergeBaseWithMain(repoRoot, headSha, env);
  return { sha, label: "merge-base(HEAD, origin/main)" };
}

type ResolvedHead = {
  readonly sha: string | undefined;
  readonly label: string;
};

/** Resolve the commit whose baselines are compared with the base: `--head`, `CENSUS_HEAD`, on
 *  `pull_request` the payload's `pull_request.head.sha`, or `undefined` when the checked tree
 *  itself is the head. */
export function resolveHead(
  repoRoot: string,
  options: { readonly cliHead?: string; readonly env?: NodeJS.ProcessEnv }
): ResolvedHead {
  const env = options.env ?? process.env;
  const explicit = options.cliHead ?? (env.CENSUS_HEAD || undefined);
  if (explicit !== undefined) {
    const sha = ensureCommit(repoRoot, explicit, { label: `head ${explicit}`, env });
    return { sha, label: explicit };
  }

  const eventName = env.GITHUB_EVENT_NAME ?? "";
  if (eventName === "pull_request") {
    const prHead = readPullRequestHeadSha(env.GITHUB_EVENT_PATH);
    const sha = ensureCommit(repoRoot, prHead, { label: `head ${prHead}`, env });
    return { sha, label: "pull_request.head.sha" };
  }

  return { sha: undefined, label: "the working tree" };
}

/** The UTF-8 text of each file under `repoRelDir` at `rev`, by its path from the repository root:
 *  one `git ls-tree` of the directory and one `git show` of each file it lists, so a directory the
 *  revision does not hold reads as no file. Throws on any git failure, so a failed read never
 *  becomes an empty or missing file. */
export function readFilesAtRevision(
  repoRoot: string,
  rev: string,
  repoRelDir: string,
  env?: NodeJS.ProcessEnv
): Map<string, string> {
  const listed = mustGit(
    repoRoot,
    ["ls-tree", "-r", "-z", "--name-only", rev, "--", `${repoRelDir}/`],
    `inspect ${repoRelDir} at ${rev}`,
    env
  );
  const files = new Map<string, string>();
  for (const path of listed.split("\0")) {
    if (path === "") continue;
    const shown = runGit(repoRoot, ["show", `${rev}:${path}`], env);
    if (shown.exitCode !== 0) {
      throw gitError(`read ${path} at ${rev}`, shown.exitCode, shown.stderr, shown.stdout);
    }
    files.set(path, shown.stdout);
  }
  return files;
}
