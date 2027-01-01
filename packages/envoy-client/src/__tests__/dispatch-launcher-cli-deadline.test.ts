import { afterEach, describe, expect, jest, setSystemTime, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type PullRequestMeta,
  type QueryPullRequest,
  runDeclareWaitCommand,
  runReportCommand,
} from "../dispatch-launcher-cli";
import { checkCommitPushed, StreamingCommitMatcher } from "../dispatch-launcher-commit-check";
import { sendToDispatch } from "../dispatch-launcher-send";
import { readSavedRequest } from "../dispatch-saved-request";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

describe("report send deadline and retryable responses", () => {
  test("503 with code and error text shows in stderr", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(
          init,
          JSON.stringify({
            error: "pull identity unavailable",
            code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          }),
          503
        ),
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("pull identity unavailable");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain(
      "run dispatch report again with the right number if the pull request number is wrong"
    );
    expect(errText).not.toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
  });

  test("503 response containing credential: safe diagnostic and pending advice", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let callCount = 0;
    let sentKey: string | undefined;
    let sentBody: string | undefined;
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        callCount++;
        const h = new Headers(init?.headers as HeadersInit);
        sentKey = h.get("Idempotency-Key") ?? undefined;
        sentBody = typeof init?.body === "string" ? init.body : undefined;
        return echoKeyResponse(
          init,
          JSON.stringify({
            error: "token tok-secret-12345 refused",
            code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          }),
          503
        );
      },
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok-secret-12345",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("response contained credential");
    expect(errText).toContain(
      "the report is saved and the launcher will send it; end the turn without sending again"
    );
    expect(errText).not.toContain("tok-secret-12345");
    const stdoutText = stdout.join("");
    expect(stdoutText).not.toContain("tok-secret-12345");

    const json = JSON.parse(stdoutText.trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles).toHaveLength(1);

    const diskFilename = savedFiles[0]!.replace(/\.json$/, "");
    const savedEnvelope = JSON.parse(readFileSync(join(dir, savedFiles[0]!), "utf8"));
    expect(json.key).toBe(sentKey);
    expect(json.key).toBe(diskFilename);
    expect(json.key).toBe(savedEnvelope.key);

    expect(sentBody).toBe(savedEnvelope.body);
    expect(sentBody).toContain('"outcome":"completed"');

    expect(JSON.stringify(savedEnvelope)).not.toContain("tok-secret-12345");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("stalled request aborts at deadline", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let callCount = 0;
    const { io, stdout, stderr } = collectIo();
    Object.assign(io, { reportTimeoutMs: 50 });
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        callCount++;
        const signal = init?.signal;
        return new Promise<Response>((_, reject) => {
          if (signal?.aborted) {
            reject(signal.reason);
            return;
          }
          signal?.addEventListener("abort", () => reject(signal.reason));
        });
      },
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("send timed out");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(false);
    expect(json.status).toBeUndefined();
  });

  test("stalled response body aborts at deadline", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let callCount = 0;
    const { io, stdout, stderr } = collectIo();
    Object.assign(io, { reportTimeoutMs: 50 });
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        callCount++;
        const signal = init?.signal;
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
        };
        const reqHeaders = init?.headers;
        if (reqHeaders) {
          const h = new Headers(reqHeaders as HeadersInit);
          const k = h.get("Idempotency-Key");
          if (k) headers["Idempotency-Key"] = k;
        }
        return new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("{"));
              if (signal?.aborted) {
                controller.error(signal.reason);
                return;
              }
              signal?.addEventListener("abort", () => controller.error(signal.reason));
            },
          }),
          { status: 200, headers }
        );
      },
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("response body timed out");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBeUndefined();
  });

  test("exactly one PUT is sent, no retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        callCount++;
        return echoKeyResponse(
          init,
          JSON.stringify({
            error: "temporarily unavailable",
            code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          }),
          503
        );
      },
      { preconnect(): void {} }
    );

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(callCount).toBe(1);
    const json = JSON.parse(stdout.join("").trim());
    expect(json.sent).toBe(true);
  });

  test("pending delivery has no final answer in stdout", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(
          init,
          JSON.stringify({
            error: "unavailable",
            code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          }),
          503
        ),
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBeUndefined();
  });
});

