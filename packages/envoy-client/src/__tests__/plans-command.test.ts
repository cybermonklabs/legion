import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  type FinishedIssue,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  type PlanRating,
  type PlanRecord,
  PROJECT_KEY_RULE,
  type ProjectPlans,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  type FakeDispatchServer,
  fakeDispatchFetch,
  startFakeDispatch,
} from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool } from "../dispatch-execute";

const TOKEN = fixtureSecret("dsp");
const emptyTaskBrief = { guidance: { skills: "", docs: "" }, role_prompt: null };

function defaultPlan(issue: string, id: string): PlanRecord {
  return {
    id,
    issue,
    generation: 1,
    source: "default",
    artifact_id: null,
    version: null,
    tasks: [
      {
        ...emptyTaskBrief,
        id: "default",
        needs: null,
        attesters: null,
        steps: ["planner", "implementer", "tester", "reviewer", "acceptance:owner"],
      },
    ],
  };
}

const ratedOnce: FinishedIssue = {
  issue: "INFRA-12",
  title: "Retry failed webhook deliveries",
  closed_at: "2026-11-16T12:00:00Z",
  plan: defaultPlan("INFRA-12", "6b1f0c3e-2d4a-5e8b-9c7d-1a2b3c4d5e6f"),
  ratings: [
    {
      rating: 4,
      reason: "The plan fit the work; the review sent it back once.",
      step_id: "8d2e4f6a-1b3c-5d7e-9f0a-2b4c6d8e0f1a",
      ended_at: "2026-11-16T11:50:00Z",
    },
  ],
  started_at: "2026-11-16T10:30:00Z",
  ended_at: "2026-11-16T12:00:00Z",
  duration_seconds: 5400,
  failed_steps: 1,
  set_model_steps: { on: 0, off: 0, unknown: 0 },
  fixes: 2,
  experiment: null,
  variant: null,
};

const ownerPlan: PlanRecord = {
  id: "3c5e7a9b-4d6f-5a8c-8e0b-2d4f6a8c0e1b",
  issue: "INFRA-11",
  generation: 2,
  source: "owner",
  artifact_id: "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d",
  version: 3,
  tasks: [
    {
      ...emptyTaskBrief,
      id: "server",
      steps: ["implementer", "reviewer"],
      needs: [],
      attesters: [{ task: "web", place: 2 }],
    },
    { ...emptyTaskBrief, id: "api", steps: ["implementer:api"], needs: ["server"], attesters: [] },
    { ...emptyTaskBrief, id: "web", steps: ["implementer:web", "tester"], needs: ["api"], attesters: [] },
  ],
};

const unrated: FinishedIssue = {
  issue: "INFRA-11",
  title: "Document the retry",
  closed_at: "2026-11-15T08:00:00Z",
  plan: ownerPlan,
  ratings: [],
  started_at: "2026-11-15T06:55:00Z",
  ended_at: "2026-11-15T07:57:05Z",
  duration_seconds: 3725,
  failed_steps: 0,
  set_model_steps: { on: 0, off: 0, unknown: 0 },
  fixes: 0,
  experiment: null,
  variant: null,
};

const ratedThrice: FinishedIssue = {
  ...ratedOnce,
  issue: "INFRA-13",
  plan: defaultPlan("INFRA-13", "7c2a1d4f-3e5b-5f9c-8d1e-2b3c4d5e6f70"),
  closed_at: "2026-11-17T09:00:00Z",
  ratings: [
    {
      rating: 4,
      reason: "The plan fit the first merge.",
      step_id: "9e0f1a2b-3c4d-5e6f-8a7b-9c0d1e2f3a4b",
      ended_at: "2026-11-17T05:10:00Z",
    },
    {
      rating: 2,
      reason: "The plan had no test step.",
      step_id: "1a2b3c4d-5e6f-5a7b-8c9d-0e1f2a3b4c5d",
      ended_at: "2026-11-17T07:00:00Z",
    },
    {
      rating: 5,
      reason: 'It said "ship it"\nand it shipped.',
      step_id: "5c6d7e8f-9a0b-5c1d-8e2f-3a4b5c6d7e8f",
      ended_at: "2026-11-17T08:55:00Z",
    },
  ],
  started_at: "2026-11-17T03:47:00Z",
  ended_at: "2026-11-17T08:55:00Z",
  duration_seconds: 18480,
  failed_steps: 0,
  fixes: 0,
};

