import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("comment-mention-person");
const TOKEN = fixtureSecret("dsp");
const COMMENT_PATH = "/api/v1/issues/DSP-1/comments";
const COMMENT = ["comment", "--issue", "DSP-1", "--body", "Over to you."] as const;

async function run(argv: readonly string[]) {
  const stateDir = makeDirectory();
  resetAdviceMemory();
  const dispatch = fakeDispatchFetch({
    handler: ({ method, url }) =>
      method === "POST" && url.pathname === COMMENT_PATH
        ? Response.json(
            {
              id: "comment-1",
              issue_key: "DSP-1",
              ask_id: null,
              reply_to: null,
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
            },
            { status: 201 }
          )
        : Response.json({ code: "NOT_FOUND", error: url.pathname }, { status: 404 }),
  });
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: () => {},
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: keyedLayer(dispatch.fetchImpl) as typeof fetch,
    }
  );
  return { code, stdout, calls: dispatch.calls };
}

test.each([
  ["person flag", ["--mention-person", "bob@example.com"], ["person:bob@example.com"]],
  ["raw target", ["--mention", "person:bob@example.com"], ["person:bob@example.com"]],
  [
    "mixed flags",
    [
      "--mention-role",
      "architect",
      "--mention-person",
      "bob@example.com",
      "--mention",
      "session:ses_01-AB",
      "--mention-person=carol@example.com",
    ],
    ["role:architect", "person:bob@example.com", "session:ses_01-AB", "person:carol@example.com"],
  ],
] as const)("sends person mentions from %s in argument order", async (_label, flags, targets) => {
  const { code, stdout, calls } = await run([...COMMENT, ...flags]);

  expect(code, stdout).toBe(0);
  expect(stdout).toStartWith("Posted comment comment-1");
  const posted = calls
    .filter((call) => call.method === "POST")
    .map((call) => ({ path: call.url.pathname, body: JSON.parse(call.body) }));
  expect(posted).toEqual([
    {
      path: COMMENT_PATH,
      body: expect.objectContaining({
        body: "Over to you.",
        mentions: targets.map((target) => ({ target })),
      }),
    },
  ]);
});

test.each([
  [
    [
      "--mention-person",
      "bob@example.com",
      "--mention-role",
      "architect",
      "--mention",
      "person:bob@example.com",
    ],
    "mentions must not repeat a target",
  ],
  [["--mention-person="], "--mention-person needs a person's login, not an empty value"],
  [
    ["--mention-person", "person:bob@example.com"],
    "write --mention-person bob@example.com, or --mention person:bob@example.com",
  ],
] as const)("refuses %j without sending a request", async (flags, problem) => {
  const { code, stdout, calls } = await run([...COMMENT, ...flags]);

  expect(code, stdout).toBe(2);
  expect(stdout).toContain(problem);
  expect(calls).toEqual([]);
});

test("dispatch comment --help shows the person flag", async () => {
  const { code, stdout, calls } = await run(["comment", "--help"]);

  expect(code, stdout).toBe(0);
  expect(stdout.split("\n")).toContain("  --mention-person <login>");
  expect(calls).toEqual([]);
});