describe("gitLsRemote streaming (PATH-stub synthetic)", () => {
  function makeGitStub(opts: { stdout: string; exit: number }): string {
    const binDir = join(tempDir(), "bin");
    mkdirSync(binDir, { recursive: true });
    const dataFile = join(binDir, "git-data.bin");
    writeFileSync(dataFile, opts.stdout);
    const script = join(binDir, "git");
    writeFileSync(
      script,
      `${["#!/bin/sh", `cat "${dataFile}"`, `exit ${opts.exit}`].join("\n")}\n`
    );
    chmodSync(script, 0o755);
    return binDir;
  }

  function syntheticLsRemote(count: number, targetSha?: string, targetIndex?: number): string {
    const lines: string[] = [];
    for (let i = 0; i < count; i++) {
      const sha =
        targetSha !== undefined && targetIndex !== undefined && i === targetIndex
          ? targetSha
          : `${String(i).padStart(8, "0")}${"0".repeat(32)}`;
      lines.push(`${sha}\trefs/heads/branch-${String(i).padStart(6, "0")}`);
    }
    return `${lines.join("\n")}\n`;
  }

  const stubPull =
    (meta: PullRequestMeta | "not_found" | "error"): QueryPullRequest =>
    async () =>
      meta;

  test("output above 5,121,698 bytes: sole late match found", async () => {
    const targetSha = "a".repeat(40);
    const data = syntheticLsRemote(78000, targetSha, 77999);
    expect(Buffer.byteLength(data)).toBeGreaterThan(5_121_698);
    const binDir = makeGitStub({ stdout: data, exit: 0 });
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      const qp = stubPull("not_found");
      expect(await checkCommitPushed("unused", "test/repo", 1, targetSha, qp)).toBe("pushed");
    } finally {
      process.env["PATH"] = origPath;
    }
  });

  test("true miss over same large output: returns not_found", async () => {
    const data = syntheticLsRemote(78000);
    expect(Buffer.byteLength(data)).toBeGreaterThan(5_121_698);
    const binDir = makeGitStub({ stdout: data, exit: 0 });
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      const qp = stubPull("not_found");
      expect(await checkCommitPushed("unused", "test/repo", 1, "f".repeat(40), qp)).toBe(
        "not_found"
      );
    } finally {
      process.env["PATH"] = origPath;
    }
  });

  test("split record: final line without trailing newline matched", async () => {
    const targetSha = "b".repeat(40);
    const data = `${"0".repeat(40)}\trefs/heads/a\n${targetSha}\trefs/heads/z`;
    const binDir = makeGitStub({ stdout: data, exit: 0 });
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      const qp = stubPull("not_found");
      expect(await checkCommitPushed("unused", "test/repo", 1, targetSha, qp)).toBe("pushed");
    } finally {
      process.env["PATH"] = origPath;
    }
  });

  test("split record: chunk boundary inside SHA — fed through production matcher", () => {
    const targetSha = "d".repeat(40);
    const line1 = `${"0".repeat(40)}\trefs/heads/first\n`;
    const line2Full = `${targetSha}\trefs/heads/second\n`;
    const chunk1 = line1 + line2Full.slice(0, 20);
    const chunk2 = line2Full.slice(20);

    const matcher = new StreamingCommitMatcher(targetSha);
    matcher.feed(chunk1);
    expect(matcher.found).toBe(false);
    matcher.feed(chunk2);
    expect(matcher.found).toBe(true);
  });

  test("nonzero exit after data: returns unreachable", async () => {
    const targetSha = "c".repeat(40);
    const data = syntheticLsRemote(10, targetSha, 5);
    const binDir = makeGitStub({ stdout: data, exit: 128 });
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      const qp = stubPull("not_found");
      expect(await checkCommitPushed("unused", "test/repo", 1, targetSha, qp)).toBe("unreachable");
    } finally {
      process.env["PATH"] = origPath;
    }
  });

  test("controlled timeout: returns unreachable", async () => {
    const binDir = join(tempDir(), "bin");
    mkdirSync(binDir, { recursive: true });
    const script = join(binDir, "git");
    writeFileSync(script, "#!/bin/sh\nexec sleep 300\n");
    chmodSync(script, 0o755);
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      jest.useFakeTimers();
      const qp = stubPull("not_found");
      const result = checkCommitPushed("unused", "test/repo", 1, "d".repeat(40), qp);
      jest.advanceTimersByTime(14_999);
      await Promise.resolve();
      expect(await Promise.race([result, Promise.resolve("pending")])).toBe("pending");
      jest.advanceTimersByTime(1);
      expect(await result).toBe("unreachable");
    } finally {
      jest.useRealTimers();
      process.env["PATH"] = origPath;
    }
  });

  test("unreachable: child spawn error from missing executable", async () => {
    const emptyBinDir = join(tempDir(), "empty-bin");
    mkdirSync(emptyBinDir, { recursive: true });
    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = emptyBinDir;
      const qp = stubPull("not_found");
      expect(await checkCommitPushed("unused", "test/repo", 1, "a".repeat(40), qp)).toBe(
        "unreachable"
      );
    } finally {
      process.env["PATH"] = origPath;
    }
  });
});

