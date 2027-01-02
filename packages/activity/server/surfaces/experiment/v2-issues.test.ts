import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { absentShareSample } from "../../compare/issue-samples";
import type { IssueContribution } from "../../compare/issues";
import { design } from "../../compare/method";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { createSources } from "../../sources";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import { day, hour } from "./read.fixture";
import {
  type IssueHour,
  type IssueSession,
  parityHours,
  paritySessions,
  provedIssueModel,
  publishSplit,
  splitStore,
} from "./v2-issues.fixture";
import { verifiedComparisonReader, verifiedRoutes } from "./v2-tools.fixture";

const label = "ACME/experiment:forest-exp-a";
const c = (numerator: number, denominator: number): IssueContribution => ({
  numerator,
  denominator,
});

/**
 * The archived study's own `loadPopulation`, `loadIssueData` and `buildWindow` (plan v7.5 archive,
 * `data75.ts`, `issues75.ts`, `lib6.ts`, `cal-orig-export.ts`) on the parity data set's study files,
 * window [00:00, 04:00): each measure's N and D per issue, issues ACME-1, ACME-2, ACME-3, as the run
 * printed them. It gave issueStatus "ok", 18 lines, none unmatched, no session hour whose lines
 * miss its open time, no tool share, and no measure with unknown tool work.
 */
const study: Record<string, IssueContribution[]> = {
  "part_share:work": [
    c(6000000, 9900000),
    c(2744444.4444444445, 5600000),
    c(7833332.666666667, 9199999),
  ],
  "part_share:waiting": [
    c(2900000, 9900000),
    c(2655555.5555555555, 5600000),
    c(1294444.138888889, 9199999),
  ],
  "part_share:stalled": [c(300000, 9900000), c(0, 5600000), c(36111.09722222222, 9199999)],
  "part_share:interrupted": [
    c(233333.33333333334, 9900000),
    c(66666.66666666666, 5600000),
    c(0, 9199999),
  ],
  "part_share:outside_classifier": [
    c(233333.33333333334, 9900000),
    c(66666.66666666666, 5600000),
    c(0, 9199999),
  ],
  "part_share:residual_gap": [
    c(116666.66666666667, 9900000),
    c(33333.33333333333, 5600000),
    c(36110.375000277774, 9199999),
  ],
  "part_share:unknown": [
    c(116666.66666666667, 9900000),
    c(33333.33333333333, 5600000),
    c(0, 9199999),
  ],
  "role_share:implementer": [
    c(5500000, 6000000),
    c(500000, 2744444.4444444445),
    c(7833332.666666667, 7833332.666666667),
  ],
  "role_share:reviewer": [
    c(500000, 6000000),
    c(2244444.4444444445, 2744444.4444444445),
    c(0, 7833332.666666667),
  ],
};

test("a whole window's issue contributions equal the calibration study's on the same data, exactly", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  // A session outside the selection, whose split was kept: none of its time is the selection's.
  model.db.run("INSERT INTO experiment_issue_time_sessions VALUES ('box-2', 'sess-d', ?, ?)", [
    day.from,
    day.to,
  ]);
  for (let at = day.from; at < day.from + 4 * hour; at += hour)
    model.db.run(
      `INSERT INTO experiment_issue_time VALUES ('box-2', 'sess-d', ?, 'ACME-9', 'claim', '["ACME-9"]', ${hour})`,
      [at]
    );
  const item = await verifiedComparisonReader(model as never)(label, day.from, day.from + 4 * hour);
  const issues = item.issues ?? {};
  expect(Object.fromEntries(Object.keys(study).map((name) => [name, issues[name]]))).toEqual(study);
  // The parts that session hours do not split keep the item reader's reason, word for word.
  expect(issues["part_share:model_work"]).toEqual({
    reason: "session hours give no model time net of failed requests",
  });
  expect(Object.keys(issues).filter((name) => name.startsWith("tool_share:"))).toEqual([]);
});

const hourAt = (index: number) => day.from + index * hour;
const routeSessions: IssueSession[] = [
  {
    host: "box-1",
    sessionId: "route-1",
    role: "implementer",
    memberFrom: hourAt(0),
    span: [hourAt(0), hourAt(8)],
  },
  {
    host: "box-1",
    sessionId: "route-2",
    role: "implementer",
    memberFrom: hourAt(0),
    span: [hourAt(0), hourAt(8)],
  },
];
/** The hours of one session from hour `start`, wholly on its one issue, with the given work each hour. */
const wholeHours = (
  sessionId: string,
  key: string,
  works: readonly number[],
  start = 0
): IssueHour[] =>
  works.map((work, k) => ({
    host: "box-1",
    sessionId,
    hour: hourAt(start + k),
    open: hour,
    parts: [work, hour - work, 0, 0, 0, 0, 0],
    rows: [[key, "claim", [key], hour]],
  }));
