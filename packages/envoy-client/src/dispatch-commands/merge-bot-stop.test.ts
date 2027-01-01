import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-merge-bot-stop");
const stop = {
  repo: "acme/widgets",
  stopped_by: "octo",
  reason: "main is red",
  stopped_at: "2027-01-01T15:00:00.123456Z",
};
const stoppedLine =
  "Merge bot landings stopped in acme/widgets by octo at 2027-01-01T15:00:00.123456Z: main is red";

interface Sent {
  readonly request: string;
  readonly key: string | null;
  readonly body: unknown;
}

async function cli(argv: string[], answer: unknown, status = 200) {
  const root = directory();
  const sent: Sent[] = [];
  let output = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "merge-bot-stop-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: () => {},
      readText: () => {
        throw new Error("this command reads no file");
      },
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
          const request = new Request(input, init);
          const url = new URL(request.url);
          const text = await request.text();
          sent.push({
            request: `${request.method} ${url.pathname}${url.search}`,
            key: request.headers.get("Idempotency-Key"),
            body: text === "" ? null : JSON.parse(text),
          });
          if (!url.pathname.startsWith("/api/internal/merge-bot/stops"))
            return Response.json({ error: "unexpected route" }, { status: 500 });
          return Response.json(answer, { status });
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, sent };
}

test("dispatch merge-bot-stop sends the reason in a PUT of the repository's stop and prints who stopped the landings, when and why", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    {
      ...stop,
      set: true,
    }
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent).toEqual([
    {
      request: "PUT /api/internal/merge-bot/stops/acme/widgets",
      key: null,
      body: { reason: "main is red" },
    },
  ]);
  expect(result.output.trim()).toBe(stoppedLine);

  const json = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red", "--json"],
    { ...stop, set: true }
  );
  expect(JSON.parse(json.output)).toEqual({ ...stop, set: true });
});

test("dispatch merge-bot-stop names the stop that already stood, and says that it changed nothing", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "release freeze"],
    { ...stop, set: false }
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent.map(({ body }) => body)).toEqual([{ reason: "release freeze" }]);
  expect(result.output.trim()).toBe(`A stop already stood, so nothing changed. ${stoppedLine}`);
});

test("dispatch merge-bot-stop sends the repository as GitHub names it, in lower case and without .git", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "Acme/Widgets.git", "--reason", "main is red"],
    { ...stop, set: true }
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent.map(({ request }) => request)).toEqual([
    "PUT /api/internal/merge-bot/stops/acme/widgets",
  ]);
});

test("dispatch merge-bot-stop prints a reason's line breaks and controls as escapes, on one line", async () => {
  const result = await cli(["merge-bot-stop", "--repo", "acme/widgets", "--reason", "red"], {
    ...stop,
    reason: "main is red\n##[error]fake",
    set: true,
  });
  expect(result.code, result.output).toBe(0);
  expect(result.output.trim().split("\n")).toEqual([
    "Merge bot landings stopped in acme/widgets by octo at 2027-01-01T15:00:00.123456Z: main is red\\n##\\x5berror]fake",
  ]);
});

test("dispatch merge-bot-stop refuses a blank reason, a reason over 500 characters and a repository that is no GitHub name before a request", async () => {
  for (const [repo, reason, says] of [
    ["acme/widgets", " ", "reason must say why, in 1 to 500 characters"],
    ["acme/widgets", "x".repeat(501), "reason must say why, in 1 to 500 characters"],
    ["acme/widgets/x", "main is red", "repo must be owner/name, a GitHub repository's name"],
  ] as const) {
    const result = await cli(["merge-bot-stop", "--repo", repo, "--reason", reason], {});
    expect(result.code, repo + reason).not.toBe(0);
    expect(result.output, repo + reason).toContain(says);
    expect(result.sent, repo + reason).toEqual([]);
  }
  const longest = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "🛑".repeat(500)],
    { ...stop, set: true }
  );
  expect(longest.code, longest.output).toBe(0);
});

test("dispatch merge-bot-stop prints Dispatch's refusal with its code", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    { code: "MERGE_BOT_STOP_INPUT", error: "reason is longer than 500 characters" },
    400
  );
  expect(result.code).not.toBe(0);
  expect(result.output).toContain("MERGE_BOT_STOP_INPUT");
  expect(result.sent).toHaveLength(1);
});

test("dispatch merge-bot-resume sends a DELETE of the repository's stop and prints the stop it cleared", async () => {
  const result = await cli(["merge-bot-resume", "--repo", "acme/widgets"], {
    repo: "acme/widgets",
    cleared: true,
    stop,
  });
  expect(result.code, result.output).toBe(0);
  expect(result.sent).toEqual([
    { request: "DELETE /api/internal/merge-bot/stops/acme/widgets", key: null, body: null },
  ]);
  expect(result.output.trim()).toBe(
    "Merge bot landings resume in acme/widgets. It cleared the stop set by octo at 2027-01-01T15:00:00.123456Z: main is red"
  );

  const none = { repo: "acme/widgets", cleared: false, stop: null };
  const unchanged = await cli(["merge-bot-resume", "--repo", "acme/widgets"], none);
  expect(unchanged.code, unchanged.output).toBe(0);
  expect(unchanged.output.trim()).toBe(
    "No stop of the merge bot's landings stood in acme/widgets, so nothing changed."
  );
  const json = await cli(["merge-bot-resume", "--repo", "acme/widgets", "--json"], none);
  expect(JSON.parse(json.output)).toEqual(none);
});

test("dispatch merge-bot-resume refuses a repository that is no GitHub name before a request", async () => {
  const result = await cli(["merge-bot-resume", "--repo", "acme"], {});
  expect(result.code).not.toBe(0);
  expect(result.output).toContain("repo must be owner/name, a GitHub repository's name");
  expect(result.sent).toEqual([]);
});

test("dispatch merge-bot-stops reads the standing stops and lists each, or says none stands", async () => {
  const other = {
    repo: "acme/gadgets",
    stopped_by: "hubot",
    reason: "release freeze",
    stopped_at: "2027-01-01T16:30:00Z",
  };
  const result = await cli(["merge-bot-stops"], { stops: [other, stop] });
  expect(result.code, result.output).toBe(0);
  expect(result.sent).toEqual([
    { request: "GET /api/internal/merge-bot/stops", key: null, body: null },
  ]);
  expect(result.output.trim().split("\n")).toEqual([
    "Merge bot landings stopped in 2 repositories:",
    "- acme/gadgets by hubot at 2027-01-01T16:30:00Z: release freeze",
    "- acme/widgets by octo at 2027-01-01T15:00:00.123456Z: main is red",
  ]);

  const one = await cli(["merge-bot-stops"], { stops: [stop] });
  expect(one.output).toContain("Merge bot landings stopped in 1 repository:");

  const none = await cli(["merge-bot-stops"], { stops: [] });
  expect(none.code, none.output).toBe(0);
  expect(none.output.trim()).toBe("No stop of the merge bot's landings stands.");

  const json = await cli(["merge-bot-stops", "--json"], { stops: [stop] });
  expect(JSON.parse(json.output)).toEqual({ stops: [stop] });
});
