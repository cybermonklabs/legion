import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { DISPATCH_SOURCE_ENTRY } from "../../test/dispatch-entry";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { runDispatchCli } from "../dispatch-cli";
import { ListenInbox } from "../listen-inbox";

const home = temporaryDirectory("dispatch-listen-command-");
const AGENT_TOKEN = fixtureSecret("dsp");
const SERVER = ["--server", "wss://envoy.example.com/v1/"];
const ENV = {
  DISPATCH_SESSION_ID: "ses_outside",
  DISPATCH_TOKEN: AGENT_TOKEN,
  DISPATCH_URL: "https://dispatch.example.com",
  HOME: home,
  XDG_STATE_HOME: home,
};

const run = (argv: readonly string[], env: Record<string, string> = ENV) =>
  runIn(env, ["listen", ...argv]);

async function runIn(env: Record<string, string>, argv: readonly string[]) {
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: () => Response.json({ code: "TOKEN_REVOKED", error: "revoked" }, { status: 401 }),
  });
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(argv, env, {
    cwd: home,
    fetchImpl,
    readText: () => "",
    stderr: (text) => {
      stderr += text;
    },
    stdout: (text) => {
      stdout += text;
    },
  });
  return { calls, code, stderr, stdout };
}

const without = (name: keyof typeof ENV) =>
  Object.fromEntries(Object.entries(ENV).filter(([key]) => key !== name));

test.each([
  [[], ENV, "--server is missing."],
  [["--server"], ENV, "--server needs a value."],
  [[...SERVER, ...SERVER], ENV, "--server is given twice."],
  [["--server", "ws://envoy.example.com/v1/"], ENV, "an encrypted WebSocket address"],
  [["--server", "envoy.example.com"], ENV, "an encrypted WebSocket address"],
  [["--server=wss://a:b@envoy.example.com/"], ENV, "without a user, a password"],
  [[...SERVER, "--follow"], ENV, "--follow needs a value."],
  [[...SERVER, "--next"], ENV, "--next stands alone"],
  [[...SERVER, "--all"], ENV, 'has no argument "--all"'],
  [SERVER, without("DISPATCH_SESSION_ID"), "Set DISPATCH_SESSION_ID"],
  [SERVER, { ...ENV, DISPATCH_SESSION_ID: "a=b" }, "does not fit"],
  [SERVER, { ...ENV, DISPATCH_URL: "http://dispatch.example.com" }, "is not encrypted"],
])("dispatch listen %j is refused before anything is asked", async (argv, env, words) => {
  const { calls, code, stderr, stdout } = await run(argv, env);
  expect({ calls, code, stdout }).toEqual({ calls: [], code: 2, stdout: "" });
  expect(stderr).toStartWith("dispatch listen: ");
  expect(stderr).toContain(words);
});

test("--help names each flag and each exit code", async () => {
  const { code, stderr, stdout } = await run(["--help"]);
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  for (const word of ["--server", "--follow", "--next", "Exit codes:"])
    expect(stdout).toContain(word);
});

test("the command asks Dispatch for the session of its settings, and ends with the reason of a refusal", async () => {
  const { calls, code, stderr, stdout } = await run(SERVER);
  expect({ code, stdout }).toEqual({ code: 1, stdout: "" });
  expect(calls.map(({ url }) => url.pathname)).toEqual(["/api/v2/agents/ses_outside/envoy-tokens"]);
  expect(stderr).toContain("This agent token was revoked.");
  expect(stderr).not.toContain(AGENT_TOKEN);
});

test.each(["http://127.0.0.1:9", "http://localhost:9"])(
  "this machine's own address %s needs no encryption",
  async (url) => {
    const { calls, code } = await run(SERVER, { ...ENV, DISPATCH_URL: url });
    expect([code, calls.length]).toEqual([1, 1]);
  }
);

test("--next reads what the session's listener kept, and asks Dispatch nothing", async () => {
  const session = "ses_reader";
  new ListenInbox(join(home, "dispatch", "sessions", session)).put("one", "text \u001b[31mone");
  const { DISPATCH_TOKEN: _, DISPATCH_URL: __, ...env } = { ...ENV, DISPATCH_SESSION_ID: session };
  const { calls, code, stderr, stdout } = await run(["--next"], env);
  expect({ calls, code, stderr }).toEqual({ calls: [], code: 0, stderr: "" });
  expect(stdout).toContain("one");
  expect(stdout).not.toContain("\u001b");
});

test("a message that the reader's pipe does not take stays unread", async () => {
  const session = "ses_pipe";
  const inbox = new ListenInbox(join(home, "dispatch", "sessions", session));
  inbox.put("one", "x".repeat(1_000_000));
  const command = Bun.spawn(
    ["/bin/sh", "-c", '"$0" "$1" listen --next | :', process.execPath, DISPATCH_SOURCE_ENTRY],
    { env: { ...ENV, DISPATCH_SESSION_ID: session }, stderr: "pipe", stdout: "ignore" }
  );
  const said = await settled("the command's end", new Response(command.stderr).text());
  expect(said).toContain("it stays unread: ");
  expect(inbox.unread()).toHaveLength(1);
});

test("in the environment of the guide, the listener and the command of an answer are one session", async () => {
  const file = join(home, "token");
  writeFileSync(file, `${AGENT_TOKEN}\n`, { mode: 0o600 });
  const env = {
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses_guide",
    DISPATCH_TOKEN_FILE: file,
    DISPATCH_URL: "https://dispatch.example.com",
    HOME: home,
  };
  const listener = await run(SERVER, env);
  expect(listener.calls.map(({ url }) => url.pathname)).toEqual([
    "/api/v2/agents/ses_guide/envoy-tokens",
  ]);
  const answer = await runIn(env, ["comment", "--issue", "ACME-12", "--body", "Yes."]);
  expect(answer.calls.map(({ body }) => JSON.parse(body))).toEqual([
    { body: "Yes.", actor: expect.objectContaining({ kind: "session", id: "ses_guide" }) },
  ]);
});
