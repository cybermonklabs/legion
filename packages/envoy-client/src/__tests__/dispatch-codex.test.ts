import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { ORIGINAL_THREAD, QUEUED_MESSAGE_ID } from "../../test/codex-launch-server-fixture";
import { runDispatchCli } from "../dispatch-cli";

const fixture = fileURLToPath(
  new URL("../../test/codex-launch-server-fixture.ts", import.meta.url)
);
const installedFixture = `#!${process.execPath}\nimport { runCodexFixture } from ${JSON.stringify(fixture)};\nawait runCodexFixture();\n`;
const signedOut = '#!/bin/sh\nprintf "%s\\n" "$*" >> "$CODEX_TEST_CALLS"\nexit 1\n';
const signedIn = { script: installedFixture };

async function runFixture(
  argv: readonly string[],
  options: { env?: Record<string, string>; script?: string } = {}
) {
  const root = mkdtempSync(join(tmpdir(), "dispatch-codex-test-"));
  const callsFile = join(root, "calls");
  writeFileSync(join(root, "codex"), options.script ?? signedOut, { mode: 0o700 });
  let output = "";
  try {
    const code = await runDispatchCli(
      argv,
      {
        HOME: root,
        PATH: root,
        TMPDIR: root,
        CODEX_TEST_CALLS: callsFile,
        ...options.env,
      },
      {
        cwd: root,
        readText: (path) => readFileSync(path, "utf8"),
        stdout: (line) => {
          output += line;
        },
        stderr: (line) => {
          output += line;
        },
        fetchImpl: Object.assign(() => {
          throw new Error("Dispatch was contacted");
        }, fetch),
      }
    );
    return { code, output, calls: existsSync(callsFile) ? readFileSync(callsFile, "utf8") : "" };
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test.each([
  { args: ["--enable", "send_message_to_user_async"] },
  { args: ["--enable=send_message_to_user_async"] },
  { args: ["-c", "tools.experimental_request_user_input.enabled=true"] },
  { args: ["--remote", "unix:///other.sock"] },
  { args: ["resume"] },
])("dispatch codex rejects unapproved launcher arguments ($args)", async ({ args }) => {
  const result = await runFixture(["codex", ...args]);
  expect(result).toMatchObject({ code: 2, calls: "" });
  expect(result.output).toContain("Usage: dispatch codex");
});

test("dispatch codex tells the signed-out user how to sign in before starting an app server", async () => {
  const result = await runFixture(["codex"]);
  expect(result).toEqual({ code: 1, calls: "login status\n", output: "run `codex login` first\n" });
});

test("the Dispatch CLI refuses a Codex host before looking for a thread or contacting Dispatch", async () => {
  const result = await runFixture(["ask", "--dry-run"], { env: { DISPATCH_HOST: "codex" } });
  expect(result).toEqual({
    code: 1,
    calls: "",
    output: "Start Codex with `dispatch codex` to use Dispatch.\n",
  });
});

function eventsFrom(calls: string) {
  return calls
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

test("the relay is the only backend client and filters thread settings and account changes", async () => {
  const answer = await runFixture(["codex", "resume", ORIGINAL_THREAD], signedIn);
  expect(answer.code, answer.output).toBe(0);
  const events = eventsFrom(answer.calls);
  expect(events.filter((event) => event === "backend connection")).toHaveLength(1);
  expect(events.find((event) => event.terminal)).toEqual({
    terminal: ["resume", ORIGINAL_THREAD],
    hasMarker: false,
  });
  const launched = events.find((event) => event.appArgs);
  expect(launched.catalog).toEqual({
    models: [{ slug: "model", experimental_supported_tools: ["exec"], description: "fixture" }],
  });
  expect(launched.appArgs).toContain("tools.experimental_request_user_input.enabled=false");
  expect(launched.appArgs).toContain("features.send_message_to_user_async=false");
  const calls = events.filter((event) => event.method);
  const resumed = calls.findIndex((event) => event.method === "thread/resume");
  expect(resumed).toBeGreaterThan(0);
  expect(calls[resumed].params.config).toEqual({
    tools: { other: 1 },
    features: { other: true },
    "unrelated.option": "kept",
  });
  expect(
    calls
      .slice(0, resumed)
      .some((event) => event.method === "config/read" && event.params.includeLayers)
  ).toBe(true);
  expect(calls.slice(resumed + 1).map((event) => event.method)).toContain("config/read");
  expect(
    calls.filter((event) => ["accountSession/switch", "account/login/start"].includes(event.method))
  ).toEqual([]);
  expect(
    calls.find((event) => event.method === "initialize").params.capabilities.experimentalApi
  ).toBe(true);
}, 15_000);

test.each(["system", "feature", "sqlite", "catalog", "after:feature"])(
  "the relay refuses the affected thread for life when %s supplies protected policy",
  async (scenario) => {
    const answer = await runFixture(["codex"], {
      ...signedIn,
      env: { CODEX_TEST_SCENARIO: scenario },
    });
    expect(answer.code, answer.output).toBe(0);
    const probe = eventsFrom(answer.calls).find((event) => event.initial);
    expect(probe.initial).toMatchObject({
      code: 0,
      text: expect.stringContaining("Usage: dispatch"),
    });
    expect(probe.original).toEqual(probe.initial);
    const refusal = { code: 1, text: "Start Codex with `dispatch codex` to use Dispatch." };
    expect(probe.copiedMarker).toEqual(refusal);
    expect(probe.refused).toEqual(refusal);
    expect(probe.afterClearing).toEqual(refusal);
  },
  15_000
);

test("a Codex subagent inherits Dispatch admission from its recorded parent", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "subagent" },
  });
  expect(answer.code, answer.output).toBe(0);
  const refused = { code: 1, text: "Start Codex with `dispatch codex` to use Dispatch." };
  expect(eventsFrom(answer.calls).find((event) => event.subagent)?.subagent).toEqual({
    admittedParent: { code: 0, text: "Usage: dispatch <command> [flags]" },
    completed: refused,
    unknownParent: refused,
    refusedParent: refused,
  });
}, 15_000);

