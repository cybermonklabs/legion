import { expect, test } from "bun:test";
import type { MergeBotShadowV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-merge-bot-shadow");
const rank = {
  known: true,
  unread: "",
  has_issue: true,
  issue_key: "",
  project: "",
  resolved_priority: null,
  board_rank: "",
  ranked: null,
};
const run = {
  attempt: 1,
  started_at: "2026-12-07T01:00:00Z",
  head_branch: "gh-readonly-queue/main/pr-12-base",
  status: "completed",
  members_read_at: null,
  bot_group: null,
  bot_group_at: null,
  bot_members: null,
  bot_verdict: "unknown" as const,
  differences: [],
};

/** A day of one group and three runs: one with its members and a named cause, one whose failure
 *  names no member, and one whose members are unknown. */
const report: MergeBotShadowV2 = {
  groups: [
    {
      id: "0193f0aa-0000-7000-8000-000000000001",
      pass_at: "2026-12-07T00:30:00Z",
      judgement: 1,
      base_sha: "b".repeat(40),
      members: [
        {
          number: 11,
          head: "h11",
          rank: {
            ...rank,
            issue_key: "ACME-1",
            project: "ACME",
            resolved_priority: 1,
            board_rank: "a0",
          },
        },
        { number: 12, head: "h12", rank },
      ],
      size: 4,
      left_out: [
        {
          number: 13,
          head: "h13",
          rank,
          reason: "check_not_passed",
          check: "e2e private-name",
          behind: 0,
          fact: "",
        },
        {
          number: 14,
          head: "h14",
          rank,
          reason: "waits_for_layer",
          check: "",
          behind: 11,
          fact: "",
        },
        {
          number: 15,
          head: "h15",
          rank,
          reason: "fact_not_read",
          check: "",
          behind: 0,
          fact: "reviews",
        },
      ],
      mode: "print",
      waits: null,
    },
  ],
  queue_reads: [],
  outcomes: [],
  runs: [
    {
      ...run,
      id: 101,
      head_sha: "1".repeat(40),
      created_at: "2026-12-07T01:00:00Z",
      conclusion: "failure",
      url: "https://github.com/cybermonklabs/legion/actions/runs/101",
      members: [
        {
          number: 11,
          head: "h11",
          position: 1,
          outcome: {
            number: 11,
            head: "h11",
            kind: "left_own_failure",
            ended_at: "2026-12-07T01:40:00Z",
            group_sha: null,
            group_id: null,
            run: 101,
            test: "//packages/envoy:api_test",
          },
        },
        { number: 12, head: "h12", position: 2, outcome: null },
      ],
      members_read_at: "2026-12-07T00:59:00Z",
      bot_group: "0193f0aa-0000-7000-8000-000000000001",
      bot_group_at: "2026-12-07T00:30:00Z",
      bot_members: [11, 12],
      bot_verdict: "leaves",
      cause: {
        known: true,
        verdict: "leaves",
        named: [11],
        tests: ["//packages/envoy:api_test"],
        cancelled: false,
      },
    },
    {
      ...run,
      id: 102,
      head_sha: "2".repeat(40),
      created_at: "2026-12-07T02:00:00Z",
      started_at: "2026-12-07T02:00:00Z",
      conclusion: "failure",
      url: "https://github.com/cybermonklabs/legion/actions/runs/102",
      members: [],
      members_read_at: "2026-12-07T02:01:00Z",
      cause: { known: true, verdict: "lands", named: [], tests: [], cancelled: false },
    },
    {
      ...run,
      id: 103,
      head_sha: "3".repeat(40),
      created_at: "2026-12-07T03:00:00Z",
      started_at: "2026-12-07T03:00:00Z",
      conclusion: "cancelled",
      url: "https://github.com/cybermonklabs/legion/actions/runs/103",
      members: null,
      cause: null,
    },
  ],
  bot_runs: [],
  failures: [],
  diagnostics: [],
};

async function cli(argv: readonly string[], answer: MergeBotShadowV2) {
  const root = directory();
  const requests: string[] = [];
  let output = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "merge-bot-shadow-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: () => {},
      readText: () => {
        throw new Error("this call reads no file");
      },
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
          const url = new URL(new Request(input, init).url);
          requests.push(`${url.pathname}${url.search}`);
          if (url.pathname !== "/api/v2/merge-bot/shadow")
            return Response.json({ error: "unexpected route" }, { status: 500 });
          return Response.json(answer);
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, requests };
}

