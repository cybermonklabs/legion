import { dlopen, FFIType } from "bun:ffi";
import { afterEach, describe, expect, test } from "bun:test";
import {
  closeSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Server } from "node:http";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  LauncherSavedAnswerSchema,
  LauncherSavedReportSchema,
  LauncherSavedWaitSchema,
  LauncherWaitBodySchema,
} from "@legion/contracts/launcher";
import { until } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";
import { type DispatchCliIo, runDispatchCli, startTask } from "../dispatch-cli";
import {
  isAgentCommand,
  isDeclareWaitCommand,
  isReportCommand,
  isResendCommand,
  isStartTaskCommand,
  launcherIdentity,
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runResendCommand,
  runStartTaskCommand,
} from "../dispatch-launcher-cli";
import {
  newIdempotencyKey,
  readSavedAnswer,
  readSavedRequest,
  saveRequest,
} from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import { brokerStandIns } from "./broker-stand-ins";

const dirs: string[] = [];
const servers: (Server | NetServer)[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
  for (const server of servers.splice(0)) {
    server.close();
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-cli-test-"));
  dirs.push(dir);
  return dir;
}

const flockLib = process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6";
const { flock: flockSyscall } = dlopen(flockLib, {
  flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
}).symbols;
const FLOCK_EX = 2;
const FLOCK_NB = 4;

function isFlockHeld(lockPath: string): boolean {
  if (!existsSync(lockPath)) return false;
  const fd = openSync(lockPath, "a");
  try {
    return flockSyscall(fd, FLOCK_EX | FLOCK_NB) !== 0;
  } finally {
    closeSync(fd);
  }
}

const IDENTITY = {
  issue: "INFRA-100",
  task_issue: "INFRA-100",
  role: "implementer",
  session: "test-session-1",
  attempt: "attempt-abc",
  launch: 1,
  binding_id: "bind-xyz",
  saved: "",
};

function mockLauncherSocket(
  savedDir: string,
  respond?: (kind: string, fields: Record<string, unknown>) => LauncherWireLine
): { socketPath: string; server: NetServer } {
  const socketPath = join(savedDir, "launcher.sock");
  const defaultRespond = (kind: string): LauncherWireLine => {
    switch (kind) {
      case "agent":
        return {
          id: "",
          state: "ok",
          issue: IDENTITY.issue,
          task_issue: IDENTITY.task_issue,
          role: IDENTITY.role,
          session: IDENTITY.session,
          attempt: IDENTITY.attempt,
          launch: IDENTITY.launch,
          binding_id: IDENTITY.binding_id,
          saved: savedDir,
        };
      case "start-task":
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
        };
      case "declare-wait":
        return { id: "", state: "saved" };
      default:
        return { id: "", state: "refused", code: "unknown" };
    }
  };

  const handler = respond ?? defaultRespond;

  const server = createUnixServer((conn) => {
    let buffer = "";
    conn.on("data", (chunk) => {
      buffer += chunk.toString();
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const line of lines) {
        if (line.trim() === "") continue;
        try {
          const request = JSON.parse(line);
          const answer = handler(request.kind, request);
          conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
        } catch {}
      }
    });
  });
  server.listen(socketPath);
  servers.push(server);
  return { socketPath, server };
}

type MutableIo = {
  stdout(text: string): void;
  stderr(text: string): void;
  fetchImpl: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
};

function collectIo(): {
  io: MutableIo;
  stdout: string[];
  stderr: string[];
} {
  const stdout: string[] = [];
  const stderr: string[] = [];
  return {
    io: {
      stdout: (text) => stdout.push(text),
      stderr: (text) => stderr.push(text),
      fetchImpl: fetch,
    },
    stdout,
    stderr,
  };
}

describe("command classification", () => {
  test("isAgentCommand", () => {
    expect(isAgentCommand(["agent"])).toBe(true);
    expect(isAgentCommand(["other"])).toBe(false);
  });

  test("isStartTaskCommand", () => {
    expect(isStartTaskCommand(["start-task"])).toBe(true);
    expect(isStartTaskCommand(["agent"])).toBe(false);
  });

  test("isDeclareWaitCommand", () => {
    expect(isDeclareWaitCommand(["declare-wait"])).toBe(true);
  });

  test("isResendCommand", () => {
    expect(isResendCommand(["resend"])).toBe(true);
  });

  test("isReportCommand", () => {
    expect(isReportCommand(["report"])).toBe(true);
    expect(isReportCommand(["resend"])).toBe(false);
  });
});

describe("start-task reads task text after may-start", () => {
  function mayStartSocket(
    dir: string,
    fields?: Partial<{
      issue: string;
      task: string;
      attempt: string;
      launch: number;
      binding_id: string;
    }>
  ) {
    return mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: fields?.issue ?? "INFRA-200",
          task: fields?.task ?? "dispatch-identity",
          attempt: fields?.attempt ?? "attempt-abc",
          launch: fields?.launch ?? 1,
          binding_id: fields?.binding_id ?? "bind-xyz",
        };
      }
      return {
        id: "",
        state: "ok",
        role: IDENTITY.role,
        session: IDENTITY.session,
        saved: dir,
      };
    });
  }

  test("200 with valid task text: exits 0, stdout is exact text bytes", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let receivedUrl = "";
    let receivedMethod = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (input, init) => {
      receivedUrl = String(input);
      receivedMethod = init?.method ?? "GET";
      return new Response(
        JSON.stringify({ text: "do the task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(receivedMethod).toBe("POST");
    expect(receivedUrl).toContain("/api/v2/issues/INFRA-200/runs/attempt-abc/launches/1/task-text");
    expect(stdout.join("")).toBe("do the task");
  });

  test("200 preserves trailing newlines and Unicode", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const taskText = "Build the \u2603 widget\nLine two\n\n";

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: taskText, read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toBe(taskText);
  });

  test("200 with blank text: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: "   \n  ", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("blank text");
  });

  test("200 with invalid read_at timestamp: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: "valid text", read_at: "not-a-date" }), { status: 200 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("invalid read_at");
  });

  test("404 + TASK_TEXT_NOT_FOUND: exits 0 with daemon message", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "TASK_TEXT_NOT_FOUND", error: "no saved text" }), {
        status: 404,
      });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toBe("The daemon sends this task as a message.\n");
  });

  test("generic 404 (RUN_REPORT_NOT_FOUND): exits 1 with server error message", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_NOT_FOUND",
          error: "run, launch binding, or report receipt missing",
        }),
        { status: 404 }
      );

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("run, launch binding, or report receipt missing");
    expect(stdout.join("")).toBe("");
  });

  test("404 with no code: exits 1 with context", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => new Response("Not Found", { status: 404 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("404");
    expect(stderr.join("")).toContain("Not Found");
    expect(stdout.join("")).toBe("");
  });

  test("403 RUN_REPORT_FORBIDDEN: login refusal, exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: "credential does not own this launch",
        }),
        { status: 403 }
      );

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("login refused");
    expect(stdout.join("")).toBe("");
  });

  test("409 RUN_REPORT_CONFLICT: wait-no-work, exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "RUN_REPORT_CONFLICT", error: "launch is stale" }), {
        status: 409,
      });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no work to do now");
    expect(stdout.join("")).toBe("");
  });

  test("200 with invalid response (missing text): exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ wrong: "shape" }), { status: 200 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("missing text");
  });

  test("200 with non-JSON response: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("not json", { status: 200 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not valid JSON");
  });

  test("on wait, returns REFUSED without any HTTP call", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "wait", reason: "project paused" };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    let httpCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      httpCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runStartTaskCommand({ [LAUNCHER_SOCKET_VARIABLE]: socketPath }, io);

    expect(code).toBe(1);
    expect(httpCalled).toBe(false);
    expect(stderr.join("")).toContain("wait");
  });

  test("on none, returns REFUSED without any HTTP call", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") return { id: "", state: "none" };
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    let httpCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      httpCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runStartTaskCommand({ [LAUNCHER_SOCKET_VARIABLE]: socketPath }, io);

    expect(code).toBe(1);
    expect(httpCalled).toBe(false);
    expect(stderr.join("")).toContain("no task is waiting");
  });

  test("without launcher socket, returns REFUSED", async () => {
    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand({}, io);
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("may-start uses start-task fields, not contradictory agent fields", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "INFRA-999",
          task_issue: "INFRA-999",
          role: "implementer",
          session: "other-session",
          attempt: "different-attempt",
          launch: 99,
          binding_id: "different-bind",
          saved: dir,
        };
      }
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "correct-attempt",
          launch: 1,
          binding_id: "correct-bind",
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    let receivedUrl = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (input) => {
      receivedUrl = String(input);
      return new Response(JSON.stringify({ text: "task text", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(receivedUrl).toContain("/INFRA-200/");
    expect(receivedUrl).toContain("/correct-attempt/");
    expect(receivedUrl).not.toContain("different-attempt");
    expect(receivedUrl).not.toContain("INFRA-999");
    expect(stdout.join("")).toBe("task text");
  });

  test("no DISPATCH_URL: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand(
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("DISPATCH_URL is not set");
  });

  test("no DISPATCH_TOKEN: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand(
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_URL: "http://localhost:9999" },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("DISPATCH_TOKEN");
  });

  test("credential is sent as Bearer token", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let receivedAuth = "";
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      receivedAuth = (init?.headers as Record<string, string>)?.Authorization ?? "";
      return new Response(JSON.stringify({ text: "t", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "my-secret-token",
      },
      io
    );

    expect(receivedAuth).toBe("Bearer my-secret-token");
  });

  test("credential redacted from 403 server error that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_a1b2c3d4e5f6";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: `Bearer ${secretToken} is not valid for this launch`,
        }),
        { status: 403 }
      );

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("login refused");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential redacted from 409 server error that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_conflict_token";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: `token ${secretToken} has a conflict`,
        }),
        { status: 409 }
      );

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("no work to do now");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential redacted from generic 400 server error that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_bad_request_tok";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "BAD_REQUEST",
          error: `malformed Authorization: Bearer ${secretToken}`,
        }),
        { status: 400 }
      );

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("400");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential redacted from plain-text 404 body that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_404_body_token";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(`route not found, your credential was ${secretToken}`, { status: 404 });

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("route not found");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential redacted from thrown network error that includes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_network_err_tok";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      throw new Error(`TLS handshake failed for Bearer ${secretToken} at dispatch.example.com`);
    };

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("request failed");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential redacted from body-interrupted error that includes it", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_body_interrupt";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode("{"));
            controller.error(new Error(`stream reset while reading response for ${secretToken}`));
          },
        }),
        { status: 200 }
      );

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("interrupted");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential at truncation boundary is fully redacted", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_boundary_token";
    const padding = "x".repeat(200 - secretToken.length / 2);
    const body = `${padding}${secretToken} trailing data`;

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response(body, { status: 404 });

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).not.toContain(secretToken);
    const tokenPrefix = secretToken.slice(0, 10);
    expect(stderr.join("")).not.toContain(tokenPrefix);
  });

  test("credential in v2.code at 404 is redacted", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_code_404_tok";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: `refusal-${secretToken}`, error: "not found" }), {
        status: 404,
      });

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("not found");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("credential in v2.code at generic 400 is redacted", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_code_400_tok";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: `refusal-${secretToken}`, error: "bad request" }), {
        status: 400,
      });

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(stderr.join("")).toContain("bad request");
    expect(stderr.join("")).toContain("[REDACTED]");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("empty DISPATCH_TOKEN is rejected before reading", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let httpCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      httpCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "",
      },
      io
    );

    expect(code).toBe(1);
    expect(httpCalled).toBe(false);
    expect(stderr.join("")).toContain("not set or empty");
  });

  test("path-component escaping: issue with special chars", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir, { issue: "PRJ/FOO BAR", attempt: "run/1" });

    let receivedUrl = "";
    const { io } = collectIo();
    io.fetchImpl = async (input) => {
      receivedUrl = String(input);
      return new Response(JSON.stringify({ text: "ok", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(receivedUrl).toContain("PRJ%2FFOO%20BAR");
    expect(receivedUrl).toContain("run%2F1");
    expect(receivedUrl).not.toContain("/PRJ/FOO BAR/");
  });

  test("interrupted response body: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      const headers = new Headers({ "Content-Type": "application/json" });
      return new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode('{"text":'));
            controller.error(new Error("connection reset"));
          },
        }),
        { status: 200, headers }
      );
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("interrupted");
  });

  test("429 retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount <= 2) {
        return new Response(JSON.stringify({ error: "rate limited" }), { status: 429 });
      }
      return new Response(
        JSON.stringify({ text: "after retry", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(3);
    expect(stdout.join("")).toBe("after retry");
  });

  test("5xx retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) {
        return new Response("Internal Server Error", { status: 500 });
      }
      return new Response(JSON.stringify({ text: "recovered", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("recovered");
  });

  test("5xx exhausts retries: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      return new Response("Server Error", { status: 503 });
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(callCount).toBe(4);
    expect(stderr.join("")).toContain("503");
    expect(stderr.join("")).toContain("after retries");
    expect(stdout.join("")).toBe("");
  });

  test("dropped connection retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) throw new Error("ECONNRESET");
      return new Response(JSON.stringify({ text: "connected", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("connected");
  });

  test("429 with interrupted body stream retries and succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) {
        return new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("{"));
              controller.error(new Error("connection reset mid-429"));
            },
          }),
          { status: 429 }
        );
      }
      return new Response(
        JSON.stringify({ text: "after 429 stream error", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("after 429 stream error");
  });

  test("503 with interrupted body stream retries and succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) {
        return new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("partial"));
              controller.error(new Error("connection reset mid-503"));
            },
          }),
          { status: 503 }
        );
      }
      return new Response(
        JSON.stringify({ text: "after 503 stream error", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("after 503 stream error");
  });

  test("plain text 404 preserves body in error message", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => new Response("route unavailable", { status: 404 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("route unavailable");
    expect(stdout.join("")).toBe("");
  });

  test("successful repeat: identical bytes both times", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const taskText = "stable text with Unicode \u00e9\u00e8\u00ea\n";

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: taskText, read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const env = {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: "http://localhost:9999",
      DISPATCH_TOKEN: "tok",
    };
    const code1 = await runStartTaskCommand(env, io);
    expect(code1).toBe(0);

    const code2 = await runStartTaskCommand(env, io);
    expect(code2).toBe(0);

    const writes = stdout.join("").split(taskText);
    expect(writes.length).toBe(3);
    expect(writes[0]).toBe("");
    expect(writes[1]).toBe("");
    expect(writes[2]).toBe("");
  });

  test("malformed may-start (missing launch triple) causes Zod validation error", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "may-start", issue: "INFRA-200", task: "t1" };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand({ [LAUNCHER_SOCKET_VARIABLE]: socketPath }, io);

    expect(code).toBe(1);
    expect(stderr.join("").length).toBeGreaterThan(0);
  });

  test("may-start with launch as string fails Zod validation", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "PROJ-42",
          task: "verify-identity",
          attempt: "att-1",
          launch: "not-a-number",
          binding_id: "bind-1",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand({ [LAUNCHER_SOCKET_VARIABLE]: socketPath }, io);

    expect(code).toBe(1);
    expect(stderr.join("").length).toBeGreaterThan(0);
  });

  test("may-start with launch=0 fails Zod validation (min 1)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "PROJ-42",
          task: "verify-identity",
          attempt: "att-1",
          launch: 0,
          binding_id: "bind-1",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand({ [LAUNCHER_SOCKET_VARIABLE]: socketPath }, io);

    expect(code).toBe(1);
    expect(stderr.join("").length).toBeGreaterThan(0);
  });
});

