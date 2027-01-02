import { expect, test } from "bun:test";
import {
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  MERGE_BOT_STOP_UNCONFIRMED,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-merge-bot-stop");
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const AT = "2027-01-01T15:00:00.123456Z";
const octo = { kind: "user", id: "octo@example.com" };
const gadgets = {
  stopped: false,
  reason: null,
  updated_by: null,
  updated_at: null,
  removed_sends: null,
};
const REMOVED = { unanswered: 1, gone: 2, last_removed_at: "2027-01-01T15:30:00Z" };

interface Sent {
  readonly request: string;
  readonly key: string | null;
  readonly body: unknown;
}

type Answer = (request: string, body: unknown, key: string | null) => Response;

function settingsAnswer(state: Record<string, unknown>): Answer {
  return () =>
    Response.json({
      merge_bot: {
        "acme/gadgets": gadgets,
        "acme/widgets": { updated_by: octo, updated_at: AT, removed_sends: null, ...state },
      },
    });
}

async function cli(argv: string[], answer: Answer) {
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
        keyedLayer(
          async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
            const request = new Request(input, init);
            const url = new URL(request.url);
            const text = await request.text();
            const body: unknown = text === "" ? null : JSON.parse(text);
            const line = `${request.method} ${url.pathname}${url.search}`;
            const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
            sent.push({ request: line, key, body });
            return answer(line, body, key);
          }
        ),
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, sent };
}

test("dispatch merge-bot-stop sends a PATCH of the settings that stops the repository, under a new Idempotency-Key, and prints the repository's state", async () => {
  const answer = settingsAnswer({ stopped: true, reason: "main is red" });
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    answer
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent).toEqual([
    {
      request: "PATCH /api/v2/settings",
      key: expect.stringMatching(UUID),
      body: { merge_bot: { "acme/widgets": { stopped: true, reason: "main is red" } } },
    },
  ]);
  expect(result.output.trim()).toBe(
    `Merge bot landings in acme/widgets are stopped, set by octo@example.com at ${AT}: main is red`
  );

  const again = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    answer
  );
  expect(again.sent[0]?.key).toMatch(UUID);
  expect(again.sent[0]?.key).not.toBe(result.sent[0]?.key);

  const json = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red", "--json"],
    answer
  );
  expect(JSON.parse(json.output)).toEqual({
    merge_bot: {
      "acme/gadgets": gadgets,
      "acme/widgets": {
        stopped: true,
        reason: "main is red",
        updated_by: octo,
        updated_at: AT,
        removed_sends: null,
      },
    },
  });
});

test("dispatch merge-bot-resume sends the same PATCH with stopped false and its reason, and prints that the landings run", async () => {
  const result = await cli(
    ["merge-bot-resume", "--repo", "acme/widgets", "--reason", "main is green again"],
    settingsAnswer({ stopped: false, reason: "main is green again" })
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent).toEqual([
    {
      request: "PATCH /api/v2/settings",
      key: expect.stringMatching(UUID),
      body: { merge_bot: { "acme/widgets": { stopped: false, reason: "main is green again" } } },
    },
  ]);
  expect(result.output.trim()).toBe(
    `Merge bot landings in acme/widgets are running, set by octo@example.com at ${AT}: main is green again`
  );
});

test("dispatch merge-bot-stop sends the repository as typed and reads its state under the canonical owner/name", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "Acme/Widgets.git", "--reason", "main is red"],
    settingsAnswer({ stopped: true, reason: "main is red" })
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent.map(({ body }) => body)).toEqual([
    { merge_bot: { "Acme/Widgets.git": { stopped: true, reason: "main is red" } } },
  ]);
  expect(result.output).toContain("Merge bot landings in acme/widgets are stopped");
});

test("dispatch merge-bot-stop prints the send records that a stop removed, and tells the reader to check GitHub", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    settingsAnswer({ stopped: true, reason: "main is red", removed_sends: REMOVED })
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output.trim().split("\n")).toEqual([
    `Merge bot landings in acme/widgets are stopped, set by octo@example.com at ${AT}: main is red`,
    "A stop removed send records before the sends settled (1 unanswered, 2 gone, last at 2027-01-01T15:30:00Z), so GitHub may have taken them: check the repository's pull requests on GitHub.",
  ]);
});

test("dispatch merge-bot-stop prints a reason's line breaks and controls as escapes, on one line", async () => {
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "red"],
    settingsAnswer({ stopped: true, reason: "main is red\n##[error]fake" })
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output.trim().split("\n")).toEqual([
    `Merge bot landings in acme/widgets are stopped, set by octo@example.com at ${AT}: main is red\\n##\\x5berror]fake`,
  ]);
});

