import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import type { Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { buildQueryString } from "../dispatch-launcher-task-start";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readTaskFile, writeTaskFile } from "../dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import {
  collectIo,
  mockLauncherSocket,
  parsedQuery,
  SESSION_ID,
  VALID_200_BODY,
} from "./task-start-test-support";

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
  const dir = mkdtempSync(join(tmpdir(), "task-start-test-"));
  dirs.push(dir);
  return dir;
}

function socket(dir: string) {
  return mockLauncherSocket(dir, servers);
}

describe("dispatch task start: query string", () => {
  test("no pending launches produces no query string", () => {
    expect(buildQueryString([])).toBe("");
  });

  test("one pending launch produces one reported parameter", () => {
    const qs = buildQueryString([{ attempt: "attempt-abc", launch: 1 }]);
    const params = new URLSearchParams(qs.slice(1));
    const values = params.getAll("reported");
    expect(values).toEqual(["attempt-abc:1"]);
  });

  test("two pending launches produce two reported parameters", () => {
    const qs = buildQueryString([
      { attempt: "attempt-abc", launch: 1 },
      { attempt: "attempt-xyz", launch: 3 },
    ]);
    const params = new URLSearchParams(qs.slice(1));
    const values = params.getAll("reported");
    expect(values).toHaveLength(2);
    expect(values).toContain("attempt-abc:1");
    expect(values).toContain("attempt-xyz:3");
  });
});

describe("dispatch task start: 200 through real command", () => {
  test("session present in 200 body does not cause rejection", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ ...VALID_200_BODY, session: SESSION_ID }), { status: 200 });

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
    expect(stdout.join("")).toContain(VALID_200_BODY.text);
    const task = readTaskFile(dir);
    expect(task).toBeDefined();
    expect(task!.state).toBe("started");
    expect(task!.session).toBe(SESSION_ID);
  });

  test("200 without session in body succeeds, session from launcher", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify(VALID_200_BODY), { status: 200 });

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
    const task = readTaskFile(dir);
    expect(task).toBeDefined();
    expect(task!.state).toBe("started");
    expect(task!.session).toBe(SESSION_ID);
    expect(task!.issue).toBe("INFRA-100");
    expect(task!.attempt).toBe("attempt-abc");
    expect(task!.launch).toBe(1);
  });

  test("fractional launch rejected", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ ...VALID_200_BODY, launch: 1.5 }), { status: 200 });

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
    expect(stderr.join("")).toContain("invalid launch");
  });

  test("a date without a time cannot start a task", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...VALID_200_BODY, read_at: VALID_200_BODY.read_at.split("T")[0] }),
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

    expect(code).not.toBe(0);
    expect(readTaskFile(dir)?.state).toBe("failed");
    expect(stderr.join("")).toContain("invalid read_at");
  });

  test("repeat read returns same read_at", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io: io1 } = collectIo();
    io1.fetchImpl = async () => new Response(JSON.stringify(VALID_200_BODY), { status: 200 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io1
    );
    const task1 = readTaskFile(dir);

    const { io: io2 } = collectIo();
    io2.fetchImpl = async () => new Response(JSON.stringify(VALID_200_BODY), { status: 200 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io2
    );
    const task2 = readTaskFile(dir);

    expect(task1!.at).toBe(task2!.at);
  });

  test("credential not in task.json or stderr", async () => {
    const secret = "xdp_secret_tok_99";
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify(VALID_200_BODY), { status: 200 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secret,
      },
      io
    );

    const taskFileContent = readFileSync(join(dir, "task.json"), "utf8");
    expect(taskFileContent).not.toContain(secret);
    expect(stderr.join("")).not.toContain(secret);
  });

  test.each([["acceptance"], [undefined]])("task.json has the role %p of Dispatch's answer", async (role) => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ ...VALID_200_BODY, role }), { status: 200 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(readTaskFile(dir)).toMatchObject({ state: "started", attempt: VALID_200_BODY.attempt });
    expect(JSON.parse(readFileSync(join(dir, "task.json"), "utf8")).role).toBe(role);
  });

  test("sends GET with reported query for pending same-session reports", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const reportKey = "report-key-1";
    writeFileSync(
      join(dir, `${reportKey}.json`),
      JSON.stringify({
        v: 1,
        key: reportKey,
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

    let capturedUrl: string | undefined;
    const { io } = collectIo();
    io.fetchImpl = async (url) => {
      capturedUrl = typeof url === "string" ? url : url.toString();
      return new Response(JSON.stringify(VALID_200_BODY), { status: 200 });
    };

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(capturedUrl).toBeDefined();
    const params = parsedQuery(capturedUrl!);
    expect(params.getAll("reported")).toEqual(["attempt-abc:1"]);
  });

  test("does not include different-session report in pending", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeFileSync(
      join(dir, "report-key-foreign.json"),
      JSON.stringify({
        v: 1,
        key: "report-key-foreign",
        kind: "report",
        method: "PUT",
        path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
        body: "{}",
        issue: "INFRA-100",
        attempt: "attempt-abc",
        launch: 1,
        binding_id: "bind-xyz",
        session: "other-session",
        saved_at: "2027-01-01T00:00:00.000Z",
      }) + "\n"
    );

    let capturedUrl: string | undefined;
    const { io } = collectIo();
    io.fetchImpl = async (url) => {
      capturedUrl = typeof url === "string" ? url : url.toString();
      return new Response(JSON.stringify(VALID_200_BODY), { status: 200 });
    };

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(capturedUrl).toBeDefined();
    expect(parsedQuery(capturedUrl!).getAll("reported")).toEqual([]);
  });
});