describe("obsolete launcher answers do not settle a saved wait", () => {
  test("an obsolete reply never discloses the wait refusal body", async () => {
    const dir = tempDir();
    const secretToken = "xdp_live_secret_cred_42";
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields["key"];
        return {
          id: "",
          state: "answered",
          status: 403,
          body: JSON.stringify({
            code: "WAIT_FORBIDDEN",
            error: `session ${secretToken} is not authorized`,
          }),
        };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_TOKEN: secretToken },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
    expect(stdout.join("") + stderr.join("")).not.toContain(secretToken);
    expect(stdout.join("") + stderr.join("")).not.toContain("WAIT_FORBIDDEN");
  });

  test("an obsolete reply cannot confirm a wait for a local job", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields["key"];
        return { id: "", state: "answered", status: 200, body: '{"ok":true}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "CI", wake_at: "2026-12-29T16:00:00Z", own_job: true }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });
});

describe("declare-wait saved state includes pending advice", () => {
  test("saved-only wait emits PENDING_WAIT_ADVICE on stderr", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "deploy", wake_at: "2026-12-29T18:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("the wait is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
  });
});

describe("report no-echo error detail on any status", () => {
  test("report 401 without key echo: shows status, code and redacted error", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const secretToken = "xdp_secret_cred_401";
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "UNAUTHORIZED",
          error: `token ${secretToken} is invalid`,
        }),
        { status: 401 }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 401");
    expect(errText).toContain("UNAUTHORIZED");
    expect(errText).toContain("[REDACTED]");
    expect(errText).not.toContain(secretToken);
    expect(errText).toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(false);
  });

  test("report 400 without key echo: shows status, code and redacted error", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "BAD_REQUEST",
          error: "malformed report body",
        }),
        { status: 400 }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 400");
    expect(errText).toContain("BAD_REQUEST");
    expect(errText).toContain("malformed report body");
    expect(errText).toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
  });

  test("report 500 without key echo and parsed error: shows detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "INTERNAL_ERROR",
          error: "unexpected server failure",
        }),
        { status: 500 }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 500");
    expect(errText).toContain("INTERNAL_ERROR");
    expect(errText).toContain("unexpected server failure");
    expect(errText).toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
  });

  test("report 502 without key echo and no parsed error: generic fallback", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("Bad Gateway", { status: 502 });

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 502: no Dispatch code");
    expect(errText).toContain("the report is saved and the launcher will send it");
  });

  test("report 401 with wrong key: does not show error detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "UNAUTHORIZED",
          error: "wrong session",
        }),
        { status: 401, headers: { "Idempotency-Key": "someone-elses-key" } }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 401");
    expect(errText).toContain("UNAUTHORIZED");
    expect(errText).toContain("wrong session");
    expect(errText).not.toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
  });
});