test("dispatch merge-bot-stop and merge-bot-resume refuse a 200 answer that holds no state for the repository, and name the command that reads it", async () => {
  for (const command of ["merge-bot-stop", "merge-bot-resume"]) {
    for (const json of [[], ["--json"]]) {
      const result = await cli(
        [command, "--repo", "acme/widgets", "--reason", "main is red", ...json],
        () => Response.json({ merge_bot: { "acme/gadgets": gadgets } })
      );
      const label = `${command} ${json.join(" ")}`;
      expect(result.code, label).not.toBe(0);
      expect(result.output, label).toContain(
        "Dispatch answered 200, but its answer holds no merge bot state for acme/widgets, so this command cannot show the state that the change made. dispatch api --path '/api/v2/settings?include=merge_bot' reads each repository's state."
      );
      expect(result.sent, label).toHaveLength(1);
    }
  }
});

test("dispatch merge-bot-stop prints a 503 MERGE_BOT_STOP_UNCONFIRMED with Dispatch's text and code, sends it once, and names the command that reads the state", async () => {
  const said =
    "Dispatch saved the stop of acme/widgets, but it cannot confirm that no merge call or merge-bot success post that the bot began before the stop can still begin: 1 send gone.";
  const result = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    (_, __, key) =>
      Response.json(
        { code: MERGE_BOT_STOP_UNCONFIRMED, error: said },
        { status: 503, headers: key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key } }
      )
  );
  expect(result.code, result.output).not.toBe(0);
  expect(result.output).toContain(`${MERGE_BOT_STOP_UNCONFIRMED}: ${said}`);
  expect(result.output).toContain(
    `${said} Read the state that stands with dispatch api --path '/api/v2/settings?include=merge_bot'.`
  );
  expect(result.output).not.toContain("may or may not have taken effect");
  expect(result.sent).toHaveLength(1);
  expect(result.sent[0]?.key).toMatch(UUID);
});

test("dispatch merge-bot-stop and merge-bot-resume fail on a change that Dispatch saved but whose answer is lost, and say to read the state and run the command again", async () => {
  for (const command of ["merge-bot-stop", "merge-bot-resume"]) {
    for (const json of [[], ["--json"]]) {
      const result = await cli(
        [command, "--repo", "acme/widgets", "--reason", "main is red", ...json],
        (_, __, key) =>
          Response.json(
            {
              code: IDEMPOTENCY_KEY_COMMITTED,
              error: "the write was made; its answer is not kept",
            },
            { status: 409, headers: key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key } }
          )
      );
      const label = `${command} ${json.join(" ")}`;
      expect(result.code, `${label}: ${result.output}`).toBe(1);
      expect(result.output, label).toContain(
        `Dispatch saved this change of acme/widgets, but its answer is lost, so this command cannot show that the change confirmed anything. Read the state that stands with dispatch api --path '/api/v2/settings?include=merge_bot', and run dispatch ${command} again: it confirms the state under a new key.`
      );
      expect(result.sent, label).toHaveLength(1);
    }
  }
  const control = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
    settingsAnswer({ stopped: true, reason: "main is red" })
  );
  expect(control.code, control.output).toBe(0);
});

test("dispatch merge-bot-stop and merge-bot-resume refuse a missing, blank or long reason and a repository that is no GitHub name before a request", async () => {
  for (const command of ["merge-bot-stop", "merge-bot-resume"]) {
    for (const [repo, reason, says] of [
      ["acme/widgets", undefined, "reason"],
      ["acme/widgets", " ", "reason must say why, in 1 to 500 characters"],
      ["acme/widgets", "x".repeat(501), "reason must say why, in 1 to 500 characters"],
      ["acme/widgets/x", "main is red", "repo must be owner/name, a GitHub repository's name"],
    ] as const) {
      const argv = [command, "--repo", repo, ...(reason === undefined ? [] : ["--reason", reason])];
      const result = await cli(argv, () => Response.json({}));
      const label = `${command} ${repo} ${reason}`;
      expect(result.code, label).not.toBe(0);
      expect(result.output, label).toContain(says);
      expect(result.sent, label).toEqual([]);
    }
  }
  const longest = await cli(
    ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "🛑".repeat(500)],
    settingsAnswer({ stopped: true, reason: "🛑".repeat(500) })
  );
  expect(longest.code, longest.output).toBe(0);
});

test("dispatch merge-bot-stop prints Dispatch's refusals with their codes", async () => {
  for (const [status, code] of [
    [400, "INVALID_INPUT"],
    [403, "FORBIDDEN"],
  ] as const) {
    const result = await cli(
      ["merge-bot-stop", "--repo", "acme/widgets", "--reason", "main is red"],
      () => Response.json({ code, error: "the merge window serves no acme/widgets" }, { status })
    );
    expect(result.code, code).not.toBe(0);
    expect(result.output, code).toContain(code);
    expect(result.sent, code).toHaveLength(1);
  }
});

const record = {
  id: "0193f0aa-0000-7000-8000-0000000000aa",
  repo: "acme/widgets",
  stopped_by: octo,
  reason: "main is red",
  stopped_at: AT,
  cleared_by: { kind: "user", id: "ada@example.com" },
  cleared_at: "2027-01-01T16:00:00Z",
  cleared_reason: "main is green again",
  removed_sends: REMOVED,
};
const standing = {
  id: "0193f0aa-0000-7000-8000-0000000000bb",
  repo: "acme/gadgets",
  stopped_by: octo,
  reason: "release freeze",
  stopped_at: "2027-01-01T17:00:00Z",
  cleared_by: null,
  cleared_at: null,
  cleared_reason: null,
  removed_sends: null,
};

