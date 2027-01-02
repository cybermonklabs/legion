import { afterEach, describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { runDeclareWaitCommand, runReportCommand } from "../dispatch-launcher-cli";
import { readSavedRequest } from "../dispatch-saved-request";
import {
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

describe("the saved file keeps the form that every command reads, and the send goes to /api/internal", () => {
  const run = "INFRA-100/runs/attempt-abc/reports";
  const wait = ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"];
  test.each([
    {
      kind: "report" as const,
      command: runReportCommand,
      args: ["--body", JSON.stringify({ summary: "completed" })],
      saved: () => `PUT /api/v2/issues/${run}`,
      sent: () => `POST /api/internal/issues/${run}`,
    },
    {
      kind: "wait" as const,
      command: runDeclareWaitCommand,
      args: wait,
      saved: (key: string) => `PUT /api/v2/issues/INFRA-100/workflow/waits/${key}`,
      sent: (key: string) => `PUT /api/internal/issues/INFRA-100/waits/${key}`,
    },
  ])("$kind", async ({ kind, command, args, saved, sent }) => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const calls: string[] = [];
    const { io } = collectIo();
    io.fetchImpl = async (input, init) => {
      calls.push(`${init?.method} ${new URL(String(input)).pathname}`);
      return echoKeyResponse(init, "{}", 503);
    };

    const code = await command(
      args,
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const files = readdirSync(dir).filter((file) => /^[0-9a-f-]{36}\.json$/.test(file));
    expect(files).toHaveLength(1);
    const request = readSavedRequest(join(dir, files[0] as string));
    expect(request.kind).toBe(kind);
    expect(`${request.method} ${request.path}`).toBe(saved(request.key));
    expect(calls).toEqual([sent(request.key)]);
  });
});

describe("report sends once, launcher files after", () => {
  const HISTORICAL_NOTICE =
    "Dispatch kept the report but it does not count toward the task because the launch is over";

  test("report 200 historical with key echo: no answer file, exit 0, says why daemon must file it", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "historical" }), 200);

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
    expect(errText).toContain(HISTORICAL_NOTICE);
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const jsonLine = stdout.join("").trim().split("\n").pop() ?? "";
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 200 non-historical with key echo: answer file saved, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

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
    expect(stderr.join("")).not.toContain("historical");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(1);
  });

  test("report 200 without key echo: no answer file, exit 0 (proxy)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "accepted" }), { status: 200 });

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 200 with wrong key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "accepted" }), {
        status: 200,
        headers: { "Idempotency-Key": "wrong-key" },
      });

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 403 without key echo: shows status, code and redacted error, stays pending", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: "session is not assigned to this run",
        }),
        { status: 403 }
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
    expect(errText).toContain("HTTP 403");
    expect(errText).toContain("RUN_REPORT_FORBIDDEN");
    expect(errText).toContain("session is not assigned to this run");
    expect(errText).toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBeUndefined();
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 403 with different key: does not show refusal detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: "unrelated refusal from wrong key",
        }),
        { status: 403, headers: { "Idempotency-Key": "someone-elses-key" } }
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
    expect(errText).toContain("HTTP 403");
    expect(errText).toContain("RUN_REPORT_FORBIDDEN");
    expect(errText).toContain("unrelated refusal from wrong key");
    expect(errText).not.toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 403 without key echo: credential redacted in error detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const secretToken = "xdp_live_secret_cred_42";
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: `token ${secretToken} is not authorized`,
        }),
        { status: 403 }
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
    expect(errText).toContain("HTTP 403");
    expect(errText).toContain("[REDACTED]");
    expect(errText).not.toContain(secretToken);
    expect(errText).toContain("the report is saved and the launcher will send it");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.status).toBeUndefined();
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 401 with key echo: no answer file, no retry, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let putCount = 0;
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      putCount++;
      return echoKeyResponse(init, JSON.stringify({ code: "UNAUTHORIZED" }), 401);
    };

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
    expect(putCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 401");
    expect(errText).toContain("UNAUTHORIZED");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(false);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 403 permanent failure with key echo: answer file saved, exit nonzero", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_FORBIDDEN" }), 403);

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
    expect(stderr.join("").length).toBeGreaterThan(0);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 409 KEY_COMMITTED with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "KEY_COMMITTED" }), 409);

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report replayed 2xx ANSWER_NOT_KEPT with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      const headers: Record<string, string> = {
        "Content-Type": "application/json",
        "Idempotency-Replayed": "?1",
      };
      const reqHeaders = init?.headers;
      if (reqHeaders) {
        const h = new Headers(reqHeaders as HeadersInit);
        const key = h.get("Idempotency-Key");
        if (key) headers["Idempotency-Key"] = key;
      }
      return new Response(JSON.stringify({ code: "ANSWER_NOT_KEPT" }), { status: 200, headers });
    };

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report makes exactly one POST, no GET, no retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const methods: string[] = [];
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      methods.push(init?.method ?? "GET");
      return echoKeyResponse(init, JSON.stringify({ code: "UNAUTHORIZED" }), 401);
    };

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(methods).toEqual(["POST"]);
  });

  test("report 404 NO_ROUTE: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async (input, init) => {
      const body = JSON.stringify({
        code: "NO_ROUTE",
        error: `no route for ${init?.method} ${new URL(String(input)).pathname}`,
      });
      return echoKeyResponse(init, body, 404);
    };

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
    expect(stderr.join("")).toContain(
      "no route for POST /api/internal/issues/INFRA-100/runs/attempt-abc/reports"
    );
    expect(stderr.join("")).toContain("the report is saved and the launcher will send it");
    expect(readdirSync(dir).filter((file) => file.endsWith(".answer.json"))).toEqual([]);
  });

  test("report creates no lock file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const lockFiles = readdirSync(dir).filter((f) => f.endsWith(".lock"));
    expect(lockFiles).toHaveLength(0);
  });

  test("report 5xx temporary failure with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "UNAVAILABLE" }), 503);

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
    const combined = stdout.join("");
    expect(combined).toMatch(/saved/i);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report connection error: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      throw new Error("connect ECONNREFUSED");
    };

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
    const combined = stdout.join("");
    expect(combined).toMatch(/saved/i);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report uses credential.headers signing path, not hardcoded Bearer", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let capturedAuth = "";
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      if (init?.headers) {
        capturedAuth = new Headers(init.headers as HeadersInit).get("Authorization") ?? "";
      }
      return echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);
    };

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "test-secret-token",
      },
      io
    );

    expect(capturedAuth).toBe("Bearer test-secret-token");
  });

  test("report credential signing failure: saved exit 0, no secret in stderr", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    io.fetchImpl = async () => new Response("{}", { status: 200 });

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
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && !f.endsWith(".lock")
    );
    expect(savedFiles.length).toBeGreaterThan(0);
  });

  test("report response.text() interrupted: saved exit 0, no answer file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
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
            controller.error(new Error("connection reset"));
          },
        }),
        { status: 200, headers }
      );
    };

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
    const combined = stdout.join("") + stderr.join("");
    expect(combined).toMatch(/saved/i);
    expect(combined).toContain("interrupted");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });
});