const neverRan: FinishedIssue = {
  issue: "INFRA-9",
  title: "Closed by hand",
  closed_at: "2026-11-14T08:00:00Z",
  plan: null,
  ratings: [],
  started_at: null,
  ended_at: null,
  duration_seconds: null,
  failed_steps: 0,
  set_model_steps: { on: 0, off: 0, unknown: 0 },
  fixes: 0,
  experiment: null,
  variant: null,
};

const uncountedTime: FinishedIssue = {
  ...ratedOnce,
  issue: "INFRA-10",
  plan: { ...defaultPlan("INFRA-10", "8d3b2e5a-4f6c-5a0d-9e2f-3c4d5e6f7a81"), generation: 2 },
  closed_at: "2026-11-14T09:00:00Z",
  ratings: [
    {
      rating: 3,
      reason: "Enough.",
      step_id: "4d5e6f7a-8b9c-5d0e-8f1a-3b4c5d6e7f80",
      ended_at: "2026-11-14T08:50:00Z",
    },
  ],
  started_at: "2026-11-14T08:58:00Z",
  ended_at: "2026-11-14T08:55:00Z",
  duration_seconds: null,
  failed_steps: 2,
  fixes: 0,
};

const otherProject: FinishedIssue = {
  issue: "ACME-3",
  title: "Rotate the signing key",
  closed_at: "2026-11-13T17:00:00Z",
  plan: {
    id: "2b4d6f8a-0c1e-5a3b-9d5f-7a9b1c3d5e7f",
    issue: "ACME-3",
    generation: 1,
    source: "owner",
    artifact_id: "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b",
    version: 1,
    tasks: [{ ...emptyTaskBrief, id: "keys", needs: [], attesters: [], steps: ["implementer", "tester"] }],
  },
  ratings: [
    {
      rating: 2,
      reason: "The plan left out the rollback.",
      step_id: "6c7d8e9f-0a1b-5c2d-8e3f-4a5b6c7d8e9f",
      ended_at: "2026-11-13T16:40:00Z",
    },
  ],
  started_at: "2026-11-13T14:05:00Z",
  ended_at: "2026-11-13T16:40:00Z",
  duration_seconds: 9300,
  failed_steps: 3,
  set_model_steps: { on: 0, off: 0, unknown: 0 },
  fixes: 0,
  experiment: null,
  variant: null,
};

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

function plansPath(project: string): string {
  return `/api/v1/projects/${project}/plans`;
}

