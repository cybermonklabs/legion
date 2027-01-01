import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import type { Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readSavedRequest, saveAnswer, saveRequest } from "../dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import {
  collectIo,
  mockLauncherSocket,
  SESSION_ID,
  VALID_200_BODY,
} from "./task-start-test-support";

const dirs: string[] = [];
const servers: NetServer[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) rmSync(dir, { recursive: true, force: true });
  for (const server of servers.splice(0)) server.close();
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "notices-test-"));
  dirs.push(dir);
  return dir;
}

function sock(dir: string) {
  return mockLauncherSocket(dir, servers);
}

function makeReport(
  dir: string,
  key: string,
  launch: number,
  opts?: { number?: number; saved_at?: string; attempt?: string; session?: string }
) {
  const report: Record<string, unknown> = {
    v: 1,
    key,
    kind: "report",
    method: "PUT",
    path: "/api/v2/issues/INFRA-100/runs/" + (opts?.attempt ?? "attempt-abc") + "/reports",
    body: "{}",
    issue: "INFRA-100",
    attempt: opts?.attempt ?? "attempt-abc",
    launch,
    binding_id: "bind-xyz",
    session: opts?.session ?? SESSION_ID,
    saved_at: opts?.saved_at ?? "2027-01-01T00:00:00.000Z",
  };
  if (opts?.number !== undefined) report["number"] = opts.number;
  writeFileSync(join(dir, `${key}.json`), JSON.stringify(report) + "\n");
}

function makeWait(
  dir: string,
  key: string,
  launch: number,
  opts?: { number?: number; saved_at?: string; attempt?: string }
) {
  const wait: Record<string, unknown> = {
    v: 1,
    key,
    kind: "wait",
    method: "PUT",
    path: "/api/v2/issues/INFRA-100/workflow/waits/" + key,
    body: "{}",
    own_job: false,
    issue: "INFRA-100",
    attempt: opts?.attempt ?? "attempt-abc",
    launch,
    binding_id: "bind-xyz",
    session: SESSION_ID,
    saved_at: opts?.saved_at ?? "2027-01-01T00:00:00.000Z",
  };
  if (opts?.number !== undefined) wait["number"] = opts.number;
  writeFileSync(join(dir, `${key}.json`), JSON.stringify(wait) + "\n");
}

function makeAnswer(dir: string, key: string, status: number, body: string) {
  writeFileSync(
    join(dir, `${key}.answer.json`),
    JSON.stringify({ status, body, at: new Date().toISOString() }) + "\n"
  );
}

function taskFetch(launch: number) {
  return async (_url: string | URL | Request, _init?: RequestInit): Promise<Response> =>
    new Response(JSON.stringify({ ...VALID_200_BODY, launch }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
}

describe("task start: notice selection includes answered files", () => {
  test("refused report (403 answer) shows notice", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "refused-report", 2);
    makeAnswer(dir, "refused-report", 403, '{"error":"forbidden"}');

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("").endsWith(VALID_200_BODY.text)).toBe(true);
    const errText = stdout.join("");
    expect(errText).toContain("saved a report that does not count");
    expect(errText).toContain("refused-report");
  });

  test("historical report (200 historical answer) shows notice", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "late-report", 2);
    makeAnswer(dir, "late-report", 200, '{"status":"historical"}');

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("").endsWith(VALID_200_BODY.text)).toBe(true);
    expect(stdout.join("")).toContain("late-report");
  });

  test("accepted wait (200 answer) still shows notice", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeWait(dir, "accepted-wait", 2);
    makeAnswer(dir, "accepted-wait", 200, '{"status":"accepted"}');

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("").endsWith(VALID_200_BODY.text)).toBe(true);
    expect(stdout.join("")).toContain("accepted-wait");
  });

  test("accepted report (200 non-historical answer) suppressed", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "accepted-report", 2);
    makeAnswer(dir, "accepted-report", 200, '{"status":"accepted"}');

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("").endsWith(VALID_200_BODY.text)).toBe(true);
    expect(stdout.join("")).not.toContain("accepted-report");
    expect(stdout.join("")).not.toContain("saved a report");
  });

  test("different attempt suppressed", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "other-report", 2, { attempt: "other-attempt" });

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).not.toContain("other-report");
  });

  test("same launch suppressed", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "same-launch-rpt", 5);

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).not.toContain("same-launch-rpt");
  });
});

