import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { createServer as createUnixServer } from "node:net";
import { join } from "node:path";
import { LauncherSavedReportSchema } from "@legion/contracts/launcher";
import { runReportCommand } from "../dispatch-launcher-cli";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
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
        PATH: process.env["PATH"] ?? "",
      }
    );

    expect(result.code).toBe(2);
    expect(result.stderr).toContain("--body cannot be combined with");

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);

    writeStartedTask(savedDir);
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
        PATH: process.env["PATH"] ?? "",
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
        PATH: process.env["PATH"] ?? "",
      }
    );

    expect(result.code).toBe(2);
    expect(result.stderr).toContain("--own-job and --no-own-job cannot both be given");

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);

    writeStartedTask(savedDir);
    const good = await spawnDispatch(
      ["declare-wait", "--waiting-on", "CI", "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_TOKEN: "tok",
        DISPATCH_URL: "http://127.0.0.1:1",
        HOME: dir,
        PATH: process.env["PATH"] ?? "",
      }
    );
    expect(good.code).toBe(0);
  });

  test("saved report validates launch and binding_id against contract schema", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);

    writeStartedTask(savedDir);
    const result = await spawnDispatch(
      ["report", "--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env["PATH"] ?? "",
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
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };

    const { socketPath } = mockLauncherSocket(dir, () => ({
      id: "",
      state: "ok",
      issue: "INFRA-100",
      role: "implementer",
      session: "s-1",
      saved: dir,
    }));
    writeStartedTask(dir, { attempt: "", binding_id: "bind-1", session: "s-1" });

    const result = await spawnDispatch(
      ["report", "--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env["PATH"] ?? "",
      }
    );

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("identity field attempt is empty");
    expect(serverHit).toBe(false);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("independent report calls produce independent keys", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const result1 = await spawnDispatch(["report", "--body", JSON.stringify({ summary: "a" })], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      HOME: dir,
      PATH: process.env["PATH"] ?? "",
    });
    expect(result1.code).toBe(0);

    const result2 = await spawnDispatch(["report", "--body", JSON.stringify({ summary: "b" })], {
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      HOME: dir,
      PATH: process.env["PATH"] ?? "",
    });
    expect(result2.code).toBe(0);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(2);

    const file1 = JSON.parse(readFileSync(join(dir, savedFiles[0]), "utf8"));
    const file2 = JSON.parse(readFileSync(join(dir, savedFiles[1]), "utf8"));
    expect(file1.key).not.toBe(file2.key);
    expect(file1.body).not.toBe(file2.body);
  });

  test("agent refuses dangerous flags with USAGE and no socket or file side effects", async () => {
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
          ...AGENT_IDENTITY,
          saved: savedDir,
        };
      }
      return { id: "", state: "refused", code: "unknown" };
    });

    const evilPath = join(dir, "must-not-exist.txt");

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
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        HOME: dir,
        PATH: process.env["PATH"] ?? "",
      }
    );
    expect(dangerous.code).not.toBe(0);
    expect(dangerous.stderr).toContain("unknown flag");
    expect(existsSync(evilPath)).toBe(false);
    expect(received.length).toBe(0);

    const combined = dangerous.stdout + dangerous.stderr;
    expect(combined).not.toContain("hostile-session");
    expect(combined).not.toContain("stolen-token");
  });

  test("task start refuses dangerous flags with USAGE and no socket, HTTP or file side effects", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const received: Record<string, unknown>[] = [];
    const { socketPath } = mockLauncherSocket(savedDir, (kind, fields) => {
      received.push({ kind, ...fields });
      switch (kind) {
        case "agent":
          return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
        default:
          return { id: "", state: "refused", code: "unknown" };
      }
    });

    let httpCalled = false;
    const httpServer = createServer((_req, res) => {
      httpCalled = true;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ text: "wire-test", read_at: "2026-12-29T10:00:00Z" }));
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    httpServer.listen(0, "127.0.0.1", onListening);
    await listening;
    trackServer(httpServer);
    const addr = httpServer.address() as { port: number };
    const dispatchUrl = `http://127.0.0.1:${addr.port}`;

    const evilPath = join(dir, "must-not-exist.txt");

    const dangerous = await spawnDispatch(
      [
        "task",
        "start",
        "--output",
        evilPath,
        "--session",
        "hostile-session",
        "--token",
        "stolen-token",
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: dispatchUrl,
        DISPATCH_TOKEN: "tok",
        HOME: dir,
        PATH: process.env["PATH"] ?? "",
      }
    );
    expect(dangerous.code).not.toBe(0);
    expect(dangerous.stderr).toContain("unknown argument");
    expect(existsSync(evilPath)).toBe(false);
    expect(httpCalled).toBe(false);
    expect(received.length).toBe(0);

    const combined = dangerous.stdout + dangerous.stderr;
    expect(combined).not.toContain("hostile-session");
    expect(combined).not.toContain("stolen-token");
  });

  test("declare-wait refuses dangerous flags with USAGE and no socket, file or credential side effects", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const received: Record<string, unknown>[] = [];
    const { socketPath } = mockLauncherSocket(savedDir, (kind, fields) => {
      received.push({ kind, ...fields });
      switch (kind) {
        case "agent":
          return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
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
        PATH: process.env["PATH"] ?? "",
      }
    );

    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("unknown flag");
    expect(existsSync(evilPath)).toBe(false);
    expect(received.length).toBe(0);

    const savedFiles = readdirSync(savedDir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);

    const combined = result.stdout + result.stderr;
    expect(combined).not.toContain("secret-do-not-save");
    expect(combined).not.toContain("stolen-credential");
    expect(combined).not.toContain("hostile-session");
  });
});

