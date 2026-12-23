import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

type GitResult = {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
};

const repositoryVariables = new Set([
  "GIT_DIR",
  "GIT_WORK_TREE",
  "GIT_INDEX_FILE",
  "GIT_COMMON_DIR",
  "GIT_OBJECT_DIRECTORY",
  "GIT_ALTERNATE_OBJECT_DIRECTORIES",
]);

export function withoutRepositoryVariables(
  env: Readonly<Record<string, string | undefined>>
): Record<string, string> {
  const kept: Record<string, string> = {};
  for (const [key, value] of Object.entries(env)) {
    if (value !== undefined && !repositoryVariables.has(key)) kept[key] = value;
  }
  return kept;
}

function gitEnv(env?: NodeJS.ProcessEnv): Record<string, string> {
  return { ...withoutRepositoryVariables(env ?? process.env), GIT_TERMINAL_PROMPT: "0" };
}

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

export function gitError(what: string, exitCode: number, stderr: string, stdout = ""): Error {
  const detail = stderr.trim() || stdout.trim() || `exit ${exitCode}`;
  return new Error(`could not ${what}: ${detail}`);
}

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

export function findRepoRoot(cwd: string, env?: NodeJS.ProcessEnv): string {
  return mustGit(cwd, ["rev-parse", "--show-toplevel"], "find repository root", env);
}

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

function ensureCommit(
  repoRoot: string,
  rev: string,
  options?: {
    readonly label?: string;
    readonly env?: NodeJS.ProcessEnv;
  }
): string {
  const env = options?.env;
  const label = options?.label ?? rev;
  const existing = verifyLocalCommit(repoRoot, rev, env);
  if (existing !== undefined) return existing;

  const depthArgs = isShallowRepo(repoRoot, env) ? ["--depth=1"] : [];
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

function mergeBaseWithMain(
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

function mergeBaseWithMainOrName(
  repoRoot: string,
  targetHeadSha: string,
  env: NodeJS.ProcessEnv
): string {
  try {
    return mergeBaseWithMain(repoRoot, targetHeadSha, env);
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    throw new Error(
      `${reason}\nThe census compares with the merge base of ${targetHeadSha} and origin/main, which it could not read; name the base with --base <rev> or CENSUS_BASE=<rev>.`
    );
  }
}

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
    const sha = mergeBaseWithMainOrName(repoRoot, prHead, env);
    return { sha, label: `merge-base(${prHead}, origin/main)` };
  }

  const headSha = mustGit(
    repoRoot,
    ["rev-parse", "--verify", "HEAD^{commit}"],
    "resolve HEAD",
    env
  );
  const sha = mergeBaseWithMainOrName(repoRoot, headSha, env);
  return { sha, label: "merge-base(HEAD, origin/main)" };
}

type ResolvedHead = {
  readonly sha: string | undefined;
  readonly label: string;
};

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