// The command reads the one /api/v2 route and prints the day: each group with its members' ranks,
// N, and each left-out pull request by its code (the lower pull request or the fact where
// the code has one, never the check's name); each run with its members and outcomes, the bot's
// group beside it, and its cause, a run whose failure names no member, a run whose members are
// unknown; and the day's verdict. A command that printed the check's free text would print
// "e2e private-name"; one that skipped unknown members would not say so.
test("dispatch merge-bot-shadow prints the bot's groups beside GitHub's merge-group runs", async () => {
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    report
  );
  expect(result.code, result.output).toBe(0);
  expect(result.requests).toEqual([
    "/api/v2/merge-bot/shadow?repo=cybermonklabs%2Flegion&day=2026-12-07",
  ]);
  for (const line of [
    "Groups the bot recorded: 1",
    "N=4; #11 (ACME-1, P1, board rank a0), #12 (an issue you do not see)",
    "left out: #13 check_not_passed, #14 waits_for_layer #11, #15 fact_not_read reviews",
    "GitHub's merge-group runs: 3",
    "- run 101 at 2026-12-07T01:00:00Z, failure, merge group 111111111111",
    "members, read at 2026-12-07T00:59:00Z: #11 (left_own_failure), #12 (outcome not recorded)",
    "beside the bot's group 0193f0aa-0000-7000-8000-000000000001",
    "cause: leaves; names #11; failed tests: //packages/envoy:api_test",
    "cause: lands; names no member",
    "members unknown: no queue read holds its merge group, or the only reads that hold it have places that repeat or skip",
    "The day stands as a print-only day.",
  ])
    expect(result.output).toContain(line);
  expect(result.output).not.toContain("e2e private-name");
  expect(result.output).not.toContain("not ended");
  const json = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07", "--json"],
    report
  );
  expect(JSON.parse(json.output)).toEqual(report);
});

// A day that fails prints each reason with its detail in place of the line that it stands. A
// command that printed "stands" whatever failures holds fails here.
test("dispatch merge-bot-shadow names each reason a day fails", async () => {
  const failing: MergeBotShadowV2 = {
    ...report,
    groups: [],
    failures: [
      {
        kind: "no_group",
        detail: "the merge bot recorded no group of cybermonklabs/legion on 2026-12-07",
      },
      {
        kind: "memberships_unknown",
        detail: "no queue read holds the merge group of any of the 3 merge-group runs",
      },
    ],
  };
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    failing
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain("The day fails as a print-only day:");
  expect(result.output).toContain(
    "- no_group: the merge bot recorded no group of cybermonklabs/legion on 2026-12-07"
  );
  expect(result.output).toContain("- memberships_unknown: no queue read holds");
  expect(result.output).not.toContain("stands");
});

// A day of another form is refused before any request.
test("dispatch merge-bot-shadow refuses a day that is no UTC date", async () => {
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "yesterday"],
    report
  );
  expect(result.code).not.toBe(0);
  expect(result.requests).toEqual([]);
  expect(result.output + result.requests.join("")).not.toContain("/api/v2/merge-bot/shadow");
});