/** Eight hours of the two route sessions, route-1 on ACME-1 and route-2 on ACME-2. */
const routeHours = (first: readonly number[], second: readonly number[]): IssueHour[] => [
  ...wholeHours("route-1", "ACME-1", first),
  ...wholeHours("route-2", "ACME-2", second),
];
/** The before hours: ACME-1 works 1/6 of its open time and ACME-2 1/4, unequally each hour. */
const before = {
  first: [400_000, 800_000, 600_000, 600_000],
  second: [700_000, 1_100_000, 900_000, 900_000],
};

type Form = "before_after" | "two_selections";

const comparisonPath = "/api/v2/activity/experiment-comparison";
/** The route's answer for `experiment` comparing [00:00, 04:00) with [04:00, 08:00) in `form`. */
async function comparison(model: Model, form: Form = "before_after", experiment = label) {
  const url = new URL(comparisonPath, "http://activity.test");
  for (const [key, value] of Object.entries({
    experiment,
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T04:00:00Z",
    compare_from: "2026-12-26T04:00:00Z",
    compare_to: "2026-12-26T08:00:00Z",
    ...(form === "before_after" ? { change_at: "2026-12-26T04:00:00Z" } : {}),
  }))
    url.searchParams.set(key, value);
  const response = await createHandler(verifiedRoutes(model))(
    new Request(url, { headers: { "Tailscale-User-Login": "operator@example.com" } })
  );
  expect(response.status).toBe(200);
  return (await response.json()) as {
    method: { smallest_open_hours: Record<string, number | null> };
    measures: Record<string, unknown>[];
  };
}

/** The route's result for `measure` comparing [00:00, 04:00) with [04:00, 08:00) in `form`. */
async function compareShare(
  model: Model,
  measure = "part_share:work",
  form: Form = "before_after"
) {
  const { measures } = await comparison(model, form);
  return measures.find((entry) => entry.measure === measure) as Record<string, unknown>;
}

/** A fit of `measure`'s comparison in `form` over 4 hours that meets both limits. */
async function withQualifyingFit<T>(
  read: () => Promise<T>,
  measure = "part_share:work",
  form: Form = "before_after"
) {
  design.calibration = [
    {
      measure,
      form,
      hours: 4,
      multiplier: 1,
      false_alarm: { events: 1, total: 20 },
      detection: { events: 10, total: 20 },
      reason: null,
      unjudged_experiments: [],
    },
  ];
  try {
    return await read();
  } finally {
    delete design.calibration;
  }
}

test("through the route, the produced contributions decide real and too small to tell with a qualifying fit", async () => {
  // After the change both issues work most of their time: 12/14.4 and 13/14.4 of it.
  using apart = await provedIssueModel(
    routeSessions,
    routeHours(
      [...before.first, 2_800_000, 3_200_000, 3_000_000, 3_000_000],
      [...before.second, 3_100_000, 3_400_000, 3_200_000, 3_300_000]
    )
  );
  const real = await withQualifyingFit(() => compareShare(apart));
  expect([real.verdict, real.reason]).toEqual(["real", null]);
  // The issues' shares: (2.4 + 3.6) / 28.8 before, (12 + 13) / 28.8 after.
  expect(real.issue_difference).toBeCloseTo(19 / 28.8, 12);
  expect(typeof real.issue_threshold).toBe("number");
  expect(Math.abs(real.issue_difference as number)).toBeGreaterThan(real.issue_threshold as number);

  // After the change, each issue works the same share as before, in other hours.
  using alike = await provedIssueModel(
    routeSessions,
    routeHours(
      [...before.first, 600_000, 600_000, 800_000, 400_000],
      [...before.second, 900_000, 900_000, 1_100_000, 700_000]
    )
  );
  const small = await withQualifyingFit(() => compareShare(alike));
  expect([small.verdict, small.reason, small.issue_difference]).toEqual([
    "too_small_to_tell",
    null,
    0,
  ]);
  expect(small.issue_threshold as number).toBeGreaterThan(0);

  // The shipped fit of that comparison does not qualify, and its reason is the verdict's.
  const shipped = await compareShare(apart);
  expect([
    shipped.verdict,
    shipped.reason,
    shipped.issue_difference,
    shipped.issue_threshold,
  ]).toEqual([
    "not_verifiable",
    "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each.",
    null,
    null,
  ]);
});

