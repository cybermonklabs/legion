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
} from "../dispatch-launcher-cli";
import { checkCommitPushed, StreamingCommitMatcher } from "../dispatch-launcher-commit-check";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readSavedRequest } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { brokerStandIns } from "./broker-stand-ins";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  createFakeTimers,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  STARTED_TASK,
  tempDir,
} from "./launcher-test-support";

afterEach(() => cleanupAll());
const TASK_IDENTITY = {
  issue: STARTED_TASK.issue,
  task_key: STARTED_TASK.task_key,
  attempt: STARTED_TASK.attempt,
  launch: STARTED_TASK.launch,
  binding_id: STARTED_TASK.binding_id,
  team_run: STARTED_TASK.team_run,
};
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
describe("task start reads task from Dispatch", () => {
  function taskStartSocket(dir: string) {
    return mockLauncherSocket(dir, () => ({
      id: "",
      state: "ok",
      ...AGENT_IDENTITY,
      saved: dir,
    }));
  }
  test("200 with valid task text: exits 0, stdout is exact text bytes", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let receivedUrl = "";
    let receivedMethod = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (input, init) => {
      receivedUrl = String(input);
      receivedMethod = init?.method ?? "GET";
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(0);
    expect(receivedMethod).toBe("GET");
    expect(receivedUrl).toContain("/api/internal/agents/test-session-1/task");
    expect(stdout.join("")).toBe("do the task");
  });
  test("200 preserves trailing newlines and Unicode", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const taskText = "Build the \u2603 widget\nLine two\n\n";
    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: taskText, read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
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
  test("200 with whitespace-only text: exits 0, prints text", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "   \n  ", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(0);
  });
  test("200 with invalid read_at timestamp: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "valid text", read_at: "not-a-date" }),
        { status: 200 }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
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
  test("404 NO_TASK_READY: refuses with no-task-ready message", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY", error: "no task ready" }), {
        status: 404,
      });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no task is ready");
  });
  test("404: leaves task.json unchanged and reports no task ready", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_NOT_FOUND",
          error: "run, launch binding, or report receipt missing",
        }),
        { status: 404 }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no task is ready");
    expect(stdout.join("")).toBe("");
  });
  test("404 with no code: exits 1 with context", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => new Response("Not Found", { status: 404 });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no task is ready");
  });
  test("403 RUN_REPORT_FORBIDDEN: login refusal, exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: "credential does not own this launch",
        }),
        { status: 403 }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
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
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "RUN_REPORT_CONFLICT", error: "launch is stale" }), {
        status: 409,
      });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("task start: conflict");
    expect(stdout.join("")).toBe("");
  });
  test("200 with invalid response (missing text): exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ wrong: "shape" }), { status: 200 });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("response missing");
  });
  test("200 with non-JSON response: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("not json", { status: 200 });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("invalid response");
  });
  test("404 NO_TASK_READY: leaves task.json unchanged", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY", error: "no task ready" }), {
        status: 404,
      });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no task is ready");
  });
  test("404 without known code: refused with reason", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ error: "nothing available" }), {
        status: 404,
      });
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("no task is ready");
  });
  test("without launcher socket, returns REFUSED", async () => {
    const { io, stderr } = collectIo();
    const code = await runTaskStartCommand(["task", "start"], {}, io);
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });
  test("task identity comes from HTTP response, not agent socket fields", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: "INFRA-999",
          role: "implementer",
          session: "other-session",
          saved: dir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });
    let receivedUrl = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (input) => {
      receivedUrl = String(input);
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "task text", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).toBe(0);
    expect(receivedUrl).toContain("/api/internal/agents/other-session/task");
    expect(stdout.join("")).toBe("task text");
  });
  test("no DISPATCH_URL: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_TOKEN: "tok" },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("DISPATCH_URL is not set");
  });
  test("no DISPATCH_TOKEN: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_URL: "http://localhost:9999" },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("DISPATCH_TOKEN");
  });
  test("credential is sent as Bearer token", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let receivedAuth = "";
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      receivedAuth = (init?.headers as Record<string, string>)?.Authorization ?? "";
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "t", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    };
    await runTaskStartCommand(
      ["task", "start"],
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
    const { socketPath } = taskStartSocket(dir);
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
    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(stderr.join("")).toContain("login refused");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential redacted from 409 server error that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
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
    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(stderr.join("")).toContain("task start: conflict");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential redacted from generic 400 server error that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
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
    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(stderr.join("")).toContain("request refused");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential redacted from plain-text 404 body that echoes it", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_404_body_token";
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(`route not found, your credential was ${secretToken}`, { status: 404 });
    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(stderr.join("")).toContain("no task is ready");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential redacted from thrown network error that includes it", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_network_err_tok";
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      throw new Error(`TLS handshake failed for Bearer ${secretToken} at dispatch.example.com`);
    };
    const clock = createFakeTimers();
    io.timerImpl = clock.timer;
    io.sleepImpl = async (ms) => {
      clock.advance(ms);
    };
    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(stderr.join("")).toContain("timed out");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential redacted from body-interrupted error that includes it", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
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
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );
    expect(code).toBe(1);
    expect(stderr.join("")).toContain("invalid response");
    expect(stderr.join("")).not.toContain(secretToken);
  });
  test("credential at truncation boundary is fully redacted", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_boundary_token";
    const padding = "x".repeat(200 - secretToken.length / 2);
    const body = `${padding}${secretToken} trailing data`;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response(body, { status: 404 });
    await runTaskStartCommand(
      ["task", "start"],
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
});