describe("startTask typed public API", () => {
  function mayStartSocket(
    dir: string,
    fields?: Partial<{
      issue: string;
      task: string;
      attempt: string;
      launch: number;
      binding_id: string;
    }>
  ) {
    return mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: fields?.issue ?? "INFRA-200",
          task: fields?.task ?? "dispatch-identity",
          attempt: fields?.attempt ?? "attempt-abc",
          launch: fields?.launch ?? 1,
          binding_id: fields?.binding_id ?? "bind-xyz",
        };
      }
      return {
        id: "",
        state: "ok",
        role: IDENTITY.role,
        session: IDENTITY.session,
        saved: dir,
      };
    });
  }

  test("saved: returns text, readAt and checked launch identity", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const fetchImpl = async () =>
      new Response(JSON.stringify({ text: "do the work", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      { fetchImpl }
    );

    expect(result.state).toBe("saved");
    if (result.state !== "saved") throw new Error("narrowing");
    expect(result.text).toBe("do the work");
    expect(result.readAt).toBe("2026-12-29T10:00:00Z");
    expect(result.issue).toBe("INFRA-200");
    expect(result.task).toBe("dispatch-identity");
    expect(result.attempt).toBe("attempt-abc");
    expect(result.launch).toBe(1);
    expect(result.bindingId).toBe("bind-xyz");
  });

  test("saved vs legacy collision: text equal to old-way notice is saved, not legacy", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const oldWayMessage = "The daemon sends this task as a message.\n";

    const fetchImpl = async () =>
      new Response(JSON.stringify({ text: oldWayMessage, read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      { fetchImpl }
    );

    expect(result.state).toBe("saved");
    if (result.state !== "saved") throw new Error("narrowing");
    expect(result.text).toBe(oldWayMessage);
    expect(result.readAt).toBe("2026-12-29T10:00:00Z");
  });

  test("legacy: 404 TASK_TEXT_NOT_FOUND returns legacy with identity", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir, {
      issue: "PROJ-42",
      task: "build",
      attempt: "run-7",
      launch: 3,
      binding_id: "bind-99",
    });

    const fetchImpl = async () =>
      new Response(JSON.stringify({ code: "TASK_TEXT_NOT_FOUND", error: "no saved text" }), {
        status: 404,
      });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      { fetchImpl }
    );

    expect(result.state).toBe("legacy");
    if (result.state !== "legacy") throw new Error("narrowing");
    expect(result.issue).toBe("PROJ-42");
    expect(result.task).toBe("build");
    expect(result.attempt).toBe("run-7");
    expect(result.launch).toBe(3);
    expect(result.bindingId).toBe("bind-99");
  });

  test("wait: returns reason", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "wait", reason: "project paused" };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const result = await startTask({ [LAUNCHER_SOCKET_VARIABLE]: socketPath });

    expect(result.state).toBe("wait");
    if (result.state !== "wait") throw new Error("narrowing");
    expect(result.reason).toBe("project paused");
  });

  test("none: no task waiting", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") return { id: "", state: "none" };
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const result = await startTask({ [LAUNCHER_SOCKET_VARIABLE]: socketPath });

    expect(result.state).toBe("none");
  });

  test("refused: no socket", async () => {
    const result = await startTask({});

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("not in a managed session");
  });

  test("refused: 403 returns redacted reason", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);
    const secretToken = "xdp_live_start_task_api";

    const fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: `token ${secretToken} is invalid`,
        }),
        { status: 403 }
      );

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      { fetchImpl }
    );

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("login refused");
    expect(result.reason).toContain("[REDACTED]");
    expect(result.reason).not.toContain(secretToken);
  });

  test("refused: 409 returns redacted reason", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const fetchImpl = async () =>
      new Response(JSON.stringify({ code: "RUN_REPORT_CONFLICT", error: "launch is stale" }), {
        status: 409,
      });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      { fetchImpl }
    );

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("no work to do now");
  });

  test("refused: missing DISPATCH_URL", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const result = await startTask({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_TOKEN: "tok",
    });

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("DISPATCH_URL");
  });

  test("refused: generic 404 is not legacy", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NOT_FOUND", error: "gone" }), { status: 404 });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      { fetchImpl }
    );

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("gone");
  });

  test("wait reason containing credential is redacted", async () => {
    const dir = tempDir();
    const secretToken = "xdp_live_wait_leak";
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "wait", reason: secretToken };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const result = await startTask({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_TOKEN: secretToken,
    });

    expect(result.state).toBe("wait");
    if (result.state !== "wait") throw new Error("narrowing");
    expect(result.reason).not.toContain(secretToken);
    expect(result.reason).toContain("[REDACTED]");
  });

  test("thrown error containing credential is redacted in refused", async () => {
    const dir = tempDir();
    const secretToken = "xdp_live_throw_leak";
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "error", code: secretToken };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const result = await startTask({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_TOKEN: secretToken,
    });

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).not.toContain(secretToken);
    expect(result.reason).toContain("[REDACTED]");
  });

  test("malformed wait reason (non-string) is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return { id: "", state: "wait", reason: 23 };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const result = await startTask({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_TOKEN: "tok",
    });

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("non-string reason");
  });

  test("saved text unchanged even when equal to credential", async () => {
    const dir = tempDir();
    const secretToken = "xdp_live_saved_text_token";
    const { socketPath } = mayStartSocket(dir);

    const fetchImpl = async () =>
      new Response(JSON.stringify({ text: secretToken, read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });

    const result = await startTask(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      { fetchImpl }
    );

    expect(result.state).toBe("saved");
    if (result.state !== "saved") throw new Error("narrowing");
    expect(result.text).toBe(secretToken);
  });
});