/** The after hours of the route test's first model: 12/14.4 and 13/14.4 of the open time works. */
const after = {
  first: [2_800_000, 3_200_000, 3_000_000, 3_000_000],
  second: [3_100_000, 3_400_000, 3_200_000, 3_300_000],
};

test.each([
  ["before_after", "baseline", "before and after"],
  ["two_selections", "compared", "two-selection"],
] as const)(
  "through the route, %s: a %s selection 1 ms under the work share's open-hours minimum is not verifiable, and one at it has a verdict",
  async (form, under, formName) => {
    const apart = routeHours(
      [...before.first, ...after.first],
      [...before.second, ...after.second]
    );
    using at = await provedIssueModel(routeSessions, apart);
    // The same sessions with one open 1 ms less, so that its selection holds 8 hours less 1 ms.
    // That hour's split holds its open time exactly, so the issue samples do not change.
    const cut =
      under === "baseline"
        ? { sessionId: "route-1", span: [hourAt(0) + 1, hourAt(8)] as const, hour: hourAt(0) }
        : { sessionId: "route-2", span: [hourAt(0), hourAt(8) - 1] as const, hour: hourAt(7) };
    using lacking = await provedIssueModel(
      routeSessions.map((session) =>
        session.sessionId === cut.sessionId ? { ...session, span: cut.span } : session
      ),
      apart.map((entry) =>
        entry.sessionId !== cut.sessionId || entry.hour !== cut.hour
          ? entry
          : {
              ...entry,
              parts: [entry.parts[0], hour - entry.parts[0] - 1, 0, 0, 0, 0, 0],
              rows: entry.rows.map(([key, attribution, issues]) => [
                key,
                attribution,
                issues,
                hour - 1,
              ]),
            }
      )
    );
    const shipped = design.smallestOpenHours;
    design.smallestOpenHours = { ...shipped, [form]: { "part_share:work": 8 } };
    try {
      const [atMinimum, underMinimum] = await withQualifyingFit(
        async () => [await comparison(at, form), await comparison(lacking, form)],
        "part_share:work",
        form
      );
      expect(atMinimum.method.smallest_open_hours["part_share:work"]).toBe(8);
      const work = ({ measures }: typeof atMinimum) =>
        measures.find((entry) => entry.measure === "part_share:work") as Record<string, unknown>;
      expect([work(atMinimum).verdict, work(atMinimum).reason]).toEqual(["real", null]);
      expect([work(underMinimum).verdict, work(underMinimum).reason]).toEqual([
        "not_verifiable",
        `The ${under} selection has 7.99 hours of agent time, fewer than 8, the smallest number for part_share:work in the ${formName} form.`,
      ]);
    } finally {
      design.smallestOpenHours = shipped;
    }
  }
);

test("a role or tool class that only the other selection lists has the study's zero contributions", async () => {
  // The study run on the parity data set with the roles implementer, planner and reviewer and the
  // class build, which no session of the set has: its output for the two, as it printed them.
  using model = await provedIssueModel(paritySessions, parityHours);
  const { issues } = await verifiedComparisonReader(model as never)(
    label,
    day.from,
    day.from + 4 * hour
  );
  expect(absentShareSample(issues, "role_share:planner", null)).toEqual([
    c(0, 6000000),
    c(0, 2744444.4444444445),
    c(0, 7833332.666666667),
  ]);
  expect(absentShareSample(issues, "tool_share:build", null)).toEqual([
    c(0, 9900000),
    c(0, 5600000),
    c(0, 9199999),
  ]);
  // A class is not known to be absent while the tool work by class is not known.
  expect(absentShareSample(issues, "tool_share:build", "no tool work by class")).toEqual({
    reason: "no tool work by class",
  });

  // Through the route: reviewers join each issue at 04:00, so only the compared selection lists
  // the role. Its share by issue is 12/24 and 13.5/26.5 there, 0 before on the same two issues.
  using joined = await provedIssueModel(
    [
      ...routeSessions,
      {
        host: "box-1",
        sessionId: "route-3",
        role: "reviewer",
        memberFrom: hourAt(4),
        span: [hourAt(4), hourAt(8)],
      },
      {
        host: "box-1",
        sessionId: "route-4",
        role: "reviewer",
        memberFrom: hourAt(4),
        span: [hourAt(4), hourAt(8)],
      },
    ],
    [
      ...routeHours(
        [...before.first, 2_800_000, 3_200_000, 3_000_000, 3_000_000],
        [...before.second, 3_100_000, 3_400_000, 3_200_000, 3_300_000]
      ),
      ...wholeHours("route-3", "ACME-1", [3_000_000, 3_000_000, 3_200_000, 2_800_000], 4),
      ...wholeHours("route-4", "ACME-2", [3_300_000, 3_400_000, 3_400_000, 3_400_000], 4),
    ]
  );
  const reviewer = await withQualifyingFit(
    () => compareShare(joined, "role_share:reviewer", "two_selections"),
    "role_share:reviewer",
    "two_selections"
  );
  expect([reviewer.verdict, reviewer.reason]).toEqual(["real", null]);
  expect(reviewer.issue_difference).toBeCloseTo(25.5 / 50.5, 12);
  expect(Math.abs(reviewer.issue_difference as number)).toBeGreaterThan(
    reviewer.issue_threshold as number
  );
});

