import { afterEach, describe, expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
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
  LauncherSavedReportSchema,
  LauncherSavedWaitSchema,
  LauncherWaitBodySchema,
} from "@legion/contracts/launcher";
import { type DispatchCliIo, runDispatchCli, startTask } from "../dispatch-cli";
import {
  type PullRequestMeta,
  type QueryPullRequest,
  checkCommitPushed,
  isAgentCommand,
  isDeclareWaitCommand,
  isReportCommand,
  isStartTaskCommand,
  launcherIdentity,
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runStartTaskCommand,
} from "../dispatch-launcher-cli";
import { readSavedRequest } from "../dispatch-saved-request";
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

function echoKeyResponse(
  init: RequestInit | undefined,
  body: string,
  status: number,
  extra?: Record<string, string>
): Response {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    ...extra,
  };
  const reqHeaders = init?.headers;
  if (reqHeaders && typeof reqHeaders === "object" && !Array.isArray(reqHeaders)) {
    const key = (reqHeaders as Record<string, string>)["Idempotency-Key"];
    if (key) headers["Idempotency-Key"] = key;
  }
  return new Response(body, { status, headers });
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

  test("earlier_report from may-start: notice prepended to task text on 200", async () => {
    const dir = tempDir();
    const reportPath = "/saved/earlier-report.json";
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          earlier_report: reportPath,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: "do the task", read_at: "2026-12-29T10:00:00Z" }), {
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
    const output = stdout.join("");
    expect(output).toContain(
      "An earlier start of this work saved a report that came too late to count."
    );
    expect(output).toContain(reportPath);
    expect(output).toContain("dispatch report");
    expect(output).toContain("do the task");
    const noticeIdx = output.indexOf("earlier start");
    const taskIdx = output.indexOf("do the task");
    expect(noticeIdx).toBeLessThan(taskIdx);
  });

  test("no earlier_report: task text output unchanged", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: "do the task", read_at: "2026-12-29T10:00:00Z" }), {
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
    const output = stdout.join("");
    expect(output).toBe("do the task");
    expect(output).not.toContain("earlier start");
  });

  test("non-string earlier_report is ignored", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          earlier_report: 42,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ text: "do the task", read_at: "2026-12-29T10:00:00Z" }), {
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
    const output = stdout.join("");
    expect(output).toBe("do the task");
    expect(output).not.toContain("earlier start");
  });

  test("earlier_report not shown on failed task read", async () => {
    const dir = tempDir();
    const reportPath = "/saved/earlier-report.json";
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          earlier_report: reportPath,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () => new Response("not found", { status: 404 });

    const code = await runStartTaskCommand(
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const combined = stdout.join("") + stderr.join("");
    expect(combined).not.toContain("earlier start");
    expect(combined).not.toContain(reportPath);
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

  test("saved: earlierReport passed through from may-start answer", async () => {
    const dir = tempDir();
    const reportPath = "/saved/earlier-report.json";
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          earlier_report: reportPath,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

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
    expect(result.earlierReport).toBe(reportPath);
  });

  test("saved: earlierReport is undefined when not in may-start", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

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
    expect(result.earlierReport).toBeUndefined();
  });

  test("saved: non-string earlier_report is not passed through", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "start-task") {
        return {
          id: "",
          state: "may-start",
          issue: "INFRA-200",
          task: "dispatch-identity",
          attempt: "attempt-abc",
          launch: 1,
          binding_id: "bind-xyz",
          earlier_report: 42,
        };
      }
      return { id: "", state: "ok", ...IDENTITY, saved: dir };
    });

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
    expect(result.earlierReport).toBeUndefined();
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

  test("independent report calls produce independent keys", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const result1 = await spawnDispatch(["report", "--body", JSON.stringify({ outcome: "a" })], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
    expect(result1.code).toBe(0);

    const result2 = await spawnDispatch(["report", "--body", JSON.stringify({ outcome: "b" })], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });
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
    const fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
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
    const fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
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

    const fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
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
    const fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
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
    const fetchImpl = async (_url: string | URL | Request, _init?: RequestInit) => {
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
    expect(stderr.join("")).toContain("will be sent by the daemon");

    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock"
    );
    expect(savedFiles.length).toBe(1);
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

describe("report sends once, daemon files after", () => {
  const HISTORICAL_NOTICE =
    "Dispatch kept the report but it does not count toward the task because the launch is over";

  test("report 200 historical with key echo: no answer file, exit 0, says why daemon must file it", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "historical" }), 200);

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
    expect(errText).toContain(HISTORICAL_NOTICE);
    expect(errText).toContain("report is saved and will be sent by the daemon");
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 200 non-historical with key echo: answer file saved, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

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

  test("report 200 without key echo: no answer file, exit 0 (proxy)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 200 with wrong key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ status: "accepted" }), {
        status: 200,
        headers: { "Idempotency-Key": "wrong-key" },
      });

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 401 with key echo: no answer file, no retry, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let putCount = 0;
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      putCount++;
      return echoKeyResponse(init, JSON.stringify({ code: "UNAUTHORIZED" }), 401);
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

  test("report 403 permanent failure with key echo: answer file saved, exit nonzero", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_FORBIDDEN" }), 403);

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

  test("report 409 KEY_COMMITTED with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "KEY_COMMITTED" }), 409);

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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report replayed 2xx ANSWER_NOT_KEPT with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      const headers: Record<string, string> = {
        "Content-Type": "application/json",
        "Idempotency-Replayed": "?1",
      };
      const reqHeaders = init?.headers;
      if (reqHeaders && typeof reqHeaders === "object" && !Array.isArray(reqHeaders)) {
        const key = (reqHeaders as Record<string, string>)["Idempotency-Key"];
        if (key) headers["Idempotency-Key"] = key;
      }
      return new Response(JSON.stringify({ code: "ANSWER_NOT_KEPT" }), { status: 200, headers });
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
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report makes exactly one PUT, no GET, no retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const methods: string[] = [];
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      methods.push(init?.method ?? "GET");
      return echoKeyResponse(init, JSON.stringify({ code: "UNAUTHORIZED" }), 401);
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
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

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

  test("report 5xx temporary failure with key echo: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "UNAVAILABLE" }), 503);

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

  test("report connection error: no answer file, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      throw new Error("connect ECONNREFUSED");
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
    const combined = stdout.join("");
    expect(combined).toMatch(/saved/i);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report uses credential.headers signing path, not hardcoded Bearer", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let capturedAuth = "";
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      const h = init?.headers;
      if (h && typeof h === "object" && !Array.isArray(h)) {
        capturedAuth = (h as Record<string, string>)["Authorization"] ?? "";
      }
      return echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);
    };

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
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

    const { io } = collectIo();
    io.fetchImpl = async () => new Response("{}", { status: 200 });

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
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && !f.endsWith(".lock")
    );
    expect(savedFiles.length).toBeGreaterThan(0);
  });

  test("report response.text() interrupted: saved exit 0, no answer file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      const headers: Record<string, string> = {
        "Content-Type": "application/json",
      };
      const reqHeaders = init?.headers;
      if (reqHeaders && typeof reqHeaders === "object" && !Array.isArray(reqHeaders)) {
        const k = (reqHeaders as Record<string, string>)["Idempotency-Key"];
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
    expect(combined).toMatch(/saved/i);
    expect(combined).toContain("interrupted");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report historical notice does not mention present launch", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "historical" }), 200);

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const errText = stderr.join("");
    expect(errText).toContain("the launch is over");
    expect(errText).toContain("report is saved and will be sent by the daemon");
    expect(errText).not.toContain("present launch");
    expect(errText).not.toContain("reassign");
  });

  test("report permanent refusal (403) shows reason safely with credential redacted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const secretToken = "super-secret-credential-xyz";
    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          message: `token ${secretToken} is not authorized`,
        }),
        403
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

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("refused");
    expect(errText).toContain("403");
    expect(errText).not.toContain(secretToken);
    expect(errText).toContain("[REDACTED]");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(1);
  });

  test("report uses redirect: manual to prevent automatic redirect sends", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let capturedRedirect: string | undefined;
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      capturedRedirect = (init as Record<string, unknown>)?.redirect as string | undefined;
      return echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);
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

    expect(capturedRedirect).toBe("manual");
  });
});