describe("broker credential loopback in task start", () => {
  const { podEnvironment, stubBroker, stubDispatch } = brokerStandIns("launcher-broker");

  function brokerSocket(dir: string) {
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
              role: "implementer",
              session: "broker-test-session",
              saved: dir,
              issue: AGENT_IDENTITY.issue,
            };
            conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
          } catch {}
        }
      });
    });
    server.listen(socketPath);
    trackServer(server);
    return { socketPath };
  }

  test("DPoP scheme used instead of Bearer", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = brokerSocket(dir);

    let receivedAuth = "";
    const { io } = collectIo();
    io.fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
      receivedAuth = (init?.headers as Record<string, string>)?.["Authorization"] ?? "";
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "broker task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const code = await runTaskStartCommand(["task", "start"], env, io);

    expect(code).toBe(0);
    expect(receivedAuth).toMatch(/^DPoP /);
    expect(receivedAuth).not.toMatch(/^Bearer /);
  });

  test("fresh proof generated per retry", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = brokerSocket(dir);

    const receivedProofs: string[] = [];
    let callCount = 0;
    const { io } = collectIo();
    io.fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      const dpop = (init?.headers as Record<string, string>)?.["DPoP"] ?? "";
      receivedProofs.push(dpop);
      if (callCount <= 2) {
        return new Response("retry", { status: 503 });
      }
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "retried task", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    const code = await runTaskStartCommand(["task", "start"], env, io);

    expect(code).toBe(0);
    expect(receivedProofs.length).toBe(3);
    const uniqueProofs = new Set(receivedProofs);
    expect(uniqueProofs.size).toBe(3);
  });

  test("broker secret redacted from error messages", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = brokerSocket(dir);

    const { io, stderr: stderrArr } = collectIo();
    io.fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
      const auth = (init?.headers as Record<string, string>)?.["Authorization"] ?? "";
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

    const code = await runTaskStartCommand(["task", "start"], env, io);

    expect(code).toBe(1);
    const errText = stderrArr.join("");
    expect(errText).toContain("login refused");
  });

  test("no bearer fallback in broker mode", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = brokerSocket(dir);

    const receivedAuths: string[] = [];
    let callCount = 0;
    const { io } = collectIo();
    io.fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      receivedAuths.push((init?.headers as Record<string, string>)?.["Authorization"] ?? "");
      if (callCount <= 2) {
        return new Response("retry", { status: 503 });
      }
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "done", read_at: "2026-12-29T10:00:00Z" }),
        { status: 200 }
      );
    };
    Object.assign(io, { sleepImpl: async () => {} });

    const env = {
      ...podEnvironment(broker.url, dispatch.url),
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_SESSION_ID: "broker-test-session",
    };

    await runTaskStartCommand(["task", "start"], env, io);

    for (const auth of receivedAuths) {
      expect(auth).toMatch(/^DPoP /);
      expect(auth).not.toMatch(/^Bearer /);
    }
  });

  test("task start stops after one 401 and records a failed login without exposing the token", async () => {
    const dir = tempDir();
    const broker = stubBroker(300);
    const dispatch = stubDispatch();
    const { socketPath } = brokerSocket(dir);
    let calls = 0;
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      calls++;
      const authorization = new Headers(init?.headers).get("authorization");
      return Response.json({ error: `expired ${authorization}` }, { status: 401 });
    };
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        ...podEnvironment(broker.url, dispatch.url),
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_SESSION_ID: "broker-test-session",
      },
      io
    );
    expect(code).toBe(1);
    expect(calls).toBe(1);
    expect(broker.trades).toHaveLength(1);
    expect(stdout.join("")).toBe("");
    expect(stderr.join("")).toContain("login refused");
    const saved = readFileSync(join(dir, "task.json"), "utf8");
    expect(JSON.parse(saved)).toMatchObject({ state: "failed", session: "broker-test-session" });
    for (const trade of broker.trades) expect(saved + stderr.join("")).not.toContain(trade.token);
  });

  for (const owner of ["broker-test-session", "another-session"]) {
    test(`task start ignores a stale hint when the credential belongs to ${owner}`, async () => {
      const dir = tempDir();
      const broker = stubBroker(300);
      const dispatch = stubDispatch();
      const { socketPath } = brokerSocket(dir);
      const { io, stdout, stderr } = collectIo();
      const requests: string[] = [];
      let signed = false;
      io.fetchImpl = async (input, init) => {
        const url = new URL(String(input));
        requests.push(`${init?.method} ${url.pathname}`);
        const headers = new Headers(init?.headers);
        signed = broker.trades.some(
          ({ token }) => headers.get("authorization") === `DPoP ${token}`
        );
        if (!signed || url.pathname !== `/api/internal/agents/${owner}/task`) {
          return Response.json({ error: "session mismatch" }, { status: 403 });
        }
        return Response.json({
          ...TASK_IDENTITY,
          text: "assigned task",
          read_at: "2026-12-29T10:00:00Z",
        });
      };
      const code = await runTaskStartCommand(
        ["task", "start"],
        {
          ...podEnvironment(broker.url, dispatch.url),
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_SESSION_ID: "wrong-session-id",
        },
        io
      );
      expect(requests).toEqual(["GET /api/internal/agents/broker-test-session/task"]);
      expect(signed).toBe(true);
      expect(broker.trades.map(({ form }) => form.get("session"))).toEqual(["broker-test-session"]);
      const task = JSON.parse(readFileSync(join(dir, "task.json"), "utf8"));
      expect(task.session).toBe("broker-test-session");
      if (owner === "broker-test-session") {
        expect(code).toBe(0);
        expect(stdout.join("")).toBe("assigned task");
        expect(task).toMatchObject({ ...TASK_IDENTITY, state: "started" });
      } else {
        expect(code).toBe(1);
        expect(stdout.join("")).toBe("");
        expect(stderr.join("")).toContain("login refused");
        expect(task.state).toBe("failed");
      }
    });
  }

  test("saved report on unavailable credentials returns OK", async () => {
    const dir = tempDir();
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
              issue: AGENT_IDENTITY.issue,
              role: "implementer",
              session: "cred-test-session",
              saved: dir,
            };
            conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
          } catch {}
        }
      });
    });
    server.listen(socketPath);
    writeStartedTask(dir, { session: "cred-test-session" });
    trackServer(server);

    const { io, stdout, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "data" })],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const out = stdout.join("");
    expect(out).toContain('"saved":true');
    expect(out).toContain('"sent":false');
    expect(stderr.join("")).toContain("the report is saved and the launcher will send it");
    expect(stderr.join("")).toContain("end the turn without sending again");

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
  });
});
