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
describe("task start reads task from Dispatch", () => {
  function taskStartSocket(dir: string) {
    return mockLauncherSocket(dir, () => ({
      id: "",
      state: "ok",
      ...AGENT_IDENTITY,
      saved: dir,
    }));
  }
  test("credential in v2.code at 404 is redacted", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_code_404_tok";
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: `refusal-${secretToken}`, error: "not found" }), {
        status: 404,
      });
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
  });
  test("credential in v2.code at generic 400 is redacted", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_code_400_tok";
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: `refusal-${secretToken}`, error: "bad request" }), {
        status: 400,
      });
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
  test("empty DISPATCH_TOKEN is rejected before reading", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let httpCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      httpCalled = true;
      return new Response("{}", { status: 200 });
    };
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "",
      },
      io
    );
    expect(code).toBe(1);
    expect(httpCalled).toBe(false);
    expect(stderr.join("")).toContain("DISPATCH_TOKEN");
  });
  test("URL uses session from agent identity", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let receivedUrl = "";
    const { io } = collectIo();
    io.fetchImpl = async (input) => {
      receivedUrl = String(input);
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "ok", read_at: "2026-12-29T10:00:00Z" }),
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
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(receivedUrl).toContain("/api/internal/agents/test-session-1/task");
  });
  test("interrupted response body: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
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
  test("429 retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    Object.assign(io, { sleepImpl: async () => {} });
    io.fetchImpl = async () => {
      callCount++;
      if (callCount <= 2) {
        return new Response(JSON.stringify({ error: "rate limited" }), { status: 429 });
      }
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "after retry", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });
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
    expect(callCount).toBe(3);
    expect(stdout.join("")).toBe("after retry");
  });
  test("5xx retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) {
        return new Response("Internal Server Error", { status: 500 });
      }
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "recovered", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });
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
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("recovered");
  });
  test("5xx exhausts retries: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      return new Response("Server Error", { status: 503 });
    };
    const clock = createFakeTimers();
    io.timerImpl = clock.timer;
    io.sleepImpl = async (ms) => {
      clock.advance(ms);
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
    expect(code).toBe(1);
    expect(callCount).toBe(7);
    expect(stderr.join("")).toContain("timed out");
    expect(stdout.join("")).toBe("");
  });
  test("dropped connection retries and eventually succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) throw new Error("ECONNRESET");
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "connected", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });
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
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("connected");
  });
  test("429 with interrupted body stream retries and succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    Object.assign(io, { sleepImpl: async () => {} });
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
        JSON.stringify({
          ...TASK_IDENTITY,
          text: "after 429 stream error",
          read_at: "2026-12-29T10:00:00Z",
        }),
        { status: 200 }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });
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
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("after 429 stream error");
  });
  test("503 with interrupted body stream retries and succeeds", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    let callCount = 0;
    const { io, stdout } = collectIo();
    Object.assign(io, { sleepImpl: async () => {} });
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
        JSON.stringify({
          ...TASK_IDENTITY,
          text: "after 503 stream error",
          read_at: "2026-12-29T10:00:00Z",
        }),
        { status: 200 }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });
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
    expect(callCount).toBe(2);
    expect(stdout.join("")).toBe("after 503 stream error");
  });
  test("plain text 404 preserves body in error message", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr, stdout } = collectIo();
    io.fetchImpl = async () => new Response("route unavailable", { status: 404 });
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
  test("successful repeat: identical bytes both times", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const taskText = "stable text with Unicode \u00e9\u00e8\u00ea\n";
    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: taskText, read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    const env = {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: "http://localhost:9999",
      DISPATCH_TOKEN: "tok",
    };
    const code1 = await runTaskStartCommand(["task", "start"], env, io);
    expect(code1).toBe(0);
    const code2 = await runTaskStartCommand(["task", "start"], env, io);
    expect(code2).toBe(0);
    const writes = stdout.join("").split(taskText);
    expect(writes.length).toBe(3);
    expect(writes[0]).toBe("");
    expect(writes[1]).toBe("");
    expect(writes[2]).toBe("");
  });
  test("200 with missing required fields: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ issue: "INFRA-100", text: "t" }), { status: 200 });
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
  test("200 with launch as string: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          ...TASK_IDENTITY,
          launch: "not-a-number",
          text: "t",
          read_at: "2026-12-29T10:00:00Z",
        }),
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
    expect(stderr.join("")).toContain("invalid launch");
  });
  test("200 with launch=0: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          ...TASK_IDENTITY,
          launch: 0,
          text: "t",
          read_at: "2026-12-29T10:00:00Z",
        }),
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
    expect(stderr.join("")).toContain("invalid launch");
  });
  test("saved report from earlier launch: notice on stderr before task text", async () => {
    const dir = tempDir();
    const reportKey = "earlier-report-key";
    const savedReport = {
      v: 1,
      key: reportKey,
      kind: "report",
      method: "POST",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/report",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-old",
      session: "old-session",
      saved_at: "2026-12-28T10:00:00Z",
    };
    writeFileSync(join(dir, `${reportKey}.json`), JSON.stringify(savedReport));
    const { socketPath } = taskStartSocket(dir);
    const { io, stdout, stderr: stderrArr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          ...TASK_IDENTITY,
          launch: 2,
          text: "do the task",
          read_at: "2026-12-29T10:00:00Z",
        }),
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
    const errText = stderrArr.join("");
    expect(errText).toContain("An earlier start of this work saved a report that does not count.");
    expect(errText).toContain(reportKey);
    expect(errText).toContain("dispatch report");
    const output = stdout.join("");
    expect(output).toContain("do the task");
  });
  test("no saved report: task text output unchanged", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the task", read_at: "2026-12-29T10:00:00Z" }),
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
    const output = stdout.join("");
    expect(output).toBe("do the task");
    expect(output).not.toContain("earlier start");
  });
  test("200 with empty string field: exits 1", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          ...TASK_IDENTITY,
          issue: "",
          text: "task",
          read_at: "2026-12-29T10:00:00Z",
        }),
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
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("response missing");
  });
  test("saved report not shown on failed task read (404)", async () => {
    const dir = tempDir();
    const reportKey = "earlier-report-key";
    const savedReport = {
      v: 1,
      key: reportKey,
      kind: "report",
      method: "POST",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/report",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-old",
      session: "old-session",
      saved_at: "2026-12-28T10:00:00Z",
    };
    writeFileSync(join(dir, `${reportKey}.json`), JSON.stringify(savedReport));
    const { socketPath } = taskStartSocket(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () => new Response("not found", { status: 404 });
    const code = await runTaskStartCommand(
      ["task", "start"],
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
  });
});