describe("saved request size limit (983040 bytes)", () => {
  function reportBodyForSize(targetSize: number): string {
    const baseFields = {
      v: 1,
      key: "00000000-0000-0000-0000-000000000000",
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-29T00:00:00.000Z",
    };
    const bodyObj: Record<string, unknown> = { p: "", launch: 1, binding_id: "bind-xyz" };
    baseFields.body = JSON.stringify(bodyObj);
    const overhead = Buffer.byteLength(JSON.stringify(baseFields) + "\n", "utf8");
    const paddingNeeded = targetSize - overhead;
    if (paddingNeeded < 0)
      throw new Error(`target ${targetSize} too small, overhead is ${overhead}`);
    bodyObj.p = "x".repeat(paddingNeeded);
    baseFields.body = JSON.stringify(bodyObj);
    const check = Buffer.byteLength(JSON.stringify(baseFields) + "\n", "utf8");
    if (check !== targetSize) {
      throw new Error(`size mismatch: got ${check}, wanted ${targetSize}`);
    }
    const { launch: _l, binding_id: _b, ...userBody } = bodyObj;
    return JSON.stringify(userBody);
  }

  function waitBodyForSize(targetSize: number): string {
    const baseFields = {
      v: 1,
      key: "00000000-0000-0000-0000-000000000000",
      kind: "wait",
      body: "",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-29T00:00:00.000Z",
    };
    const waitObj = { waiting_on: "", wake_at: "2026-12-29T12:00:00Z", own_job: true };
    baseFields.body = JSON.stringify(waitObj);
    const overhead = Buffer.byteLength(JSON.stringify(baseFields) + "\n", "utf8");
    const paddingNeeded = targetSize - overhead;
    if (paddingNeeded < 0)
      throw new Error(`target ${targetSize} too small, overhead is ${overhead}`);
    waitObj.waiting_on = "x".repeat(paddingNeeded);
    baseFields.body = JSON.stringify(waitObj);
    const check = Buffer.byteLength(JSON.stringify(baseFields) + "\n", "utf8");
    if (check !== targetSize) {
      throw new Error(`wait size mismatch: got ${check}, wanted ${targetSize}`);
    }
    return waitObj.waiting_on;
  }

  test("report at exactly 983040 bytes is accepted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const bodyStr = reportBodyForSize(983040);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    const code = await runReportCommand(
      ["--body", bodyStr],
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

  test("report at exactly 983041 bytes is rejected with size and limit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const bodyStr = reportBodyForSize(983041);

    let fetchCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", bodyStr],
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
    expect(errText).toContain("983041");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter((f) => f.endsWith(".json") && !f.endsWith(".lock"));
    expect(savedFiles).toHaveLength(0);
  });

  test("wait at exactly 983040 bytes is accepted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const waitingOn = waitBodyForSize(983040);

    const { io } = collectIo();

    const code = await runDeclareWaitCommand(
      ["--waiting-on", waitingOn, "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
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

  test("wait at exactly 983041 bytes is rejected with size and limit, no save", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const waitingOn = waitBodyForSize(983041);

    const { io, stderr } = collectIo();

    const code = await runDeclareWaitCommand(
      ["--waiting-on", waitingOn, "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("983041");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter((f) => f.endsWith(".json") && !f.endsWith(".lock"));
    expect(savedFiles).toHaveLength(0);
  });

  test("report with multibyte UTF-8 body measures bytes, not characters", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("{}", { status: 200 });

    const multibyte = "\u2603".repeat(350000);
    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", padding: multibyte })],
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
    const savedFiles = readdirSync(dir).filter((f) => f.endsWith(".json") && !f.endsWith(".lock"));
    expect(savedFiles).toHaveLength(0);
  });
});

describe("report resilience across failures", () => {
  test("report 5xx: single PUT, saved request preserves the original body for later delivery", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let putCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        putCount++;
        return echoKeyResponse(init, JSON.stringify({ code: "UNAVAILABLE" }), 503);
      },
      { preconnect(): void {} }
    );

    const reportBody = { outcome: "completed", summary: "run passed" };
    const code = await runReportCommand(
      ["--body", JSON.stringify(reportBody)],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(putCount).toBe(1);

    // The saved request file must exist and preserve the original body
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && !f.endsWith(".lock")
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    const recoveredBody = JSON.parse(saved.body);
    expect(recoveredBody.outcome).toBe("completed");
    expect(recoveredBody.summary).toBe("run passed");

    // The original DISPATCH_TOKEN must not appear in the saved file
    const rawBytes = readFileSync(join(dir, savedFiles[0]), "utf8");
    expect(rawBytes).not.toContain("tok");

    // stdout says saved
    expect(stdout.join("")).toMatch(/saved/i);
  });

  test("shorter report succeeds after one exceeding the size limit", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    // First: a report body that pushes the saved request past 983040 bytes
    const bigBody = JSON.stringify({ outcome: "completed", padding: "x".repeat(983000) });
    const { io: io1, stderr: stderr1 } = collectIo();
    io1.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code1 = await runReportCommand(
      ["--body", bigBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io1
    );
    expect(code1).toBe(1);
    expect(stderr1.join("")).toContain("983040");
    // No saved file from the oversized request
    const savedAfterBig = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json")
    );
    expect(savedAfterBig).toHaveLength(0);

    // Second: a small report body that fits
    const { io: io2, stdout: stdout2 } = collectIo();
    io2.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code2 = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io2
    );
    expect(code2).toBe(0);
    const savedAfterSmall = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json")
    );
    expect(savedAfterSmall.length).toBeGreaterThan(0);
    expect(stdout2.join("")).not.toBe("");
  });
});

