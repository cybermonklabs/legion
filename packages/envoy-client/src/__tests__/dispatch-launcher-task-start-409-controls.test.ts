import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import type { Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readTaskFile, writeTaskFile } from "../dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import { collectIo, mockLauncherSocket, SESSION_ID } from "./task-start-test-support";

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
  const dir = mkdtempSync(join(tmpdir(), "task-start-409-ctrl-"));
  dirs.push(dir);
  return dir;
}

function socket(dir: string) {
  return mockLauncherSocket(dir, servers);
}

describe("dispatch task start: 409 controls", () => {
  test("malformed 409 body writes failed when no started state", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () => new Response("NOT JSON AT ALL", { status: 409 });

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
    const task = readTaskFile(dir);
    expect(task).toBeDefined();
    expect(task!.state).toBe("failed");
  });

  test("malformed 409 body preserves started state", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      task_key: "do-the-thing",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      team_run: "run-uuid-1",
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io } = collectIo();
    io.fetchImpl = async () => new Response("NOT JSON AT ALL", { status: 409 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const task = readTaskFile(dir);
    expect(task!.state).toBe("started");
    expect(task!.attempt).toBe("attempt-abc");
  });

  test("unrelated 409 without started state writes failed", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "TASK_RETIRED",
          error: "task was retired",
          attempt: "attempt-abc",
          launch: 1,
        }),
        { status: 409 }
      );

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const task = readTaskFile(dir);
    expect(task).toBeDefined();
    expect(task!.state).toBe("failed");
  });

  test("TASK_LAUNCH_TAKEN with differing session writes failed on matching launch", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      task_key: "do-the-thing",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      team_run: "run-uuid-1",
      session: "other-session",
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "TASK_LAUNCH_TAKEN",
          error: "task was taken",
          attempt: "attempt-abc",
          launch: 1,
        }),
        { status: 409 }
      );

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const task = readTaskFile(dir);
    expect(task!.state).toBe("failed");
    expect(task!.attempt).toBe("attempt-abc");
    expect(task!.launch).toBe(1);
  });
});
