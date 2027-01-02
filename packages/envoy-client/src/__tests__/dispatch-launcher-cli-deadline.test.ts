import { afterEach, describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { bearerCredential } from "../bearer";
import { runDeclareWaitCommand, runReportCommand } from "../dispatch-launcher-cli";
import { sendToDispatch } from "../dispatch-launcher-send";
import { readSavedRequest } from "../dispatch-saved-request";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  createFakeTimers,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  sendClock,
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
    expect(errText).toContain("The report is saved and the launcher will retry");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain(
      "If that is a wrong number, run dispatch report with the correct one."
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
      ["--body", JSON.stringify({ summary: "completed" })],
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

    const [file] = savedFiles;
    if (file === undefined) throw new Error("missing saved request");
    const diskFilename = file.replace(/\.json$/, "");
    const savedEnvelope = JSON.parse(readFileSync(join(dir, file), "utf8"));
    expect(json.key).toBe(sentKey);
    expect(json.key).toBe(diskFilename);
    expect(json.key).toBe(savedEnvelope.key);

    expect(sentBody).toBe(savedEnvelope.body);
    expect(sentBody).toContain('"summary":"completed"');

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
    const clock = sendClock();
    io.timerImpl = clock.timer;
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        callCount++;
        const signal = init?.signal;
        clock.blocked(signal);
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

    const waiting = runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    await clock.expire();
    const code = await waiting;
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
    const clock = sendClock();
    io.timerImpl = clock.timer;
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
        const response = new Response(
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
        const read = response.text.bind(response);
        response.text = () => {
          clock.blocked(signal);
          return read();
        };
        return response;
      },
      { preconnect(): void {} }
    );

    const waiting = runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    await clock.expire();
    const code = await waiting;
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ["--body", JSON.stringify({ summary: "completed" })],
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
      ...bearerCredential(canary),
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
      config: async () => ({ config: { enabled: true, url: "http://127.0.0.1:1", credential } }),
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
    const clock = sendClock();
    const canary = `xdp_blocked_secret_${Date.now()}`;
    let headersCalled = 0;
    let fetchCalled = 0;
    let sawAbort = false;
    const credential = {
      ...bearerCredential(canary),
      secret() {
        return canary;
      },
      async headers(_method: string, _url: string, _body: unknown, signal?: AbortSignal) {
        headersCalled++;
        clock.blocked(signal);
        if (!signal) throw new Error("signal not passed");
        await new Promise<void>((resolve) =>
          signal.addEventListener("abort", () => resolve(), { once: true })
        );
        sawAbort = signal.aborted;
        throw new Error(`aborted exchange with ${canary}`);
      },
    };

    const waiting = sendToDispatch({
      method: "PUT",
      path: "/api/v2/test",
      key: "test-key",
      body: "{}",
      savedDir: tempDir(),
      config: async () => ({ config: { enabled: true, url: "http://127.0.0.1:1", credential } }),
      timerImpl: clock.timer,
      fetchImpl() {
        fetchCalled++;
        throw new Error("unexpected fetch");
      },
    });

    await clock.expire();
    const result = await waiting;
    expect(result.kind).toBe("no-answer");
    if (result.kind !== "no-answer") throw new Error("narrowing");
    expect(result.detail).not.toContain(canary);
    expect(result.detail).toBe("send timed out");
    expect(sawAbort).toBe(true);
    expect(headersCalled).toBe(1);
    expect(fetchCalled).toBe(0);
  });
});

for (const stage of ["login", "headers", "fetch", "body"] as const) {
  test(`login and ${stage} share one deadline even if ${stage} ignores abort`, async () => {
    const clock = createFakeTimers();
    const release = Promise.withResolvers<void>();
    const dir = tempDir();
    let puts = 0;
    let reached = false;
    let settled = false;
    async function hold() {
      reached = true;
      await release.promise;
    }
    const credential = bearerCredential("test");
    const send = sendToDispatch({
      method: "PUT",
      path: "/api/v2/test",
      key: "once",
      body: "{}",
      savedDir: dir,
      timerImpl: clock.timer,
      config: async () => {
        clock.advance(20_000);
        if (stage === "login") await hold();
        return {
          config: {
            enabled: true,
            url: "http://127.0.0.1:1",
            credential: {
              ...credential,
              async headers(...args) {
                if (stage === "headers") await hold();
                return credential.headers(...args);
              },
            },
          },
        };
      },
      async fetchImpl(_url, init) {
        puts++;
        if (stage === "fetch") await hold();
        const response = echoKeyResponse(init, "{}", 200);
        if (stage === "body")
          response.text = async () => {
            await hold();
            return "{}";
          };
        return response;
      },
    }).finally(() => {
      settled = true;
    });
    try {
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(reached).toBe(true);
      clock.advance(9_999);
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(settled).toBe(false);
      clock.advance(1);
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(settled).toBe(true);
      expect(await send).toMatchObject({
        kind: "no-answer",
        detail: stage === "body" ? "response body timed out" : "send timed out",
      });
    } finally {
      release.resolve();
    }
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(puts).toBe(stage === "login" || stage === "headers" ? 0 : 1);
    expect(readdirSync(dir)).toEqual([]);
  });
}

test("a failed login reports the file error without showing the credential or sending", async () => {
  let sends = 0;
  const result = await sendToDispatch({
    method: "PUT",
    path: "/api/v2/test",
    key: "once",
    body: "{}",
    savedDir: tempDir(),
    config: async () => {
      throw Object.assign(new Error("synthetic-login-secret"), { code: "EACCES" });
    },
    fetchImpl: async () => {
      sends++;
      return new Response();
    },
  });
  expect(result).toEqual({ kind: "no-answer", detail: "cannot read the worker login (EACCES)" });
  expect(sends).toBe(0);
});
