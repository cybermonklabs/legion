import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { createServer as createUnixServer } from "node:net";
import { join } from "node:path";

import { runDeclareWaitCommand } from "../dispatch-launcher-cli";
import { sendToDispatch } from "../dispatch-launcher-send";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readSavedRequest, saveRequest } from "../dispatch-saved-request";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  createFakeTimers,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  trackServer,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

const TASK_IDENTITY = {
  issue: "INFRA-100",
  task_key: "do-the-thing",
  attempt: "attempt-abc",
  launch: 5,
  binding_id: "bind-xyz",
  team_run: "run-uuid-1",
};

const WAIT_TASK_OVERRIDES = { launch: 5 as const };

describe("declare-wait: not-readable refusal", () => {
  test("launcher not-readable aborts without sending", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "agent") return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
      if (kind === "declare-wait") return { id: "", state: "refused", code: "not-readable" };
      return { id: "", state: "refused", code: "unknown" };
    });
    const { io, stderr } = collectIo();
    let fetchCalled = false;
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: () => {
          fetchCalled = true;
          return Promise.resolve(new Response("", { status: 200 }));
        },
      }
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("could not read the saved wait");
    expect(fetchCalled).toBe(false);
  });
});

describe("declare-wait: silent socket", () => {
  test("5-second silence from launcher still sends to Dispatch", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const socketPathFixed = join(dir, "silent.sock");
    const clock = createFakeTimers();
    const waiting = Promise.withResolvers<void>();
    const silentServer = createUnixServer((conn) => {
      let buffer = "";
      conn.on("data", (chunk) => {
        buffer += chunk.toString();
        const lines = buffer.split("\n");
        buffer = lines.pop() ?? "";
        for (const line of lines) {
          if (line.trim() === "") continue;
          try {
            const request = JSON.parse(line);
            if (request.kind === "declare-wait") return waiting.resolve();
            const answer = {
              id: request.id,
              state: "ok",
              ...AGENT_IDENTITY,
              saved: savedDir,
            };
            conn.write(`${JSON.stringify(answer)}\n`);
          } catch {}
        }
      });
    });
    silentServer.listen(socketPathFixed);
    trackServer(silentServer);

    let fetchCalled = false;
    const { io } = collectIo();
    const sending = runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPathFixed,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: (_url, init) => {
          fetchCalled = true;
          return Promise.resolve(echoKeyResponse(init, "{}", 200));
        },
        timerImpl: clock.timer,
      }
    );
    await waiting.promise;
    clock.advance(4_999);
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(fetchCalled).toBe(false);
    clock.advance(1);
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(fetchCalled).toBe(true);
    const code = await sending;
    expect(code).toBe(0);
  });
});

describe("declare-wait: credential rejection", () => {
  test("saved but not sent when credential cannot be resolved", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );
    expect(code).toBe(0);
    expect(stdout.join("")).toContain('"saved":true');
    expect(stdout.join("")).toContain('"sent":false');
  });
});

describe("declare-wait: required identity fields", () => {
  test("missing task_key returns REFUSED without saving or sending", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, { ...WAIT_TASK_OVERRIDES, task_key: undefined });
    const { socketPath } = mockLauncherSocket(savedDir);
    let fetchCalled = false;
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: () => {
          fetchCalled = true;
          return Promise.resolve(new Response("{}", { status: 200 }));
        },
      }
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("no started task");
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(savedDir).filter(
      (f: string) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("missing team_run returns REFUSED without saving or sending", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, { ...WAIT_TASK_OVERRIDES, team_run: undefined });
    const { socketPath } = mockLauncherSocket(savedDir);
    let fetchCalled = false;
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: () => {
          fetchCalled = true;
          return Promise.resolve(new Response("{}", { status: 200 }));
        },
      }
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("no started task");
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(savedDir).filter(
      (f: string) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("empty task_key returns REFUSED without saving or sending", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, { ...WAIT_TASK_OVERRIDES, task_key: "" });
    const { socketPath } = mockLauncherSocket(savedDir);
    let fetchCalled = false;
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: () => {
          fetchCalled = true;
          return Promise.resolve(new Response("{}", { status: 200 }));
        },
      }
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("no started task");
    expect(fetchCalled).toBe(false);
  });
});

describe("declare-wait: version refusal does not send", () => {
  test("version refusal from launcher does not send to Dispatch", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir, (kind) => {
      if (kind === "agent") return { id: "", state: "ok", ...AGENT_IDENTITY, saved: savedDir };
      if (kind === "declare-wait")
        return {
          id: "",
          state: "refused",
          code: "version",
          supported: [1],
        };
      return { id: "", state: "refused", code: "unknown" };
    });
    let fetchCalled = false;
    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: () => {
          fetchCalled = true;
          return Promise.resolve(new Response("{}", { status: 200 }));
        },
      }
    );
    expect(fetchCalled).toBe(false);
    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    expect(output.saved).toBe(true);
    expect(output.sent).toBe(false);
    expect(stderr.join("")).toContain("launcher will send it");
  });
});