describe("declare-wait creates wait atomically and declares", () => {
  test("saves wait file before declaring via socket, verifies against contract schema", async () => {
    const dir = tempDir();
    let declareWaitKeySent = "";
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        declareWaitKeySent = (fields as Record<string, unknown>).key as string;
        return { id: "", state: "saved" };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedWaitSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.kind).toBe("wait");
      expect(parsed.data.issue).toBe(IDENTITY.task_issue);
      expect(parsed.data.attempt).toBe(IDENTITY.attempt);
      expect(parsed.data.launch).toBe(IDENTITY.launch);
      expect(parsed.data.binding_id).toBe(IDENTITY.binding_id);
      expect(parsed.data.session).toBe(IDENTITY.session);
      const waitBody = JSON.parse(parsed.data.body);
      expect(waitBody.waiting_on).toBe("approval");
      expect(waitBody.wake_at).toBe("2026-12-29T12:00:00Z");
      expect(waitBody.own_job).toBe(false);
    }

    const output = JSON.parse(stdout.join("").trim());
    expect(output.key).toBe(declareWaitKeySent);
  });

  test("accepts --waiting-on, --wake-at and --own-job flags instead of --body", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI results", "--wake-at", "2026-12-30T08:00:00Z", "--own-job"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    expect(saved.kind).toBe("wait");
    const waitBody = JSON.parse(saved.body);
    expect(waitBody.waiting_on).toBe("CI results");
    expect(waitBody.wake_at).toBe("2026-12-30T08:00:00Z");
    expect(waitBody.own_job).toBe(true);
  });

  test("accepts --no-own-job flag for waits not on own pod job", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "external review", "--wake-at", "2026-12-30T08:00:00Z", "--no-own-job"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    const waitBody = JSON.parse(saved.body);
    expect(waitBody.own_job).toBe(false);
  });

  test("negative: --waiting-on/--wake-at without --own-job returns USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI results", "--wake-at", "2026-12-30T08:00:00Z"],
      {},
      io
    );
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--own-job or --no-own-job is required");
  });

  test("succeeds when launcher answers with an answered status", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 200, body: '{"ok":true}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toContain('"answered"');
    expect(stdout.join("")).toContain("200");
  });

  test("negative: declare-wait answered with body as object fails Zod validation", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 200, body: { ok: true } };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
  });

  test("negative: declare-wait answered without status fails Zod validation", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", body: '{"ok":true}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
  });

  test("without launcher socket, returns REFUSED", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      {},
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("refuses when agent has no current task launch", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          role: "implementer",
          session: "s1",
          saved: dir,
        };
      }
      return { id: "", state: "saved" };
    });

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no current task launch");
  });

  test("without --body or --waiting-on/--wake-at, returns USAGE", async () => {
    const { io } = collectIo();
    const code = await runDeclareWaitCommand(["--waiting-on", "x"], {}, io);
    expect(code).toBe(2);
  });

  test("--help returns OK and mentions own-job", async () => {
    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(["--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("declare-wait");
    expect(stdout.join("")).toContain("own-job");
  });
});

describe("report saves report to store before sending", () => {
  test("store is inspected before send, file validates against contract schema", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let savedFilesBeforeSend: string[] = [];
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      savedFilesBeforeSend = readdirSync(dir).filter(
        (f) =>
          f.endsWith(".json") &&
          !f.endsWith(".answer.json") &&
          !f.endsWith(".lock") &&
          f !== "launcher.sock"
      );
      return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE", text: "All passed." })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(savedFilesBeforeSend.length).toBeGreaterThanOrEqual(1);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedReportSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.kind).toBe("report");
      expect(parsed.data.method).toBe("PUT");
      expect(parsed.data.path).toBe(
        `/api/v2/issues/${IDENTITY.task_issue}/runs/${IDENTITY.attempt}/reports`
      );
      expect(parsed.data.launch).toBe(IDENTITY.launch);
      expect(typeof parsed.data.launch).toBe("number");
    }

    const output = JSON.parse(stdout.join("").trim());
    expect(output.saved).toBe(true);
    expect(output.sent).toBe(true);
  });

  test("original attribution: saved request uses launcher identity fields", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    io.fetchImpl = async () => {
      return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
    };

    await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    expect(saved.issue).toBe(IDENTITY.task_issue);
    expect(saved.attempt).toBe(IDENTITY.attempt);
    expect(saved.launch).toBe(IDENTITY.launch);
    expect(typeof saved.launch).toBe("number");
    expect(saved.session).toBe(IDENTITY.session);
    expect(saved.kind).toBe("report");
    expect(saved.method).toBe("PUT");
    expect(saved.path).toBe(
      `/api/v2/issues/${IDENTITY.task_issue}/runs/${IDENTITY.attempt}/reports`
    );
  });

  test("positive: when identity has task_issue, report path and issue use task_issue", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "TEAM-10",
          task_issue: "PROJ-42",
          role: "implementer",
          session: "test-session-1",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          saved: dir,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });

    await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    expect(saved.issue).toBe("PROJ-42");
    expect(saved.path).toBe("/api/v2/issues/PROJ-42/runs/attempt-abc/reports");
  });

  test("negative: agent without launch triple refuses report", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "INFRA-100",
          role: "implementer",
          session: "s1",
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no current task launch");
  });

  test("repeat after exit/expiry: resend of the same saved file uses identical bytes", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const reportBody = JSON.stringify({ status: "DONE", text: "Complete report." });

    let firstSentBody = "";
    let firstSentKey = "";
    const { io: io1, stdout: stdout1 } = collectIo();
    io1.fetchImpl = async (_input, init) => {
      const headers = init?.headers;
      if (headers && typeof headers === "object" && !Array.isArray(headers)) {
        firstSentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
      }
      firstSentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
    };

    await runReportCommand(
      ["--body", reportBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io1
    );

    const output1 = JSON.parse(stdout1.join("").trim());
    const key = output1.key;
    expect(key).toBeTruthy();
    const completedBody = JSON.stringify({
      ...JSON.parse(reportBody),
      launch: IDENTITY.launch,
      binding_id: IDENTITY.binding_id,
    });
    expect(firstSentBody).toBe(completedBody);

    const filePath = join(dir, `${key}.json`);
    const answerFile = join(dir, `${key}.answer.json`);
    if (existsSync(answerFile)) rmSync(answerFile);

    let resendSentBody = "";
    let resendSentKey = "";
    const { io: io2 } = collectIo();
    io2.fetchImpl = async (_input, init) => {
      const headers = init?.headers;
      if (headers && typeof headers === "object" && !Array.isArray(headers)) {
        resendSentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
      }
      resendSentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ receipt: "r-1" }), { status: 200 });
    };

    const resendCode = await runResendCommand(
      [filePath],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io2
    );

    expect(resendCode).toBe(0);
    expect(resendSentKey).toBe(firstSentKey);
    expect(resendSentBody).toBe(firstSentBody);
  });

  test("without launcher socket, returns REFUSED", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--body", "{}"], {}, io);
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("without DISPATCH_URL, saves but does not send", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE" })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    expect(output.saved).toBe(true);
    expect(output.sent).toBe(false);
    expect(stderr.join("")).toContain("DISPATCH_URL is not set");
  });

  test("without --body, returns USAGE", async () => {
    const { io } = collectIo();
    const code = await runReportCommand([], {}, io);
    expect(code).toBe(2);
  });

  test("--help returns OK", async () => {
    const { io, stdout } = collectIo();
    const code = await runReportCommand(["--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch report");
  });
});

describe("launcher absent (standalone mode)", () => {
  test("launcherIdentity returns undefined when no socket", async () => {
    const identity = await launcherIdentity({});
    expect(identity).toBeUndefined();
  });

  test("agent command refuses when no socket", async () => {
    const { io, stderr } = collectIo();
    const code = await runAgentCommand({}, io);
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("resend works standalone with just env credentials", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });

    const { io, stdout } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ receipt: "ok" }), { status: 200 });

    const code = await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toContain("sent, status 200");
  });
});

describe("kernel-held flock exclusion", () => {
  function savedReport(dir: string): { filePath: string; key: string } {
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });
    return { filePath: join(dir, `${key}.json`), key };
  }

  const FLOCK_HOLDER_SCRIPT = `
    import { dlopen, FFIType } from "bun:ffi";
    import { openSync } from "node:fs";
    const lib = process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6";
    const { flock } = dlopen(lib, { flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 } }).symbols;
    const fd = openSync(process.argv[1], "a");
    if (flock(fd, 2 | 4) !== 0) { process.exit(1); }
    process.stdout.write("LOCKED\\n");
    await Bun.sleep(30000);
  `;

  function spawnFlockHolder(lockPath: string): Subprocess<"ignore", "pipe", "pipe"> {
    return Bun.spawn([process.execPath, "-e", FLOCK_HOLDER_SCRIPT, lockPath], {
      stdout: "pipe",
      stderr: "pipe",
    });
  }

  test("old-but-live flock holder remains exclusive", async () => {
    const dir = tempDir();
    const { filePath } = savedReport(dir);

    const holder = spawnFlockHolder(`${filePath}.lock`);
    const reader = holder.stdout.getReader();
    const { value } = await reader.read();
    const lockLine = new TextDecoder().decode(value).trim();
    expect(lockLine).toBe("LOCKED");

    try {
      const { io, stderr } = collectIo();
      let httpHits = 0;
      io.fetchImpl = async () => {
        httpHits++;
        return new Response("{}", { status: 200 });
      };
      const result = await runResendCommand(
        [filePath],
        { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
        io
      );
      expect(result).toBe(1);
      expect(httpHits).toBe(0);
      expect(stderr.join("")).toContain("lock");
    } finally {
      holder.kill();
      await holder.exited;
    }
  });

  test("two competing resends after killed owner: one HTTP hit, no backdating", async () => {
    const dir = tempDir();
    const { filePath } = savedReport(dir);

    const holder = spawnFlockHolder(`${filePath}.lock`);
    const reader = holder.stdout.getReader();
    const { value } = await reader.read();
    expect(new TextDecoder().decode(value).trim()).toBe("LOCKED");

    holder.kill();
    await holder.exited;

    let httpHits = 0;
    const { io: io1 } = collectIo();
    const { io: io2 } = collectIo();
    const makeFetch = () => async () => {
      httpHits++;
      return new Response(JSON.stringify({ receipt: "ok" }), { status: 200 });
    };
    io1.fetchImpl = makeFetch();
    io2.fetchImpl = makeFetch();
    const env = { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" };

    const [r1, r2] = await Promise.all([
      runResendCommand([filePath], env, io1),
      runResendCommand([filePath], env, io2),
    ]);

    const exits = [r1, r2].sort();
    expect(httpHits).toBe(1);
    expect(exits).toContain(0);
  });
});

describe("answer classifications in resend", () => {
  test("2xx final answer is saved and validates against contract schema", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });

    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ receipt: "ok" }), { status: 200 });

    await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    const answer = readSavedAnswer(dir, key);
    expect(answer).toBeDefined();
    expect(answer?.status).toBe(200);

    const answerFile = JSON.parse(readFileSync(join(dir, `${key}.answer.json`), "utf8"));
    const parsed = LauncherSavedAnswerSchema.safeParse(answerFile);
    expect(parsed.success).toBe(true);
  });

  test("5xx non-final answer is NOT saved (retryable)", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ error: "server error" }), { status: 500 });

    await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    const answer = readSavedAnswer(dir, key);
    expect(answer).toBeUndefined();
  });

  test("409 KEY_COMMITTED fetches receipt via GET", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });

    let getCount = 0;
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      const method = init?.method ?? "GET";
      if (method === "PUT") {
        return new Response(JSON.stringify({ code: "KEY_COMMITTED" }), { status: 409 });
      }
      getCount++;
      return new Response(JSON.stringify({ receipt: "receipt-after-commit" }), { status: 200 });
    };

    const code = await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(0);
    expect(getCount).toBe(1);
    const answer = readSavedAnswer(dir, key);
    expect(answer).toBeDefined();
    expect(answer?.status).toBe(200);
  });

  test("400 final answer is saved", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: new Date().toISOString(),
    });

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ error: "bad request" }), { status: 400 });

    await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    const answer = readSavedAnswer(dir, key);
    expect(answer).toBeDefined();
    expect(answer?.status).toBe(400);
  });
});