test("a Codex shim records the native app server it launches", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "system", CODEX_TEST_WRAPPED: "1" },
  });
  expect(answer.code, answer.output).toBe(0);
  const probe = eventsFrom(answer.calls).find((event) => event.initial);
  expect(probe.initial).toMatchObject({
    code: 0,
    text: expect.stringContaining("Usage: dispatch"),
  });
}, 15_000);

test("the relay queues a version-seven submission and takes it back before a refused cold resume", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "queue" },
  });
  expect(answer.code, answer.output).toBe(0);
  const events = eventsFrom(answer.calls);
  expect(events.find((event) => event.inbox)).toMatchObject({
    inbox: 204,
    stored: 204,
    refused: 409,
    stagedWaiting: false,
    stagedHeld: true,
  });
  const adds = events.filter((event) => event.method === "thread/queue/add");
  expect(adds.map((event) => event.params)).toEqual([
    {
      threadId: ORIGINAL_THREAD,
      clientUserMessageId: QUEUED_MESSAGE_ID,
      input: [{ type: "text", text: "- item\n- two", text_elements: [] }],
    },
  ]);
  const idle = events.findIndex((event) => event.method === "fixture/idle");
  expect(events.indexOf(adds[0])).toBeGreaterThan(idle);
  const deletion = events.findIndex((event) => event.method === "thread/queue/delete");
  const resume =
    events.length -
    1 -
    [...events].reverse().findIndex((event) => event.method === "thread/resume");
  expect(deletion).toBeGreaterThan(idle);
  expect(resume).toBeGreaterThan(deletion);
  expect(events[deletion].params).toEqual({
    threadId: ORIGINAL_THREAD,
    queuedSubmissionId: "submission",
  });
}, 15_000);
