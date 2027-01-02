import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { runDispatchCli } from "../dispatch-cli";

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

async function run(argv: readonly string[], env: Record<string, string> = ENV) {
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: () => Response.json({ code: "TOKEN_REVOKED", error: "revoked" }, { status: 401 }),
  });
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(["listen", ...argv], env, {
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
  [[...SERVER, "--follow", "--until-message"], ENV, "--follow needs a value."],
  [[...SERVER, "--all"], ENV, 'has no argument "--all"'],
  [SERVER, without("DISPATCH_SESSION_ID"), "Set DISPATCH_SESSION_ID"],
  [SERVER, { ...ENV, DISPATCH_SESSION_ID: "a=b" }, "does not fit"],
])("dispatch listen %j is refused before anything is asked", async (argv, env, words) => {
  const { calls, code, stderr, stdout } = await run(argv, env);
  expect({ calls, code, stdout }).toEqual({ calls: [], code: 2, stdout: "" });
  expect(stderr).toStartWith("dispatch listen: ");
  expect(stderr).toContain(words);
});

test("--help names each flag and each exit code", async () => {
  const { code, stderr, stdout } = await run(["--help"]);
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  for (const word of ["--server", "--follow", "--until-message", "Exit codes:"])
    expect(stdout).toContain(word);
});

test("the command asks Dispatch for the session of its settings, and ends with the reason of a refusal", async () => {
  const { calls, code, stderr, stdout } = await run(SERVER);
  expect({ code, stdout }).toEqual({ code: 1, stdout: "" });
  expect(calls.map(({ url }) => url.pathname)).toEqual(["/api/v2/agents/ses_outside/envoy-tokens"]);
  expect(stderr).toContain("This agent token was revoked.");
  expect(stderr).not.toContain(AGENT_TOKEN);
});