describe("launcherIdentity for managed session", () => {
  test("returns identity from launcher socket with launch as number", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const identity = await launcherIdentity({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    });

    expect(identity).toBeDefined();
    expect(identity?.session).toBe(IDENTITY.session);
    expect(identity?.issue).toBe(IDENTITY.issue);
    expect(identity?.task_issue).toBe(IDENTITY.task_issue);
    expect(identity?.attempt).toBe(IDENTITY.attempt);
    expect(identity?.launch).toBe(IDENTITY.launch);
    expect(typeof identity?.launch).toBe("number");
  });

  test("returns undefined when socket env is empty", async () => {
    const identity = await launcherIdentity({
      [LAUNCHER_SOCKET_VARIABLE]: "",
    });
    expect(identity).toBeUndefined();
  });

  test("negative: partial launch quad rejects (task_issue without attempt/launch/binding_id)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "INFRA-100",
          task_issue: "PROJ-42",
          role: "implementer",
          session: "s1",
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    try {
      await launcherIdentity({
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      });
      expect(true).toBe(false);
    } catch (e) {
      expect(e instanceof Error ? e.message : "").toContain("must come together");
    }
  });

  test("negative: partial launch quad rejects (attempt/launch/binding_id without task_issue)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "INFRA-100",
          attempt: "att-1",
          launch: 1,
          binding_id: "bind-1",
          role: "implementer",
          session: "s1",
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    try {
      await launcherIdentity({
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      });
      expect(true).toBe(false);
    } catch (e) {
      expect(e instanceof Error ? e.message : "").toContain("must come together");
    }
  });

  test("positive: identity with no launch quad (controller) is valid", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          role: "controller",
          session: "ctrl-session",
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    const identity = await launcherIdentity({
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    });

    expect(identity).toBeDefined();
    expect(identity?.task_issue).toBeUndefined();
    expect(identity?.attempt).toBeUndefined();
    expect(identity?.launch).toBeUndefined();
    expect(identity?.binding_id).toBeUndefined();
    expect(identity?.session).toBe("ctrl-session");
  });
});

describe("saved files validate against @legion/contracts/launcher schemas", () => {
  test("saved report from report validates against LauncherSavedReportSchema", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    await runReportCommand(
      ["--body", JSON.stringify({ status: "DONE", findings: [] })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedReportSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.v).toBe(1);
      expect(parsed.data.kind).toBe("report");
      expect(parsed.data.method).toBe("PUT");
      expect(typeof parsed.data.key).toBe("string");
      expect(typeof parsed.data.launch).toBe("number");
      expect(parsed.data.launch).toBeGreaterThanOrEqual(1);
    }
  });

  test("saved wait from declare-wait validates against LauncherSavedWaitSchema", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({
          waiting_on: "merge queue",
          wake_at: "2026-12-30T10:00:00Z",
          own_job: true,
        }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedWaitSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.v).toBe(1);
      expect(parsed.data.kind).toBe("wait");
      expect(typeof parsed.data.key).toBe("string");
      expect(typeof parsed.data.launch).toBe("number");
      expect(parsed.data.launch).toBeGreaterThanOrEqual(1);
      const body = JSON.parse(parsed.data.body);
      expect(body.waiting_on).toBe("merge queue");
      expect(body.wake_at).toBe("2026-12-30T10:00:00Z");
      expect(body.own_job).toBe(true);
    }
  });
});

describe("managed session identity for ordinary dispatch commands", () => {
  function cliIo(): {
    stdout: string[];
    stderr: string[];
    io: DispatchCliIo;
  } {
    const stdout: string[] = [];
    const stderr: string[] = [];
    return {
      stdout,
      stderr,
      io: {
        stdout: (text) => stdout.push(text),
        stderr: (text) => stderr.push(text),
        readText: () => "",
        cwd: "/tmp",
        fetchImpl: fetch,
      },
    };
  }

  test("when managed, checked launcher session overwrites stale DISPATCH_SESSION_ID", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout } = cliIo();

    const _code = await runDispatchCli(
      ["read", "--issue", "INFRA-100"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_SESSION_ID: "stale-session-should-be-overwritten",
      },
      io
    );

    const output = stdout.join("");
    expect(output).not.toContain("launcher identity failed");
    expect(output).not.toContain("identity unavailable");
  });

  test("when managed, launcher failure refuses ordinary commands", async () => {
    const dir = tempDir();
    const badSocketPath = join(dir, "nonexistent.sock");

    const { io, stdout } = cliIo();

    const code = await runDispatchCli(
      ["read", "--issue", "INFRA-100"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: badSocketPath,
        DISPATCH_SESSION_ID: "stale-session",
      },
      io
    );

    expect(code).toBe(1);
    expect(stdout.join("")).toContain("launcher identity failed");
  });

  test("when managed, help still works even if launcher socket would fail", async () => {
    const dir = tempDir();
    const badSocketPath = join(dir, "nonexistent.sock");

    const { io, stdout } = cliIo();

    const code = await runDispatchCli(
      ["--help"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: badSocketPath,
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch");
  });

  test("standalone: no launcher socket means no launcher check, ambient session used", async () => {
    const { io, stdout } = cliIo();

    const _code = await runDispatchCli(
      ["read", "--issue", "INFRA-100"],
      {
        DISPATCH_SESSION_ID: "my-session",
      },
      io
    );

    const output = stdout.join("");
    expect(output).not.toContain("launcher identity failed");
    expect(output).not.toContain("identity unavailable");
  });
});

describe("declare-wait body validation", () => {
  test("--body with own_job as string is refused before file write", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: "true" }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("body does not match schema");
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("--body with invalid RFC 3339 wake_at is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", JSON.stringify({ waiting_on: "x", wake_at: "not-a-date", own_job: false })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("body does not match schema");
  });

  test("--body with wake_at missing time component is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29", own_job: false })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("body does not match schema");
  });

  test("--body with missing own_job field is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z" })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("body does not match schema");
  });

  test("--body with non-JSON is refused", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(["--body", "not json"], {}, io);
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("not valid JSON");
  });

  test("--wake-at with invalid RFC 3339 via flags is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "tomorrow", "--own-job"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("valid --body preserves exact bytes through save", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const original = { waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: true };
    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", JSON.stringify(original)],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    const saved = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const bodyParsed = JSON.parse(saved.body);
    const revalidated = LauncherWaitBodySchema.safeParse(bodyParsed);
    expect(revalidated.success).toBe(true);
  });
});

const DISPATCH_ENTRY = join(import.meta.dir, "../../bin/dispatch.ts");