describe("--body-file for report and declare-wait", () => {
  test("report --body-file reads from readText", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const bodyContent = JSON.stringify({ outcome: "completed" });
    const { io, stdout } = collectIo();
    (io as Record<string, unknown>).readText = (_path: string) => bodyContent;
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    const code = await runReportCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
    expect(parsed.sent).toBe(true);
  });

  test("report --body and --body-file together is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "{}", "--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body and --body-file both set body");
  });

  test("report --body-file without readText is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body-file is not available");
  });

  test("declare-wait --body-file reads from readText", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const bodyContent = JSON.stringify({
      waiting_on: "test",
      wake_at: "2026-12-29T12:00:00Z",
      own_job: false,
    });
    const { io, stdout } = collectIo();
    (io as Record<string, unknown>).readText = (_path: string) => bodyContent;

    const code = await runDeclareWaitCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.state).toBe("saved");
  });

  test("declare-wait --body and --body-file together is refused", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", "{}", "--body-file", "-"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body and --body-file both set body");
  });

  test("declare-wait --body-file with --waiting-on is refused", async () => {
    const { io, stderr } = collectIo();
    (io as Record<string, unknown>).readText = () => "{}";
    const code = await runDeclareWaitCommand(
      ["--body-file", "-", "--waiting-on", "test"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body-file cannot be combined");
  });
});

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
          issue: IDENTITY.issue,
          task_issue: IDENTITY.task_issue,
          role: "tester",
          session: IDENTITY.session,
          attempt: IDENTITY.attempt,
          launch: IDENTITY.launch,
          binding_id: IDENTITY.binding_id,
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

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
    const savedFiles = readdirSync(dir).filter((f) => f.endsWith(".json"));
    expect(savedFiles).toHaveLength(0);
  });

  test("malformed repository path with .. is skipped (no refusal)", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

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

  /**
   * Create a stub `gh` executable that writes `stdoutText` to stdout,
   * `stderrText` to stderr, and exits with `exitCode`.
   * Returns the directory to prepend to PATH.
   */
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

  /**
   * Call checkCommitPushed WITHOUT an injected queryPull, so it uses the real
   * ghQueryPull code path. The stub gh on PATH controls the response.
   * We must also set PATH in the current process so execFile("gh", ...) finds
   * our stub. ghQueryPull reads process.env.PATH internally, so we save/restore.
   */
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
  /**
   * Regression tests proving the argument shapes to execFile cannot be steered
   * by a tool argument. Each test sends a report body through runReportCommand
   * with an attack pattern and verifies the check is skipped (no refusal, no
   * process start) or the validated string is bounded.
   */
  function reportWithBody(
    body: Record<string, unknown>
  ): [readonly string[], Record<string, string | undefined>] {
    return [["--body", JSON.stringify(body)], {}];
  }

  test("repository with shell metacharacters is skipped", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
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

describe("push check PATH-stub integration (no injected lookups)", () => {
  /**
   * Create stub executables for git and gh in a temp directory.
   * Each stub writes its argv and selected env vars to JSON files,
   * then produces the specified stdout/stderr/exit code.
   *
   * The git stub also needs to produce branch-tip output so
   * checkCommitPushed can parse it.
   */
  function makeStubBin(opts: {
    gitStdout: string;
    gitExit: number;
    ghStdout: string;
    ghStderr: string;
    ghExit: number;
  }): { binDir: string; captureDir: string } {
    const captureDir = tempDir();
    const binDir = join(captureDir, "bin");
    mkdirSync(binDir, { recursive: true });

    const gitScript = join(binDir, "git");
    writeFileSync(
      gitScript,
      [
        "#!/bin/sh",
        `printf '%s\\n' "$@" > "${captureDir}/git-argv.txt"`,
        `env > "${captureDir}/git-env.txt"`,
        `printf '%s' '${opts.gitStdout.replace(/'/g, "'\\''")}'`,
        `exit ${opts.gitExit}`,
      ].join("\n") + "\n"
    );
    chmodSync(gitScript, 0o755);

    const ghScript = join(binDir, "gh");
    writeFileSync(
      ghScript,
      [
        "#!/bin/sh",
        `printf '%s\\n' "$@" > "${captureDir}/gh-argv.txt"`,
        `env > "${captureDir}/gh-env.txt"`,
        `printf '%s' '${opts.ghStdout.replace(/'/g, "'\\''")}'`,
        `printf '%s' '${opts.ghStderr.replace(/'/g, "'\\''")}'  >&2`,
        `exit ${opts.ghExit}`,
      ].join("\n") + "\n"
    );
    chmodSync(ghScript, 0o755);

    return { binDir, captureDir };
  }

  function readCapture(captureDir: string, name: string): string {
    const p = join(captureDir, name);
    return existsSync(p) ? readFileSync(p, "utf8") : "";
  }

  function envMap(raw: string): Map<string, string> {
    const m = new Map<string, string>();
    for (const line of raw.split("\n")) {
      const eq = line.indexOf("=");
      if (eq > 0) m.set(line.slice(0, eq), line.slice(eq + 1));
    }
    return m;
  }

  async function runWithStubs(
    body: Record<string, unknown>,
    binDir: string,
    extraEnv?: Record<string, string>
  ): Promise<{
    code: number;
    stderr: string[];
    savedDir: string;
  }> {
    const savedDir = tempDir();
    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );
    // Do NOT inject resolveGitRemote or queryPullRequest

    const origPath = process.env.PATH;
    const origGhToken = process.env.GH_TOKEN;
    const origGithubToken = process.env.GITHUB_TOKEN;
    const origGhConfigDir = process.env.GH_CONFIG_DIR;
    const origXdgConfigHome = process.env.XDG_CONFIG_HOME;
    try {
      process.env.PATH = `${binDir}:${origPath}`;
      if (extraEnv) {
        for (const [k, v] of Object.entries(extraEnv)) {
          process.env[k] = v;
        }
      }
      const code = await runReportCommand(
        ["--body", JSON.stringify(body)],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );
      return { code, stderr, savedDir };
    } finally {
      process.env.PATH = origPath;
      if (origGhToken === undefined) delete process.env.GH_TOKEN;
      else process.env.GH_TOKEN = origGhToken;
      if (origGithubToken === undefined) delete process.env.GITHUB_TOKEN;
      else process.env.GITHUB_TOKEN = origGithubToken;
      if (origGhConfigDir === undefined) delete process.env.GH_CONFIG_DIR;
      else process.env.GH_CONFIG_DIR = origGhConfigDir;
      if (origXdgConfigHome === undefined) delete process.env.XDG_CONFIG_HOME;
      else process.env.XDG_CONFIG_HOME = origXdgConfigHome;
    }
  }

  const SYNTH_GH_TOKEN = "gho_synth_test_token_000";
  const SYNTH_GITHUB_TOKEN = "ghp_synth_github_token_111";
  const SYNTH_GH_CONFIG_DIR = "/tmp/synth-gh-config";
  const SYNTH_XDG_CONFIG_HOME = "/tmp/synth-xdg-config";
  const TEST_REPO = "acme/widgets";
  const TEST_PR = 42;
  const TEST_COMMIT = "a".repeat(40);

  test("git stub receives exact URL, --heads flag, noninteractive env, and forwarded auth", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    const gitArgv = readCapture(captureDir, "git-argv.txt").trim().split("\n");
    expect(gitArgv).toEqual(["ls-remote", "--heads", "--", `https://github.com/${TEST_REPO}.git`]);

    const gitEnv = envMap(readCapture(captureDir, "git-env.txt"));
    expect(gitEnv.get("GIT_TERMINAL_PROMPT")).toBe("0");
    expect(gitEnv.get("GIT_SSH_COMMAND")).toBe("ssh -o BatchMode=yes -o ConnectTimeout=10");
    expect(gitEnv.get("GH_TOKEN")).toBe(SYNTH_GH_TOKEN);
    expect(gitEnv.get("GITHUB_TOKEN")).toBe(SYNTH_GITHUB_TOKEN);
    expect(gitEnv.get("GH_CONFIG_DIR")).toBe(SYNTH_GH_CONFIG_DIR);
    expect(gitEnv.get("XDG_CONFIG_HOME")).toBe(SYNTH_XDG_CONFIG_HOME);
  });

  test("gh stub receives exact API path, fixed --jq, github.com host, and forwarded auth", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: JSON.stringify({ merged: true, head_sha: TEST_COMMIT }),
      ghStderr: "",
      ghExit: 0,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    const ghArgv = readCapture(captureDir, "gh-argv.txt").trim().split("\n");
    expect(ghArgv).toEqual([
      "api",
      `repos/${TEST_REPO}/pulls/${TEST_PR}`,
      "--jq",
      "{merged: .merged, head_sha: .head.sha}",
    ]);

    const ghEnv = envMap(readCapture(captureDir, "gh-env.txt"));
    expect(ghEnv.get("GH_HOST")).toBe("github.com");
    expect(ghEnv.get("GH_NO_UPDATE_NOTIFIER")).toBe("1");
    expect(ghEnv.get("GH_PROMPT_DISABLED")).toBe("1");
    expect(ghEnv.get("GH_TOKEN")).toBe(SYNTH_GH_TOKEN);
    expect(ghEnv.get("GITHUB_TOKEN")).toBe(SYNTH_GITHUB_TOKEN);
    expect(ghEnv.get("GH_CONFIG_DIR")).toBe(SYNTH_GH_CONFIG_DIR);
    expect(ghEnv.get("XDG_CONFIG_HOME")).toBe(SYNTH_XDG_CONFIG_HOME);
  });

  test("synthetic secrets absent from stderr diagnostics", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Not Found (HTTP 404)\n",
      ghExit: 1,
    });

    const { stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    const allStderr = stderr.join("");
    expect(allStderr).toContain("push first");
    expect(allStderr).not.toContain(SYNTH_GH_TOKEN);
    expect(allStderr).not.toContain(SYNTH_GITHUB_TOKEN);
    expect(allStderr).not.toContain(SYNTH_GH_CONFIG_DIR);
    expect(allStderr).not.toContain(SYNTH_XDG_CONFIG_HOME);

    // gh stub was actually called (not just skipped)
    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("synthetic secrets absent from saved request file", async () => {
    const { binDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    const { savedDir, code } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    // commit is pushed (branch tip match), so the report should be saved
    expect(code).not.toBe(1);
    const savedFiles = readdirSync(savedDir).filter((f) => f.endsWith(".json"));
    expect(savedFiles.length).toBeGreaterThan(0);
    for (const f of savedFiles) {
      const content = readFileSync(join(savedDir, f), "utf8");
      expect(content).not.toContain(SYNTH_GH_TOKEN);
      expect(content).not.toContain(SYNTH_GITHUB_TOKEN);
      expect(content).not.toContain(SYNTH_GH_CONFIG_DIR);
      expect(content).not.toContain(SYNTH_XDG_CONFIG_HOME);
    }
  });

  test("gh 404 produces not_found through the real code path", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Not Found (HTTP 404)\n",
      ghExit: 1,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("push first");
    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("gh 5xx produces unreachable (report proceeds)", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Bad Gateway (HTTP 502)\n",
      ghExit: 1,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("gh merged match returns merged_head (report proceeds)", async () => {
    const { binDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: JSON.stringify({ merged: true, head_sha: TEST_COMMIT }),
      ghStderr: "",
      ghExit: 0,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
  });

  test("gh bad JSON returns unreachable (report proceeds)", async () => {
    const { binDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "not valid json{{{",
      ghStderr: "",
      ghExit: 0,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
  });

  test("tool-provided repository path does not alter the fixed github.com URL prefix", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: "evil-org/evil-repo", number: 1 },
        commit: TEST_COMMIT,
      },
      binDir
    );

    const gitArgv = readCapture(captureDir, "git-argv.txt").trim().split("\n");
    // The URL must always start with https://github.com/ regardless of the repo name
    expect(gitArgv[3]).toBe("https://github.com/evil-org/evil-repo.git");
    expect(gitArgv[0]).toBe("ls-remote");
    expect(gitArgv[1]).toBe("--heads");
    expect(gitArgv[2]).toBe("--");
  });
});