test("a window whose split is not read, or does not fall on whole hours, gives each measure a reason", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  model.db.run(
    "UPDATE experiment_issue_time_sessions SET read_to = ? WHERE session_id = 'sess-c'",
    [day.from + 3 * hour]
  );
  const unread = await verifiedComparisonReader(model as never)(
    label,
    day.from,
    day.from + 4 * hour
  );
  expect(unread.issues?.["part_share:work"]).toEqual({
    reason: "the session split of the hour from 2026-12-26T03:00:00.000Z is not read yet",
  });
  expect(unread.issues?.["role_share:reviewer"]).toEqual(unread.issues?.["part_share:work"]);
  // Either bound alone off the hour.
  for (const [from, to] of [
    [day.from + 30 * 60_000, day.from + 4 * hour],
    [day.from, day.from + 4 * hour + 30 * 60_000],
  ] as const) {
    const offHour = await verifiedComparisonReader(model as never)(label, from, to);
    expect([from, to, offHour.issues?.["part_share:waiting"]]).toEqual([
      from,
      to,
      {
        reason:
          "the session split is kept by UTC hour, and this window does not start and end on one",
      },
    ]);
  }
});

test("a split row of a shape the calibration's rule does not read, and a window with only UNKNOWN time, give reasons", async () => {
  // Shared time with one public issue left: the study's builder stopped on it.
  using odd = await provedIssueModel(paritySessions, [
    ...parityHours.filter(
      ({ sessionId, hour: at }) => !(sessionId === "sess-a" && at === day.from)
    ),
    {
      ...(parityHours[0] as IssueHour),
      rows: [
        ["", "shared", ["ACME-1"], 600_000],
        ["ACME-1", "claim", ["ACME-1"], 3_000_000],
      ],
    },
  ]);
  const read = await verifiedComparisonReader(odd as never)(label, day.from, day.from + 4 * hour);
  expect(read.issues?.["part_share:work"]).toEqual({
    reason:
      "The session split holds a row the calibration's rule does not read: attribution shared, no issue key.",
  });
  // No split row at all: every session hour is UNKNOWN, as in a study population the store did not map.
  using unmapped = await provedIssueModel(
    paritySessions,
    parityHours.map((entry) => ({ ...entry, rows: [] }))
  );
  const none = await verifiedComparisonReader(unmapped as never)(
    label,
    day.from,
    day.from + 4 * hour
  );
  expect(none.issues?.["role_share:implementer"]).toEqual({
    reason: "Issue mapping is unavailable for this experiment.",
  });
});

/**
 * The route test's first model, with route-1 splitting each hour in half between ACME-1 and a
 * second row of `other`'s key and attribution: an issue of another project, an issue of ACME in
 * `unlabelled` that lacks the label, or no issue at all.
 */
const provedHalfSplit = (
  other: readonly [string, string, readonly string[]],
  unlabelled: readonly string[] = []
) =>
  provedIssueModel(
    routeSessions,
    routeHours([...before.first, ...after.first], [...before.second, ...after.second]).map(
      (entry) =>
        entry.sessionId !== "route-1"
          ? entry
          : {
              ...entry,
              rows: [
                ["ACME-1", "claim", ["ACME-1"], hour / 2],
                [...other, hour / 2],
              ],
            }
    ),
    { unlabelled }
  );

/** Everything `value` holds as text, its nanosecond counts included, to search for a key. */
const text = (value: unknown) =>
  JSON.stringify(value, (_, v) => (typeof v === "bigint" ? v.toString() : v));