test("dispatch merge-bot-stops reads the record with only the flags given, prints it as a table, and names the next page", async () => {
  const page = {
    items: [standing, record],
    total: 3,
    next: "/api/internal/merge-bot/stops?repo=acme%2Fwidgets&limit=2&page_token=page+2",
  };
  const bare = await cli(["merge-bot-stops"], () => Response.json(page));
  expect(bare.code, bare.output).toBe(0);
  expect(bare.sent).toEqual([
    { request: "GET /api/internal/merge-bot/stops", key: null, body: null },
  ]);
  expect(bare.output.trimEnd().split("\n")).toEqual([
    "STOPPED                      REPOSITORY    BY                STARTED AGAIN         BY               SENDS REMOVED                                       WHY STOPPED     WHY STARTED AGAIN",
    "2027-01-01T17:00:00Z         acme/gadgets  octo@example.com  stands                -                -                                                   release freeze  -",
    `${AT}  acme/widgets  octo@example.com  2027-01-01T16:00:00Z  ada@example.com  1 unanswered, 2 gone, last at 2027-01-01T15:30:00Z  main is red     main is green again`,
    "2 of 3 stops, newest first.",
    "A stop removed the record of each send under SENDS REMOVED before that send settled, so GitHub may have taken it: check the repository's pull requests on GitHub.",
    "Next page: dispatch merge-bot-stops --page 'page 2'",
  ]);

  const flagged = await cli(
    ["merge-bot-stops", "--repo", "acme/widgets", "--limit", "2", "--page", "page 1"],
    () => Response.json(page)
  );
  expect(flagged.code, flagged.output).toBe(0);
  expect(flagged.sent.map(({ request }) => request)).toEqual([
    "GET /api/internal/merge-bot/stops?repo=acme%2Fwidgets&limit=2&page_token=page+1",
  ]);
  expect(flagged.output).toContain("2 of 3 stops in acme/widgets, newest first.");
  expect(flagged.output).toContain(
    "Next page: dispatch merge-bot-stops --repo acme/widgets --limit 2 --page 'page 2'"
  );

  const last = await cli(["merge-bot-stops"], () =>
    Response.json({ items: [standing], total: 1, next: null })
  );
  expect(last.output).toContain("1 of 1 stop, newest first.");
  expect(last.output).not.toContain("Next page");
  expect(last.output).not.toContain("GitHub may have taken it");

  const none = await cli(["merge-bot-stops", "--repo", "acme/widgets"], () =>
    Response.json({ items: [], total: 0, next: null })
  );
  expect(none.code, none.output).toBe(0);
  expect(none.output.trim()).toBe(
    "No stop of the merge bot's landings in acme/widgets is on record."
  );

  const json = await cli(["merge-bot-stops", "--json"], () => Response.json(page));
  expect(JSON.parse(json.output)).toEqual(page);
});

test("dispatch merge-bot-stops with --limit 0 sends limit=0 and prints the number of stops alone", async () => {
  const result = await cli(["merge-bot-stops", "--repo", "acme/widgets", "--limit", "0"], () =>
    Response.json({ items: [], total: 3, next: null })
  );
  expect(result.code, result.output).toBe(0);
  expect(result.sent.map(({ request }) => request)).toEqual([
    "GET /api/internal/merge-bot/stops?repo=acme%2Fwidgets&limit=0",
  ]);
  expect(result.output.trim()).toBe("3 stops in acme/widgets on record.");
});

test("dispatch merge-bot-stops prints Dispatch's refusals of a page token with their codes", async () => {
  for (const code of ["PAGE_TOKEN_FILTERS", "PAGE_TOKEN_INVALID"]) {
    const result = await cli(
      ["merge-bot-stops", "--repo", "acme/gadgets", "--page", "page 2"],
      () => Response.json({ code, error: "the page token does not fit this list" }, { status: 400 })
    );
    expect(result.code, code).not.toBe(0);
    expect(result.output, code).toContain(code);
    expect(result.sent.map(({ request }) => request)).toEqual([
      "GET /api/internal/merge-bot/stops?repo=acme%2Fgadgets&page_token=page+2",
    ]);
  }
});

test("dispatch merge-bot-stops refuses a limit outside 0 to 200 and a repository that is no GitHub name before a request", async () => {
  for (const argv of [["--limit=-1"], ["--limit", "201"], ["--limit", "2.5"], ["--repo", "acme"]]) {
    const result = await cli(["merge-bot-stops", ...argv], () => Response.json({}));
    expect(result.code, argv.join(" ")).not.toBe(0);
    expect(result.sent, argv.join(" ")).toEqual([]);
  }
});
