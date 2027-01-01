import { execFile, spawn } from "node:child_process";

const GIT_LS_REMOTE_TIMEOUT_MS = 15_000;
const GH_API_TIMEOUT_MS = 15_000;
const FULL_SHA_RE = /^[0-9a-f]{40}(?:[0-9a-f]{24})?$/;

export interface PullRequestMeta {
  readonly merged: boolean;
  readonly head_sha: string;
}

export type QueryPullRequest = (
  repository: string,
  number: number
) => Promise<PullRequestMeta | "not_found" | "error">;

export class StreamingCommitMatcher {
  private remainder = "";
  found = false;
  constructor(private readonly commit: string) {}
  feed(chunk: string): void {
    this.remainder += chunk;
    for (
      let newline = this.remainder.indexOf("\n");
      newline !== -1;
      newline = this.remainder.indexOf("\n")
    ) {
      const line = this.remainder.slice(0, newline);
      this.remainder = this.remainder.slice(newline + 1);
      const sha = line.split("\t")[0];
      if (sha === this.commit) this.found = true;
    }
  }
  finish(): void {
    if (!this.found && this.remainder.length > 0) {
      const sha = this.remainder.split("\t")[0];
      if (sha === this.commit) this.found = true;
    }
  }
}

function gitLsRemoteHasCommit(
  repository: string,
  commit: string
): Promise<"found" | "not_found" | "unreachable"> {
  return new Promise((resolve) => {
    const matcher = new StreamingCommitMatcher(commit);
    let settled = false;
    const timer = setTimeout(() => {
      if (!settled) {
        settled = true;
        gitChild.kill();
        resolve("unreachable");
      }
    }, GIT_LS_REMOTE_TIMEOUT_MS);

    const gitChild = spawn("git", ["ls-remote", "--heads", "--", repository], {
      stdio: ["pipe", "pipe", "ignore"],
      env: {
        PATH: process.env["PATH"],
        HOME: process.env["HOME"],
        GIT_TERMINAL_PROMPT: "0",
        GIT_SSH_COMMAND: "ssh -o BatchMode=yes -o ConnectTimeout=10",
        ...(process.env["GH_TOKEN"] !== undefined && { GH_TOKEN: process.env["GH_TOKEN"] }),
        ...(process.env["GITHUB_TOKEN"] !== undefined && {
          GITHUB_TOKEN: process.env["GITHUB_TOKEN"],
        }),
        ...(process.env["GH_CONFIG_DIR"] !== undefined && {
          GH_CONFIG_DIR: process.env["GH_CONFIG_DIR"],
        }),
        ...(process.env["XDG_CONFIG_HOME"] !== undefined && {
          XDG_CONFIG_HOME: process.env["XDG_CONFIG_HOME"],
        }),
        ...(process.env["LEGION_GH_OWNERS_DIR"] !== undefined && {
          LEGION_GH_OWNERS_DIR: process.env["LEGION_GH_OWNERS_DIR"],
        }),
        ...(process.env["LEGION_GH_PATH"] !== undefined && {
          LEGION_GH_PATH: process.env["LEGION_GH_PATH"],
        }),
      },
    });
    gitChild.stdin?.end();
    gitChild.stdout?.setEncoding("utf8");
    gitChild.stdout?.on("data", (chunk: string) => {
      matcher.feed(chunk);
    });
    gitChild.on("error", () => {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        resolve("unreachable");
      }
    });
    gitChild.on("close", (code) => {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        if (code !== 0) {
          resolve("unreachable");
        } else {
          matcher.finish();
          resolve(matcher.found ? "found" : "not_found");
        }
      }
    });
  });
}