describe("dispatch task start: error responses through real command", () => {
  test("404 tells agent to end the turn, preserves started state", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      task_key: VALID_200_BODY.task_key,
      team_run: VALID_200_BODY.team_run,
      binding_id: VALID_200_BODY.binding_id,
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY" }), { status: 404 });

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
    expect(stderr.join("")).toContain("no task is ready");
    const task = readTaskFile(dir);
    expect(task!.state).toBe("started");
  });

  test("403 returns refused", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ error: "session not authorized", code: "FORBIDDEN" }), {
        status: 403,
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

    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("login refused");
  });

  test("unrelated conflict preserves matching started task", async () => {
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
    expect(task!.state).toBe("started");
    expect(task!.attempt).toBe("attempt-abc");
    expect(task!.launch).toBe(1);
  });

  test("409 non-matching does not overwrite successor", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      task_key: "do-the-thing",
      attempt: "attempt-abc",
      launch: 2,
      team_run: VALID_200_BODY.team_run,
      binding_id: VALID_200_BODY.binding_id,
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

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
    expect(task!.state).toBe("started");
    expect(task!.launch).toBe(2);
  });

  test("401 stops at once without retry", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    let callCount = 0;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      return new Response(JSON.stringify({ error: "denied" }), {
        status: 401,
      });
    };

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
    expect(callCount).toBe(1);
    expect(stderr.join("")).toContain("login refused");
    expect(stderr.join("")).not.toContain("denied");
  });

  test("other 4xx ends immediately without retry", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    let callCount = 0;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      return new Response(JSON.stringify({ error: "bad request" }), {
        status: 400,
      });
    };

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(callCount).toBe(1);
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("request refused");
  });

  test("ordinary failure preserves started state", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      task_key: VALID_200_BODY.task_key,
      team_run: VALID_200_BODY.team_run,
      binding_id: VALID_200_BODY.binding_id,
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ error: "bad" }), { status: 400 });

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
  });

  test("failure without started state writes failed", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify({ error: "bad" }), { status: 400 });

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

  test("503 then 200 succeeds", async () => {
    let callCount = 0;
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => {
      callCount++;
      if (callCount === 1) {
        return new Response("unavailable", { status: 503 });
      }
      return new Response(JSON.stringify(VALID_200_BODY), { status: 200 });
    };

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
    expect(callCount).toBe(2);
    expect(stdout.join("")).toContain(VALID_200_BODY.text);
  });
});

describe("dispatch task start: 404 file preservation", () => {
  test("404 without started state does not write task.json", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY" }), { status: 404 });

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
    expect(task).toBeUndefined();
  });

  test("404 with corrupt task.json preserves file bytes exactly", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const corruptContent = "{invalid\n";
    writeFileSync(join(dir, "task.json"), corruptContent);

    const { io } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ code: "NO_TASK_READY" }), { status: 404 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const content = readFileSync(join(dir, "task.json"), "utf8");
    expect(content).toBe(corruptContent);
  });
});

