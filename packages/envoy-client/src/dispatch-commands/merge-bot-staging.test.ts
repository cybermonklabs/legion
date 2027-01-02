import { expect, test } from "bun:test";
import type { MergeBotStagingV2 } from "@legion/contracts/dispatch-api-internal";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-merge-bot-staging");
const id = "0193f0aa-0000-7000-8000-000000000001";
const report: { stagings: MergeBotStagingV2[] } = {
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

const firstPage = "/api/internal/merge-bot/staging?repo=acme%2Fwidgets&day=2026-12-07&limit=200";

interface StagingPage {
  readonly items: readonly MergeBotStagingV2[];
  readonly total: number;
  readonly next: string | null;
}

function onePage(items: readonly MergeBotStagingV2[]): Record<string, StagingPage> {
  return { [firstPage]: { items, total: items.length, next: null } };
}

async function cli(
  extra: string[] = [],
  pages: Record<string, StagingPage> = onePage(report.stagings),
  day = "2026-12-07"
) {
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
          const address = `${url.pathname}${url.search}`;
          requests.push(`${init?.method ?? "GET"} ${address}`);
          return address in pages
            ? Response.json(pages[address])
            : Response.json({ error: "unexpected route" }, { status: 500 });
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
  expect(result.requests).toEqual([`GET ${firstPage}`]);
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
  expect((await cli([], onePage(ended.stagings))).output).toContain(`staging ${id}: leaves`);
  const empty = await cli([], onePage([]));
  expect(empty.code, empty.output).toBe(0);
  expect(empty.output).toContain("No staging");
});

test("dispatch merge-bot-staging prints the stagings of every page as one answer", async () => {
  const [first] = report.stagings;
  const stagings = ["1", "2", "3"].map((last) => ({
    ...structuredClone(first),
    id: `${id.slice(0, -1)}${last}`,
  }));
  const second = `${firstPage}&page_token=second`;
  const third = `${firstPage}&page_token=third`;
  const pages = {
    [firstPage]: { items: stagings.slice(0, 1), total: 3, next: second },
    [second]: { items: stagings.slice(1, 2), total: 3, next: third },
    [third]: { items: stagings.slice(2), total: 3, next: null },
  };
  const json = await cli(["--json"], pages);
  expect(json.code, json.output).toBe(0);
  expect(json.requests).toEqual([`GET ${firstPage}`, `GET ${second}`, `GET ${third}`]);
  expect(JSON.parse(json.output)).toEqual({ stagings });
  const text = await cli([], pages);
  for (const staging of stagings) expect(text.output).toContain(`staging ${staging.id}:`);
});

test("dispatch merge-bot-staging shows the short commit or not built for each staging", async () => {
  const built = structuredClone(report);
  built.stagings[0].sha = "abcdef1234567890abcdef1234567890abcdef1234";
  const unbuilt = structuredClone(report.stagings[0]);
  unbuilt.id = "0193f0aa-0000-7000-8000-000000000002";
  unbuilt.sha = "";
  built.stagings.push(unbuilt);
  const result = await cli([], onePage(built.stagings));
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain("commit: abcdef123456");
  expect(result.output).toContain("commit: not built");
  expect(result.output).not.toContain(built.stagings[0].sha);
});

test("dispatch merge-bot-staging refuses an invalid day before a request", async () => {
  const result = await cli([], onePage(report.stagings), "not-a-date");
  expect(result.code).not.toBe(0);
  expect(result.output).toContain("day must be a UTC date");
  expect(result.requests).toEqual([]);
});
