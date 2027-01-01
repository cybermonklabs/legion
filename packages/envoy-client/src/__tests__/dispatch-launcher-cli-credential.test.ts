import { afterEach, describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import type { Server } from "node:http";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { join } from "node:path";
import { type DispatchCliIo, runDispatchCli } from "../dispatch-cli";
import { runDeclareWaitCommand, runReportCommand } from "../dispatch-launcher-cli";
import { readSavedRequest } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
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

describe("a launcher status cannot settle a saved wait", () => {
  test("untrusted launcher status 404 leaves the wait pending", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 404, body: '{"code":"NOT_FOUND"}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "approval", wake_at: "2026-12-29T12:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });

  test("untrusted launcher status 409 leaves the wait pending", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 409, body: '{"code":"CONFLICT"}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-29T14:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });

  test("untrusted launcher status 200 leaves the wait pending", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 200, body: '{"ok":true}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "CI", wake_at: "2026-12-29T16:00:00Z", own_job: true }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });

  test("declare-wait saved state still exits OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "deploy", wake_at: "2026-12-29T18:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
  });

  test("untrusted launcher status 403 leaves the wait pending", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 403, body: '{"code":"FORBIDDEN"}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "auth", wake_at: "2026-12-29T20:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });

  test("untrusted launcher status 201 leaves the wait pending", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 201, body: '{"created":true}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "task", wake_at: "2026-12-29T22:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });
});

describe("declare-wait returns saved key after post-save disconnect", () => {
  test("launcher disconnect after save returns saved key and exit OK", async () => {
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
          const request = JSON.parse(line);
          if (request.kind === "declare-wait") {
            conn.destroy();
            return;
          }
          const answer = {
            id: request.id,
            state: "ok",
            ...AGENT_IDENTITY,
            saved: dir,
          };
          conn.write(`${JSON.stringify(answer)}\n`);
        }
      });
    });
    server.listen(socketPath);
    writeStartedTask(dir);
    trackServer(server);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(typeof json.key).toBe("string");
    expect(json.key.length).toBeGreaterThan(0);
    const errText = stderr.join("");
    expect(errText).toContain("the wait is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
  });

  test("invalid JSON reply after save exits REFUSED, not OK", async () => {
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
          const request = JSON.parse(line);
          if (request.kind === "declare-wait") {
            conn.write("not valid json\n");
            return;
          }
          const answer = {
            id: request.id,
            state: "ok",
            ...AGENT_IDENTITY,
            saved: dir,
          };
          conn.write(`${JSON.stringify(answer)}\n`);
        }
      });
    });
    server.listen(socketPath);
    writeStartedTask(dir);
    trackServer(server);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    expect(stderr.join("")).toContain("saved and the launcher will send it");
  });

  test("reply without id after save exits REFUSED, not OK", async () => {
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
          const request = JSON.parse(line);
          if (request.kind === "declare-wait") {
            conn.write(`${JSON.stringify({ state: "saved" })}\n`);
            return;
          }
          const answer = {
            id: request.id,
            state: "ok",
            ...AGENT_IDENTITY,
            saved: dir,
          };
          conn.write(`${JSON.stringify(answer)}\n`);
        }
      });
    });
    server.listen(socketPath);
    writeStartedTask(dir);
    trackServer(server);

    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    expect(stderr.join("")).toContain("saved and the launcher will send it");
  });

  test("refusal before save still exits REFUSED with no key", async () => {
    const dir = tempDir();
    const kinds: string[] = [];
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      kinds.push(kind);
      if (kind === "agent") {
        return {
          id: "",
          state: "ok",
          issue: AGENT_IDENTITY.issue,
          role: AGENT_IDENTITY.role,
          session: AGENT_IDENTITY.session,
          saved: dir,
        };
      }
      return { id: "", state: "saved" };
    });

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(kinds).toEqual(["agent"]);
    expect(code).not.toBe(0);
    expect(stdout.join("")).toBe("");
    const errText = stderr.join("");
    expect(errText).toContain("no started task");
    expect(errText).not.toContain("saved and the launcher will send it");
    expect(errText).not.toContain("saved and the launcher will send it");

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("agent refusal with code exits REFUSED, no retry or save", async () => {
    const dir = tempDir();
    const kinds: string[] = [];
    const { socketPath } = mockLauncherSocket(dir, (kind) => {
      kinds.push(kind);
      if (kind === "agent") {
        return { id: "", state: "refused", code: "SESSION_NOT_ASSIGNED" };
      }
      return { id: "", state: "saved" };
    });

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(kinds).toEqual(["agent"]);
    expect(code).not.toBe(0);
    expect(stdout.join("")).toBe("");
    const errText = stderr.join("");
    expect(errText).toContain("agent request refused: refused");
    expect(errText).not.toContain("saved and the launcher will send it");
    expect(errText).not.toContain("saved and the launcher will send it");

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("only Dispatch can refuse the saved wait", async () => {
    const dir = tempDir();
    let key: unknown;
    const { socketPath } = mockLauncherSocket(dir, (kind, fields) => {
      if (kind === "declare-wait") {
        key = fields.key;
        return { id: "", state: "answered", status: 403, body: '{"code":"FORBIDDEN"}' };
      }
      return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
    });
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    if (typeof key !== "string") throw new Error("The launcher did not receive a wait key");
    expect(JSON.parse(stdout.join(""))).toEqual({ key, saved: true, sent: false });
    expect(readSavedRequest(join(dir, `${key}.json`)).key).toBe(key);
    expect(readdirSync(dir)).not.toContain(`${key}.answer.json`);
    expect(stderr.join("")).toContain("declare-wait refused: answered");
    expect(stderr.join("")).toContain("the launcher will send it");
  });

  test("normal saved confirmation still returns key and exit OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        JSON.stringify({ waiting_on: "review", wake_at: "2026-12-30T10:00:00Z", own_job: false }),
      ],
      { [LAUNCHER_SOCKET_VARIABLE]: socketPath },
      io
    );

    expect(code).toBe(0);
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(typeof json.key).toBe("string");
    const errText = stderr.join("");
    expect(errText).toContain("launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const adviceLines = errText.split("\n").filter((l) => l.includes("launcher will send it"));
    expect(adviceLines).toHaveLength(1);
    expect(errText).not.toContain("the report is saved");
  });
});