describe("declare-wait: body bytes preserved", () => {
  test("saved body matches sent body exactly", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir);
    let sentBody: string | undefined;
    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--waiting-on", "CI merge", "--wake-at", "2027-01-01T00:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async (_url, init) => {
          sentBody = typeof init?.body === "string" ? init.body : undefined;
          return echoKeyResponse(init, "{}", 200);
        },
      }
    );
    expect(code).toBe(0);
    const savedFiles = readdirSync(savedDir).filter(
      (f: string) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
    const savedRequest = readSavedRequest(join(savedDir, savedFiles[0]!));
    if (sentBody === undefined) throw new Error("sentBody was not captured");
    expect(savedRequest.body).toBe(sentBody);
  });
});

describe("declare-wait: own_job in task_wait body and on disk", () => {
  test("own_job: true appears in both saved file and Dispatch body", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir);
    let sentBody: string | undefined;
    let sentKey: string | undefined;
    const { io } = collectIo();
    await runDeclareWaitCommand(
      ["--waiting-on", "build", "--wake-at", "2027-01-01T00:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async (_url, init) => {
          sentBody = typeof init?.body === "string" ? init.body : undefined;
          const h = new Headers(init?.headers as HeadersInit);
          sentKey = h.get("Idempotency-Key") ?? undefined;
          return echoKeyResponse(init, "{}", 200);
        },
      }
    );
    const savedFiles = readdirSync(savedDir).filter(
      (f: string) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    const savedRequest = readSavedRequest(join(savedDir, savedFiles[0]!));
    expect(savedRequest).toMatchObject({ kind: "wait", own_job: true });
    expect(sentBody).toBeDefined();
    expect(sentBody).toBe(savedRequest.body);
    expect(sentKey).toBe(savedRequest.key);
    const sentParsed = JSON.parse(sentBody!);
    expect(sentParsed.task_wait.own_job).toBe(true);
  });

  test("own_job: false appears in both saved file and Dispatch body", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir);
    let sentBody: string | undefined;
    let sentKey: string | undefined;
    const { io } = collectIo();
    await runDeclareWaitCommand(
      ["--waiting-on", "review", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async (_url, init) => {
          sentBody = typeof init?.body === "string" ? init.body : undefined;
          const h = new Headers(init?.headers as HeadersInit);
          sentKey = h.get("Idempotency-Key") ?? undefined;
          return echoKeyResponse(init, "{}", 200);
        },
      }
    );
    const savedFiles = readdirSync(savedDir).filter(
      (f: string) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    const savedRequest = readSavedRequest(join(savedDir, savedFiles[0]!));
    expect(savedRequest).toMatchObject({ kind: "wait", own_job: false });
    expect(sentBody).toBeDefined();
    expect(sentBody).toBe(savedRequest.body);
    expect(sentKey).toBe(savedRequest.key);
    const sentParsed = JSON.parse(sentBody!);
    expect(sentParsed.task_wait.own_job).toBe(false);
  });

  test("old envelope with own_job: true replays saved body unchanged at the internal address", async () => {
    const dir = tempDir();
    const oldBody =
      '{ "task_wait" :  { "task_key" : "do-the-thing" , "attempt" : "attempt-abc" , "launch" : 1 , "session" : "test-session-1" , "team_run" : "run-uuid-1" , "binding_id" : "bind-xyz" , "waiting_on" : "old-request" , "wake_at" : "2027-01-01T00:00:00Z" } }';
    expect(JSON.stringify(JSON.parse(oldBody))).not.toBe(oldBody);

    saveRequest(dir, {
      key: "old-true-key",
      kind: "wait",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/workflow/waits/old-true-key",
      body: oldBody,
      own_job: true,
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-01T00:00:00.000Z",
    });

    const read = readSavedRequest(join(dir, "old-true-key.json"));
    expect(read.body).toBe(oldBody);
    expect(read).toMatchObject({ kind: "wait", own_job: true });
    const parsed = JSON.parse(read.body);
    expect(parsed.task_wait.own_job).toBeUndefined();

    let emittedTo: string | undefined;
    let emittedBody: string | undefined;
    let emittedKey: string | undefined;
    const outcome = await sendToDispatch({
      method: read.method,
      path: read.path,
      key: read.key,
      body: read.body,
      savedDir: dir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({ Authorization: "Bearer test" }),
            secret: () => "",
          },
        },
      }),
      fetchImpl: async (url, init) => {
        emittedTo = `${init?.method} ${url}`;
        emittedBody = typeof init?.body === "string" ? init.body : undefined;
        const h = new Headers(init?.headers as HeadersInit);
        emittedKey = h.get("Idempotency-Key") ?? undefined;
        return echoKeyResponse(init, "{}", 200);
      },
    });
    expect(emittedTo).toBe(
      "PUT http://localhost:1/api/internal/issues/INFRA-100/waits/old-true-key"
    );
    expect(emittedBody).toBe(oldBody);
    expect(emittedKey).toBe(read.key);
    expect(outcome.kind).toBe("final");
  });

  test("old envelope with own_job: false replays saved body unchanged at the internal address", async () => {
    const dir = tempDir();
    const oldBody =
      '{ "task_wait" :  { "task_key" : "do-the-thing" , "attempt" : "attempt-abc" , "launch" : 1 , "session" : "test-session-1" , "team_run" : "run-uuid-1" , "binding_id" : "bind-xyz" , "waiting_on" : "external-review" , "wake_at" : "2027-01-01T00:00:00Z" } }';
    expect(JSON.stringify(JSON.parse(oldBody))).not.toBe(oldBody);

    saveRequest(dir, {
      key: "old-false-key",
      kind: "wait",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/workflow/waits/old-false-key",
      body: oldBody,
      own_job: false,
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-01T00:00:00.000Z",
    });

    const read = readSavedRequest(join(dir, "old-false-key.json"));
    expect(read.body).toBe(oldBody);
    expect(read).toMatchObject({ kind: "wait", own_job: false });
    const parsed = JSON.parse(read.body);
    expect(parsed.task_wait.own_job).toBeUndefined();

    let emittedTo: string | undefined;
    let emittedBody: string | undefined;
    let emittedKey: string | undefined;
    const outcome = await sendToDispatch({
      method: read.method,
      path: read.path,
      key: read.key,
      body: read.body,
      savedDir: dir,
      config: async () => ({
        config: {
          enabled: true as const,
          url: "http://localhost:1",
          credential: {
            scheme: "Bearer" as const,
            headers: async () => ({ Authorization: "Bearer test" }),
            secret: () => "",
          },
        },
      }),
      fetchImpl: async (url, init) => {
        emittedTo = `${init?.method} ${url}`;
        emittedBody = typeof init?.body === "string" ? init.body : undefined;
        const h = new Headers(init?.headers as HeadersInit);
        emittedKey = h.get("Idempotency-Key") ?? undefined;
        return echoKeyResponse(init, "{}", 200);
      },
    });
    expect(emittedTo).toBe(
      "PUT http://localhost:1/api/internal/issues/INFRA-100/waits/old-false-key"
    );
    expect(emittedBody).toBe(oldBody);
    expect(emittedKey).toBe(read.key);
    expect(outcome.kind).toBe("final");
  });
});

