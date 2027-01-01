import { afterEach, describe, expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Server } from "node:http";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { LauncherSavedReportSchema, LauncherSavedWaitSchema } from "@legion/contracts/launcher";
import { type DispatchCliIo, runDispatchCli } from "../dispatch-cli";
import {
  isAgentCommand,
  isDeclareWaitCommand,
  isReportCommand,
  isStartTaskCommand,
  launcherIdentity,
  type PullRequestMeta,
  type QueryPullRequest,
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runStartTaskCommand,
} from "../dispatch-launcher-cli";
import { checkCommitPushed, StreamingCommitMatcher } from "../dispatch-launcher-commit-check";
import { readSavedRequest } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { brokerStandIns } from "./broker-stand-ins";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  STARTED_TASK,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

describe("pre-save commit push check", () => {
  function git(cwd: string, ...args: string[]): string {
    return execFileSync("git", args, {
      cwd,
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        GIT_TERMINAL_PROMPT: "0",
        GIT_AUTHOR_NAME: "test",
        GIT_AUTHOR_EMAIL: "test@test",
        GIT_COMMITTER_NAME: "test",
        GIT_COMMITTER_EMAIL: "test@test",
      },
      encoding: "utf8",
    }).trim();
  }

  function makeBareOrigin(): string {
    const bare = join(tempDir(), "origin.git");
    git(tmpdir(), "init", "--bare", bare);
    return bare;
  }

  function pushCommitToBranch(bare: string, branch: string): string {
    const work = join(tempDir(), "work");
    mkdirSync(work, { recursive: true });
    git(work, "init");
    git(work, "checkout", "-b", branch);
    git(work, "commit", "--allow-empty", "-m", "test commit");
    const sha = git(work, "rev-parse", "HEAD");
    git(work, "remote", "add", "origin", bare);
    git(work, "push", "origin", branch);
    return sha;
  }

  const stubPull =
    (meta: PullRequestMeta | "not_found" | "error"): QueryPullRequest =>
    async () =>
      meta;

  test("pushed: commit on a branch tip", async () => {
    const bare = makeBareOrigin();
    const sha = pushCommitToBranch(bare, "main");
    const qp = stubPull("not_found");
    expect(await checkCommitPushed(bare, "test/repo", 1, sha, qp)).toBe("pushed");
  });

  test("not_found: commit not on any branch, PR query returns not_found", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const qp = stubPull("not_found");
    expect(await checkCommitPushed(bare, "test/repo", 1, "a".repeat(40), qp)).toBe("not_found");
  });

  test("unreachable: nonexistent git remote", async () => {
    const fake = join(tempDir(), "does-not-exist.git");
    const qp = stubPull("not_found");
    expect(await checkCommitPushed(fake, "test/repo", 1, "a".repeat(40), qp)).toBe("unreachable");
  });

  test("unreachable: PR query returns error (network)", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const qp = stubPull("error");
    expect(await checkCommitPushed(bare, "test/repo", 1, "b".repeat(40), qp)).toBe("unreachable");
  });

  test("merged_head: branch deleted, merged PR head matches commit", async () => {
    const bare = makeBareOrigin();
    const sha = pushCommitToBranch(bare, "feature");
    git(bare, "update-ref", "-d", "refs/heads/feature");
    const qp = stubPull({ merged: true, head_sha: sha });
    expect(await checkCommitPushed(bare, "test/repo", 7, sha, qp)).toBe("merged_head");
  });

  test("not_found: open PR whose head matches the commit but is not merged", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "c".repeat(40);
    const qp = stubPull({ merged: false, head_sha: commit });
    expect(await checkCommitPushed(bare, "test/repo", 5, commit, qp)).toBe("not_found");
  });

  test("not_found: closed-unmerged PR whose head matches the commit", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "d".repeat(40);
    const qp = stubPull({ merged: false, head_sha: commit });
    expect(await checkCommitPushed(bare, "test/repo", 8, commit, qp)).toBe("not_found");
  });

  test("not_found: merged PR whose original head differs from the commit", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "e".repeat(40);
    const qp = stubPull({ merged: true, head_sha: "f".repeat(40) });
    expect(await checkCommitPushed(bare, "test/repo", 9, commit, qp)).toBe("not_found");
  });

  test("not_found: merge SHA offered as commit, merged PR head is different", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const mergeSha = "1".repeat(40);
    const realHead = "2".repeat(40);
    const qp = stubPull({ merged: true, head_sha: realHead });
    expect(await checkCommitPushed(bare, "test/repo", 10, mergeSha, qp)).toBe("not_found");
  });

  test("non-implementer report skips the push check", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const unpushedSha = "c".repeat(40);

    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: AGENT_IDENTITY.issue,
          task_issue: STARTED_TASK.issue,
          role: "tester",
          session: AGENT_IDENTITY.session,
          attempt: STARTED_TASK.attempt,
          launch: STARTED_TASK.launch,
          binding_id: STARTED_TASK.binding_id,
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    (io as Record<string, unknown>).resolveGitRemote = () => bare;
    (io as Record<string, unknown>).queryPullRequest = stubPull("not_found");

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: 1 },
          commit: unpushedSha,
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("implementer report with unpushed commit is refused before saving", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const unpushedSha = "d".repeat(40);

    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(async () => new Response("{}", { status: 200 }), {
      preconnect(): void {},
    });
    (io as Record<string, unknown>).resolveGitRemote = () => bare;
    (io as Record<string, unknown>).queryPullRequest = stubPull("not_found");

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: 1 },
          commit: unpushedSha,
        }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("push first");
    const savedFiles = readdirSync(dir).filter((f) => f.endsWith(".json") && f !== "task.json");
    expect(savedFiles).toHaveLength(0);
  });

  test("malformed repository path with .. is skipped (no refusal)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "../secret", number: 1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("short commit SHA is skipped (not full 40 chars)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: 1 },
          commit: "abc1234",
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });
});