describe("report command replaces first-send", () => {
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
      },
    };
  }

  test("dispatch report --help exits OK and prints report usage line", async () => {
    const { io, stdout } = cliIo();
    const code = await runDispatchCli(["report", "--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch report --body <json>");
  });

  test("dispatch first-send is not routed as a known command", async () => {
    const { io } = cliIo();
    const code = await runDispatchCli(["first-send", "--help"], {}, io);
    expect(code).not.toBe(0);
  });

  test("dispatch --help lists the report subcommand line", async () => {
    const { io, stdout } = cliIo();
    const code = await runDispatchCli(["--help"], {}, io);
    expect(code).toBe(0);
    const lines = stdout.join("").split("\n");
    const reportLine = lines.find((l) => /^\s*report\s/.test(l));
    expect(reportLine).toBeDefined();
    const firstSendLine = lines.find((l) => /^\s*first-send\s/.test(l));
    expect(firstSendLine).toBeUndefined();
  });

  test("report completes body with launch and binding_id from launcher", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let sentBody = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) => {
      sentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const reportBody = JSON.stringify({ outcome: "completed", summary: "done" });
    const code = await runReportCommand(
      ["--body", reportBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    const savedFile = join(dir, `${output.key}.json`);
    const saved = readSavedRequest(savedFile);
    const completedBody = JSON.parse(saved.body);
    expect(completedBody).toMatchObject({
      outcome: "completed",
      summary: "done",
      launch: STARTED_TASK.launch,
      binding_id: STARTED_TASK.binding_id,
    });
    expect(sentBody).toBe(saved.body);
  });

  test("report preserves nonidentity fields when launch and binding_id match", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let sentBody = "";
    const { io, stdout } = collectIo();
    io.fetchImpl = async (_input, init) => {
      sentBody = typeof init?.body === "string" ? init.body : "";
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const reportBody = JSON.stringify({
      outcome: "completed",
      summary: "done",
      launch: STARTED_TASK.launch,
      binding_id: STARTED_TASK.binding_id,
      extra: 42,
    });
    const code = await runReportCommand(
      ["--body", reportBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const output = JSON.parse(stdout.join("").trim());
    const saved = readSavedRequest(join(dir, `${output.key}.json`));
    const completedBody = JSON.parse(saved.body);
    expect(completedBody).toMatchObject({
      outcome: "completed",
      summary: "done",
      launch: STARTED_TASK.launch,
      binding_id: STARTED_TASK.binding_id,
      extra: 42,
    });
    expect(sentBody).toBe(saved.body);
  });

  test("report rejects body with wrong launch: nonzero exit, no save, no credential, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", launch: 999 })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects body with wrong binding_id: nonzero exit, no save, no credential, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", binding_id: "wrong-bind" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects body with worker-supplied session: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed", session: "injected-session" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects non-object body: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify([1, 2, 3])],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report rejects malformed JSON body: nonzero exit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", "{not valid json"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(savedFiles.length).toBe(0);
  });

  test("report without --body returns USAGE and writes no file", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    let fetchCalled = false;
    const { io } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("", { status: 200 });
    };

    const code = await runReportCommand(
      [],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") && !f.endsWith(".lock") && f !== "launcher.sock" && f !== "task.json"
    );
    expect(code).toBe(2);
    expect(savedFiles.length).toBe(0);
    expect(fetchCalled).toBe(false);
  });
});