describe("dispatch task start: args and help", () => {
  test("--help prints help and exits 0", async () => {
    const { io, stdout } = collectIo();

    const code = await runTaskStartCommand(["task", "start", "--help"], {}, io);

    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch task start");
  });

  test("unknown flag rejected", async () => {
    const { io, stderr } = collectIo();

    const code = await runTaskStartCommand(["task", "start", "--verbose"], {}, io);

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("unknown argument");
  });

  test("wrong task verb rejected", async () => {
    const { io, stderr } = collectIo();

    const code = await runTaskStartCommand(["task", "stop"], {}, io);

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("expected exactly");
  });

  test("missing args rejected", async () => {
    const { io } = collectIo();

    const code = await runTaskStartCommand(["task"], {}, io);

    expect(code).toBe(2);
  });
});

describe("dispatch task start: earlier notices", () => {
  test("earlier report from prior launch shown with path", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const reportKey = "earlier-report";
    writeFileSync(
      join(dir, `${reportKey}.json`),
      JSON.stringify({
        v: 1,
        key: reportKey,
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

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ ...VALID_200_BODY, launch: 2 }), { status: 200 });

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
    expect(stderr).toEqual([]);
    const output = stdout.join("");
    expect(output.endsWith("\n" + VALID_200_BODY.text)).toBe(true);
    expect(output).toContain("saved a report that does not count");
    expect(output).toContain(reportKey);
  });

  test("earlier wait from prior launch shown with path", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const waitKey = "earlier-wait";
    writeFileSync(
      join(dir, `${waitKey}.json`),
      JSON.stringify({
        v: 1,
        key: waitKey,
        kind: "wait",
        method: "PUT",
        path: "/api/v2/issues/INFRA-100/workflow/waits/" + waitKey,
        body: "{}",
        own_job: false,
        issue: "INFRA-100",
        attempt: "attempt-abc",
        launch: 1,
        binding_id: "bind-xyz",
        session: SESSION_ID,
        saved_at: "2027-01-01T00:00:00.000Z",
      }) + "\n"
    );

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(JSON.stringify({ ...VALID_200_BODY, launch: 2 }), { status: 200 });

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
    expect(stderr).toEqual([]);
    const output = stdout.join("");
    expect(output.endsWith("\n" + VALID_200_BODY.text)).toBe(true);
    expect(output).toContain("declared a wait");
    expect(output).toContain(waitKey);
  });

  test("refusal does not show earlier report path", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    const reportKey = "earlier-report-2";
    writeFileSync(
      join(dir, `${reportKey}.json`),
      JSON.stringify({
        v: 1,
        key: reportKey,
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

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("{}", { status: 404 });

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(stderr.join("")).not.toContain(reportKey);
  });
});

describe("dispatch task start: task.json excluded from scans", () => {
  test("task.json not listed as pending request", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "started",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      task_key: VALID_200_BODY.task_key,
      team_run: VALID_200_BODY.team_run,
      binding_id: VALID_200_BODY.binding_id,
      session: SESSION_ID,
      at: "2027-01-01T00:00:00.000Z",
    });

    let capturedUrl: string | undefined;
    const { io } = collectIo();
    io.fetchImpl = async (url) => {
      capturedUrl = typeof url === "string" ? url : url.toString();
      return new Response(JSON.stringify(VALID_200_BODY), { status: 200 });
    };

    await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(capturedUrl).toBeDefined();
    expect(parsedQuery(capturedUrl!).getAll("reported")).toEqual([]);
  });
});

describe("dispatch task start: 409 nonstarted and malformed state", () => {
  test("409 with no task.json writes failed without launcher inference", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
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
    expect(task!.issue).toBeUndefined();
    expect(task!.attempt).toBeUndefined();
    expect(task!.launch).toBeUndefined();
  });

  test("409 with failed task.json overwrites with failed", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeTaskFile(dir, {
      state: "failed",
      reason: "previous failure",
      session: SESSION_ID,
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
    if (task?.state !== "failed") throw new Error("expected the saved failure");
    expect(task.reason).not.toBe("previous failure");
  });

  test("corrupt task.json is treated as absent on 409", async () => {
    const dir = tempDir();
    const { socketPath } = socket(dir);
    writeFileSync(join(dir, "task.json"), "NOT JSON\n");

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
    expect(task).toBeDefined();
    expect(task!.state).toBe("failed");
    expect(task!.issue).toBeUndefined();
    expect(task!.attempt).toBeUndefined();
  });
});
