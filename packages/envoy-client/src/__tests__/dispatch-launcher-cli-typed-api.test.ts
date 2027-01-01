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
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  STARTED_TASK,
  tempDir,
  writeStartedTask,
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

describe("task start via runTaskStartCommand", () => {
  function taskStartSocket(dir: string) {
    return mockLauncherSocket(dir, () => ({
      id: "",
      state: "ok",
      ...AGENT_IDENTITY,
      saved: dir,
    }));
  }

  test("200: exits 0 and prints task text", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the work", read_at: "2026-12-29T10:00:00Z" }),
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

    expect(code).toBe(0);
    expect(stdout.join("")).toContain("do the work");
  });

  test("404: exits 1 with no-task-ready", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY", error: "no task" }), { status: 404 });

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

  test("refused: no socket", async () => {
    const { io, stderr } = collectIo();
    const code = await runTaskStartCommand(["task", "start"], {}, io);

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("refused: 403 returns redacted reason", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);
    const secretToken = "xdp_live_start_task_api";

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: `token ${secretToken} is invalid`,
        }),
        { status: 403 }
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
    expect(stderr.join("")).toContain("login refused");
    expect(stderr.join("")).not.toContain(secretToken);
  });

  test("refused: 409 conflict", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stderr } = collectIo();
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
    expect(stderr.join("")).toContain("task start:");
  });

  test("refused: missing DISPATCH_URL", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath, DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("DISPATCH_URL");
  });

  test("refused: generic 404", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NOT_FOUND", error: "gone" }), { status: 404 });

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

  test("saved text unchanged even when equal to credential", async () => {
    const dir = tempDir();
    const secretToken = "xdp_live_saved_text_token";
    const { socketPath } = taskStartSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: secretToken, read_at: "2026-12-29T10:00:00Z" }),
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

    expect(code).toBe(0);
    expect(stdout.join("")).toContain(secretToken);
  });

  test("saved report from earlier launch: notice on stderr", async () => {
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
      launch: 0,
      binding_id: "bind-old",
      session: "old-session",
      saved_at: "2026-12-28T10:00:00Z",
    };
    writeFileSync(join(dir, `${reportKey}.json`), JSON.stringify(savedReport));

    const { socketPath } = taskStartSocket(dir);

    const { io, stderr: stderrArr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the work", read_at: "2026-12-29T10:00:00Z" }),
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

    expect(code).toBe(0);
    expect(stderrArr.join("")).toContain(
      "An earlier start of this work saved a report that does not count."
    );
  });

  test("no saved report: no notice", async () => {
    const dir = tempDir();
    const { socketPath } = taskStartSocket(dir);

    const { io, stderr: stderrArr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the work", read_at: "2026-12-29T10:00:00Z" }),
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

    expect(code).toBe(0);
    expect(stderrArr.join("")).not.toContain("earlier start");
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
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);

    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedWaitSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.kind).toBe("wait");
      expect(parsed.data.issue).toBe(STARTED_TASK.issue);
      expect(parsed.data.attempt).toBe(STARTED_TASK.attempt);
      expect(parsed.data.launch).toBe(STARTED_TASK.launch);
      expect(parsed.data.binding_id).toBe(STARTED_TASK.binding_id);
      expect(parsed.data.session).toBe(AGENT_IDENTITY.session);
      const waitBody = JSON.parse(parsed.data.body);
      expect(waitBody.task_wait.waiting_on).toBe("approval");
      expect(waitBody.task_wait.wake_at).toBe("2026-12-29T12:00:00Z");
      expect(waitBody.task_wait.own_job).toBe(false);
      expect(parsed.data.own_job).toBe(false);
    }

    const output = JSON.parse(stdout.join("").trim());
    expect(output.key).toBe(declareWaitKeySent);
  });

  test("accepts --waiting-on, --wake-at and --own-job flags instead of --body", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    expect(saved.kind).toBe("wait");
    const waitBody = JSON.parse(saved.body);
    expect(waitBody.task_wait.waiting_on).toBe("CI results");
    expect(waitBody.task_wait.wake_at).toBe("2026-12-30T08:00:00Z");
    expect(waitBody.task_wait.own_job).toBe(true);
    expect(saved.own_job).toBe(true);
  });

  test("accepts --no-own-job flag for waits not on own pod job", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    const waitBody = JSON.parse(saved.body);
    expect(waitBody.task_wait).toBeDefined();
    expect(waitBody.task_wait.own_job).toBe(false);
    expect(saved.own_job).toBe(false);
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

  test("an obsolete wait reply with a successful status is never final", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 200, body: '{"ok":true}' };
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

  test("an obsolete wait reply with an object body is never final", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 200, body: { ok: true } };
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

  test("an obsolete wait reply with a missing status is never final", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", body: '{"ok":true}' };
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

  test("refuses when no started task", async () => {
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
    expect(stderr.join("")).toContain("no started task");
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