test("dispatch merge-bot-shadow prints each comparison difference with its reason", async () => {
  const comparison = structuredClone(report);
  comparison.runs[0].differences = [
    {
      kind: "github_only",
      number: 13,
      github: "member",
      bot: "left_out",
      reason: "check_not_passed",
    },
    {
      kind: "bot_only",
      number: 12,
      github: "absent",
      bot: "member",
      reason: "not_in_github_group",
    },
    { kind: "order", number: 0, github: "#11, #14", bot: "#14, #11", reason: "admission_order" },
    {
      kind: "outcome",
      number: 11,
      github: "landed",
      bot: "remove",
      reason: "bot_cause_names_member",
    },
  ];
  comparison.runs[1].cause = {
    known: false,
    verdict: "unknown",
    named: [],
    tests: [],
    cancelled: false,
  };
  comparison.runs[1].differences = [
    { kind: "unknown", number: 0, github: "known members", bot: "unknown", reason: "no_bot_group" },
  ];
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    comparison
  );
  expect(result.code, result.output).toBe(0);
  for (const line of [
    "github_only #13: GitHub member; bot left_out; reason: check_not_passed",
    "bot_only #12: GitHub absent; bot member; reason: not_in_github_group",
    "order: GitHub #11, #14; bot #14, #11; reason: admission_order",
    "outcome #11: GitHub landed; bot remove; reason: bot_cause_names_member",
    "unknown: GitHub known members; bot unknown; reason: no_bot_group",
    "cause unknown: no known cause recorded for this run and attempt",
  ])
    expect(result.output).toContain(line);
  expect(result.output).not.toContain("e2e private-name");
});

test("dispatch merge-bot-shadow keeps an actual run separate from an untested proposal", async () => {
  for (const conclusion of ["success", "failure"]) {
    const comparison = structuredClone(report);
    comparison.runs = [comparison.runs[0]];
    const actual = comparison.runs[0];
    actual.conclusion = conclusion;
    actual.bot_verdict = "not_tested";
    actual.members = [{ number: 11, head: "h11", position: 1, outcome: null }];
    actual.cause = conclusion === "success" ? null : actual.cause;
    actual.differences = [
      {
        kind: "unknown",
        number: 11,
        github: "unknown",
        bot: "not_tested",
        reason: "outcome_not_recorded",
      },
      {
        kind: "bot_only",
        number: 12,
        github: "absent",
        bot: "member",
        reason: "not_in_github_group",
      },
    ];
    const result = await cli(
      ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
      comparison
    );
    expect(result.code, result.output).toBe(0);
    expect(result.output).toContain(
      `- run 101 at 2026-12-07T01:00:00Z, ${conclusion}, merge group`
    );
    expect(result.output).toContain(
      "bot verdict: not_tested (this run did not test the proposed group)"
    );
    expect(result.output).toContain(
      "bot_only #12: GitHub absent; bot member; reason: not_in_github_group"
    );
    if (conclusion === "failure") {
      expect(result.output).toContain(
        "run cause: leaves; names #11; failed tests: //packages/envoy:api_test"
      );
    }
    expect(result.output).not.toContain("bot verdict: lands");
    expect(result.output).not.toContain("bot verdict: leaves");
  }
});

test("dispatch merge-bot-shadow prints a changed base as a group-wide head difference", async () => {
  const comparison = structuredClone(report);
  comparison.runs = [comparison.runs[0]];
  comparison.runs[0].bot_verdict = "not_tested";
  comparison.runs[0].differences = [
    { kind: "head", number: 0, github: "base base-a", bot: "base base-b", reason: "head_changed" },
  ];
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    comparison
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain(
    "head: GitHub base base-a; bot base base-b; reason: head_changed"
  );
  expect(result.output).not.toContain("head #0");
  expect(result.output).toContain(
    "bot verdict: not_tested (this run did not test the proposed group)"
  );
});

test("dispatch merge-bot-shadow never calls a Verification failure a standing day", async () => {
  for (const kind of [
    "no_group",
    "no_run",
    "memberships_unknown",
    "bot_ran_ci",
    "day_not_over",
  ] as const) {
    const failing = structuredClone(report);
    failing.groups[0].members = [];
    failing.failures = [{ kind, detail: "the required comparison evidence is missing" }];
    const result = await cli(
      ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
      failing
    );
    expect(result.code, result.output).toBe(0);
    expect(result.output).toContain("The day fails as a print-only day:");
    expect(result.output).toContain(`- ${kind}: the required comparison evidence is missing`);
    expect(result.output).not.toContain("The day stands as a print-only day.");
  }
});