describe("task start: notice ordering by number, saved_at, key", () => {
  test("newest by number wins when two earlier reports exist", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "old-report", 2, { number: 3 });
    makeReport(dir, "new-report", 3, { number: 9 });

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stdout.join("");
    expect(errText).toContain("new-report");
    expect(errText).not.toContain("old-report");
  });

  test("same number breaks tie by saved_at then key", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "aaa-report", 2, { number: 9, saved_at: "2027-01-01T00:00:00.000Z" });
    makeReport(dir, "zzz-report", 3, { number: 9, saved_at: "2027-01-01T00:00:00.000Z" });

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stdout.join("");
    expect(errText).toContain("zzz-report");
    expect(errText).not.toContain("aaa-report");
  });

  test("missing number counts as 0", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "no-number", 2);
    makeReport(dir, "has-number", 3, { number: 1 });

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stdout.join("");
    expect(errText).toContain("has-number");
    expect(errText).not.toContain("no-number");
  });

  test("saved_at breaks tie when numbers equal", async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    makeReport(dir, "early-time", 2, { number: 5, saved_at: "2026-12-01T00:00:00.000Z" });
    makeReport(dir, "late-time", 3, { number: 5, saved_at: "2027-01-15T00:00:00.000Z" });

    const { io, stdout } = collectIo();
    io.fetchImpl = taskFetch(5);

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stdout.join("");
    expect(errText).toContain("late-time");
    expect(errText).not.toContain("early-time");
  });
});

describe("saveRequest: number persistence", () => {
  test("first save gets number 1", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const result = saveRequest(dir, {
      key: crypto.randomUUID(),
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });

    const onDisk = JSON.parse(readFileSync(join(dir, `${result.key}.json`), "utf8"));
    expect(onDisk.number).toBe(1);
  });

  test("second save gets number 2", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const fields = {
      kind: "report" as const,
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    };
    saveRequest(dir, { ...fields, key: crypto.randomUUID() });
    const b = saveRequest(dir, { ...fields, key: crypto.randomUUID() });

    const onDisk = JSON.parse(readFileSync(join(dir, `${b.key}.json`), "utf8"));
    expect(onDisk.number).toBe(2);
  });

  test("number counts answered requests too", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const fields = {
      kind: "report" as const,
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    };
    const a = saveRequest(dir, { ...fields, key: crypto.randomUUID() });
    saveAnswer(dir, a.key, {
      status: 200,
      body: '{"status":"accepted"}',
      at: new Date().toISOString(),
    });
    const b = saveRequest(dir, { ...fields, key: crypto.randomUUID() });

    const bDisk = JSON.parse(readFileSync(join(dir, `${b.key}.json`), "utf8"));
    expect(bDisk.number).toBe(2);
  });

  test("number not in body field", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const result = saveRequest(dir, {
      key: crypto.randomUUID(),
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: '{"outcome":"pass"}',
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });

    expect(result.body).toBe('{"outcome":"pass"}');
    const bodyParsed = JSON.parse(result.body);
    expect(bodyParsed.number).toBeUndefined();
  });

  test("excludes task.json from number scan", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      join(dir, "task.json"),
      JSON.stringify({
        state: "started",
        issue: "INFRA-100",
        attempt: "attempt-abc",
        launch: 1,
        session: SESSION_ID,
        at: new Date().toISOString(),
        number: 999,
      }) + "\n"
    );

    const result = saveRequest(dir, {
      key: crypto.randomUUID(),
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });

    const onDisk = JSON.parse(readFileSync(join(dir, `${result.key}.json`), "utf8"));
    expect(onDisk.number).toBe(1);
  });

  test("old v1 file without number is readable", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const key = "old-v1-key";
    writeFileSync(
      join(dir, `${key}.json`),
      JSON.stringify({
        v: 1,
        key,
        kind: "report",
        method: "PUT",
        path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
        body: "{}",
        issue: "INFRA-100",
        attempt: "attempt-abc",
        launch: 1,
        binding_id: "bind-xyz",
        session: SESSION_ID,
        saved_at: "2027-01-01T00:00:00.000Z",
      }) + "\n"
    );

    const request = readSavedRequest(join(dir, `${key}.json`));
    expect(request.key).toBe(key);
    expect(request.number).toBeUndefined();
  });

  test("size measured includes number and newline", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    const key = crypto.randomUUID();
    saveRequest(dir, {
      key,
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });

    const content = readFileSync(join(dir, `${key}.json`), "utf8");
    const parsed = JSON.parse(content);
    expect(parsed.number).toBe(1);
    expect(content.endsWith("\n")).toBe(true);
    expect(Buffer.byteLength(content, "utf8")).toBe(content.length);
  });

  test("wait saves get sequential numbers alongside reports", () => {
    const dir = tempDir();
    mkdirSync(dir, { recursive: true });
    saveRequest(dir, {
      key: crypto.randomUUID(),
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });
    const waitKey = crypto.randomUUID();
    const waitResult = saveRequest(dir, {
      key: waitKey,
      kind: "wait",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/workflow/waits/" + waitKey,
      body: '{"task_wait":{}}',
      own_job: false,
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: SESSION_ID,
      saved_at: new Date().toISOString(),
    });

    const onDisk = JSON.parse(readFileSync(join(dir, `${waitResult.key}.json`), "utf8"));
    expect(onDisk.number).toBe(2);
  });
});