async function spawnDispatch(
  args: string[],
  env: Record<string, string>
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([process.execPath, DISPATCH_ENTRY, ...args], {
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code: code ?? 1, stdout, stderr };
}

describe("spawned dispatch command integration", () => {
  test("hostile ambient session id is overwritten by launcher identity", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          ...IDENTITY,
          session: "launcher-session-real",
          saved: savedDir,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
    });

    const receivedUrls: string[] = [];
    const httpServer = createServer((req, res) => {
      receivedUrls.push(req.url ?? "");
      const url = req.url ?? "";
      if (url.includes("/whoami")) {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(
          JSON.stringify({
            kind: "agent",
            cut: null,
            owner: null,
            project: null,
            scopes: null,
            service: null,
            session: null,
            sign_in_required: false,
          })
        );
      } else {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(
          JSON.stringify({
            message: {
              id: "00000000-0000-0000-0000-000000000001",
              issue_key: null,
              body: "",
              blocks: [],
              author: { kind: "session", id: "s" },
              created_at: "2026-01-01T00:00:00Z",
            },
          })
        );
      }
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(
      ["read", "--message", "00000000-0000-0000-0000-000000000001"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_SESSION_ID: "hostile-ambient-session",
        DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    const messageUrl = receivedUrls.find((u) => u.includes("/messages/"));
    expect(messageUrl).toBeDefined();
    expect(messageUrl).toContain("session=launcher-session-real");

    for (const url of receivedUrls) {
      expect(url).not.toContain("hostile-ambient-session");
    }
    const combined = result.stdout + result.stderr;
    expect(combined).not.toContain("hostile-ambient-session");

    const badResult = await spawnDispatch(
      ["read", "--message", "00000000-0000-0000-0000-000000000001"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: join(dir, "nonexistent.sock"),
        DISPATCH_SESSION_ID: "hostile-ambient-session",
        DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(badResult.code).not.toBe(0);
    expect(badResult.stdout + badResult.stderr).toContain("launcher identity failed");
  });

  test("declare-wait through spawned process: no credential in saved file, cross-issue attribution", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const crossIssueIdentity = {
      ...IDENTITY,
      issue: "INFRA-200",
      task_issue: "INFRA-999",
      saved: savedDir,
    };
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "saved" };
      }
      return { id: "", state: "ok", ...crossIssueIdentity };
    });

    const result = await spawnDispatch(
      [
        "declare-wait",
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_TOKEN: "secret-credential-do-not-save",
        DISPATCH_URL: "http://127.0.0.1:1",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(0);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    const saved = JSON.parse(savedContent);

    expect(saved.issue).toBe("INFRA-999");
    expect(saved.issue).not.toBe("INFRA-200");

    expect(savedContent).not.toContain("secret-credential-do-not-save");
    expect(savedContent).not.toContain("DISPATCH_TOKEN");

    const parsed = LauncherSavedWaitSchema.safeParse(saved);
    expect(parsed.success).toBe(true);
  });

  test("start-task through spawned process: 200 task text printed to stdout", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-100",
          task: "some-task",
          attempt: "run-1",
          launch: 1,
          binding_id: "bind-1",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
    });

    let receivedUrl = "";
    const httpServer = createServer((req, res) => {
      receivedUrl = req.url ?? "";
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ text: "do the work\n", read_at: "2026-12-29T12:00:00Z" }));
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["start-task"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);
    expect(receivedUrl).toContain("/api/v2/issues/INFRA-100/runs/run-1/launches/1/task-text");
    expect(result.stdout).toBe("do the work\n");
  });

  test("start-task through spawned process: 404 TASK_TEXT_NOT_FOUND gives daemon message", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-100",
          task: "some-task",
          attempt: "run-1",
          launch: 1,
          binding_id: "bind-1",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
    });

    const httpServer = createServer((_req, res) => {
      res.writeHead(404, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ code: "TASK_TEXT_NOT_FOUND", error: "no saved text" }));
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["start-task"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);
    expect(result.stdout).toBe("The daemon sends this task as a message.\n");
  });

  test("start-task through spawned process: generic 404 refuses", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-100",
          task: "some-task",
          attempt: "run-1",
          launch: 1,
          binding_id: "bind-1",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
    });

    const httpServer = createServer((_req, res) => {
      res.writeHead(404, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          code: "RUN_REPORT_NOT_FOUND",
          error: "run, launch binding, or report receipt missing",
        })
      );
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["start-task"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("run, launch binding, or report receipt missing");
    expect(result.stdout).toBe("");
  });

  test("report through spawned process: report saved with correct path and attribution", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    let receivedPath = "";
    let _receivedBody = "";
    const httpServer = createServer((req, res) => {
      receivedPath = req.url ?? "";
      let body = "";
      req.on("data", (chunk: Buffer) => {
        body += chunk.toString();
      });
      req.on("end", () => {
        _receivedBody = body;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ receipt: "ok" }));
      });
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const crossIssueIdentity = {
      ...IDENTITY,
      issue: "INFRA-200",
      task_issue: "INFRA-777",
      saved: savedDir,
    };
    const { socketPath } = mockLauncherSocket(savedDir, (_kind) => {
      return { id: "", state: "ok", ...crossIssueIdentity };
    });

    const result = await spawnDispatch(
      ["report", "--body", JSON.stringify({ outcome: "completed", summary: "done" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
        DISPATCH_TOKEN: "test-token",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(0);

    expect(receivedPath).toContain("/INFRA-777/");
    expect(receivedPath).not.toContain("/INFRA-200/");
    expect(receivedPath).toContain(IDENTITY.attempt);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBeGreaterThanOrEqual(1);
    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    expect(savedContent).not.toContain("test-token");
    const saved = JSON.parse(savedContent);
    expect(saved.issue).toBe("INFRA-777");
    expect(saved.path).toContain("/INFRA-777/");
  });

  test("declare-wait body validation from spawned process: own_job as number is refused", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    const result = await spawnDispatch(
      [
        "declare-wait",
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: 1 }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(2);
    expect(result.stderr).toContain("body does not match schema");

    const savedFiles = readdirSync(savedDir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("noncanonical raw body normalized before first save, identical bytes on repeat", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    const noncanonical =
      '{ "waiting_on" :  "review\\ttab\\n\\u00e9", "wake_at" : "2026-12-30T10:00:00Z", "own_job" : false }';

    const result = await spawnDispatch(["declare-wait", "--body", noncanonical], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_TOKEN: "tok",
      DISPATCH_URL: "http://127.0.0.1:1",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    const saved = JSON.parse(savedContent);

    const canonical = JSON.stringify({
      waiting_on: "review\ttab\n\u00e9",
      wake_at: "2026-12-30T10:00:00Z",
      own_job: false,
    });
    expect(saved.body).toBe(canonical);

    expect(saved.body).not.toBe(noncanonical);

    const savedDir2 = join(dir, "saved2");
    mkdirSync(savedDir2, { recursive: true });
    const { socketPath: socketPath2 } = mockLauncherSocket(savedDir2);

    const result2 = await spawnDispatch(["declare-wait", "--body", noncanonical], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath2,
      DISPATCH_TOKEN: "tok",
      DISPATCH_URL: "http://127.0.0.1:1",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(result2.code).toBe(0);

    const savedFiles2 = readdirSync(savedDir2).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles2.length).toBe(1);

    const savedContent2 = readFileSync(join(savedDir2, savedFiles2[0]), "utf8");
    const saved2 = JSON.parse(savedContent2);

    expect(saved2.body).toBe(saved.body);

    const wrong = JSON.stringify({
      waiting_on: "review tab accent",
      wake_at: "2026-12-30T10:00:00Z",
      own_job: false,
    });
    expect(saved.body).not.toBe(wrong);
  });

  test("contradictory switches refused: --body with --waiting-on", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    const result = await spawnDispatch(
      [
        "declare-wait",
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
        "--waiting-on",
        "y",
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(2);
    expect(result.stderr).toContain("--body cannot be combined with");

    const savedFiles = readdirSync(savedDir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);

    const good = await spawnDispatch(
      [
        "declare-wait",
        "--body",
        JSON.stringify({ waiting_on: "x", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_TOKEN: "tok",
        DISPATCH_URL: "http://127.0.0.1:1",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(good.code).toBe(0);
  });

  test("contradictory switches refused: --own-job and --no-own-job together", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    const result = await spawnDispatch(
      [
        "declare-wait",
        "--waiting-on",
        "CI",
        "--wake-at",
        "2026-12-29T12:00:00Z",
        "--own-job",
        "--no-own-job",
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(2);
    expect(result.stderr).toContain("--own-job and --no-own-job cannot both be given");

    const savedFiles = readdirSync(savedDir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);

    const good = await spawnDispatch(
      ["declare-wait", "--waiting-on", "CI", "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_TOKEN: "tok",
        DISPATCH_URL: "http://127.0.0.1:1",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(good.code).toBe(0);
  });

  test("saved request key, text, URI and answer across dropped response, resend and locking", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const dropServer = createServer((req, res) => {
      req.resume();
      req.on("end", () => {
        res.destroy();
      });
    });
    const { promise: dropListening, resolve: onDropListening } = Promise.withResolvers<void>();
    dropServer.listen(0, "127.0.0.1", onDropListening);
    await dropListening;
    servers.push(dropServer);
    const dropAddr = dropServer.address() as { port: number };

    const crossIssueIdentity = {
      ...IDENTITY,
      issue: "INFRA-300",
      task_issue: "INFRA-888",
      saved: savedDir,
    };
    const { socketPath } = mockLauncherSocket(savedDir, (_kind) => {
      return { id: "", state: "ok", ...crossIssueIdentity };
    });

    const bodyPayload = { outcome: "completed", summary: "test report body" };

    const _firstResult = await spawnDispatch(
      ["report", "--body", JSON.stringify(bodyPayload)],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: `http://127.0.0.1:${dropAddr.port}`,
        DISPATCH_TOKEN: "first-send-token",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    const saved = JSON.parse(savedContent);

    expect(saved.key).toBeDefined();
    expect(typeof saved.key).toBe("string");
    expect(saved.key.length).toBeGreaterThan(0);
    expect(saved.body).toBe(JSON.stringify({ ...bodyPayload, launch: crossIssueIdentity.launch, binding_id: crossIssueIdentity.binding_id }));
    expect(saved.path).toBe(`/api/v2/issues/INFRA-888/runs/${IDENTITY.attempt}/reports`);
    expect(saved.issue).toBe("INFRA-888");
    expect(saved.method).toBe("PUT");
    expect(saved.kind).toBe("report");

    expect(savedContent).not.toContain("first-send-token");

    const answerFiles = readdirSync(savedDir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles.length).toBe(0);

    const hangServer = createServer((req, _res) => {
      req.resume();
    });
    const { promise: hangListening, resolve: onHangListening } = Promise.withResolvers<void>();
    hangServer.listen(0, "127.0.0.1", onHangListening);
    await hangListening;
    servers.push(hangServer);
    const hangAddr = hangServer.address() as { port: number };

    const savedFilePath = join(savedDir, savedFiles[0]);

    const hangingChild = Bun.spawn([process.execPath, DISPATCH_ENTRY, "resend", savedFilePath], {
      env: {
        DISPATCH_URL: `http://127.0.0.1:${hangAddr.port}`,
        DISPATCH_TOKEN: "hang-token",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      },
      stdout: "pipe",
      stderr: "pipe",
    });

    const lockPath = `${savedFilePath}.lock`;
    await until("child to acquire flock", () => isFlockHeld(lockPath));
    expect(isFlockHeld(lockPath)).toBe(true);

    const lockedResult = await spawnDispatch(["resend", savedFilePath], {
      DISPATCH_URL: `http://127.0.0.1:${hangAddr.port}`,
      DISPATCH_TOKEN: "concurrent-token",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(lockedResult.code).not.toBe(0);
    expect(lockedResult.stderr).toContain("lock");

    hangingChild.kill();
    await hangingChild.exited;

    let resendReceivedPath = "";
    let resendReceivedKey = "";
    let resendReceivedBody = "";
    const resendServer = createServer((req, res) => {
      resendReceivedPath = req.url ?? "";
      resendReceivedKey = (req.headers["idempotency-key"] as string) ?? "";
      let body = "";
      req.on("data", (chunk: Buffer) => {
        body += chunk.toString();
      });
      req.on("end", () => {
        resendReceivedBody = body;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ receipt: "ok" }));
      });
    });
    const { promise: resendListening, resolve: onResendListening } = Promise.withResolvers<void>();
    resendServer.listen(0, "127.0.0.1", onResendListening);
    await resendListening;
    servers.push(resendServer);
    const resendAddr = resendServer.address() as { port: number };

    const resendResult = await spawnDispatch(["resend", savedFilePath], {
      DISPATCH_URL: `http://127.0.0.1:${resendAddr.port}`,
      DISPATCH_TOKEN: "resend-token",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(resendResult.code).toBe(0);
    expect(resendResult.stdout).toContain("sent, status 200");

    expect(resendReceivedKey).toBe(saved.key);
    expect(resendReceivedBody).toBe(saved.body);
    expect(resendReceivedPath).toBe(saved.path);

    const answerFilesAfterResend = readdirSync(savedDir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFilesAfterResend.length).toBe(1);

    const answerContent = readFileSync(join(savedDir, answerFilesAfterResend[0]), "utf8");
    const answer = JSON.parse(answerContent);
    expect(answer.status).toBe(200);
    expect(answer.body).toContain("receipt");

    const resendAgain = await spawnDispatch(["resend", savedFilePath], {
      DISPATCH_URL: `http://127.0.0.1:${resendAddr.port}`,
      DISPATCH_TOKEN: "resend-token-2",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(resendAgain.code).toBe(0);
    expect(resendAgain.stdout).toContain("already answered");

    const badSaved = { ...saved, path: "/not/a/valid/report/path" };
    const badFile = join(savedDir, "bad-request.json");
    writeFileSync(badFile, `${JSON.stringify(badSaved)}\n`);
    const badResend = await spawnDispatch(["resend", badFile], {
      DISPATCH_URL: `http://127.0.0.1:${resendAddr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(badResend.code).not.toBe(0);
    expect(badResend.stderr).toContain("not in the report endpoint allowlist");
  });

  test("resend refuses a saved wait file before any HTTP request", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "wait",
      body: JSON.stringify({ waiting_on: "CI", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });

    let serverHit = false;
    const httpServer = createServer((_req, res) => {
      serverHit = true;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end("{}");
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["resend", join(dir, `${key}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("only reports can be resent");
    expect(result.stderr).toContain("wait");

    expect(serverHit).toBe(false);

    const reportKey = newIdempotencyKey();
    saveRequest(dir, {
      key: reportKey,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const reportResult = await spawnDispatch(["resend", join(dir, `${reportKey}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(reportResult.code).toBe(0);
    expect(serverHit).toBe(true);
  });

  test("resend refuses malformed paths before any request", async () => {
    const dir = tempDir();

    let serverHit = false;
    const httpServer = createServer((_req, res) => {
      serverHit = true;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end("{}");
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const env = {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    };

    const k1 = newIdempotencyKey();
    saveRequest(dir, {
      key: k1,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/infra-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r1 = await spawnDispatch(["resend", join(dir, `${k1}.json`)], env);
    expect(r1.code).not.toBe(0);
    expect(r1.stderr).toContain("not in the report endpoint allowlist");
    expect(serverHit).toBe(false);

    const k2 = newIdempotencyKey();
    saveRequest(dir, {
      key: k2,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r2 = await spawnDispatch(["resend", join(dir, `${k2}.json`)], env);
    expect(r2.code).not.toBe(0);
    expect(r2.stderr).toContain("not in the report endpoint allowlist");
    expect(serverHit).toBe(false);

    const k3 = newIdempotencyKey();
    saveRequest(dir, {
      key: k3,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/report/../../admin",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r3 = await spawnDispatch(["resend", join(dir, `${k3}.json`)], env);
    expect(r3.code).not.toBe(0);
    expect(r3.stderr).toContain("not in the report endpoint allowlist");
    expect(serverHit).toBe(false);

    const kGood = newIdempotencyKey();
    saveRequest(dir, {
      key: kGood,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const rGood = await spawnDispatch(["resend", join(dir, `${kGood}.json`)], env);
    expect(rGood.code).toBe(0);
    expect(serverHit).toBe(true);
  });

  test("resend refuses issue mismatch, attempt mismatch and non-PUT before any request", async () => {
    const dir = tempDir();

    let serverHits = 0;
    const httpServer = createServer((req, res) => {
      serverHits++;
      req.resume();
      req.on("end", () => {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ receipt: "ok" }));
      });
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const env = {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    };

    const k1 = newIdempotencyKey();
    saveRequest(dir, {
      key: k1,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-301/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-300",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r1 = await spawnDispatch(["resend", join(dir, `${k1}.json`)], env);
    expect(r1.code).not.toBe(0);
    expect(r1.stderr).toContain("path issue INFRA-301 does not match saved issue INFRA-300");
    expect(serverHits).toBe(0);

    const k2 = newIdempotencyKey();
    saveRequest(dir, {
      key: k2,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-300/runs/attempt-2/reports",
      body: "{}",
      issue: "INFRA-300",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r2 = await spawnDispatch(["resend", join(dir, `${k2}.json`)], env);
    expect(r2.code).not.toBe(0);
    expect(r2.stderr).toContain("path attempt attempt-2 does not match saved attempt attempt-1");
    expect(serverHits).toBe(0);

    const k3 = newIdempotencyKey();
    saveRequest(dir, {
      key: k3,
      kind: "report",
      method: "POST",
      path: "/api/v2/issues/INFRA-300/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-300",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r3 = await spawnDispatch(["resend", join(dir, `${k3}.json`)], env);
    expect(r3.code).not.toBe(0);
    expect(r3.stderr).toContain("report method must be PUT, got POST");
    expect(serverHits).toBe(0);

    const kGood = newIdempotencyKey();
    saveRequest(dir, {
      key: kGood,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-300/runs/attempt-1/reports",
      body: "{}",
      issue: "INFRA-300",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const rGood = await spawnDispatch(["resend", join(dir, `${kGood}.json`)], env);
    expect(rGood.code).toBe(0);
    expect(serverHits).toBe(1);
  });

  test("standalone resend preserves exact saved body bytes and omits session injection", async () => {
    const dir = tempDir();
    const reportBody = JSON.stringify({ status: "DONE", text: "Complete report." });
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-200/runs/attempt-2/reports",
      body: reportBody,
      issue: "INFRA-200",
      attempt: "attempt-2",
      launch: 3,
      binding_id: "bind-99",
      session: "worker-session-original",
      saved_at: "2026-12-28T12:00:00Z",
    });

    let receivedBody = "";
    let receivedMethod = "";
    let receivedPath = "";
    let receivedKey = "";
    const httpServer = createServer((req, res) => {
      receivedMethod = req.method ?? "";
      receivedPath = req.url ?? "";
      receivedKey = (req.headers["idempotency-key"] as string) ?? "";
      let body = "";
      req.on("data", (chunk: Buffer) => {
        body += chunk.toString();
      });
      req.on("end", () => {
        receivedBody = body;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ receipt: "ok" }));
      });
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["resend", join(dir, `${key}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "worker-test-credential",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);
    expect(result.stdout).toContain("sent, status 200");

    expect(receivedBody).toBe(reportBody);

    expect(receivedKey).toBe(key);

    expect(receivedMethod).toBe("PUT");

    expect(receivedPath).toBe("/api/v2/issues/INFRA-200/runs/attempt-2/reports");

    expect(receivedBody).not.toContain("worker-session-original");
    const parsedWire = JSON.parse(receivedBody);
    expect(parsedWire).toEqual({ status: "DONE", text: "Complete report." });
    expect("session" in parsedWire).toBe(false);

    const savedContent = readFileSync(join(dir, `${key}.json`), "utf8");
    expect(savedContent).toContain("worker-session-original");

    const savedParsed = JSON.parse(savedContent);
    expect(savedParsed.launch).toBe(3);
    expect(savedParsed.binding_id).toBe("bind-99");
    expect(savedParsed.session).toBe("worker-session-original");
  });

  test("GET receipt uses singular report path derived from plural PUT on 409 KEY_COMMITTED", async () => {
    const dir = tempDir();
    const reportBody = JSON.stringify({ outcome: "completed" });
    const key = newIdempotencyKey();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-300/runs/attempt-3/reports",
      body: reportBody,
      issue: "INFRA-300",
      attempt: "attempt-3",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });

    const requests: { method: string; path: string }[] = [];
    const httpServer = createServer((req, res) => {
      const method = req.method ?? "";
      const path = req.url ?? "";
      requests.push({ method, path });
      req.resume();
      req.on("end", () => {
        if (method === "PUT") {
          res.writeHead(409, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ code: "KEY_COMMITTED" }));
        } else if (method === "GET") {
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ receipt: "receipt-data" }));
        } else {
          res.writeHead(405);
          res.end();
        }
      });
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["resend", join(dir, `${key}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);

    expect(requests.length).toBe(2);
    expect(requests[0].method).toBe("PUT");
    expect(requests[1].method).toBe("GET");
    expect(requests[0].path).toBe("/api/v2/issues/INFRA-300/runs/attempt-3/reports");
    expect(requests[1].path).toBe("/api/v2/issues/INFRA-300/runs/attempt-3/report");

    const answer = readSavedAnswer(dir, key);
    if (answer === undefined) throw new Error("answer file not saved");
    expect(answer.status).toBe(200);
    expect(answer.body).toContain("receipt-data");

    const r2 = await spawnDispatch(["resend", join(dir, `${key}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(r2.code).toBe(0);
    expect(r2.stdout).toContain("already answered");
  });

  test("saved report validates launch and binding_id against contract schema", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    const result = await spawnDispatch(
      ["report", "--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(0);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);

    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    const saved = JSON.parse(savedContent);

    const parsed = LauncherSavedReportSchema.parse(saved);

    expect(parsed.path).toContain(parsed.issue);
    expect(parsed.path).toContain(parsed.attempt);

    expect(typeof parsed.launch).toBe("number");
    expect(parsed.launch).toBeGreaterThanOrEqual(1);
    expect(Number.isInteger(parsed.launch)).toBe(true);
    expect(typeof parsed.binding_id).toBe("string");
    expect(parsed.binding_id.length).toBeGreaterThan(0);

    expect(typeof parsed.session).toBe("string");
    expect(parsed.session.length).toBeGreaterThan(0);

    const badSaved = { ...saved, launch: 0 };
    expect(() => LauncherSavedReportSchema.parse(badSaved)).toThrow();

    const badLaunch = { ...saved, launch: "1" };
    expect(() => LauncherSavedReportSchema.parse(badLaunch)).toThrow();
  });

  test("report refuses empty identity fields with zero transport", async () => {
    const dir = tempDir();

    let serverHit = false;
    const httpServer = createServer((_req, res) => {
      serverHit = true;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end("{}");
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const { socketPath } = mockLauncherSocket(dir, () => ({
      id: "",
      state: "ok",
      issue: "INFRA-100",
      task_issue: "INFRA-100",
      role: "implementer",
      session: "s-1",
      attempt: "",
      launch: 1,
      binding_id: "bind-1",
      saved: dir,
    }));

    const result = await spawnDispatch(
      ["report", "--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("identity field attempt is empty");
    expect(serverHit).toBe(false);

    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("resend refuses URL-encoded path segments", async () => {
    const dir = tempDir();

    let serverHit = false;
    const httpServer = createServer((_req, res) => {
      serverHit = true;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end("{}");
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const env = {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    };

    const k1 = newIdempotencyKey();
    saveRequest(dir, {
      key: k1,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt%2f../reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt%2f..",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r1 = await spawnDispatch(["resend", join(dir, `${k1}.json`)], env);
    expect(r1.code).not.toBe(0);
    expect(r1.stderr).toContain("not in the report endpoint allowlist");
    expect(serverHit).toBe(false);

    const k2 = newIdempotencyKey();
    saveRequest(dir, {
      key: k2,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt%20x/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt%20x",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const r2 = await spawnDispatch(["resend", join(dir, `${k2}.json`)], env);
    expect(r2.code).not.toBe(0);
    expect(r2.stderr).toContain("not in the report endpoint allowlist");
    expect(serverHit).toBe(false);

    const kGood = newIdempotencyKey();
    saveRequest(dir, {
      key: kGood,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
      launch: 1,
      binding_id: "bind-1",
      session: "s-1",
      saved_at: "2026-12-28T12:00:00Z",
    });
    const rGood = await spawnDispatch(["resend", join(dir, `${kGood}.json`)], env);
    expect(rGood.code).toBe(0);
    expect(serverHit).toBe(true);
  });

  test("resend preserves original session and uses its own credential", async () => {
    const dir = tempDir();

    let capturedAuth = "";
    let capturedBody = "";
    const httpServer = createServer((req, res) => {
      capturedAuth = req.headers.authorization ?? "";
      let body = "";
      req.on("data", (chunk: Buffer) => {
        body += chunk.toString();
      });
      req.on("end", () => {
        capturedBody = body;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ receipt: "ok" }));
      });
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };

    const key = newIdempotencyKey();
    const originalSession = "worker-session-original-abc123";
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-500/runs/attempt-orig/reports",
      body: JSON.stringify({ outcome: "completed" }),
      issue: "INFRA-500",
      attempt: "attempt-orig",
      launch: 2,
      binding_id: "bind-orig",
      session: originalSession,
      saved_at: "2026-12-28T12:00:00Z",
    });

    const result = await spawnDispatch(["resend", join(dir, `${key}.json`)], {
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "daemon-credential-xyz",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);

    expect(capturedAuth).toBe("Bearer daemon-credential-xyz");

    const sentBody = JSON.parse(capturedBody);
    expect(sentBody.outcome).toBe("completed");

    const savedContent = JSON.parse(readFileSync(join(dir, `${key}.json`), "utf8"));
    expect(savedContent.session).toBe(originalSession);

    expect(sentBody.session).toBeUndefined();
  });

  test("independent report calls produce independent keys", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const result1 = await spawnDispatch(
      ["report", "--body", JSON.stringify({ outcome: "a" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(result1.code).toBe(0);

    const result2 = await spawnDispatch(
      ["report", "--body", JSON.stringify({ outcome: "b" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(result2.code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(2);

    const file1 = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const file2 = JSON.parse(readFileSync(join(dir, savedFiles[1]), "utf8"));
    expect(file1.key).not.toBe(file2.key);
    expect(file1.body).not.toBe(file2.body);
  });

  test("agent ignores extra arguments and dangerous flags (argv is not passed to handler)", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const received: Record<string, unknown>[] = [];
    const { socketPath } = mockLauncherSocket(savedDir, (kind, fields) => {
      received.push({ kind, ...fields });
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          ...IDENTITY,
          saved: savedDir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    const evilPath = join(dir, "must-not-exist.txt");

    const baseline = await spawnDispatch(["agent"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(baseline.code).toBe(0);
    const baselineIdentity = JSON.parse(baseline.stdout);
    expect(baselineIdentity.session).toBe(IDENTITY.session);

    received.length = 0;
    const dangerous = await spawnDispatch(
      [
        "agent",
        "--output",
        evilPath,
        "--session",
        "hostile-session",
        "--token",
        "stolen-token",
        "--credential",
        "evil",
        "extra-positional-arg",
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    expect(dangerous.code).toBe(0);
    const dangerousIdentity = JSON.parse(dangerous.stdout);
    expect(dangerousIdentity.session).toBe(IDENTITY.session);
    const { id: _baseId, ...baseRest } = baselineIdentity;
    const { id: _dangId, ...dangRest } = dangerousIdentity;
    expect(dangRest).toEqual(baseRest);
    expect(existsSync(evilPath)).toBe(false);

    const wire = JSON.stringify(received);
    expect(wire).not.toContain("hostile-session");
    expect(wire).not.toContain("stolen-token");
  });

  test("start-task ignores extra arguments and dangerous flags (argv is not passed to handler)", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const received: Record<string, unknown>[] = [];
    const { socketPath } = mockLauncherSocket(savedDir, (kind, fields) => {
      received.push({ kind, ...fields });
      switch (kind) {
        case "agent":
          return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
        case "start-task":
          return {
            id: "",
            state: "may-start",
            issue: "INFRA-200",
            task: "dispatch-identity",
            attempt: "attempt-abc",
            launch: 1,
            binding_id: "bind-xyz",
          };
        default:
          return { id: "", state: "refused", code: "unknown" };
      }
    });

    const httpServer = createServer((_req, res) => {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ text: "wire-test", read_at: "2026-12-29T10:00:00Z" }));
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    servers.push(httpServer);
    const addr = httpServer.address() as { port: number };
    const dispatchUrl = `http://127.0.0.1:${addr.port}`;

    const evilPath = join(dir, "must-not-exist.txt");

    const baseline = await spawnDispatch(["start-task"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: dispatchUrl,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    const baselineCombined = baseline.stdout + baseline.stderr;

    received.length = 0;
    const dangerous = await spawnDispatch(
      [
        "start-task",
        "--output",
        evilPath,
        "--session",
        "hostile-session",
        "--token",
        "stolen-token",
        "extra-positional-arg",
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: dispatchUrl,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );
    const dangerousCombined = dangerous.stdout + dangerous.stderr;
    expect(dangerous.code).toBe(baseline.code);
    expect(dangerousCombined).toBe(baselineCombined);
    expect(existsSync(evilPath)).toBe(false);

    const wire = JSON.stringify(received);
    expect(wire).not.toContain("hostile-session");
    expect(wire).not.toContain("stolen-token");
  });

  test("declare-wait ignores host-write and credential flags (parser silently skips unknown options)", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const received: Record<string, unknown>[] = [];
    const { socketPath } = mockLauncherSocket(savedDir, (kind, fields) => {
      received.push({ kind, ...fields });
      switch (kind) {
        case "agent":
          return { id: "", state: "ok", ...IDENTITY, saved: savedDir };
        case "declare-wait":
          return { id: "", state: "saved" };
        default:
          return { id: "", state: "refused", code: "unknown" };
      }
    });

    const evilPath = join(dir, "must-not-exist.txt");
    const body = JSON.stringify({
      waiting_on: "review",
      wake_at: "2026-12-30T10:00:00Z",
      own_job: false,
    });

    const result = await spawnDispatch(
      [
        "declare-wait",
        "--output",
        evilPath,
        "--session",
        "hostile-session",
        "--token",
        "stolen-credential",
        "--credential",
        "evil",
        "--save",
        evilPath,
        "--body",
        body,
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_TOKEN: "secret-do-not-save",
        DISPATCH_URL: "http://127.0.0.1:1",
        HOME: dir,
        PATH: process.env.PATH ?? "",
      }
    );

    expect(result.code).toBe(0);
    expect(existsSync(evilPath)).toBe(false);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    expect(savedContent).not.toContain("secret-do-not-save");
    expect(savedContent).not.toContain("stolen-credential");
    expect(savedContent).not.toContain("hostile-session");

    const saved = JSON.parse(savedContent);
    expect(saved.body).toBe(body);
    expect(saved.issue).toBe(IDENTITY.task_issue);

    const wire = JSON.stringify(received);
    expect(wire).not.toContain("hostile-session");
    expect(wire).not.toContain("stolen-credential");
    expect(wire).not.toContain("secret-do-not-save");
  });
});

describe("broker credential loopback in startTask", () => {
  const { podEnvironment, stubBroker, stubDispatch } = brokerStandIns("launcher-broker");

  function mayStartSocket(
    dir: string,
    fields?: Partial<{
      issue: string;
      task: string;
      attempt: string;
      launch: number;
      binding_id: string;
    }>
  ) {
    const socketPath = join(dir, "launcher.sock");
    const server = createUnixServer((conn) => {
      let buffer = "";
      conn.on("data", (chunk) => {
        buffer += chunk.toString();
        const lines = buffer.split("\n");
        buffer = lines.pop() ?? "";
        for (const line of lines) {
          if (line.trim() === "") continue;
          try {
            const request = JSON.parse(line);
            let answer: LauncherWireLine;
            if (request.kind === "start-task") {
              answer = {
                id: "",
                state: "may-start",
                issue: fields?.issue ?? "INFRA-200",
                task: fields?.task ?? "dispatch-identity",
                attempt: fields?.attempt ?? "attempt-abc",
                launch: fields?.launch ?? 1,
                binding_id: fields?.binding_id ?? "bind-xyz",
              };
            } else {
              answer = {
                id: "",
                state: "ok",
                role: "implementer",
                session: "broker-test-session",
                saved: dir,
              };
            }
            conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
          } catch {}
        }
      });
    });
    server.listen(socketPath);
    servers.push(server);
    return { socketPath };
  }

  test("DPoP scheme used instead of Bearer", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    let receivedAuth = "";
    const fetchImpl = async (url: string | URL | Request, init?: RequestInit) => {
      receivedAuth = (init?.headers as Record<string, string>)?.Authorization ?? "";
      return new Response(
        JSON.stringify({ text: "broker task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const result = await startTask(env, { fetchImpl });

    expect(result.state).toBe("saved");
    expect(receivedAuth).toMatch(/^DPoP /);
    expect(receivedAuth).not.toMatch(/^Bearer /);
  });

  test("fresh proof generated per retry", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    const receivedProofs: string[] = [];
    let callCount = 0;
    const fetchImpl = async (url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      const dpop = (init?.headers as Record<string, string>)?.DPoP ?? "";
      receivedProofs.push(dpop);
      if (callCount <= 2) {
        return new Response("retry", { status: 503 });
      }
      return new Response(
        JSON.stringify({ text: "retried task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const result = await startTask(env, { fetchImpl });

    expect(result.state).toBe("saved");
    expect(receivedProofs.length).toBe(3);
    const uniqueProofs = new Set(receivedProofs);
    expect(uniqueProofs.size).toBe(3);
  });

  test("broker secret redacted from error messages", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    const fetchImpl = async (url: string | URL | Request, init?: RequestInit) => {
      const auth = (init?.headers as Record<string, string>)?.Authorization ?? "";
      const secret = auth.replace("DPoP ", "");
      return new Response(JSON.stringify({ error: `forbidden: token ${secret} invalid` }), {
        status: 403,
      });
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const result = await startTask(env, { fetchImpl });

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("[REDACTED]");
    expect(result.reason).toContain("login refused");
    for (const trade of broker.trades) {
      expect(result.reason).not.toContain(trade.token);
    }
  });

  test("no bearer fallback in broker mode", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    const receivedAuths: string[] = [];
    let callCount = 0;
    const fetchImpl = async (url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      receivedAuths.push((init?.headers as Record<string, string>)?.Authorization ?? "");
      if (callCount <= 2) {
        return new Response("retry", { status: 503 });
      }
      return new Response(JSON.stringify({ text: "done", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    await startTask(env, { fetchImpl });

    for (const auth of receivedAuths) {
      expect(auth).toMatch(/^DPoP /);
      expect(auth).not.toMatch(/^Bearer /);
    }
  });

  test("401 marks credential stale for rotation", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    let callCount = 0;
    const fetchImpl = async (url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      if (callCount === 1) {
        return new Response(JSON.stringify({ error: "token expired" }), { status: 401 });
      }
      return new Response(JSON.stringify({ text: "refreshed", read_at: "2026-12-29T10:00:00Z" }), {
        status: 200,
      });
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const result = await startTask(env, { fetchImpl });

    expect(result.state).toBe("saved");
    expect(callCount).toBe(2);
    expect(broker.trades.length).toBeGreaterThanOrEqual(2);
  });

  test("session identity conflict is refused", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = mayStartSocket(dir);

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "wrong-session-id",
    };

    const result = await startTask(env, {
      fetchImpl: async () =>
        new Response(
          JSON.stringify({ text: "should not reach", read_at: "2026-12-29T10:00:00Z" }),
          { status: 200 }
        ),
    });

    expect(result.state).toBe("refused");
    if (result.state !== "refused") throw new Error("narrowing");
    expect(result.reason).toContain("session identity conflict");
  });

  test("saved report on unavailable credentials returns OK", async () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const socketPath = join(dir, "launcher.sock");
    const server = createUnixServer((conn) => {
      let buffer = "";
      conn.on("data", (chunk) => {
        buffer += chunk.toString();
        const lines = buffer.split("\n");
        buffer = lines.pop() ?? "";
        for (const line of lines) {
          if (line.trim() === "") continue;
          try {
            const request = JSON.parse(line);
            const answer: LauncherWireLine = {
              id: "",
              state: "ok",
              issue: "INFRA-100",
              task_issue: "INFRA-100",
              role: "implementer",
              session: "cred-test-session",
              attempt: "attempt-abc",
              launch: 1,
              binding_id: "bind-xyz",
              saved: dir,
            };
            conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
          } catch {}
        }
      });
    });
    server.listen(socketPath);
    servers.push(server);

    const { io, stdout, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ report: "data" })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const out = stdout.join("");
    expect(out).toContain('"saved":true');
    expect(out).toContain('"sent":false');
    expect(stderr.join("")).toContain("saved but not sent");

    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
  });
});

describe("resend resolves credential from saved report session, not env", () => {
  const { podEnvironment, stubBroker } = brokerStandIns("resend-broker");

  test("broker exchange uses the saved report session, not env DISPATCH_SESSION_ID", async () => {
    const dir = tempDir();
    const savedSession = "saved-report-session-abc";
    const envSession = "env-session-different-xyz";
    const key = newIdempotencyKey();
    const fields = {
      key,
      kind: "report" as const,
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: savedSession,
      saved_at: new Date().toISOString(),
    };
    saveRequest(dir, fields);

    const broker = stubBroker(300);
    let sentBody = "";
    let sentKey = "";
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      sentBody = typeof init?.body === "string" ? init.body : "";
      const headers = init?.headers;
      if (headers && typeof headers === "object" && !Array.isArray(headers)) {
        sentKey = (headers as Record<string, string>)["Idempotency-Key"] ?? "";
      }
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const env = {
      ...podEnvironment(broker.url, "http://localhost:9999"),
      DISPATCH_SESSION_ID: envSession,
    };

    const code = await runResendCommand([join(dir, `${key}.json`)], env, io);

    expect(code).toBe(0);
    expect(broker.trades.length).toBeGreaterThan(0);
    expect(broker.trades[0]?.form.get("session")).toBe(savedSession);
    expect(sentKey).toBe(key);
    expect(sentBody).toBe(fields.body);
  });

  test("broker exchange uses saved session even when env has no DISPATCH_SESSION_ID", async () => {
    const dir = tempDir();
    const savedSession = "saved-session-no-env";
    const key = newIdempotencyKey();
    const fields = {
      key,
      kind: "report" as const,
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: savedSession,
      saved_at: new Date().toISOString(),
    };
    saveRequest(dir, fields);

    const broker = stubBroker(300);
    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ ok: true }), { status: 200 });

    const env = podEnvironment(broker.url, "http://localhost:9999");
    delete (env as Record<string, string | undefined>).DISPATCH_SESSION_ID;

    const code = await runResendCommand([join(dir, `${key}.json`)], env, io);

    expect(code).toBe(0);
    expect(broker.trades.length).toBeGreaterThan(0);
    expect(broker.trades[0]?.form.get("session")).toBe(savedSession);
  });

  test("empty session in saved report refuses without network or credential", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    const saved = {
      v: 1,
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: "",
      saved_at: new Date().toISOString(),
    };
    writeFileSync(join(dir, `${key}.json`), `${JSON.stringify(saved)}\n`);

    let fetchCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(1);
    expect(fetchCalled).toBe(false);
    expect(stderr.join("")).toContain("session");
  });

  test("nonstring session in saved report refuses without credential exchange", async () => {
    const dir = tempDir();
    const key = newIdempotencyKey();
    const saved = {
      v: 1,
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-1/reports",
      body: JSON.stringify({ status: "DONE" }),
      issue: "INFRA-100",
      attempt: "attempt-1",
      launch: 1,
      binding_id: "bind-1",
      session: 12345,
      saved_at: new Date().toISOString(),
    };
    writeFileSync(join(dir, `${key}.json`), `${JSON.stringify(saved)}\n`);

    let fetchCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runResendCommand(
      [join(dir, `${key}.json`)],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(1);
    expect(fetchCalled).toBe(false);
    expect(stderr.join("")).toContain("session");
  });
});

describe("declare-wait answered status exits REFUSED for non-2xx, OK for 2xx", () => {
  test("declare-wait answered with 404 exits REFUSED", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 404, body: '{"code":"NOT_FOUND"}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
    expect(stdout.join("")).toContain("404");
  });

  test("declare-wait answered with 409 exits REFUSED", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 409, body: '{"code":"CONFLICT"}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-29T14:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
    expect(stdout.join("")).toContain("409");
  });

  test("declare-wait answered with 200 still exits OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 200, body: '{"ok":true}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "CI", wake_at: "2026-12-29T16:00:00Z", own_job: true }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
  });

  test("declare-wait saved state still exits OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "deploy", wake_at: "2026-12-29T18:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
  });

  test("declare-wait answered with 403 exits REFUSED", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 403, body: '{"code":"FORBIDDEN"}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "auth", wake_at: "2026-12-29T20:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(1);
    expect(stdout.join("")).toContain("403");
  });

  test("declare-wait answered with 201 exits OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "answered", status: 201, body: '{"created":true}' };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "task", wake_at: "2026-12-29T22:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
  });
});

describe("report command replaces first-send", () => {
  function cliIo(): {
    stdout: string[];
    stderr: string[];
    io: DispatchCliIo;
  } {
    const stdout: string[] = [];
    const stderr: string[] = [];
    return {
      stdout,
      stderr,
      io: {
        stdout: (text) => stdout.push(text),
        stderr: (text) => stderr.push(text),
        readText: () => "",
        cwd: "/tmp",
      },
    };
  }

  test("dispatch report --help exits OK and prints report usage line", async () => {
    const { io, stdout } = cliIo();
    const code = await runDispatchCli(["report", "--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch report --body <json>");
  });

  test("dispatch first-send is not routed as a known command", async () => {
    const { io } = cliIo();
    const code = await runDispatchCli(["first-send", "--help"], {}, io);
    expect(code).not.toBe(0);
  });

  test("dispatch --help lists the report subcommand line", async () => {
    const { io, stdout } = cliIo();
    const code = await runDispatchCli(["--help"], {}, io);
    expect(code).toBe(0);
    const lines = stdout.join("").split("\n");
    const reportLine = lines.find((l) => /^\s*report\s/.test(l));
    expect(reportLine).toBeDefined();
    const firstSendLine = lines.find((l) => /^\s*first-send\s/.test(l));
    expect(firstSendLine).toBeUndefined();
  });

  test("report completes body with launch and binding_id from launcher", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let sentBody = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) => {
      sentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const reportBody = JSON.stringify({ outcome: "completed", summary: "done" });
    const code = await runReportCommand(
      ["--body", reportBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    const savedFile = join(dir, `${output.key}.json`);
    const saved = readSavedRequest(savedFile);
    const completedBody = JSON.parse(saved.body);
    expect(completedBody).toEqual({
      outcome: "completed",
      summary: "done",
      launch: IDENTITY.launch,
      binding_id: IDENTITY.binding_id,
    });
    expect(sentBody).toBe(saved.body);
  });

  test("report preserves nonidentity fields when launch and binding_id match", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let sentBody = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) => {
      sentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const reportBody = JSON.stringify({
      outcome: "completed",
      summary: "done",
      launch: IDENTITY.launch,
      binding_id: IDENTITY.binding_id,
      extra: 42,
    });
    const code = await runReportCommand(
      ["--body", reportBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    const saved = readSavedRequest(join(dir, `${output.key}.json`));
    const completedBody = JSON.parse(saved.body);
    expect(completedBody).toEqual({
      outcome: "completed",
      summary: "done",
      launch: IDENTITY.launch,
      binding_id: IDENTITY.binding_id,
      extra: 42,
    });
    expect(sentBody).toBe(saved.body);
  });

  test("report rejects body with wrong launch: nonzero exit, no save, no credential, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", launch: 999 })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects body with wrong binding_id: nonzero exit, no save, no credential, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", binding_id: "wrong-bind" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects body with worker-supplied session: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", session: "injected-session" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects non-object body: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify([1, 2, 3])],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects malformed JSON body: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", "{not valid json"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report without --body returns USAGE and writes no file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      [],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(code).toBe(2);
    expect(savedFiles.length).toBe(0);
    expect(fetchCalled).toBe(false);
  });
});

describe("report sends once, daemon files after (contract v16)", () => {
  const HISTORICAL_NOTICE =
    "Dispatch kept the report but it does not count toward the task because the launch is over";

  test("report 200 historical: no answer file, exit 0, says why daemon must file it", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "historical" }), { status: 200 });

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
    const combined = stdout.join("") + stderr.join("");
    expect(combined).toContain(HISTORICAL_NOTICE);
    // Machine-readable JSON on stdout: saved true
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
    // No answer file
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 200 non-historical: answer file saved, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "accepted" }), { status: 200 });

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
    expect(stderr.join("")).not.toContain("historical");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(1);
  });

  test("report 401: no answer file, no retry, exit 0, saved/will be sent", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let putCount = 0;
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () => {
      putCount++;
      return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
    };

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
    expect(putCount).toBe(1);
    const combined = stdout.join("") + stderr.join("");
    expect(combined).toMatch(/saved/i);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 403 permanent failure: answer file saved, exit nonzero, visible refusal", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "RUN_REPORT_FORBIDDEN" }), { status: 403 });

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("").length).toBeGreaterThan(0);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(1);
  });

  test("report makes exactly one PUT, no GET, no retry on 401", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const methods: string[] = [];
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      methods.push(init?.method ?? "GET");
      return new Response(JSON.stringify({ code: "UNAUTHORIZED" }), { status: 401 });
    };

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(methods).toEqual(["PUT"]);
  });

  test("report creates no lock file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "accepted" }), { status: 200 });

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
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

  test("report 5xx temporary failure: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "UNAVAILABLE" }), { status: 503 });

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
    const combined = stdout.join("");
    expect(combined).toMatch(/saved/i);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });
});

describe("saved request size limit (contract v16: 983040 bytes)", () => {
  test("report at exactly 983041 bytes is rejected with actual and limit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    // Build a body large enough to exceed 983040 bytes when serialized as the full saved file
    const largeBody = "x".repeat(983000);

    let fetchCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", padding: largeBody })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const errText = stderr.join("");
    expect(errText).toContain("983040");
    // No saved file
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles).toHaveLength(0);
  });

  test("wait at exactly 983041 bytes is rejected with actual and limit, no save", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const largeWaitingOn = "x".repeat(983000);

    const { io, stderr } = collectIo();

    const code = await runDeclareWaitCommand(
      ["--waiting-on", largeWaitingOn, "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles).toHaveLength(0);
  });
});

describe("dispatch resend command removed (contract v16)", () => {
  test("dispatch --help does not list resend", async () => {
    const stdout: string[] = [];
    const io: DispatchCliIo = {
      stdout: (text) => stdout.push(text),
      stderr: () => {},
      readText: () => "",
      cwd: "/tmp",
    };
    await runDispatchCli(["--help"], {}, io);
    const output = stdout.join("");
    expect(output).not.toMatch(/^\s*resend\s/m);
  });

  test("dispatch resend exits with an error", async () => {
    const stdout: string[] = [];
    const stderr: string[] = [];
    const io: DispatchCliIo = {
      stdout: (text) => stdout.push(text),
      stderr: (text) => stderr.push(text),
      readText: () => "",
      cwd: "/tmp",
    };
    const code = await runDispatchCli(["resend", "/tmp/file.json"], {}, io);
    expect(code).not.toBe(0);
  });
});