describe("ghQueryPull via offline gh stubs", () => {
  function git(cwd: string, ...args: string[]): string {
    return execFileSync("git", args, {
      cwd,
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        GIT_TERMINAL_PROMPT: "0",
        GIT_AUTHOR_NAME: "test",
        GIT_AUTHOR_EMAIL: "test@test",
        GIT_COMMITTER_NAME: "test",
        GIT_COMMITTER_EMAIL: "test@test",
      },
      encoding: "utf8",
    }).trim();
  }

  function makeBareOrigin(): string {
    const bare = join(tempDir(), "origin.git");
    git(tmpdir(), "init", "--bare", bare);
    return bare;
  }

  function pushCommitToBranch(bare: string, branch: string): string {
    const work = join(tempDir(), "work");
    mkdirSync(work, { recursive: true });
    git(work, "init");
    git(work, "checkout", "-b", branch);
    git(work, "commit", "--allow-empty", "-m", "test commit");
    const sha = git(work, "rev-parse", "HEAD");
    git(work, "remote", "add", "origin", bare);
    git(work, "push", "origin", branch);
    return sha;
  }

  function makeGhStub(exitCode: number, stdoutText: string, stderrText: string): string {
    const binDir = join(tempDir(), "bin");
    mkdirSync(binDir, { recursive: true });
    const script = join(binDir, "gh");
    writeFileSync(
      script,
      `#!/bin/sh\nprintf '%s' '${stdoutText.replace(/'/g, "'\\''")}'\nprintf '%s' '${stderrText.replace(/'/g, "'\\''")}' >&2\nexit ${exitCode}\n`
    );
    chmodSync(script, 0o755);
    return binDir;
  }

  async function callWithGhStub(
    bare: string,
    repository: string,
    pullNumber: number,
    commit: string,
    binDir: string
  ): Promise<"pushed" | "merged_head" | "unreachable" | "not_found"> {
    const origPath = process.env.PATH;
    try {
      process.env.PATH = `${binDir}:${origPath}`;
      return await checkCommitPushed(bare, repository, pullNumber, commit);
    } finally {
      process.env.PATH = origPath;
    }
  }

  test("gh stub 404: returns not_found for HTTP 404 on stderr", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "a".repeat(40);
    const binDir = makeGhStub(1, "", "gh: Not Found (HTTP 404)\n");
    expect(await callWithGhStub(bare, "test/repo", 99, commit, binDir)).toBe("not_found");
  });

  test("gh stub 5xx: returns unreachable for HTTP 502", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "b".repeat(40);
    const binDir = makeGhStub(1, "", "gh: Bad Gateway (HTTP 502)\n");
    expect(await callWithGhStub(bare, "test/repo", 1, commit, binDir)).toBe("unreachable");
  });

  test("gh stub bad JSON: returns unreachable", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "c".repeat(40);
    const binDir = makeGhStub(0, "not valid json{{{", "");
    expect(await callWithGhStub(bare, "test/repo", 1, commit, binDir)).toBe("unreachable");
  });

  test("gh stub open PR: not merged returns not_found", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "d".repeat(40);
    const json = JSON.stringify({ merged: false, head_sha: commit });
    const binDir = makeGhStub(0, json, "");
    expect(await callWithGhStub(bare, "test/repo", 5, commit, binDir)).toBe("not_found");
  });

  test("gh stub merged match: merged PR head equals commit returns merged_head", async () => {
    const bare = makeBareOrigin();
    const sha = pushCommitToBranch(bare, "feature");
    git(bare, "update-ref", "-d", "refs/heads/feature");
    const json = JSON.stringify({ merged: true, head_sha: sha });
    const binDir = makeGhStub(0, json, "");
    expect(await callWithGhStub(bare, "test/repo", 7, sha, binDir)).toBe("merged_head");
  });

  test("gh stub merged wrong head: different head_sha returns not_found", async () => {
    const bare = makeBareOrigin();
    pushCommitToBranch(bare, "main");
    const commit = "e".repeat(40);
    const json = JSON.stringify({ merged: true, head_sha: "f".repeat(40) });
    const binDir = makeGhStub(0, json, "");
    expect(await callWithGhStub(bare, "test/repo", 9, commit, binDir)).toBe("not_found");
  });
});

describe("push check argument shape boundaries", () => {
  function reportWithBody(
    body: Record<string, unknown>
  ): [readonly string[], Record<string, string | undefined>] {
    return [["--body", JSON.stringify(body)], {}];
  }

  test("repository with shell metacharacters is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "owner/repo;rm -rf /", number: 1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("repository with deep path traversal is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "../../etc", number: 1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("repository with spaces is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "owner/repo name", number: 1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("commit with uppercase hex is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: 1 },
          commit: "A".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("64-char SHA-256 commit is accepted by the pattern", async () => {
    const bare = join(tempDir(), "origin.git");
    execFileSync("git", ["init", "--bare", bare], {
      env: { PATH: process.env.PATH, HOME: process.env.HOME, GIT_TERMINAL_PROMPT: "0" },
    });
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    (io as Record<string, unknown>).resolveGitRemote = () => bare;
    (io as Record<string, unknown>).queryPullRequest = async () => "not_found" as const;
    const sha256 = "a".repeat(64);
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: 1 },
          commit: sha256,
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).toContain("push first");
    expect(code).toBe(1);
  });

  test("missing pull_request.repository is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { number: 1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("missing pull_request.number is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo" },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });

  test("negative pull_request.number is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "test/repo", number: -1 },
          commit: "a".repeat(40),
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("push first");
    expect(code).not.toBe(1);
  });
});
