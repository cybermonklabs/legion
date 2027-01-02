import { afterEach, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { LAUNCHER_COMMANDS } from "../dispatch-launcher-commands";
import { runReportCommand } from "../dispatch-launcher-report";
import {
  cleanupAll,
  collectIo,
  echoKeyResponse,
  launcherEnv,
  mockLauncherSocket,
  savedRequestFiles,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(cleanupAll);
const credential = "synthetic-credential-for-report-test";
const pull = { repository: "team/project", number: 85 };
async function report(fields: object, status = 200, reply: object = {}, broken = false) {
  const dir = tempDir();
  const { socketPath } = mockLauncherSocket(dir);
  writeStartedTask(dir);
  const { io, stderr, stdout } = collectIo();
  let sends = 0;
  io.fetchImpl = async (_url, init) => {
    sends++;
    const response = echoKeyResponse(init, JSON.stringify(reply), status);
    if (broken)
      Object.defineProperty(response, "headers", {
        get() {
          throw Object.assign(new Error(`invalid response ${credential}`), { code: "EIO" });
        },
      });
    return response;
  };
  const exit = await runReportCommand(
    ["--body", JSON.stringify(fields)],
    launcherEnv(socketPath, { DISPATCH_TOKEN: credential }),
    io
  );
  const files = readdirSync(dir);
  const err = stderr.join("");
  const out = stdout.join("");
  expect(err + out).not.toContain(credential);
  return {
    exit,
    err,
    out,
    sends,
    dir,
    requests: savedRequestFiles(files),
    answers: files.filter((f) => f.endsWith(".answer.json")),
  };
}
for (const [name, fields] of [
  ["case alias", { summary: "finished", launch: 1, Launch: 2 }],
  ["credential file", { url: "http://localhost", token: credential }],
  ["unknown report field", { summary: "done", custom_field: credential }],
  ["unknown pull request field", { summary: "done", pull_request: { ...pull, Number: 42 } }],
  ["array instead of facts", { summary: "done", pull_request: [pull] }],
] as const) {
  test(`rejects ${name} before the first save`, async () => {
    const r = await report(fields);
    expect(r.exit).not.toBe(0);
    expect(r.sends).toBe(0);
    expect(r.requests).toEqual([]);
    expect(r.answers).toEqual([]);
  });
}
test("preserves the complete set of report facts", async () => {
  const facts = {
    summary: "ok",
    verdict: "pass",
    body: "a detailed result",
    commit: "123",
    after_receipt: "old",
    return_to: 2,
    failed_tasks: ["task"],
    rating: 4,
    rating_reason: "clear",
    pull_request: { ...pull, repository_id: 6, pull_id: 77, merge_commit: "abc" },
  };
  const r = await report(facts);
  expect(r.exit).toBe(0);
  expect(r.sends).toBe(1);
  expect(r.requests).toHaveLength(1);
  expect(r.answers).toHaveLength(1);
  const disk = JSON.parse(readFileSync(join(r.dir, r.requests[0]!), "utf8"));
  expect(JSON.parse(disk.body)).toMatchObject(facts);
});
for (const error of [
  "the run or launch is not current",
  "Dispatch refuses the identity of team/project#85: repository changed.",
]) {
  test(`reports the refusal without claiming another report exists for ${error}`, async () => {
    const r = await report({ summary: "done" }, 409, {
      code: "RUN_REPORT_CONFLICT",
      error: `${error}\n\u001b`,
      other: "private-response-data",
    });
    expect(r.exit).not.toBe(0);
    expect(r.answers).toHaveLength(1);
    expect(r.err).toContain(error);
    expect(r.err).not.toContain("different report");
    expect(r.err).not.toContain("private-response-data");
    expect(r.err.trimEnd()).not.toMatch(/\p{Cc}/u);
  });
}
for (const [status, reply] of [
  [307, {}],
  [200, { code: "ANSWER_NOT_KEPT" }],
] as const) {
  test(`leaves an unresolved ${status} with a key echo open`, async () => {
    const r = await report({ summary: "done" }, status, reply);
    expect(r.exit).toBe(0);
    expect(r.requests).toHaveLength(1);
    expect(r.answers).toHaveLength(0);
    expect(r.err).toContain("launcher");
  });
}
test("an unexpected error after saving identifies the request and the safe cause", async () => {
  const r = await report({ summary: "done" }, 200, {}, true);
  expect(r.exit).toBe(0);
  expect(r.sends).toBe(1);
  expect(r.requests).toHaveLength(1);
  expect(r.answers).toEqual([]);
  const key = JSON.parse(readFileSync(join(r.dir, r.requests[0]!), "utf8")).key;
  expect(JSON.parse(r.out)).toEqual({ key, saved: true, sent: false });
  expect(r.err).toContain("EIO");
  expect(r.err).toContain("launcher");
});
test("the submitted identity survives a change in Dispatch wording", async () => {
  const r = await report({ summary: "done", pull_request: pull }, 503, {
    code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
    error: "Observation unavailable",
    raw: "private-response-data",
  });
  expect(r.exit).toBe(0);
  expect(r.answers).toHaveLength(0);
  expect(r.err).toContain("team/project#85");
  expect(r.err).toContain("Observation unavailable");
  expect(r.err).toContain("launcher will retry");
  expect(r.err).not.toContain("private-response-data");
});

for (const command of ["report", "declare-wait"]) {
  test(`the command catalogue explains how ${command} reads a body file or stdin`, () => {
    const entry = LAUNCHER_COMMANDS.find(({ name }) => name === command);
    expect(entry?.help()).toContain(`dispatch ${command} --body-file <path | ->`);
  });
}

for (const field of ["report", "pull_request"]) {
  test(`identifies an unknown ${field} field on one line without showing its value`, async () => {
    const facts = { ['bad\n\u001b\u009b\u202e"key']: credential };
    const r = await report(field === "report" ? facts : { pull_request: { ...pull, ...facts } });
    expect(r.exit).toBe(2);
    expect(r.sends).toBe(0);
    expect(r.requests).toEqual([]);
    expect(r.err).toBe(
      `dispatch report: unknown ${field} field "bad\\n\\u001b\\u009b\\u202e\\"key"\n`
    );
  });
}
