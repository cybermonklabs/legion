import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runDeclareWaitCommand } from "../dispatch-launcher-cli";
import { runReportCommand } from "../dispatch-launcher-report";
import { writeTaskFile } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";

const SESSION_ID = "cmd-identity-session";

const dirs: string[] = [];
const servers: NetServer[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
  for (const server of servers.splice(0)) {
    server.close();
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "cmd-identity-test-"));
  dirs.push(dir);
  return dir;
}

function mockLauncherSocket(
  savedDir: string,
  opts?: { session?: string }
): { socketPath: string; server: NetServer } {
  const socketPath = join(savedDir, "launcher.sock");
  const session = opts?.session ?? SESSION_ID;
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
          switch (request.kind) {
            case "agent":
              answer = {
                id: request.id,
                state: "ok",
                role: "implementer",
                session,
                saved: savedDir,
              };
              break;
            case "declare-wait":
              answer = {
                id: request.id,
                state: "saved",
              };
              break;
            default:
              answer = { id: request.id, state: "refused", code: "unknown" };
              break;
          }
          conn.write(`${JSON.stringify(answer)}\n`);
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
  readText?: (path: string) => string;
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
      fetchImpl: async () => new Response("{}", { status: 200 }),
    },
    stdout,
    stderr,
  };
}

function defaultEnv(socketPath: string): Record<string, string> {
  return {
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: "http://localhost:9999",
    DISPATCH_TOKEN: "tok",
  };
}

function writeStartedTask(dir: string, overrides?: Record<string, unknown>): void {
  writeTaskFile(dir, {
    state: "started",
    issue: "INFRA-200",
    task_key: "implement",
    attempt: "attempt-uuid-1",
    launch: 2,
    binding_id: "bind-uuid-1",
    team_run: "run-uuid-1",
    session: SESSION_ID,
    at: "2027-01-01T00:00:00.000Z",
    ...overrides,
  });
}

describe("report: identity from task.json", () => {
  test("report with started task.json saves request with correct identity", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_url, init) => {
      const key = new Headers(init?.headers).get("Idempotency-Key");
      if (!key) throw Error("no saved key");
      return new Response("{}", { status: 200, headers: { "Idempotency-Key": key } });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "pass" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const out = JSON.parse(stdout.join("").trim());
    expect(out.saved).toBe(true);
    expect(out.sent).toBe(true);
  });

  test("report without task.json says run dispatch task start first", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--body", "{}"], defaultEnv(socketPath), io);

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("report with failed task.json says run dispatch task start first", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeTaskFile(dir, {
      state: "failed",
      reason: "previous failure",
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--body", "{}"], defaultEnv(socketPath), io);

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("report with wrong-session task.json says run dispatch task start first", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir, { session: "different-session" });

    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--body", "{}"], defaultEnv(socketPath), io);

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("report uses task.json issue and attempt for request path", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let capturedUrl = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (url) => {
      capturedUrl = String(url);
      return new Response("{}", { status: 200 });
    };

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "pass" })],
      defaultEnv(socketPath),
      io
    );

    expect(capturedUrl).toContain("/api/internal/issues/INFRA-200/runs/attempt-uuid-1/reports");
  });

  test("report saves binding_id and launch from task.json into request body", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let capturedBody = "";
    const { io } = collectIo();
    io.fetchImpl = async (_url, init) => {
      capturedBody = (init?.body as string) ?? "";
      return new Response("{}", { status: 200 });
    };

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "pass" })],
      defaultEnv(socketPath),
      io
    );

    const parsed = JSON.parse(capturedBody);
    expect(parsed.launch).toBe(2);
    expect(parsed.binding_id).toBe("bind-uuid-1");
  });
});

describe("declare-wait: identity from task.json", () => {
  test("declare-wait with started task.json saves and tells launcher", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI pipeline", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const out = JSON.parse(stdout.join("").trim());
    expect(out.saved).toBe(true);
  });

  test("declare-wait without task.json says run dispatch task start first", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "test", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      defaultEnv(socketPath),
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("declare-wait with wrong-session task.json says run dispatch task start first", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir, { session: "other-session" });

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "test", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      defaultEnv(socketPath),
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("declare-wait uses task.json fields in task_wait body", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let capturedBody = "";
    const { io } = collectIo();
    io.fetchImpl = async (_url, init) => {
      capturedBody = (init?.body as string) ?? "";
      return new Response("{}", { status: 200 });
    };

    await runDeclareWaitCommand(
      ["--waiting-on", "CI pipeline", "--wake-at", "2027-01-02T00:00:00.000Z", "--own-job"],
      defaultEnv(socketPath),
      io
    );

    const files = readdirSync(dir).filter(
      (f: string) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    expect(files.length).toBeGreaterThanOrEqual(1);
    const saved = JSON.parse(readFileSync(join(dir, files[0]!), "utf8"));
    expect(saved.attempt).toBe("attempt-uuid-1");
    expect(saved.launch).toBe(2);
    expect(saved.binding_id).toBe("bind-uuid-1");
    expect(saved.issue).toBe("INFRA-200");

    const waitBody = JSON.parse(saved.body);
    expect(waitBody.task_wait.task_key).toBe("implement");
    expect(waitBody.task_wait.team_run).toBe("run-uuid-1");
    expect(waitBody.task_wait.attempt).toBe("attempt-uuid-1");
    expect(waitBody.task_wait.launch).toBe(2);
  });

  test("declare-wait with failed task.json refuses", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeTaskFile(dir, {
      state: "failed",
      reason: "taken",
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "test", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      defaultEnv(socketPath),
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });

  test("declare-wait with incomplete task.json (missing task_key) refuses", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeFileSync(
      join(dir, "task.json"),
      JSON.stringify({
        state: "started",
        issue: "INFRA-200",
        attempt: "attempt-uuid-1",
        launch: 2,
        binding_id: "bind-uuid-1",
        team_run: "run-uuid-1",
        session: SESSION_ID,
        at: "2027-01-01T00:00:00.000Z",
      })
    );

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "test", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      defaultEnv(socketPath),
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("Run dispatch task start first");
  });
});

describe("report and wait: no socket", () => {
  test("report without socket says not in managed session", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "{}"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("not in a managed session");
  });

  test("declare-wait without socket says not in managed session", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "test", "--wake-at", "2027-01-02T00:00:00.000Z", "--no-own-job"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("not in a managed session");
  });
});
