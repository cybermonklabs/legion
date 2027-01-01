import { afterEach, describe, expect, test } from "bun:test";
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
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  STARTED_TASK,
  tempDir,
  trackServer,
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
          ...AGENT_IDENTITY,
          session: "launcher-session-real",
          saved: savedDir,
        };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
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
    trackServer(httpServer);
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

    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "declare-wait") {
        return { id: "", state: "saved" };
      }
      return {
        id: "",
        state: "ok",
        ...AGENT_IDENTITY,
        issue: "INFRA-200",
        saved: savedDir,
      };
    });
    writeStartedTask(savedDir, { issue: "INFRA-999" });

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
        f !== "launcher.sock" &&
        f !== "task.json"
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

  test("task start through spawned process: 200 task text printed to stdout", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
    });

    let receivedUrl = "";
    const httpServer = createServer((req, res) => {
      receivedUrl = req.url ?? "";
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({ ...TASK_IDENTITY, text: "do the work\n", read_at: "2026-12-29T12:00:00Z" })
      );
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["task", "start"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(0);
    expect(receivedUrl).toContain("/api/internal/agents/");
    expect(result.stdout).toBe("do the work\n");
  });

  test("task start through spawned process: 404 returns no-task-ready", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
    });

    const httpServer = createServer((_req, res) => {
      res.writeHead(404, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ code: "TASK_TEXT_NOT_FOUND", error: "no saved text" }));
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["task", "start"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).toBe(1);
    expect(result.stderr).toContain("no task is ready");
  });

  test("task start through spawned process: generic 404 refuses", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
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
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };

    const result = await spawnDispatch(["task", "start"], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
      DISPATCH_TOKEN: "tok",
      HOME: dir,
      PATH: process.env.PATH ?? "",
    });

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("no task is ready");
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
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };

    const { socketPath } = mockLauncherSocket(savedDir, (_kind) => {
      return {
        id: "",
        state: "ok",
        ...AGENT_IDENTITY,
        issue: "INFRA-200",
        saved: savedDir,
      };
    });
    writeStartedTask(savedDir, { issue: "INFRA-777" });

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
    expect(receivedPath).toContain(STARTED_TASK.attempt);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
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
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("noncanonical raw body normalized before first save, identical bytes on repeat", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);
    writeStartedTask(savedDir);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);

    const savedContent = readFileSync(join(savedDir, savedFiles[0]), "utf8");
    const saved = JSON.parse(savedContent);

    const canonical = JSON.stringify({
      task_wait: {
        task_key: "do-the-thing",
        attempt: "attempt-abc",
        launch: 1,
        session: "test-session-1",
        team_run: "run-uuid-1",
        binding_id: "bind-xyz",
        waiting_on: "review\ttab\n\u00e9",
        wake_at: "2026-12-30T10:00:00Z",
        own_job: false,
      },
    });
    expect(saved.body).toBe(canonical);

    expect(saved.body).not.toBe(noncanonical);

    const savedDir2 = join(dir, "saved2");
    mkdirSync(savedDir2, { recursive: true });
    const { socketPath: socketPath2 } = mockLauncherSocket(savedDir2);
    writeStartedTask(savedDir2);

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
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles2.length).toBe(1);

    const savedContent2 = readFileSync(join(savedDir2, savedFiles2[0]), "utf8");
    const saved2 = JSON.parse(savedContent2);

    expect(saved2.body).toBe(saved.body);

    const wrong = JSON.stringify({
      task_wait: {
        task_key: "do-the-thing",
        attempt: "attempt-abc",
        launch: 1,
        session: "test-session-1",
        team_run: "run-uuid-1",
        binding_id: "bind-xyz",
        waiting_on: "review tab accent",
        wake_at: "2026-12-30T10:00:00Z",
        own_job: false,
      },
    });
    expect(saved.body).not.toBe(wrong);
  });
});
