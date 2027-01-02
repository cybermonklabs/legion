import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { runReportCommand } from "../dispatch-launcher-cli";
import { sendToDispatch } from "../dispatch-launcher-send";
import { readSavedRequest } from "../dispatch-saved-request";
import {
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  sendClock,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

describe("sendToDispatch: answer classification", () => {
  const dir = tempDir();

  const baseArgs = {
    method: "POST" as const,
    path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
    key: "test-key-1",
    body: '{"test": true}',
    savedDir: dir,
    config: async () => ({
      config: {
        enabled: true as const,
        url: "http://localhost:1",
        credential: {
          scheme: "Bearer" as const,
          headers: async () => ({ Authorization: "Bearer test" }),
          secret: () => "",
        },
      },
    }),
  };

  test("401 is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"error":"unauthorized"}', 401),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("403 with Dispatch code is not-yet", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"code":"FORBIDDEN"}', 403),
    });
    expect(outcome.kind).toBe("not-yet");
  });

  test("408 is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, "{}", 408),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("429 is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, "{}", 429),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("409 KEY_IN_FLIGHT is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"code":"KEY_IN_FLIGHT"}', 409),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("409 KEY_COMMITTED is not-yet", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"code":"KEY_COMMITTED"}', 409),
    });
    expect(outcome.kind).toBe("not-yet");
  });

  test("200 with historical status is historical, no answer file", async () => {
    const testDir = tempDir();
    const outcome = await sendToDispatch({
      ...baseArgs,
      savedDir: testDir,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"status":"historical"}', 200),
    });
    expect(outcome.kind).toBe("historical");
    const answerFile = join(testDir, `${baseArgs.key}.answer.json`);
    expect(existsSync(answerFile)).toBe(false);
  });

  test("200 keyed success is final, answer file written", async () => {
    const testDir = tempDir();
    const outcome = await sendToDispatch({
      ...baseArgs,
      savedDir: testDir,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"accepted":true}', 200),
    });
    expect(outcome.kind).toBe("final");
    if (outcome.kind === "final") {
      expect(outcome.status).toBe(200);
    }
    const answerFile = join(testDir, `${baseArgs.key}.answer.json`);
    expect(existsSync(answerFile)).toBe(true);
  });

  test("409 RUN_REPORT_CONFLICT keyed is final", async () => {
    const testDir = tempDir();
    const outcome = await sendToDispatch({
      ...baseArgs,
      savedDir: testDir,
      fetchImpl: async (_url, init) => echoKeyResponse(init, '{"code":"RUN_REPORT_CONFLICT"}', 409),
    });
    expect(outcome.kind).toBe("final");
  });

  test("missing key echo with Dispatch code is not-yet", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async () =>
        new Response('{"code":"SOME_CODE"}', {
          status: 503,
          headers: { "Content-Type": "application/json" },
        }),
    });
    expect(outcome.kind).toBe("not-yet");
  });

  test("missing key echo without Dispatch code is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      fetchImpl: async () => new Response("proxy error", { status: 502 }),
    });
    expect(outcome.kind).toBe("no-answer");
  });

  test("send timeout is no-answer", async () => {
    const clock = sendClock();
    const waiting = sendToDispatch({
      ...baseArgs,
      timerImpl: clock.timer,
      fetchImpl: async (_url: string | URL | Request, init?: RequestInit) => {
        const signal = init?.signal;
        clock.blocked(signal);
        return new Promise<Response>((_resolve, reject) => {
          if (signal) {
            signal.addEventListener("abort", () => reject(signal.reason), { once: true });
          }
        });
      },
    });
    await clock.expire();
    const outcome = await waiting;
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("timed out");
    }
  });

  test("credential failure is no-answer", async () => {
    const outcome = await sendToDispatch({
      ...baseArgs,
      config: async () => ({
        config: {
          ...(await baseArgs.config()).config,
          credential: {
            scheme: "Bearer" as const,
            headers: async () => {
              throw new Error("key not found");
            },
            secret: () => "",
          },
        },
      }),
      fetchImpl: async () => new Response("{}", { status: 200 }),
    });
    expect(outcome.kind).toBe("no-answer");
    if (outcome.kind === "no-answer") {
      expect(outcome.detail).toContain("credential failed");
    }
  });
});

describe("report: no session in body", () => {
  test("report rejects body containing session field", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);
    writeStartedTask(savedDir);
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", '{"session": "test", "summary": "ok"}'],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("must not contain a session field");
  });
});

describe("report: saved_at consistency", () => {
  test("saved_at in file equals saved_at in body", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);
    writeStartedTask(savedDir);
    let sentBody: string | undefined;
    const { io } = collectIo();
    await runReportCommand(
      ["--body", '{"summary": "passed"}'],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async (_url, init) => {
          sentBody = typeof init?.body === "string" ? init.body : undefined;
          return echoKeyResponse(init, "{}", 200);
        },
      }
    );
    const savedFiles = require("node:fs")
      .readdirSync(savedDir)
      .filter(
        (f: string) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
      );
    expect(savedFiles.length).toBe(1);
    const savedRequest = readSavedRequest(join(savedDir, savedFiles[0]));
    const bodyParsed = JSON.parse(savedRequest.body);
    expect(bodyParsed.saved_at).toBe(savedRequest.saved_at);
    if (sentBody) {
      const sentParsed = JSON.parse(sentBody);
      expect(sentParsed.saved_at).toBe(savedRequest.saved_at);
    }
  });
});

describe("report and wait: no daemon advice", () => {
  test("report pending advice says launcher not daemon", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);
    writeStartedTask(savedDir);
    const { io, stderr } = collectIo();
    await runReportCommand(
      ["--body", '{"summary": "ok"}'],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    const allStderr = stderr.join("");
    expect(allStderr).toContain("launcher will send it");
    expect(allStderr).not.toContain("daemon");
  });
});