async function readPlans(args: Record<string, unknown>, answer: ProjectPlans) {
  const dispatch = fakeDispatchFetch({ routes: { [plansPath("INFRA")]: answer } });
  const result = await executeDispatchTool({
    tool: "dispatch_plans",
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    env: {},
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: dispatch.fetchImpl,
  });
  return {
    result,
    requests: dispatch.calls.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`),
  };
}

function defaultHeader(project: string, listed: number, planned: number, finished: number): string {
  return `${project}: ${listed} of ${planned} finished issues with a plan or a rating; ${finished} finished in all; --since <RFC 3339 time> prints every finished issue closed since then`;
}

const DEFAULT_QUERY = "planned_or_rated=true&limit=20";

function finishedRun(issue: FinishedIssue, first: number, count: number): FinishedIssue[] {
  return Array.from({ length: count }, (_, place) => ({
    ...issue,
    issue: `INFRA-${first - place}`,
    closed_at: new Date(Date.parse("2026-11-20T12:00:00Z") - place * 3_600_000)
      .toISOString()
      .replace(".000Z", "Z"),
  }));
}

describe("dispatch plans", () => {
  test("prints chosen task and step plans with combined attempt, failure and fix counts", async () => {
    const taskPlan: PlanRecord = {
      ...ownerPlan,
      id: "f7d7cacc-bc44-487f-8e47-3b31f535cf9c",
      issue: ratedOnce.issue,
      version: 3,
      tasks: [
        { ...emptyTaskBrief, id: "join", role: "joiner", needs: [], attesters: [] },
        { ...emptyTaskBrief, id: "review", role: "reviewer", needs: ["join"], attesters: [] },
      ],
    };
    const issue = {
      ...ratedOnce,
      plan: taskPlan,
      plans: [
        taskPlan,
        { ...taskPlan, version: 2 },
        defaultPlan(ratedOnce.issue, "previous-default-plan"),
      ],
      attempts: 6,
      failed_steps: 1,
      failures: 2,
      fixes: 1,
    };
    const { result } = await readPlans({ project: "INFRA" }, { project: "INFRA", issues: [issue] });
    expect(result.text).toContain(
      "run 2 plan owner (2 tasks: join:joiner review:reviewer) version 3 | run 2 plan owner (2 tasks: join:joiner review:reviewer) version 2"
    );
    expect(result.text).toContain("run 1 plan default");
    expect(result.text).toContain("time 1h30m attempts 6 failures 2");
    expect(result.text).toContain("fixes 1");
    expect(result.text).toContain(
      'ratings 4/5 "The plan fit the work; the review sent it back once."'
    );
  });

  test("keeps the legacy plans text when a step-only issue has combined counts and plan history", async () => {
    const earlier = defaultPlan(ratedOnce.issue, "older-step-plan");
    const plan = { ...defaultPlan(ratedOnce.issue, "latest-step-plan"), generation: 2 };
    const issue = {
      ...ratedOnce,
      plan,
      plans: [plan, earlier],
      attempts: 7,
      failures: 1,
    };
    const { result } = await readPlans(
      { project: "INFRA", since: "1970-01-01T00:00:00Z" },
      { project: "INFRA", issues: [issue] }
    );
    expect(result.text.split("\n")).toEqual([
      "INFRA: 1 finished issues",
      'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0 fixes 2',
    ]);
    expect(result.details).toEqual({ project: "INFRA", issues: [issue] });
  });

  // If this test fails because it is brittle, delete it.
  test("with no since, it asks for the 20 newest finished issues with a plan or a rating, and prints Dispatch's counts", async () => {
    const planned = finishedRun(ratedOnce, 125, 20);
    const answer: ProjectPlans = {
      project: "INFRA",
      issues: planned,
      total: 25,
      finished_total: 3567,
    };

    const { result, requests } = await readPlans({ project: "INFRA" }, answer);

    expect(requests).toEqual([`GET /api/v1/projects/INFRA/plans?${DEFAULT_QUERY}`]);
    const lines = result.text.split("\n");
    expect(lines[0]).toBe(defaultHeader("INFRA", 20, 25, 3567));
    expect(lines.slice(1).map((line) => line.split(" ")[0])).toEqual(
      planned.map((issue) => issue.issue)
    );
    expect(result.details).toEqual({ project: "INFRA", issues: planned });
  });

  // If this test fails because it is brittle, delete it.
  test("a Dispatch that answers every finished issue and no count still prints the 20 newest with a plan or a rating, and counts them", async () => {
    const planned = finishedRun(ratedOnce, 125, 25);
    const unplanned = finishedRun(neverRan, 99, 10);
    const issues = [
      planned[0],
      ...unplanned.slice(0, 5),
      ...planned.slice(1),
      ...unplanned.slice(5),
    ];
    const answer: ProjectPlans = { project: "INFRA", issues };

    const { result, requests } = await readPlans({ project: "INFRA" }, answer);

    expect(requests).toEqual([`GET /api/v1/projects/INFRA/plans?${DEFAULT_QUERY}`]);
    const lines = result.text.split("\n");
    expect(lines[0]).toBe(defaultHeader("INFRA", 20, 25, 35));
    expect(lines.slice(1).map((line) => line.split(" ")[0])).toEqual(
      planned.slice(0, 20).map((issue) => issue.issue)
    );
    expect(result.details).toEqual({ project: "INFRA", issues: planned.slice(0, 20) });
  });

  test("an explicit since prints every finished issue of its window, those with no plan too, under the plain header", async () => {
    const issues = [...finishedRun(ratedOnce, 125, 25), neverRan];
    const answer: ProjectPlans = { project: "INFRA", issues };

    const { result, requests } = await readPlans(
      { project: "INFRA", since: "2026-11-01T00:00:00Z" },
      answer
    );

    expect(requests).toEqual(["GET /api/v1/projects/INFRA/plans?since=2026-11-01T00%3A00%3A00Z"]);
    const lines = result.text.split("\n");
    expect(lines[0]).toBe("INFRA: 26 finished issues");
    expect(lines).toHaveLength(27);
    expect(lines[26]).toBe(
      "INFRA-9 closed 2026-11-14T08:00:00Z plan none ratings none time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0"
    );
    expect(result.details).toEqual({ project: "INFRA", issues });
  });

  // If this test fails because it is brittle, delete it.
  test("a blank since, or one of spaces alone, asks for the 20 newest with a plan or a rating, under the default header", async () => {
    for (const since of ["", "   "]) {
      const answer: ProjectPlans = {
        project: "INFRA",
        issues: [ratedOnce, unrated],
        total: 2,
        finished_total: 40,
      };

      const { result, requests } = await readPlans({ project: "INFRA", since }, answer);

      expect(requests, JSON.stringify(since)).toEqual([
        `GET /api/v1/projects/INFRA/plans?${DEFAULT_QUERY}`,
      ]);
      expect(result.text.split("\n")[0], JSON.stringify(since)).toBe(
        defaultHeader("INFRA", 2, 2, 40)
      );
    }
  });

  // If this test fails because it is brittle, delete it.
  test("prints a header, then one line per finished issue, a rated one and an unrated one", async () => {
    const answer: ProjectPlans = { project: "INFRA", issues: [ratedOnce, unrated] };

    const { result, requests } = await readPlans({ project: "INFRA" }, answer);

    expect(requests).toEqual([`GET /api/v1/projects/INFRA/plans?${DEFAULT_QUERY}`]);
    expect(result.text).toBe(
      [
        defaultHeader("INFRA", 2, 2, 2),
        'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0 fixes 2',
        "INFRA-11 closed 2026-11-15T08:00:00Z plan owner (3 tasks: implementer reviewer) ratings none time 1h2m failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
      ].join("\n")
    );
    expect(result.details).toEqual({ project: "INFRA", issues: [ratedOnce, unrated] });
  });

  // If this test fails because it is brittle, delete it.
  test("an issue prints its three counts after its failed steps", async () => {
    const answer: ProjectPlans = {
      project: "INFRA",
      issues: [
        { ...ratedOnce, set_model_steps: { on: 3, off: 1, unknown: 0 } },
        { ...unrated, set_model_steps: { on: 2, off: 1, unknown: 2 } },
      ],
    };

    const { result } = await readPlans({ project: "INFRA" }, answer);

    const lines = result.text.split("\n");
    expect(lines[1]).toEndWith(" time 1h30m failed steps 1 on set model 3 off 1 unknown 0 fixes 2");
    expect(lines[2]).toEndWith(
      " ratings none time 1h2m failed steps 0 on set model 2 off 1 unknown 2 fixes 0"
    );
    expect(result.details).toEqual({ project: "INFRA", issues: answer.issues });
  });

  test("an answer with no set_model_steps prints - for each of the three counts", async () => {
    const { set_model_steps: _counts, ...older } = unrated;

    const { result } = await readPlans(
      { project: "INFRA" },
      { project: "INFRA", issues: [older as FinishedIssue] }
    );

    expect(result.text.split("\n")[1]).toEndWith(
      " ratings none time 1h2m failed steps 0 on set model - off - unknown - fixes 0"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("an issue a Dispatch that counts no fixes answers ends at its three counts", async () => {
    const { fixes: _counted, ...noCount } = ratedOnce;
    const answer: ProjectPlans = {
      project: "INFRA",
      issues: [noCount as FinishedIssue, { ...unrated, fixes: 0 }],
    };

    const { result } = await readPlans({ project: "INFRA" }, answer);

    expect(result.text.split("\n")).toEqual([
      defaultHeader("INFRA", 2, 2, 2),
      'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0',
      "INFRA-11 closed 2026-11-15T08:00:00Z plan owner (3 tasks: implementer reviewer) ratings none time 1h2m failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
    ]);
    expect(result.details).toEqual({
      project: "INFRA",
      issues: [noCount, { ...unrated, fixes: 0 }],
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an issue whose answer leaves a member out prints the words for it in that member's place", async () => {
    const drawn: FinishedIssue = { ...ratedOnce, experiment: "planning", variant: "b" };
    const whole =
      'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0 fixes 2 variant planning/b';
    for (const [member, part, printed] of [
      [
        "plan",
        "plan default (1 tasks: planner implementer tester reviewer acceptance:owner)",
        "plan left out by Dispatch",
      ],
      [
        "ratings",
        'ratings 4/5 "The plan fit the work; the review sent it back once."',
        "ratings left out by Dispatch",
      ],
      ["duration_seconds", "time 1h30m", "time left out by Dispatch"],
      ["failed_steps", "failed steps 1", "failed steps left out by Dispatch"],
      ["set_model_steps", "on set model 0 off 0 unknown 0", "on set model - off - unknown -"],
      ["fixes", " fixes 2", ""],
      ["experiment", " variant planning/b", ""],
      ["variant", " variant planning/b", ""],
    ] as const) {
      const { [member]: _left, ...kept } = drawn;
      const { result } = await readPlans(
        { project: "INFRA" },
        { project: "INFRA", issues: [kept as FinishedIssue] }
      );

      expect(result.text.split("\n")[1], member).toBe(whole.replace(part, printed));
    }
  });

  // If this test fails because it is brittle, delete it.
  test("an issue in an experiment prints its variant on its line, and another prints none", async () => {
    const drawn: FinishedIssue = { ...ratedOnce, experiment: "planning", variant: "b" };
    const answer: ProjectPlans = { project: "INFRA", issues: [drawn, unrated] };

    const { result } = await readPlans({ project: "INFRA" }, answer);

    expect(result.text.split("\n")).toEqual([
      defaultHeader("INFRA", 2, 2, 2),
      'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0 fixes 2 variant planning/b',
      "INFRA-11 closed 2026-11-15T08:00:00Z plan owner (3 tasks: implementer reviewer) ratings none time 1h2m failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
    ]);
  });

  test("an issue with three ratings lists each in the order the retros ran, each reason one JSON string", async () => {
    const answer: ProjectPlans = { project: "INFRA", issues: [ratedThrice] };

    const { result } = await readPlans({ project: "INFRA" }, answer);

    expect(result.text.split("\n")).toEqual([
      defaultHeader("INFRA", 1, 1, 1),
      'INFRA-13 closed 2026-11-17T09:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the first merge.", 2/5 "The plan had no test step.", 5/5 "It said \\"ship it\\"\\nand it shipped." time 5h8m failed steps 0 on set model 0 off 0 unknown 0 fixes 0',
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("each rating prints out of the most of the contract's scale", async () => {
    const [least, most] = [LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST];
    const answer: ProjectPlans = {
      project: "INFRA",
      issues: [
        {
          ...ratedThrice,
          ratings: [
            {
              rating: most,
              reason: "The plan fit the first merge.",
              step_id: "5a6b7c8d-9e0f-5a1b-8c2d-3e4f5a6b7c8d",
              ended_at: "2026-11-17T05:10:00Z",
            },
            {
              rating: least,
              reason: "The plan sent the second merge back.",
              step_id: "0b1c2d3e-4f5a-5b6c-9d7e-8f9a0b1c2d3e",
              ended_at: "2026-11-17T07:00:00Z",
            },
            {
              rating: least + 1,
              reason: "The plan had no rollback step.",
              step_id: "9f0a1b2c-3d4e-5f6a-8b7c-9d0e1f2a3b4c",
              ended_at: "2026-11-17T08:55:00Z",
            },
          ],
        },
      ],
    };

    const { result } = await readPlans({ project: "INFRA" }, answer);

    expect(result.text.split("\n")).toEqual([
      defaultHeader("INFRA", 1, 1, 1),
      `INFRA-13 closed 2026-11-17T09:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings ${most}/${most} "The plan fit the first merge.", ${least}/${most} "The plan sent the second merge back.", ${least + 1}/${most} "The plan had no rollback step." time 5h8m failed steps 0 on set model 0 off 0 unknown 0 fixes 0`,
    ]);
  });

  test("a reason holding U+0085, U+2028 or U+2029 prints each one escaped, the same JSON string", async () => {
    for (const [reason, printed] of [
      [
        "The plan fit.\u0085The review did not.\u0085The merge did.",
        '"The plan fit.\\u0085The review did not.\\u0085The merge did."',
      ],
      [
        "The plan fit.\u2028The review did not.\u2028The merge did.",
        '"The plan fit.\\u2028The review did not.\\u2028The merge did."',
      ],
      [
        "The plan fit.\u2029The review did not.\u2029The merge did.",
        '"The plan fit.\\u2029The review did not.\\u2029The merge did."',
      ],
      [
        "Tasks.\u2028Steps.\u0085Roles.\u2029Agents.\u2028\u0085\u2029Done.",
        '"Tasks.\\u2028Steps.\\u0085Roles.\\u2029Agents.\\u2028\\u0085\\u2029Done."',
      ],
    ] as const) {
      const rating: PlanRating = {
        rating: 3,
        reason,
        step_id: "7e8f9a0b-1c2d-5e3f-8a4b-5c6d7e8f9a0b",
        ended_at: "2026-11-14T07:50:00Z",
      };
      const answer: ProjectPlans = {
        project: "INFRA",
        issues: [{ ...neverRan, ended_at: "2026-11-14T07:50:00Z", ratings: [rating] }],
      };

      const { result } = await readPlans({ project: "INFRA" }, answer);

      const lines = result.text.split("\n");
      expect(lines, printed).toEqual([
        defaultHeader("INFRA", 1, 1, 1),
        `INFRA-9 closed 2026-11-14T08:00:00Z plan none ratings 3/5 ${printed} time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0`,
      ]);
      const line =
        /^.* ratings 3\/5 (".*") time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0$/;
      const shown = line.exec(lines[1] ?? "")?.[1];
      expect(JSON.parse(shown ?? "null"), printed).toBe(reason);
    }
  });

  test("the issues print in the order Dispatch answers them, newest closed first, not by key", async () => {
    const answer: ProjectPlans = {
      project: "INFRA",
      issues: [
        { ...neverRan, issue: "INFRA-12", closed_at: "2026-11-17T10:00:00Z" },
        { ...neverRan, issue: "INFRA-9", closed_at: "2026-11-16T10:00:00Z" },
        { ...neverRan, issue: "INFRA-11", closed_at: "2026-11-15T10:00:00Z" },
      ],
    };

    const { result } = await readPlans({ project: "INFRA", since: "2026-11-01T00:00:00Z" }, answer);

    expect(result.text.split("\n")).toEqual([
      "INFRA: 3 finished issues",
      "INFRA-12 closed 2026-11-17T10:00:00Z plan none ratings none time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
      "INFRA-9 closed 2026-11-16T10:00:00Z plan none ratings none time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
      "INFRA-11 closed 2026-11-15T10:00:00Z plan none ratings none time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("an issue with no time prints time -, and one Legion never ran prints plan none too", async () => {
    const answer: ProjectPlans = { project: "INFRA", issues: [uncountedTime, neverRan] };

    const { result } = await readPlans({ project: "INFRA", since: "2026-11-01T00:00:00Z" }, answer);

    expect(result.text.split("\n")).toEqual([
      "INFRA: 2 finished issues",
      'INFRA-10 closed 2026-11-14T09:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 3/5 "Enough." time - failed steps 2 on set model 0 off 0 unknown 0 fixes 0',
      "INFRA-9 closed 2026-11-14T08:00:00Z plan none ratings none time - failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a null list reads as an empty one: no issue, no rating, no task", async () => {
    const empty: readonly ProjectPlans[] = [
      { project: "INFRA", issues: [] },
      { project: "INFRA", issues: null },
    ];
    for (const answer of empty) {
      const { result } = await readPlans({ project: "INFRA" }, answer);

      expect(result.text, JSON.stringify(answer)).toBe(defaultHeader("INFRA", 0, 0, 0));
      expect(result.details, JSON.stringify(answer)).toEqual({ project: "INFRA", issues: [] });
    }
    const nulls: ProjectPlans = {
      project: "INFRA",
      issues: [{ ...unrated, ratings: null, plan: { ...ownerPlan, tasks: null } }],
    };

    const { result } = await readPlans({ project: "INFRA" }, nulls);

    expect(result.text.split("\n")[1]).toBe(
      "INFRA-11 closed 2026-11-15T08:00:00Z plan owner (0 tasks: -) ratings none time 1h2m failed steps 0 on set model 0 off 0 unknown 0 fixes 0"
    );
  });

  test("since and until ride as the read's query, and the default list's filter and limit ride without since", async () => {
    const answer: ProjectPlans = { project: "INFRA", issues: [] };

    const both = await readPlans(
      { project: "INFRA", since: "2026-11-01T00:00:00Z", until: "2026-11-17T00:00:00Z" },
      answer
    );
    const sinceAlone = await readPlans({ project: "INFRA", since: "2026-11-01T00:00:00Z" }, answer);
    const untilAlone = await readPlans({ project: "INFRA", until: "2026-11-17T00:00:00Z" }, answer);
    const neither = await readPlans({ project: "INFRA" }, answer);

    expect(
      [both.requests, sinceAlone.requests, untilAlone.requests, neither.requests].flat()
    ).toEqual([
      "GET /api/v1/projects/INFRA/plans?since=2026-11-01T00%3A00%3A00Z&until=2026-11-17T00%3A00%3A00Z",
      "GET /api/v1/projects/INFRA/plans?since=2026-11-01T00%3A00%3A00Z",
      `GET /api/v1/projects/INFRA/plans?until=2026-11-17T00%3A00%3A00Z&${DEFAULT_QUERY}`,
      `GET /api/v1/projects/INFRA/plans?${DEFAULT_QUERY}`,
    ]);
  });

  test("time counts whole hours and the minutes left, rounded down", async () => {
    const lines: string[] = [];
    for (const [start, end, seconds] of [
      ["2026-11-14T06:00:00Z", "2026-11-14T06:00:00Z", 0],
      ["2026-11-14T06:00:00Z", "2026-11-14T06:00:59Z", 59],
      ["2026-11-14T06:00:00Z", "2026-11-14T06:59:59Z", 3599],
      ["2026-11-14T06:00:00Z", "2026-11-14T07:00:00Z", 3600],
      ["2026-11-14T06:00:00Z", "2026-11-15T07:01:01Z", 90061],
    ] as const) {
      const answer: ProjectPlans = {
        project: "INFRA",
        issues: [{ ...unrated, started_at: start, ended_at: end, duration_seconds: seconds }],
      };
      const { result } = await readPlans({ project: "INFRA" }, answer);
      lines.push((result.text.split("\n")[1] ?? "").replace(/.* time (\S+) .*/, "$1"));
    }

    expect(lines).toEqual(["0h0m", "0h0m", "0h59m", "1h0m", "25h1m"]);
  });
});

describe("dispatch plans on the command line", () => {
  const makeDirectory = temporaryDirectories("dispatch-plans");
  const servers: FakeDispatchServer<unknown>[] = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop();
  });

  let stateDir = "";
  beforeEach(() => {
    stateDir = makeDirectory();
  });

  function dispatchServing(): FakeDispatchServer<unknown> {
    const infra: ProjectPlans = { project: "INFRA", issues: [ratedOnce, unrated] };
    const acme: ProjectPlans = { project: "ACME", issues: [otherProject] };
    const server = startFakeDispatch({
      routes: { [plansPath("INFRA")]: infra, [plansPath("ACME")]: acme },
    });
    servers.push(server);
    return server;
  }

  function readsSince(server: FakeDispatchServer<unknown>, before: number): string[] {
    return server.reads.slice(before).map((url) => `${url.pathname}${url.search}`);
  }

  async function run(
    server: FakeDispatchServer<unknown>,
    argv: readonly string[],
    session: Readonly<Record<string, string>> = {}
  ): Promise<{ code: number; stdout: string }> {
    let stdout = "";
    const code = await runDispatchCli(
      argv,
      {
        HOME: stateDir,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-1",
        DISPATCH_URL: server.url,
        DISPATCH_TOKEN: TOKEN,
        DISPATCH_STATE_DIR: stateDir,
        ...session,
      },
      {
        stdout: (text) => {
          stdout += text;
        },
        stderr: () => {},
        readText: (path) => readFileSync(path, "utf-8"),
        cwd: stateDir,
      }
    );
    return { code, stdout };
  }

  const sessions: readonly Readonly<Record<string, string>>[] = [{}, { LEGION_ISSUE: "CORE-8" }];

  // If this test fails because it is brittle, delete it.
  test("--project reads that project's finished issues and prints them, exit 0, whatever LEGION_ISSUE names", async () => {
    const server = dispatchServing();
    for (const [project, printed] of [
      [
        "INFRA",
        [
          defaultHeader("INFRA", 2, 2, 2),
          'INFRA-12 closed 2026-11-16T12:00:00Z plan default (1 tasks: planner implementer tester reviewer acceptance:owner) ratings 4/5 "The plan fit the work; the review sent it back once." time 1h30m failed steps 1 on set model 0 off 0 unknown 0 fixes 2',
          "INFRA-11 closed 2026-11-15T08:00:00Z plan owner (3 tasks: implementer reviewer) ratings none time 1h2m failed steps 0 on set model 0 off 0 unknown 0 fixes 0",
        ],
      ],
      [
        "ACME",
        [
          defaultHeader("ACME", 1, 1, 1),
          'ACME-3 closed 2026-11-13T17:00:00Z plan owner (1 tasks: implementer tester) ratings 2/5 "The plan left out the rollback." time 2h35m failed steps 3 on set model 0 off 0 unknown 0 fixes 0',
        ],
      ],
    ] as const) {
      for (const session of sessions) {
        const label = `${project} ${JSON.stringify(session)}`;
        const before = server.reads.length;

        const { code, stdout } = await run(server, ["plans", "--project", project], session);

        expect(readsSince(server, before), label).toEqual([
          `/api/v1/projects/${project}/plans?${DEFAULT_QUERY}`,
        ]);
        expect(code, label).toBe(0);
        expect(stdout, label).toBe(`${printed.join("\n")}\n`);
      }
    }
  });

  test("--since and --until ride as the read's query, each alone or both, and neither when not given", async () => {
    const server = dispatchServing();
    const since = "2026-11-01T08:15:30Z";
    const until = "2026-11-17T06:30:45Z";
    const cases: readonly [readonly string[], string][] = [
      [[], `?${DEFAULT_QUERY}`],
      [["--since", since], "?since=2026-11-01T08%3A15%3A30Z"],
      [["--until", until], `?until=2026-11-17T06%3A30%3A45Z&${DEFAULT_QUERY}`],
      [
        ["--since", since, "--until", until],
        "?since=2026-11-01T08%3A15%3A30Z&until=2026-11-17T06%3A30%3A45Z",
      ],
    ];
    for (const [bounds, query] of cases) {
      const before = server.reads.length;

      const { code } = await run(server, ["plans", "--project", "INFRA", ...bounds]);

      expect(readsSince(server, before), bounds.join(" ")).toEqual([
        `/api/v1/projects/INFRA/plans${query}`,
      ]);
      expect(code, bounds.join(" ")).toBe(0);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a project that is not a key is refused once, sending nothing, exit 2", async () => {
    const server = dispatchServing();
    for (const session of sessions) {
      const before = server.reads.length;

      const { code, stdout } = await run(server, ["plans", "--project", "infra"], session);

      expect(readsSince(server, before), JSON.stringify(session)).toEqual([]);
      expect(code, JSON.stringify(session)).toBe(2);
      expect(stdout, JSON.stringify(session)).toContain(
        "dispatch plans was not called: 1 problem\n"
      );
      expect(
        stdout.split(`project is not a project key: ${PROJECT_KEY_RULE}`),
        JSON.stringify(session)
      ).toHaveLength(2);
    }
  });
});
