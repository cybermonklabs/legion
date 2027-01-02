import { expect } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import type { Server } from "node:http";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { LauncherTaskStarted as StartedTaskFile } from "@legion/contracts/launcher";
import type { DeadlineTimer } from "../dispatch-launcher-task-start";
import type { LauncherWireLine } from "../launcher-client";

export const SESSION_ID = "test-session-1";

export const AGENT_IDENTITY = {
  role: "implementer" as const,
  session: SESSION_ID,
  issue: "INFRA-100",
};

export const STARTED_TASK: StartedTaskFile = {
  state: "started",
  issue: "INFRA-100",
  task_key: "do-the-thing",
  attempt: "attempt-abc",
  launch: 1,
  binding_id: "bind-xyz",
  team_run: "run-uuid-1",
  session: SESSION_ID,
  at: "2027-01-01T00:00:00.000Z",
};

export function writeStartedTask(
  savedDir: string,
  overrides?: Partial<StartedTaskFile>
): StartedTaskFile {
  const task = { ...STARTED_TASK, ...overrides };
  writeFileSync(join(savedDir, "task.json"), `${JSON.stringify(task)}\n`);
  return task;
}

const trackedDirs: string[] = [];
const trackedServers: (Server | NetServer)[] = [];

export function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-cli-test-"));
  trackedDirs.push(dir);
  return dir;
}

export function trackServer(server: Server | NetServer): void {
  trackedServers.push(server);
}

export function cleanupAll(): void {
  for (const dir of trackedDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
  for (const server of trackedServers.splice(0)) {
    server.close();
  }
}

export type AgentResponder = (kind: string, fields: Record<string, unknown>) => LauncherWireLine;

export function mockLauncherSocket(
  savedDir: string,
  respond?: AgentResponder
): { socketPath: string; server: NetServer } {
  const socketPath = join(savedDir, "launcher.sock");
  const defaultRespond: AgentResponder = (kind) => {
    switch (kind) {
      case "agent":
        return {
          id: "",
          state: "ok",
          role: AGENT_IDENTITY.role,
          session: AGENT_IDENTITY.session,
          issue: AGENT_IDENTITY.issue,
          saved: savedDir,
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
  trackedServers.push(server);
  return { socketPath, server };
}

export type MutableIo = {
  stdout(text: string): void;
  stderr(text: string): void;
  fetchImpl: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  sleepImpl?: (ms: number) => Promise<void>;
  timerImpl?: DeadlineTimer;
  readText?: (path: string) => string;
};

export function collectIo(): {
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

export function echoKeyResponse(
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
  if (reqHeaders) {
    const h = new Headers(reqHeaders as HeadersInit);
    const key = h.get("Idempotency-Key");
    if (key) headers["Idempotency-Key"] = key;
  }
  return new Response(body, { status, headers });
}

export function savedRequestFiles(entries: string[]): string[] {
  return entries.filter(
    (f) =>
      f.endsWith(".json") &&
      !f.endsWith(".answer.json") &&
      !f.endsWith(".lock") &&
      f !== "launcher.sock" &&
      f !== "task.json"
  );
}

import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";

export function launcherEnv(
  socketPath: string,
  extra?: Record<string, string>
): Record<string, string> {
  return {
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: "http://localhost:9999",
    DISPATCH_TOKEN: "tok",
    ...extra,
  };
}

export { LAUNCHER_SOCKET_VARIABLE };

export function createFakeTimers() {
  let time = 0;
  const cbs: { at: number; fn: () => void; cancelled: boolean }[] = [];

  function fire() {
    const due = cbs.filter((cb) => !cb.cancelled && cb.at <= time).sort((a, b) => a.at - b.at);
    for (const cb of due) {
      cb.cancelled = true;
      cb.fn();
    }
  }

  return {
    timer: {
      schedule(ms: number, fn: () => void) {
        const cb = { at: time + ms, fn, cancelled: false };
        cbs.push(cb);
        return {
          cancel() {
            cb.cancelled = true;
          },
        };
      },
    } as DeadlineTimer,

    advance(ms: number) {
      time += ms;
      fire();
    },

    now() {
      return time;
    },
  };
}

export function sendClock() {
  const clock = createFakeTimers();
  const pending = Promise.withResolvers<AbortSignal>();
  return {
    timer: clock.timer,
    blocked(signal: AbortSignal | null | undefined) {
      if (!signal) throw new Error("send has no abort signal");
      pending.resolve(signal);
    },
    async expire() {
      const signal = await pending.promise;
      clock.advance(29_999);
      expect(signal.aborted).toBe(false);
      clock.advance(1);
      expect(signal.aborted).toBe(true);
    },
  };
}

const DISPATCH_ENTRY = join(import.meta.dir, "../../bin/dispatch.ts");

export async function spawnDispatch(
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