describe("declare-wait: identity fields in task_wait body", () => {
  test("task_key and team_run from identity appear in task_wait body", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeStartedTask(savedDir, WAIT_TASK_OVERRIDES);
    const { socketPath } = mockLauncherSocket(savedDir);
    let sentBody: string | undefined;
    const { io } = collectIo();
    await runDeclareWaitCommand(
      ["--waiting-on", "tests", "--wake-at", "2027-01-01T00:00:00Z", "--no-own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async (_url, init) => {
          sentBody = typeof init?.body === "string" ? init.body : undefined;
          return echoKeyResponse(init, "{}", 200);
        },
      }
    );
    expect(sentBody).toBeDefined();
    const parsed = JSON.parse(sentBody!);
    expect(parsed.task_wait.task_key).toBe("do-the-thing");
    expect(parsed.task_wait.team_run).toBe("run-uuid-1");
    expect(parsed.task_wait.attempt).toBe("attempt-abc");
    expect(parsed.task_wait.session).toBe("test-session-1");
    expect(parsed.task_wait.binding_id).toBe("bind-xyz");
    expect(parsed.task_wait.waiting_on).toBe("tests");
    expect(parsed.task_wait.own_job).toBe(false);
  });
});

describe("task start: saved report and saved wait notices", () => {
  function taskFetch(text: string, readAt: string) {
    return async (_url: string | URL | Request, _init?: RequestInit): Promise<Response> => {
      return new Response(JSON.stringify({ ...TASK_IDENTITY, text, read_at: readAt }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    };
  }

  function writeSavedReport(savedDir: string, key: string, launch: number) {
    const report = {
      v: 1,
      key,
      kind: "report",
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/attempt-abc/reports",
      body: "{}",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch,
      binding_id: "bind-old",
      session: "old-session",
      saved_at: "2026-12-28T10:00:00Z",
    };
    writeFileSync(join(savedDir, `${key}.json`), JSON.stringify(report));
  }

  function writeSavedWait(savedDir: string, key: string, launch: number) {
    const wait = {
      v: 1,
      key,
      kind: "wait",
      method: "PUT",
      path: "/api/internal/issues/INFRA-100/waits/" + key,
      body: JSON.stringify({
        task_wait: {
          waiting_on: "review",
          wake_at: "2027-01-01T00:00:00Z",
          own_job: false,
        },
      }),
      own_job: false,
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch,
      binding_id: "bind-old",
      session: "old-session",
      saved_at: "2026-12-28T10:00:00Z",
    };
    writeFileSync(join(savedDir, `${key}.json`), JSON.stringify(wait));
  }

  test("both saved report and saved wait: notices appear before task text on stdout", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeSavedReport(savedDir, "old-report", 2);
    writeSavedWait(savedDir, "old-wait", 2);

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: taskFetch("Build the widget.", "2027-01-01T00:00:00Z"),
      }
    );
    expect(code).toBe(0);

    expect(stderr).toEqual([]);
    const errText = stdout.join("");
    expect(errText).toContain("An earlier start of this work declared a wait.");
    expect(errText).toContain("It does not hold for you.");
    expect(errText).toContain("declare it again with `dispatch declare-wait`.");
    expect(errText).toContain("An earlier start of this work saved a report that does not count.");
    expect(errText).toContain("send it as your own with `dispatch report`.");

    const output = stdout.join("");
    expect(output.indexOf("saved a report")).toBeLessThan(output.indexOf("declared a wait"));
    expect(output.endsWith("\nBuild the widget.")).toBe(true);
  });

  test("only saved wait: wait notice before task text, no report notice", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeSavedWait(savedDir, "old-wait", 2);

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: taskFetch("Fix the bug.", "2027-01-01T00:00:00Z"),
      }
    );
    expect(code).toBe(0);
    expect(stderr).toEqual([]);
    const errText = stdout.join("");
    expect(errText).toContain("declared a wait");
    expect(stdout.join("")).toContain("Fix the bug.");
    expect(errText).not.toContain("saved a report");
  });

  test("only saved report: report notice before task text, no wait notice", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeSavedReport(savedDir, "old-report", 2);

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: taskFetch("Write the tests.", "2027-01-01T00:00:00Z"),
      }
    );
    expect(code).toBe(0);
    expect(stderr).toEqual([]);
    const errText = stdout.join("");
    expect(errText).toContain("saved a report that does not count");
    expect(stdout.join("")).toContain("Write the tests.");
    expect(errText).not.toContain("declared a wait");
  });

  test("no saved requests: task text alone on stdout", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: taskFetch("Read the spec.", "2027-01-01T00:00:00Z"),
      }
    );
    expect(code).toBe(0);
    const output = stdout.join("");
    expect(output).toBe("Read the spec.");
    expect(stderr.join("")).not.toContain("declared a wait");
    expect(stderr.join("")).not.toContain("saved a report");
  });

  test("404 refusal: no saved-request notices shown", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeSavedReport(savedDir, "old-report", 2);
    writeSavedWait(savedDir, "old-wait", 2);

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async () =>
          new Response(
            JSON.stringify({
              code: "NO_TASK_READY",
              error: "no task ready",
            }),
            {
              status: 404,
              headers: { "Content-Type": "application/json" },
            }
          ),
      }
    );
    expect(code).not.toBe(0);
    const allStderr = stderr.join("");
    expect(allStderr).toContain("no task is ready");
    expect(stdout.join("")).not.toContain("saved a report");
    expect(stdout.join("")).not.toContain("declared a wait");
    expect(allStderr).not.toContain("saved a report");
    expect(allStderr).not.toContain("declared a wait");
  });

  test("403 refusal: no saved-request notices shown", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    writeSavedReport(savedDir, "old-report", 2);
    writeSavedWait(savedDir, "old-wait", 2);

    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stdout, stderr } = collectIo();
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      {
        ...io,
        fetchImpl: async () =>
          new Response(
            JSON.stringify({
              code: "RUN_REPORT_FORBIDDEN",
              error: "wrong login",
            }),
            {
              status: 403,
              headers: { "Content-Type": "application/json" },
            }
          ),
      }
    );
    expect(code).not.toBe(0);
    const allStderr = stderr.join("");
    expect(allStderr).toContain("login refused");
    expect(stdout.join("")).not.toContain("saved a report");
    expect(stdout.join("")).not.toContain("declared a wait");
    expect(allStderr).not.toContain("saved a report");
    expect(allStderr).not.toContain("declared a wait");
  });
});

describe("task start: no task ready", () => {
  test("404 tells agent no task is ready", async () => {
    const dir = tempDir();
    const savedDir = join(dir, "saved");
    mkdirSync(savedDir, { recursive: true });
    const { socketPath } = mockLauncherSocket(savedDir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "NO_TASK_READY",
          error: "no task ready",
        }),
        { status: 404 }
      );
    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("no task is ready");
  });
});
