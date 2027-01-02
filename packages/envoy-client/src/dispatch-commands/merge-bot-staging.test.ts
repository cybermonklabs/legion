import { expect, test } from "bun:test";
import type { MergeBotStagingsV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-merge-bot-staging");
const id = "0193f0aa-0000-7000-8000-000000000001";
const report: MergeBotStagingsV2 = {
  stagings: [
    {
      id,
      group_id: "group",
      half_of: null,
      base_sha: "base",
      sha: "staging-sha",
      tree: "tree",
      started_at: "2026-12-07T00:00:00Z",
      ended_at: null,
      tested_at: null,
      verdict: "",
      members: [
        {
          number: 7,
          head: "1234567890abcdef",
          rank: {
            known: true,
            has_issue: false,
            unread: "",
            issue_key: "",
            project: "",
            resolved_priority: null,
            board_rank: "",
            ranked: null,
          },
        },
      ],
      pushes: [
        {
          n: 1,
          ref: `automation/merge-bot/${id}/1`,
          reason: "first",
          intended_at: "2026-12-07T00:01:00Z",
          sent_at: "2026-12-07T00:01:01Z",
          completed_at: null,
          run: 41,
          run_url: "https://github.com/acme/widgets/actions/runs/41",
          retry: [],
          base_runs: [],
          timed_out: [],
          cancel: {
            reason: "outside_cancel",
            named: [],
            check_wait: "10m0s",
            works: [{ work: "shard (1)", run: 41, observed_at: "2026-12-07T00:01:50Z" }],
          },
        },
        {
          n: 2,
          ref: `automation/merge-bot/${id}/2`,
          reason: "outside_cancel",
          intended_at: "2026-12-07T00:02:00Z",
          sent_at: null,
          completed_at: null,
          run: 0,
          run_url: "",
          retry: [],
          base_runs: [],
          timed_out: [],
          cancel: null,
        },
      ],
      cancels: [{ work: "shard (1)", count: 1 }],
      retried: [],
      left: [
        {
          number: 7,
          head: "1234567890abcdef",
          reason: "own_failure",
          run: 41,
          test: "//pkg:test",
          told: true,
          comment: "dispatch://ACME-7/comment/comment-seven",
        },
      ],
      tester: "github",
    },
  ],
};

async function cli(extra: string[] = [], answer: unknown = report, day = "2026-12-07") {
  const root = directory();
  const requests: string[] = [];
  let output = "";
  const code = await runDispatchCli(
    ["merge-bot-staging", "--repo", "acme/widgets", "--day", day, ...extra],
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "staging-cli",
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
          const url = new URL(new Request(input, init).url);
          requests.push(`${init?.method ?? "GET"} ${url.pathname}${url.search}`);
          if (url.pathname !== "/api/v2/merge-bot/staging")
            return Response.json({ error: "unexpected route" }, { status: 500 });
          return Response.json(answer);
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, requests };
}

test("dispatch merge-bot-staging prints members, sent and intended pushes, cancels and departures", async () => {
  const result = await cli();
  expect(result.code, result.output).toBe(0);
  expect(result.requests).toEqual([
    "GET /api/v2/merge-bot/staging?repo=acme%2Fwidgets&day=2026-12-07",
  ]);
  for (const line of [
    `staging ${id}: in flight`,
    "members: #7@1234567890ab",
    "1 first sent https://github.com/acme/widgets/actions/runs/41",
    "2 outside_cancel intended",
    "shard (1): 1",
    "#7 own_failure",
    "//pkg:test",
    "dispatch://ACME-7/comment/comment-seven",
  ])
    expect(result.output).toContain(line);
  const json = await cli(["--json"]);
  expect(JSON.parse(json.output)).toEqual(report);
});

test("dispatch merge-bot-staging prints ended verdicts and an empty day", async () => {
  const ended = structuredClone(report);
  ended.stagings[0].verdict = "leaves";
  expect((await cli([], ended)).output).toContain(`staging ${id}: leaves`);
  const empty = await cli([], { stagings: [] });
  expect(empty.code, empty.output).toBe(0);
  expect(empty.output).toContain("No staging");
});

test("dispatch merge-bot-staging shows the short commit or not built for each staging", async () => {
  const built = structuredClone(report);
  built.stagings[0].sha = "abcdef1234567890abcdef1234567890abcdef1234";
  const unbuilt = structuredClone(report.stagings[0]);
  unbuilt.id = "0193f0aa-0000-7000-8000-000000000002";
  unbuilt.sha = "";
  built.stagings.push(unbuilt);
  const result = await cli([], built);
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain("commit: abcdef123456");
  expect(result.output).toContain("commit: not built");
  expect(result.output).not.toContain(built.stagings[0].sha);
});

test("dispatch merge-bot-staging refuses an invalid day before a request", async () => {
  const result = await cli([], report, "not-a-date");
  expect(result.code).not.toBe(0);
  expect(result.output).toContain("day must be a UTC date");
  expect(result.requests).toEqual([]);
});