test("time the split gives to another project's issue is no issue's time: the labelled issue's sample is pinned, and no answer names the other key", async () => {
  using split = await provedHalfSplit(["OTHER-7", "claim", ["OTHER-7"]]);
  const item = await verifiedComparisonReader(split as never)(label, day.from, day.from + 4 * hour);
  // ACME-1 holds half of each of route-1's hours: half its work (2.4 h) over half its open time
  // (14.4 h); ACME-2 holds route-2's whole hours.
  expect(item.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
  ]);
  expect(text(item)).not.toContain("OTHER-7");
  // Through the route, that time counts as the same time on no issue does.
  using unattributed = await provedHalfSplit(["", "unattributed", []]);
  const [other, none] = await withQualifyingFit(async () => [
    await comparison(split),
    await comparison(unattributed),
  ]);
  const work = ({ measures }: typeof other) =>
    measures.find((entry) => entry.measure === "part_share:work") as Record<string, unknown>;
  // The issues' work shares: (1.2 + 3.6) / 21.6 before, (6 + 13) / 21.6 after.
  expect(work(other).issue_difference).toBeCloseTo(14.2 / 21.6, 12);
  expect(work(other)).toEqual(work(none));
  expect(text(other)).not.toContain("OTHER-7");
});

test("a split row of another project's issue in a shape the calibration's rule does not read names no key", async () => {
  using split = await provedHalfSplit(["OTHER-7", "guessed", ["OTHER-7"]]);
  const answer = await withQualifyingFit(() => comparison(split));
  expect(text(answer)).not.toContain("OTHER-7");
  using own = await provedHalfSplit(["ACME-1", "guessed", ["ACME-1"]]);
  const item = await verifiedComparisonReader(own as never)(label, day.from, day.from + 4 * hour);
  expect(item.issues?.["part_share:work"]).toEqual({
    reason:
      "The session split holds a row the calibration's rule does not read: attribution guessed, an issue key.",
  });
});

test("an issue of the label's project without the label is no issue's time, no answer names it, and ties of an older data set are not read", async () => {
  using split = await provedHalfSplit(["ACME-9", "claim", ["ACME-9"]], ["ACME-9"]);
  const item = await verifiedComparisonReader(split as never)(label, day.from, day.from + 4 * hour);
  expect(item.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
  ]);
  expect(text(item)).not.toContain("ACME-9");
  const answer = await withQualifyingFit(() => comparison(split));
  expect(text(answer)).not.toContain("ACME-9");
  // A held session's label row from an older data set leaves the ties unstamped.
  split.db.run("UPDATE generation SET experiment_label_ties_generation_id = NULL");
  const older = await verifiedComparisonReader(split as never)(
    label,
    day.from,
    day.from + 4 * hour
  );
  expect(older.issues?.["part_share:work"]).toEqual({
    reason: "the label's issue ties are not of this data set yet",
  });
});

/** Runs `read` with `ACTIVITY_EXPERIMENT_PROJECT` set to `project`, or unset, then restores it. */
async function withProject<T>(project: string | undefined, read: () => Promise<T>) {
  const saved = process.env.ACTIVITY_EXPERIMENT_PROJECT;
  const set = (value: string | undefined) => {
    if (value === undefined) delete process.env.ACTIVITY_EXPERIMENT_PROJECT;
    else process.env.ACTIVITY_EXPERIMENT_PROJECT = value;
  };
  set(project);
  try {
    return await read();
  } finally {
    set(saved);
  }
}

test("the top-level ID takes the configured project's issues while the data set shows it, and otherwise names why without the project", async () => {
  const id = "forest-exp-a";
  const read = (model: Model) =>
    verifiedComparisonReader(model as never)(id, day.from, day.from + 4 * hour);
  using project = await provedHalfSplit(["ACME-9", "claim", ["ACME-9"]], ["ACME-9"]);
  using other = await provedHalfSplit(["OTHER-7", "claim", ["OTHER-7"]]);
  for (const model of [project, other])
    model.db.run("INSERT INTO visible_projects VALUES ('ACME', 'ACME-1')");
  // Every issue of the project counts, the label's or not; another project's is no issue's time.
  const shown = await withProject("ACME", () => read(project));
  expect(shown.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
    c(1_200_000, 7_200_000),
  ]);
  const elsewhere = await withProject("ACME", () => read(other));
  expect(elsewhere.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
  ]);
  expect(text(elsewhere)).not.toContain("OTHER-7");

  const unset = await withProject(undefined, () => read(other));
  expect(unset.issues?.["part_share:work"]).toEqual({
    reason: "no project is set whose issues this experiment's samples take",
  });
  // The data set lists another project, not this one.
  project.db.run("UPDATE visible_projects SET project = 'OTHER', issue_key = 'OTHER-7'");
  const hidden = await withProject("ACME", () =>
    withQualifyingFit(() => comparison(project, "before_after", id))
  );
  const work = hidden.measures.find((entry) => entry.measure === "part_share:work");
  expect([work?.verdict, work?.reason]).toEqual([
    "not_verifiable",
    "Baseline: the data set does not show the project whose issues this experiment's samples take",
  ]);
  expect(text(hidden)).not.toContain("ACME");
  expect(text(unset.issues)).not.toContain("ACME");
});

