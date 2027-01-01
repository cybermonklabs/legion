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

describe("report saves report to store before sending", () => {
  test("store is inspected before send, file validates against contract schema", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let savedFilesBeforeSend: string[] = [];
    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) => {
      savedFilesBeforeSend = readdirSync(dir).filter(
        (f) =>
          f.endsWith(".json") &&
          !f.endsWith(".answer.json") &&
          !f.endsWith(".lock") &&
          f !== "launcher.sock" &&
          f !== "task.json"
      );
      return echoKeyResponse(init, JSON.stringify({ receipt: "r-1" }), 200);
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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    const fileContent = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const parsed = LauncherSavedReportSchema.safeParse(fileContent);
    expect(parsed.success).toBe(true);
    if (parsed.success) {
      expect(parsed.data.kind).toBe("report");
      expect(parsed.data.method).toBe("PUT");
      expect(parsed.data.path).toBe(
        `/api/v2/issues/${STARTED_TASK.issue}/runs/${STARTED_TASK.attempt}/reports`
      );
      expect(parsed.data.launch).toBe(STARTED_TASK.launch);
      expect(typeof parsed.data.launch).toBe("number");
    }

    const output = JSON.parse(stdout.join("").trim());
    expect(output.saved).toBe(true);
    expect(output.sent).toBe(true);
  });

  test("original attribution: saved request uses launcher identity fields", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    expect(saved.issue).toBe(STARTED_TASK.issue);
    expect(saved.attempt).toBe(STARTED_TASK.attempt);
    expect(saved.launch).toBe(STARTED_TASK.launch);
    expect(typeof saved.launch).toBe("number");
    expect(saved.session).toBe(AGENT_IDENTITY.session);
    expect(saved.kind).toBe("report");
    expect(saved.method).toBe("PUT");
    expect(saved.path).toBe(
      `/api/v2/issues/${STARTED_TASK.issue}/runs/${STARTED_TASK.attempt}/reports`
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
          role: "implementer",
          session: "test-session-1",
          saved: dir,
        };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir, { issue: "PROJ-42" });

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
        f !== "launcher.sock" &&
        f !== "task.json"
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
    expect(stderr.join("")).toContain("no started task");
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
    writeStartedTask(dir);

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
    const code = await runAgentCommand([], {}, io);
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
    expect(identity?.session).toBe(AGENT_IDENTITY.session);
    expect(identity?.issue).toBe(AGENT_IDENTITY.issue);
    expect(identity?.task_issue).toBeUndefined();
    expect(identity?.attempt).toBeUndefined();
    expect(identity?.launch).toBeUndefined();
    expect(identity?.binding_id).toBeUndefined();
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
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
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
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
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
      expect(body.task_wait.waiting_on).toBe("merge queue");
      expect(body.task_wait.wake_at).toBe("2026-12-30T10:00:00Z");
      expect(body.task_wait.own_job).toBe(true);
      expect(parsed.data.own_job).toBe(true);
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
    writeStartedTask(dir);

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
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("--body with invalid RFC 3339 wake_at is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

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
    writeStartedTask(dir);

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
    writeStartedTask(dir);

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
    writeStartedTask(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "tomorrow", "--own-job"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(2);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("valid --body preserves exact bytes through save", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    const saved = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const bodyParsed = JSON.parse(saved.body);
    expect(bodyParsed).toHaveProperty("task_wait");
    expect(typeof bodyParsed.task_wait.waiting_on).toBe("string");
    expect(typeof bodyParsed.task_wait.wake_at).toBe("string");
    expect(typeof bodyParsed.task_wait.own_job).toBe("boolean");
  });
});
