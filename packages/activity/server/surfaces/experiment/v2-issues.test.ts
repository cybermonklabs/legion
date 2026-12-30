import { expect, test } from "bun:test";
import { absentShareSample } from "../../compare/issue-samples";
import type { IssueContribution } from "../../compare/issues";
import { design } from "../../compare/method";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import type { SurfaceDependencies } from "../../surface-modules";
import { routes } from "./index";
import { day, hour } from "./read.fixture";
import { comparisonReader } from "./v2";
import {
  type IssueHour,
  type IssueSession,
  issueModel,
  parityHours,
  paritySessions,
} from "./v2-issues.fixture";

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
  using model = await issueModel(paritySessions, parityHours);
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
  const item = await comparisonReader(model as never)(label, day.from, day.from + 4 * hour);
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
/** The route's answer comparing [00:00, 04:00) with [04:00, 08:00) in `form`. */
async function comparison(model: Model, form: Form = "before_after") {
  const url = new URL(comparisonPath, "http://activity.test");
  for (const [key, value] of Object.entries({
    experiment: label,
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T04:00:00Z",
    compare_from: "2026-12-26T04:00:00Z",
    compare_to: "2026-12-26T08:00:00Z",
    ...(form === "before_after" ? { change_at: "2026-12-26T04:00:00Z" } : {}),
  }))
    url.searchParams.set(key, value);
  const response = await createHandler(routes({ model } as unknown as SurfaceDependencies))(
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
  using apart = await issueModel(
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
  using alike = await issueModel(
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
    "A held-out experiment exceeded the 5% false-alarm limit.",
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
    using at = await issueModel(routeSessions, apart);
    // The same sessions with one open 1 ms less, so that its selection holds 8 hours less 1 ms.
    // That hour's split holds its open time exactly, so the issue samples do not change.
    const cut =
      under === "baseline"
        ? { sessionId: "route-1", span: [hourAt(0) + 1, hourAt(8)] as const, hour: hourAt(0) }
        : { sessionId: "route-2", span: [hourAt(0), hourAt(8) - 1] as const, hour: hourAt(7) };
    using lacking = await issueModel(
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
  using model = await issueModel(paritySessions, parityHours);
  const { issues } = await comparisonReader(model as never)(label, day.from, day.from + 4 * hour);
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
  using joined = await issueModel(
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
  using model = await issueModel(paritySessions, parityHours);
  model.db.run(
    "UPDATE experiment_issue_time_sessions SET read_to = ? WHERE session_id = 'sess-c'",
    [day.from + 3 * hour]
  );
  const unread = await comparisonReader(model as never)(label, day.from, day.from + 4 * hour);
  expect(unread.issues?.["part_share:work"]).toEqual({
    reason: "the session split of the hour from 2026-12-26T03:00:00.000Z is not read yet",
  });
  expect(unread.issues?.["role_share:reviewer"]).toEqual(unread.issues?.["part_share:work"]);
  const offHour = await comparisonReader(model as never)(
    label,
    day.from + 30 * 60_000,
    day.from + 4 * hour + 30 * 60_000
  );
  expect(offHour.issues?.["part_share:waiting"]).toEqual({
    reason: "the session split is kept by UTC hour, and this window does not start and end on one",
  });
});

test("a split row of a shape the calibration's rule does not read, and a window with only UNKNOWN time, give reasons", async () => {
  // Shared time with one public issue left: the study's builder stopped on it.
  using odd = await issueModel(paritySessions, [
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
  const read = await comparisonReader(odd as never)(label, day.from, day.from + 4 * hour);
  expect(read.issues?.["part_share:work"]).toEqual({
    reason:
      "The session split holds a row the calibration's rule does not read: attribution shared, no issue key, 1 issue.",
  });
  // No split row at all: every session hour is UNKNOWN, as in a study population the store did not map.
  using unmapped = await issueModel(
    paritySessions,
    parityHours.map((entry) => ({ ...entry, rows: [] }))
  );
  const none = await comparisonReader(unmapped as never)(label, day.from, day.from + 4 * hour);
  expect(none.issues?.["role_share:implementer"]).toEqual({
    reason: "Issue mapping is unavailable for this experiment.",
  });
});
