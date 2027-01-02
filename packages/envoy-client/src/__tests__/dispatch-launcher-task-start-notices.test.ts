import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import type { Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runReportCommand } from "../dispatch-launcher-report";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readSavedRequest, readTaskFile, saveAnswer, saveRequest } from "../dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import { echoKeyResponse } from "./launcher-test-support";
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

function env(socketPath: string): Record<string, string> {
  return {
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: "http://localhost:9999",
    DISPATCH_TOKEN: "tok",
  };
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
    makeReport(dir, "zzz-early-time", 2, { number: 5, saved_at: "2026-12-01T00:00:00.000Z" });
    makeReport(dir, "aaa-late-time", 3, { number: 5, saved_at: "2027-01-15T00:00:00.000Z" });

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
    expect(errText).toContain("aaa-late-time");
    expect(errText).not.toContain("zzz-early-time");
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

for (const history of ["none", "report", "wait", "both"]) {
  test(`task output with ${history} preserves all of the task and separates the notices`, async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    const { io, stdout } = collectIo();
    const text = "  First line\n\nLast line with a space ";
    writeFileSync(join(dir, "broken.json"), "{bad");
    const notices: string[] = [];
    if (history === "report" || history === "both") {
      makeReport(dir, "earlier", 1);
      notices.push(
        `An earlier start of this work saved a report that does not count. It is in the file \`${join(dir, "earlier.json")}\`; the answer of Dispatch lies beside it if there is one. Do not do the work again. Check whether that report is still true. If it is, send it as your own with \`dispatch report\`. If it is not, do only what is missing, and report that.`
      );
    }
    if (history === "wait" || history === "both") {
      makeWait(dir, "waiting", 1);
      notices.push(
        `An earlier start of this work declared a wait. It does not hold for you. It is in the file \`${join(dir, "waiting.json")}\`. Check whether you still have to wait. If you do, declare it again with \`dispatch declare-wait\`.`
      );
    }
    io.fetchImpl = async () => Response.json({ ...VALID_200_BODY, launch: 2, text });
    expect(await runTaskStartCommand(["task", "start"], env(socketPath), io)).toBe(0);
    const prefix = history === "none" ? "" : `${notices.join("\n")}\n\n`;
    expect(stdout.join("")).toBe(prefix + text);
  });
}

test("a successor sees an unanswered report and sends its facts under its own launch", async () => {
  const dir = tempDir();
  const { issue, attempt } = VALID_200_BODY;
  const facts = {
    summary: "Checks passed",
    verdict: "pass",
    body: "Verified the corrected build.",
  };
  let session = SESSION_ID;
  const nextSession = "successor-session";
  const successor = { ...VALID_200_BODY, launch: 2, binding_id: "successor-binding" };
  const { socketPath } = mockLauncherSocket(dir, servers, () => ({
    id: "",
    state: "ok",
    issue,
    role: "implementer",
    session,
    saved: dir,
  }));
  const successorEnv = { ...env(socketPath), DISPATCH_TOKEN: "synthetic-successor-credential" };
  const { io, stdout } = collectIo();
  const requests: Request[] = [];
  io.fetchImpl = async (input, init) => {
    const request = new Request(input, init);
    requests.push(request);
    if (request.method === "GET")
      return Response.json(session === SESSION_ID ? VALID_200_BODY : successor);
    if (session === SESSION_ID)
      return Response.json({ code: "RUN_REPORT_FORBIDDEN" }, { status: 403 });
    return echoKeyResponse(init, '{"receipt":"successor-receipt"}', 200);
  };

  const predecessorEnv = env(socketPath);
  expect(await runTaskStartCommand(["task", "start"], predecessorEnv, io)).toBe(0);
  expect(await runReportCommand(["--body", JSON.stringify(facts)], predecessorEnv, io)).toBe(0);
  expect(requests).toHaveLength(2);
  expect(requests[0]?.method).toBe("GET");
  const predecessor = requests[1];
  const oldKey = predecessor?.headers.get("Idempotency-Key");
  if (!predecessor || !oldKey) throw new Error("the predecessor submitted no saved report");
  const oldReportPath = join(dir, `${oldKey}.json`);
  const original = readFileSync(oldReportPath, "utf8");
  expect(existsSync(join(dir, `${oldKey}.answer.json`))).toBe(false);
  requests.length = 0;
  stdout.length = 0;
  session = nextSession;

  expect(await runTaskStartCommand(["task", "start"], successorEnv, io)).toBe(0);
  const output = stdout.join("");
  expect(output).toContain(`in the file \`${oldReportPath}\``);
  expect(output).toContain("Do not do the work again.");
  expect(output.endsWith(`\n\n${successor.text}`)).toBe(true);

  const savedReport = readSavedRequest(oldReportPath);
  if (savedReport?.kind !== "report")
    throw new Error("the successor cannot read the retained report");
  expect(savedReport.method).toBe(predecessor.method);
  const { summary, verdict, body } = JSON.parse(savedReport.body);
  expect(
    await runReportCommand(["--body", JSON.stringify({ summary, verdict, body })], successorEnv, io)
  ).toBe(0);
  expect(requests.map(({ method, url }) => [method, url])).toEqual([
    ["GET", `http://localhost:9999/api/internal/agents/${session}/task`],
    [savedReport.method, predecessor.url],
  ]);
  const report = requests[1];
  const newKey = report?.headers.get("Idempotency-Key") ?? "";
  expect(newKey).not.toBe("");
  expect(newKey).not.toBe(oldKey);
  expect(report?.headers.get("Authorization")).toBe(`Bearer ${successorEnv.DISPATCH_TOKEN}`);
  expect(await report?.json()).toEqual({
    ...facts,
    launch: 2,
    binding_id: successor.binding_id,
    saved_at: expect.any(String),
  });
  expect(readSavedRequest(join(dir, `${newKey}.json`))).toMatchObject({
    attempt,
    launch: 2,
    binding_id: successor.binding_id,
    session,
  });
  expect(readFileSync(oldReportPath, "utf8")).toBe(original);
  expect(existsSync(join(dir, `${oldKey}.answer.json`))).toBe(false);
});