test("a session with a public and a hidden claim keeps its public issue's time, and no answer names or counts the hidden issue", async () => {
  // The store's row of the two claims at once is shared time: no issue's time.
  using mixed = await provedHalfSplit(["", "shared", ["ACME-1", "HIDDEN-3"]]);
  const item = await verifiedComparisonReader(mixed as never)(label, day.from, day.from + 4 * hour);
  expect(item.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
  ]);
  expect(text(item)).not.toContain("HIDDEN-3");
  // A row of a shape the rule does not read, whose issue list holds the hidden issue as well.
  using odd = await provedHalfSplit(["ACME-1", "guessed", ["ACME-1", "HIDDEN-3"]]);
  const answer = await withQualifyingFit(() => comparison(odd));
  const work = answer.measures.find((entry) => entry.measure === "part_share:work");
  expect([work?.verdict, work?.reason]).toEqual([
    "not_verifiable",
    "Baseline: The session split holds a row the calibration's rule does not read: attribution guessed, an issue key.",
  ]);
  expect(text(answer)).not.toContain("HIDDEN-3");
  expect(text(answer)).not.toMatch(/\d issues?\b/);
});

test("the top-level ID's samples are not ready, never 0, while the list of visible projects or the project's issues is empty", async () => {
  const id = "forest-exp-a";
  using model = await provedHalfSplit(["OTHER-7", "claim", ["OTHER-7"]]);
  const work = async () => {
    const answer = await withProject("ACME", () =>
      withQualifyingFit(() => comparison(model, "before_after", id))
    );
    const measure = answer.measures.find((entry) => entry.measure === "part_share:work");
    return [measure?.verdict, measure?.reason];
  };
  expect(await work()).toEqual([
    "not_verifiable",
    "Baseline: the data set lists no visible project yet, so no issue is known",
  ]);
  model.db.run("INSERT INTO visible_projects VALUES ('ACME', 'ACME-1')");
  expect((await work())[0]).toBe("real");
  model.db.run("DELETE FROM issues WHERE project = 'ACME'");
  expect(await work()).toEqual([
    "not_verifiable",
    "Baseline: the issues of the project this experiment's samples take are not read yet",
  ]);
});

test("through the route, a split the store gives no coverage receipt for is not read yet, never 0", async () => {
  const hours = routeHours([...before.first, ...after.first], [...before.second, ...after.second]);
  using model = await provedIssueModel(routeSessions, hours);
  expect((await withQualifyingFit(() => compareShare(model))).verdict).toBe("real");
  // A first read at a cut whose receipt has neither the marker nor the first fill's proof.
  model.db.run("DELETE FROM experiment_issue_time_read");
  await publishSplit(model, splitStore(hours, [], { markerThrough: null, completeFrom: null }));
  const work = await withQualifyingFit(() => compareShare(model));
  expect([work.verdict, work.reason]).toEqual([
    "not_verifiable",
    "Baseline: the session split of the hour from 2026-12-26T00:00:00.000Z is not read yet",
  ]);
});

test("a shared row that names an issue key is still no issue's time", async () => {
  using keyed = await provedHalfSplit(["ACME-1", "shared", ["ACME-1", "ACME-2"]]);
  const item = await verifiedComparisonReader(keyed as never)(label, day.from, day.from + 4 * hour);
  // As with the same time on no issue: ACME-1 keeps only its claimed half of route-1's hours.
  expect(item.issues?.["part_share:work"]).toEqual([
    c(1_200_000, 7_200_000),
    c(3_600_000, 14_400_000),
  ]);
});

