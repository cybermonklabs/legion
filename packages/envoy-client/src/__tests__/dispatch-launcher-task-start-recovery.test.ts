import { afterEach, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { readTaskFile, saveRequest } from "../dispatch-saved-request";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";
import { VALID_200_BODY } from "./task-start-test-support";

afterEach(cleanupAll);

function taskFixture() {
  const dir = tempDir();
  const { socketPath } = mockLauncherSocket(dir);
  const { io, stdout, stderr } = collectIo();
  const env = {
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: "http://localhost:1",
    DISPATCH_TOKEN: "fixture-login",
  };
  const run = () => runTaskStartCommand(["task", "start"], env, io);
  return { dir, io, stdout, stderr, env, run };
}

test("an interrupted task retries the same read with each pending launch once", async () => {
  const { dir, io, stdout, stderr, run } = taskFixture();
  const urls: string[] = [];
  const sleeps: number[] = [];
  for (const [key, launch] of [
    ["first", 1],
    ["second", 1],
    ["third", 2],
  ] as const) {
    saveRequest(dir, {
      key,
      kind: "report",
      method: "POST",
      path: "/api/internal/issues/INFRA-100/runs/another/reports",
      issue: "INFRA-100",
      attempt: "another",
      launch,
      binding_id: "binding",
      session: AGENT_IDENTITY.session,
      saved_at: new Date().toISOString(),
      body: "{}",
    });
  }
  writeFileSync(join(dir, "third.answer.json"), "{");
  io.sleepImpl = async (ms) => {
    sleeps.push(ms);
  };
  io.fetchImpl = async (url, init) => {
    urls.push(`${init?.method} ${String(url)}`);
    if (urls.length === 1)
      return new Response(
        new ReadableStream({
          start(controller) {
            controller.error(new Error("reset"));
          },
        })
      );
    return Response.json(VALID_200_BODY);
  };
  const code = await run();
  expect(code).toBe(0);
  expect(sleeps).toEqual([1000]);
  expect(urls).toHaveLength(2);
  expect(urls[0]).toBe(urls[1]);
  expect(urls[0]).toStartWith("GET http://localhost:1/api/internal/agents/");
  expect(new URL(urls[0]!.slice(4)).searchParams.getAll("reported").sort()).toEqual([
    "another:1",
    "another:2",
  ]);
  expect(readTaskFile(dir)?.state).toBe("started");
  expect(stdout.join("")).toBe(VALID_200_BODY.text);
  expect(stderr).toEqual([]);
});

for (const started of [true, false]) {
  test(`an unreadable login records the reason unless a task is started (${started})`, async () => {
    const { dir, io, stderr, env, run } = taskFixture();
    if (started) writeStartedTask(dir);
    const before = started ? readFileSync(join(dir, "task.json"), "utf8") : undefined;
    Reflect.deleteProperty(env, "DISPATCH_TOKEN");
    Object.assign(env, { DISPATCH_TOKEN_FILE: join(dir, "missing") });
    let sent = 0;
    io.fetchImpl = async () => {
      sent++;
      return Response.json(VALID_200_BODY);
    };
    expect(await run()).toBe(1);
    expect(sent).toBe(0);
    if (before !== undefined) expect(readFileSync(join(dir, "task.json"), "utf8")).toBe(before);
    else {
      const task = readTaskFile(dir);
      if (task?.state !== "failed") throw new Error("expected a failure record");
      expect(task?.session).toBe(AGENT_IDENTITY.session);
      expect(task?.reason).toBeTruthy();
      expect(stderr.join("")).toContain(task.reason);
    }
  });
}

test("a refused task write names task.json and the filesystem error without exposing the login", async () => {
  const { dir, io, stderr, stdout, run } = taskFixture();
  mkdirSync(join(dir, "task.json"));
  io.fetchImpl = async () => Response.json(VALID_200_BODY);
  expect(await run()).toBe(1);
  expect(stderr.join("")).toContain("task.json");
  expect(stderr.join("")).toMatch(/EISDIR|ENOTDIR|EEXIST/);
  expect(stderr.join("")).not.toContain("fixture-login");
  expect(stdout).toEqual([]);
});