test("a saved path that cannot be listed stops the task read before the request", async () => {
  const dir = tempDir();
  const saved = join(dir, "file");
  writeFileSync(saved, "existing file");
  const { socketPath } = mockLauncherSocket(dir, servers, () => ({
    id: "",
    state: "ok",
    session: SESSION_ID,
    issue: "INFRA-100",
    role: "implementer",
    saved,
  }));
  const { io, stderr } = collectIo();
  let requests = 0;
  io.fetchImpl = async () => {
    requests++;
    return Response.json(VALID_200_BODY);
  };
  expect(await runTaskStartCommand(["task", "start"], env(socketPath), io)).toBe(1);
  expect(requests).toBe(0);
  expect(stderr.join("")).toContain("cannot list saved reports");
  expect(readFileSync(saved, "utf8")).toBe("existing file");
});

test("a new unreadable sequence after GET cannot hide the task already saved", async () => {
  const dir = tempDir();
  const { socketPath } = sock(dir);
  const { io, stdout, stderr } = collectIo();
  io.fetchImpl = async () => {
    makeReport(dir, "overflow", 1, { number: Number.MAX_SAFE_INTEGER + 1 });
    return Response.json({ ...VALID_200_BODY, launch: 2 });
  };
  expect(await runTaskStartCommand(["task", "start"], env(socketPath), io)).toBe(0);
  expect(readTaskFile(dir)?.state).toBe("started");
  expect(stdout.join("")).toBe(VALID_200_BODY.text);
  expect(stderr.join("")).toContain("cannot read earlier notices");
});

test("a missing task route leaves prior bytes untouched and identifies the HTTP failure", async () => {
  const dir = tempDir();
  const { socketPath } = sock(dir);
  const { io, stderr } = collectIo();
  const file = join(dir, "task.json");
  const original = "prior state without a final newline";
  writeFileSync(file, original);
  io.fetchImpl = async () => new Response("unavailable", { status: 404 });
  expect(await runTaskStartCommand(["task", "start"], env(socketPath), io)).toBe(1);
  expect(readFileSync(file, "utf8")).toBe(original);
  expect(stderr.join("")).toContain("HTTP 404");
  expect(stderr.join("")).not.toContain("no task is ready");
});

test("a lost launcher socket identifies the connection failure", async () => {
  const { io, stderr } = collectIo();
  expect(await runTaskStartCommand(["task", "start"], env(join(tempDir(), "missing")), io)).toBe(1);
  expect(stderr.join("")).toContain("launcher socket");
  expect(stderr.join("")).not.toContain("task.json");
});

for (const started of [false, true]) {
  test(`an unsafe saved number stops the task read and ${started ? "protects the started task" : "records the failure"}`, async () => {
    const dir = tempDir();
    const { socketPath } = sock(dir);
    const { io, stderr, stdout } = collectIo();
    const task = join(dir, "task.json");
    const { read_at, text: _text, ...assigned } = VALID_200_BODY;
    const original = JSON.stringify({
      ...assigned,
      state: "started",
      session: SESSION_ID,
      at: read_at,
    });
    if (started) writeFileSync(task, original);
    makeReport(dir, "overflow", 1, { number: Number.MAX_SAFE_INTEGER + 1 });
    let calls = 0;
    io.fetchImpl = async () => {
      calls++;
      return Response.json(VALID_200_BODY);
    };
    expect(await runTaskStartCommand(["task", "start"], env(socketPath), io)).toBe(1);
    expect(calls).toBe(0);
    expect(stdout.join("")).toBe("");
    if (started) expect(readFileSync(task, "utf8")).toBe(original);
    else {
      const failure = readTaskFile(dir);
      if (failure?.state !== "failed") throw new Error("expected a failure record");
      expect(failure?.session).toBe(SESSION_ID);
      expect(failure?.reason).toContain("number");
      expect(stderr.join("")).toContain(failure?.reason ?? "missing failure");
    }
    expect(stderr.join("")).not.toContain("cannot list");
  });
}