test("the 1 ms a session's end leaves unsplit is no issue's time, not UNKNOWN time", async () => {
  // Every hour's split is time on no issue; in each session's last hour it holds 1 ms less than
  // the hour is open.
  using ended = await provedIssueModel(
    routeSessions,
    routeHours([...before.first, ...after.first], [...before.second, ...after.second]).map(
      (entry) => ({
        ...entry,
        rows: [["", "unattributed", [], entry.hour === hourAt(7) ? hour - 1 : hour]],
      })
    )
  );
  const item = await verifiedComparisonReader(ended as never)(
    label,
    day.from + 4 * hour,
    day.from + 8 * hour
  );
  // No UNKNOWN time: the samples hold no issue, rather than the reason of an unmapped window.
  expect(item.issues?.["part_share:work"]).toEqual([]);
});

test("a part the item read gives with a reason keeps that reason in the samples, word for word", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  model.db.run("INSERT INTO uncounted_work VALUES ('box-1', 'sess-a', 'recovery_unavailable')");
  const item = await verifiedComparisonReader(model as never)(label, day.from, day.from + 4 * hour);
  const reason = { reason: "the work recovery read failed for 1 session" };
  expect([
    item.issues?.["part_share:work"],
    item.issues?.["part_share:waiting"],
    item.issues?.["role_share:implementer"],
  ]).toEqual([reason, reason, reason]);
});

const visitsUnready =
  "the store does not yet show whether its records of Legion's stage visits are complete, and a missing visit would move a session's time from one issue to another";
// The measures whose issue weights the store's split gives by stage visit or claim; listed here,
// not imported, so that a change to the reader's list shows in this test.
const visitFed = [
  "part_share:work",
  "part_share:waiting",
  "part_share:stalled",
  "part_share:interrupted",
  "part_share:outside_classifier",
  "part_share:residual_gap",
  "part_share:unknown",
  "role_share:implementer",
  "role_share:reviewer",
];
/**
 * Eight hours of `sessionId`, three quarters on `main` and a quarter on `side`, with every part in
 * each hour: `first` before 04:00 and `second` after, and 50 s of waiting more work each hour.
 */
const everyPart = (
  sessionId: string,
  [main, side]: readonly [string, string],
  first: readonly [number, number, number, number, number, number, number],
  second: typeof first
): IssueHour[] =>
  Array.from({ length: 8 }, (_, k) => {
    const [work, waiting, ...rest] = k < 4 ? first : second;
    return {
      host: "box-1",
      sessionId,
      hour: hourAt(k),
      open: hour,
      parts: [work + k * 50_000, waiting - k * 50_000, ...rest] as const,
      rows: [
        [main, "claim", [main], (3 * hour) / 4],
        [side, "claim", [side], hour / 4],
      ],
    };
  });

/** Two sessions' eight hours with every part, each with a quarter of its time on another issue. */
const everyPartModel = () =>
  provedIssueModel(
    [routeSessions[0] as IssueSession, { ...(routeSessions[1] as IssueSession), role: "reviewer" }],
    [
      ...everyPart(
        "route-1",
        ["ACME-1", "ACME-2"],
        [1_500_000, 900_000, 300_000, 300_000, 200_000, 250_000, 150_000],
        [2_400_000, 500_000, 200_000, 100_000, 100_000, 200_000, 100_000]
      ),
      ...everyPart(
        "route-2",
        ["ACME-2", "ACME-1"],
        [1_000_000, 1_400_000, 400_000, 200_000, 300_000, 200_000, 100_000],
        [1_800_000, 900_000, 300_000, 300_000, 100_000, 150_000, 50_000]
      ),
    ]
  );
/**
 * Reads the names of the comparison's measures on `model`, and gives a reader of its measures by
 * name with a fit for every measure that meets both limits, so that each verdict could rest on its
 * issues. The coverage of a lane changes no measure's name, and a comparison takes a few tenths of
 * a second in a loaded run, so a test reads the names once, not before each comparison.
 */