describe("no secret leakage during credential failure", () => {
  test("immediate credential rejection does not leak canary secret", async () => {
    const canary = `xdp_canary_secret_${Date.now()}`;
    let headersCalled = 0;
    let fetchCalled = 0;
    const credential = {
      secret() {
        return canary;
      },
      async headers() {
        headersCalled++;
        throw new Error(`token exchange failed for ${canary}`);
      },
    };

    const result = await sendToDispatch({
      method: "PUT",
      path: "/api/v2/test",
      key: "test-key",
      body: "{}",
      savedDir: tempDir(),
      config: { url: "http://127.0.0.1:1", credential } as never,
      timeoutMs: 5_000,
      fetchImpl() {
        fetchCalled++;
        throw new Error("unexpected fetch");
      },
    });

    expect(result.kind).toBe("no-answer");
    if (result.kind !== "no-answer") throw new Error("narrowing");
    expect(result.detail).not.toContain(canary);
    expect(result.detail).toBe("credential failed");
    expect(headersCalled).toBe(1);
    expect(fetchCalled).toBe(0);
  });

  test("credential blocked until signal abort does not leak secret", async () => {
    const canary = `xdp_blocked_secret_${Date.now()}`;
    let headersCalled = 0;
    let fetchCalled = 0;
    let sawAbort = false;
    const credential = {
      secret() {
        return canary;
      },
      async headers(_method: string, _url: string, _body: unknown, signal?: AbortSignal) {
        headersCalled++;
        if (!signal) throw new Error("signal not passed");
        await new Promise<void>((resolve) =>
          signal.addEventListener("abort", () => resolve(), { once: true })
        );
        sawAbort = signal.aborted;
        throw new Error(`aborted exchange with ${canary}`);
      },
    };

    const result = await sendToDispatch({
      method: "PUT",
      path: "/api/v2/test",
      key: "test-key",
      body: "{}",
      savedDir: tempDir(),
      config: { url: "http://127.0.0.1:1", credential } as never,
      timeoutMs: 25,
      fetchImpl() {
        fetchCalled++;
        throw new Error("unexpected fetch");
      },
    });

    expect(result.kind).toBe("no-answer");
    if (result.kind !== "no-answer") throw new Error("narrowing");
    expect(result.detail).not.toContain(canary);
    expect(result.detail).toBe("send timed out");
    expect(sawAbort).toBe(true);
    expect(headersCalled).toBe(1);
    expect(fetchCalled).toBe(0);
  });
});

describe("report saved_at is captured after push check", () => {
  test("saved_at uses the clock after the merged-head lookup completes", async () => {
    const dir = tempDir();
    const targetSha = "e".repeat(40);

    const binDir = join(tempDir(), "bin");
    mkdirSync(binDir, { recursive: true });
    const gitScript = join(binDir, "git");
    writeFileSync(
      gitScript,
      `${["#!/bin/sh", `printf '%s\\trefs/heads/main\\n' '${"0".repeat(40)}'`, "exit 0"].join("\n")}\n`
    );
    chmodSync(gitScript, 0o755);

    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let lookupDone = "";
    const { io } = collectIo();
    (io as Record<string, unknown>)["resolveGitRemote"] = () => "unused";
    (io as Record<string, unknown>)["queryPullRequest"] = async () => {
      setSystemTime(new Date(Date.now() + 1_000));
      lookupDone = new Date().toISOString();
      return { merged: true, head_sha: targetSha };
    };
    io.fetchImpl = async (_input: RequestInfo | URL, init?: RequestInit) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    const origPath = process.env["PATH"];
    try {
      process.env["PATH"] = `${binDir}:${origPath}`;
      const code = await runReportCommand(
        [
          "--body",
          JSON.stringify({
            outcome: "completed",
            commit: targetSha,
            pull_request: { repository: "test/repo", number: 1 },
          }),
        ],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );

      expect(code).toBe(0);
      expect(lookupDone).not.toBe("");

      const savedFiles = readdirSync(dir).filter(
        (f) =>
          f.endsWith(".json") &&
          !f.endsWith(".answer.json") &&
          !f.endsWith(".lock") &&
          f !== "launcher.sock" &&
          f !== "task.json"
      );
      expect(savedFiles.length).toBeGreaterThanOrEqual(1);
      const savedContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
      const savedAt = savedContent.saved_at;
      expect(typeof savedAt).toBe("string");
      expect(savedAt).toBe(lookupDone);
    } finally {
      setSystemTime();
      process.env["PATH"] = origPath;
    }
  });
});