test("dispatch merge-bot-shadow diagnoses a cancelled match without inventing agreement", async () => {
  const failing = structuredClone(report);
  failing.runs[0].conclusion = "cancelled";
  failing.runs[0].bot_verdict = "unknown";
  failing.runs[0].cause = null;
  failing.runs[0].members =
    failing.runs[0].members?.map((member) => ({
      ...member,
      outcome: null,
    })) ?? null;
  failing.runs[1].bot_verdict = "not_tested";
  failing.diagnostics = [{ kind: "groups_not_tested", detail: "no known outcome was compared" }];
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    failing
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain("bot verdict: unknown");
  expect(result.output).toContain("- groups_not_tested: no known outcome was compared");
  expect(result.output).toContain("The day stands as a print-only day.");
  expect(result.output.toLowerCase()).not.toContain("agreed");
});

test("dispatch merge-bot-shadow names an ambiguous member entry without inventing agreement", async () => {
  const ambiguous = structuredClone(report);
  ambiguous.runs[0].bot_group = null;
  ambiguous.runs[0].bot_group_at = null;
  ambiguous.runs[0].bot_members = null;
  ambiguous.runs[0].bot_verdict = "not_tested";
  ambiguous.runs[0].differences = [
    {
      kind: "unknown",
      number: 0,
      github: "queue read unnamed",
      bot: "not compared",
      reason: "fact_not_read",
    },
  ];
  ambiguous.diagnostics = [
    { kind: "groups_not_tested", detail: "the member's entry is ambiguous" },
  ];
  const result = await cli(
    ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
    ambiguous
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain(
    "unknown: GitHub queue read unnamed; bot not compared; reason: fact_not_read"
  );
  expect(result.output).toContain("bot verdict: not_tested");
  expect(result.output).toContain("The day stands as a print-only day.");
  expect(result.output.toLowerCase()).not.toContain("agreed");
});

test("dispatch merge-bot-shadow keeps a no-failure day standing with its cause diagnostic", async () => {
  for (const unknown of [false, true]) {
    const standing = structuredClone(report);
    standing.runs = [standing.runs[0]];
    const observed = standing.runs[0];
    observed.conclusion = unknown ? "failure" : "success";
    observed.bot_verdict = unknown ? "unknown" : "lands";
    observed.cause = unknown
      ? { known: false, verdict: "unknown", named: [], tests: [], cancelled: false }
      : null;
    observed.members =
      observed.members?.map((member) => ({
        ...member,
        outcome: null,
      })) ?? null;
    observed.differences = [
      {
        kind: "unknown",
        number: 11,
        github: "unknown",
        bot: observed.bot_verdict,
        reason: "outcome_not_recorded",
      },
    ];
    standing.diagnostics = [
      ...(unknown
        ? [{ kind: "groups_not_tested" as const, detail: "no known outcome was compared" }]
        : []),
      { kind: "no_known_cause", detail: "no failed run has a known cause" },
    ];
    const result = await cli(
      ["merge-bot-shadow", "--repo", "cybermonklabs/legion", "--day", "2026-12-07"],
      standing
    );
    expect(result.code, result.output).toBe(0);
    expect(result.output).toContain("The day stands as a print-only day.");
    expect(result.output).toContain("Diagnostics:");
    expect(result.output).toContain("- no_known_cause: no failed run has a known cause");
    if (unknown)
      expect(result.output).toContain("- groups_not_tested: no known outcome was compared");
    expect(result.output).not.toContain("The day fails");
    expect(result.output.toLowerCase()).not.toContain("agreed");
    expect(result.output.toLowerCase()).not.toContain("agreement");
  }
});