async function qualifiedReader(model: Model): Promise<() => Promise<Measures>> {
  const names = (await comparison(model)).measures.map(({ measure }) => measure as string);
  return async () => {
    design.calibration = names.map((measure) => ({
      measure,
      form: "before_after" as const,
      hours: 4,
      multiplier: 1,
      false_alarm: { events: 1, total: 20 },
      detection: { events: 10, total: 20 },
      reason: null,
      unjudged_experiments: [],
    }));
    try {
      return Object.fromEntries(
        (await comparison(model)).measures.map((entry) => [entry.measure as string, entry])
      );
    } finally {
      delete design.calibration;
    }
  };
}
/** A comparison's measure entries by measure name. */
type Measures = Record<string, Record<string, unknown>>;
const visitsThrough = (model: Model, through: number | null) => {
  model.db.run("DELETE FROM coverage WHERE source = 'stage_visits'");
  if (through !== null)
    model.db.run("INSERT INTO coverage VALUES ('stage_visits', NULL, ?1, 'complete', NULL, ?1)", [
      through,
    ]);
};
/** `ready` with each fed share's issue figures and verdict withdrawn for the `side` not ready. */
const notReady = (ready: Measures, side: string) =>
  Object.fromEntries(
    Object.entries(ready).map(([name, entry]) => [
      name,
      visitFed.includes(name)
        ? {
            ...entry,
            issue_difference: null,
            issue_threshold: null,
            verdict: "not_verifiable",
            reason: entry.reason ?? `${side}: ${visitsUnready}`,
          }
        : entry,
    ])
  );
/** Asserts that every fed share has its issue figures, and that the work share's verdict is real. */
const expectFedReady = (ready: Measures) => {
  expect(
    visitFed.filter(
      (name) =>
        typeof ready[name]?.issue_difference !== "number" ||
        typeof ready[name]?.issue_threshold !== "number"
    )
  ).toEqual([]);
  expect([ready["part_share:work"]?.verdict, ready["part_share:work"]?.reason]).toEqual([
    "real",
    null,
  ]);
};

/**
 * The model both rows below read, with the lane complete through the compared window's end, its
 * measure reader and the measures it reads then. A comparison takes a few tenths of a second in a
 * loaded run, so the model and its control comparisons are made once for both rows, not in each.
 */
describe("stage visits coverage", () => {
  let shared: {
    model: Awaited<ReturnType<typeof everyPartModel>>;
    qualifiedMeasures: () => Promise<Measures>;
    ready: Measures;
  };
  beforeAll(async () => {
    const model = await everyPartModel();
    visitsThrough(model, hourAt(8));
    const qualifiedMeasures = await qualifiedReader(model);
    shared = { model, qualifiedMeasures, ready: await qualifiedMeasures() };
  });
  afterAll(() => shared?.model[Symbol.dispose]());

  test("until the store shows its stage visits complete through a window's end, each share the split weighs by issue has no issue difference, threshold or verdict, with that reason, and every other figure stays as it was", async () => {
    const { model, qualifiedMeasures, ready } = shared;
    // Control: complete through the compared window's end, each fed share has its issue figures.
    expectFedReady(ready);
    for (const [phase, through, expected] of [
      ["no record of the lane", null, notReady(ready, "Baseline")],
      [
        "complete 1 ms short of the compared window's end",
        hourAt(8) - 1,
        notReady(ready, "Compared"),
      ],
      ["complete through the compared window's end", hourAt(8), ready],
    ] as const) {
      visitsThrough(model, through);
      expect([phase, await qualifiedMeasures()]).toEqual([phase, expected]);
    }
  });

  test("the stage visits coverage a refresh stores from the store's source reader leaves each share the split weighs by issue not ready", async () => {
    // A whole refresh through the store's source reader, against a store with no rows, observed
    // after the compared window's end; its published coverage is the writer's, not a fixture's.
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    const refreshed = openModel(":memory:");
    type Row = {
      source: string;
      host: string | null;
      through: number | null;
      state: string;
      detail: string | null;
      completeThrough: number | null;
    };
    let written: Row[];
    try {
      await refreshed.refresh(
        createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href }),
        { from: day.to - hour, to: day.to, observedAt: day.to },
        new AbortController().signal
      );
      written = refreshed.db
        .query<Row, []>(
          `SELECT source, host, through, state, detail, complete_through AS completeThrough
           FROM coverage WHERE source = 'stage_visits'`
        )
        .all();
    } finally {
      refreshed.close();
      await store.stop(true);
    }
    expect(written).toHaveLength(1);

    const { model, qualifiedMeasures, ready } = shared;
    // Control: the same model with the lane complete through the end has every fed issue figure.
    expectFedReady(ready);
    visitsThrough(model, null);
    for (const row of written)
      model.db.run("INSERT INTO coverage VALUES (?, ?, ?, ?, ?, ?)", [
        row.source,
        row.host,
        row.through,
        row.state,
        row.detail,
        row.completeThrough,
      ]);
    expect(await qualifiedMeasures()).toEqual(notReady(ready, "Baseline"));
  });
});