function ghQueryPull(
  repository: string,
  number: number
): Promise<PullRequestMeta | "not_found" | "error"> {
  return new Promise((resolve) => {
    const ghChild = execFile(
      "gh",
      [
        "api",
        `repos/${repository}/pulls/${number}`,
        "--jq",
        "{merged: .merged, head_sha: .head.sha}",
      ],
      {
        timeout: GH_API_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
        env: {
          PATH: process.env["PATH"],
          HOME: process.env["HOME"],
          GH_NO_UPDATE_NOTIFIER: "1",
          GH_PROMPT_DISABLED: "1",
          GH_HOST: "github.com",
          ...(process.env["GH_TOKEN"] !== undefined && { GH_TOKEN: process.env["GH_TOKEN"] }),
          ...(process.env["GITHUB_TOKEN"] !== undefined && {
            GITHUB_TOKEN: process.env["GITHUB_TOKEN"],
          }),
          ...(process.env["GH_CONFIG_DIR"] !== undefined && {
            GH_CONFIG_DIR: process.env["GH_CONFIG_DIR"],
          }),
          ...(process.env["XDG_CONFIG_HOME"] !== undefined && {
            XDG_CONFIG_HOME: process.env["XDG_CONFIG_HOME"],
          }),
          ...(process.env["LEGION_GH_OWNERS_DIR"] !== undefined && {
            LEGION_GH_OWNERS_DIR: process.env["LEGION_GH_OWNERS_DIR"],
          }),
          ...(process.env["LEGION_GH_PATH"] !== undefined && {
            LEGION_GH_PATH: process.env["LEGION_GH_PATH"],
          }),
        },
      },
      (error, stdout, stderr) => {
        if (error) {
          if (/\bHTTP 404\b/.test(stderr)) {
            resolve("not_found");
          } else {
            resolve("error");
          }
          return;
        }
        try {
          const parsed: unknown = JSON.parse(stdout);
          if (typeof parsed === "object" && parsed !== null) {
            const obj = parsed as Record<string, unknown>;
            if (typeof obj["merged"] === "boolean" && typeof obj["head_sha"] === "string") {
              resolve({
                merged: obj["merged"],
                head_sha: obj["head_sha"],
              });
              return;
            }
          }
          resolve("error");
        } catch {
          resolve("error");
        }
      }
    );
    ghChild.stdin?.end();
  });
}

function isValidRepoPath(repo: string): boolean {
  if (!/^[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/.test(repo)) return false;
  for (const segment of repo.split("/")) {
    if (segment === "." || segment === "..") return false;
  }
  return true;
}

function isPullRequestBody(value: unknown): value is { repository: string; number: number } {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const obj = value as Record<string, unknown>;
  return (
    typeof obj["repository"] === "string" &&
    typeof obj["number"] === "number" &&
    Number.isInteger(obj["number"]) &&
    (obj["number"] as number) >= 1
  );
}

function normalizeRepoPath(repo: string): string {
  let normalized = repo.trim();
  if (normalized.endsWith(".git")) {
    normalized = normalized.slice(0, -4);
  }
  return normalized;
}

export async function checkReportCommit(
  bodyObj: Record<string, unknown>,
  resolveGitRemote: ((repository: string) => string) | undefined,
  queryPull: QueryPullRequest | undefined
): Promise<"ok" | "not_found" | "skip"> {
  const bodyCommit = bodyObj["commit"];
  if (
    !isPullRequestBody(bodyObj["pull_request"]) ||
    typeof bodyCommit !== "string" ||
    !FULL_SHA_RE.test(bodyCommit)
  ) {
    return "skip";
  }
  const rawRepo = bodyObj["pull_request"].repository;
  const repo = normalizeRepoPath(rawRepo);
  if (!isValidRepoPath(repo)) return "skip";
  const remoteUrl = resolveGitRemote ? resolveGitRemote(repo) : `https://github.com/${repo}.git`;
  const result = await checkCommitPushed(
    remoteUrl,
    repo,
    bodyObj["pull_request"].number,
    bodyCommit,
    queryPull
  );
  if (result === "not_found") return "not_found";
  return "ok";
}

export async function checkCommitPushed(
  remoteUrl: string,
  repository: string,
  pullNumber: number,
  commit: string,
  queryPull: QueryPullRequest = ghQueryPull
): Promise<"pushed" | "merged_head" | "unreachable" | "not_found"> {
  const lsResult = await gitLsRemoteHasCommit(remoteUrl, commit);
  if (lsResult === "unreachable") return "unreachable";
  if (lsResult === "found") return "pushed";

  const prMeta = await queryPull(repository, pullNumber);
  if (prMeta === "error") return "unreachable";
  if (prMeta === "not_found") return "not_found";
  if (prMeta.merged && prMeta.head_sha === commit) return "merged_head";

  return "not_found";
}
