import { describe, expect, test } from "bun:test";
import { ExactMs } from "../../shared/experiment-window";
import { type ComparisonRequest, type Design, design as shippedDesign } from "./method";
import {
  type ComparisonAnswer,
  type ItemNumbers,
  type ItemParts,
  type ItemSource,
  type ItemSources,
  type ReadItem,
  readComparison as readWithDesign,
  type ToolTime,
  type WindowAnswer,
} from "./read";

// Expected values are worked by hand from the framework's section "The comparison" and the API
// design: each number of a selection or a period is the item route's number for the same window,
// with a reason beside each null number and beside each number whose source was read only to a
// time before the window's end (the short read first when both apply), and none beside a known
// number whose source was read through the window's end; each window shows its share inputs, its
// null parts with their reasons, and its own sources;
// a part's share and a tool class's share (its `work_ms`) divide by `total.open_ms`; a role's share
// divides its `parts.work` by `total.parts.work`; a source not read through a window's end makes
// the measures it feeds unknown, with its reason. The whole-window values and the spread over
// four periods are displayed separately from the evidence used for a verdict.

const hour = 3_600_000;
const t0 = Date.parse("2026-12-27T00:00:00Z");
const iso = (ms: number) => new Date(ms).toISOString();
const design: Design = { ...shippedDesign, calibration: [] };
const noGraderMinimum = "There is no measured minimum for grader counts.";
const proofRates = [
  "points_per_agent_hour",
  "points_per_dollar",
  "functions_per_agent_hour",
  "functions_per_dollar",
];
const mergeRate = "merged_pulls_per_agent_hour";
/** The grader's counts as the item route gives them: twice as many proved functions as points. */
const graded = (points: number | null, reason: string | null = null): ItemNumbers["proofs"] => ({
  points: { added: points, reason },
  functions: { added: points === null ? null : 2 * points, reason },
});
const noCalibration =
  "False alarms and detection have not been measured for this measure, form and period length.";

const readComparison = (readItem: ReadItem, request: ComparisonRequest, d = design) =>
  readWithDesign(readItem, request, d);

/**
 * A source as the item route sends it (API design, `sources`): read at `at` (null: never read), with the
 * newest publication, and its instant, an hour before, and the item route's reason.
 */
function source(at: number | null, reason: string | null = null): ItemSource {
  return {
    observed_at: at === null ? null : iso(at),
    version: at === null ? null : iso(at - hour),
    published_at: at === null ? null : iso(at - hour),
    reason,
  };
}

/** Read at 2026-12-29T00:00Z, after the end of every window here. */
const fresh = source(t0 + 48 * hour);

/** The item route's five sources, each fresh unless `over` gives it. */
function sources(over: Partial<ItemSources> = {}): ItemSources {
  return { sessions: fresh, calls: fresh, merges: fresh, grades: fresh, record: fresh, ...over };
}

/**
 * The item answer for a window, summed from per-hour figures. In hour h after t0, with
 * f = -1, 0, 0, 1 for h mod 4 = 0, 1, 2, 3: 5 + f point theorems and twice as many proved
 * functions, as the grader counts them; 10 h of agent time open; work 8 + 0.2f h, of it model
 * work 5 + 0.1f h; waiting 2 - 0.2f h; bash calls open 4 + 0.2f h with 2 + 0.1f h of tool work,
 * and edit calls open 3 h with 1 h of tool work; the implementer's work 6 + 0.2f h and the
 * reviewer's 2 h; $100 + 10f; 2 + f merged pull requests. Build waits are null, and each other part
 * of the 20 parts of the API design is 0, so the work and the waiting fill the agent time open. A
 * whole 4-hour selection holds 20 point theorems and 40 proved functions, 8 merged pull requests,
 * 40 h open, 32 h of work (20 h model work), 8 h of waiting, bash work 8 h (16 h open), edit work
 * 4 h (12 h open), the implementer 24 h, the reviewer 8 h, and $400.
 */
function item(from: number, to: number, over: Partial<ItemNumbers> = {}): ItemNumbers {
  const sum = {
    points: 0,
    merges: 0,
    work: 0,
    model: 0,
    waiting: 0,
    bash: 0,
    implementer: 0,
    usd: 0,
  };
  const hours = (to - from) / hour;
  for (let start = from; start < to; start += hour) {
    const h = Math.round((start - t0) / hour);
    const f = [-1, 0, 0, 1][((h % 4) + 4) % 4] as number;
    sum.points += 5 + f;
    sum.merges += 2 + f;
    sum.work += 8 + 0.2 * f;
    sum.model += 5 + 0.1 * f;
    sum.waiting += 2 - 0.2 * f;
    sum.bash += 2 + 0.1 * f;
    sum.implementer += 6 + 0.2 * f;
    sum.usd += 100 + 10 * f;
  }
  return {
    proofs: graded(sum.points, null),
    merged_pulls: { merges: sum.merges, reason: null },
    total: {
      open_ms: 10 * hour * hours,
      open_ms_unknown: null,
      parts: {
        work: sum.work * hour,
        model_work: sum.model * hour,
        failed_request_in_model: 0,
        waiting: sum.waiting * hour,
        stalled: 0,
        interrupted: 0,
        outside_classifier: 0,
        residual_gap: 0,
        unknown: 0,
        build_wait: null,
        ci_wait: 0,
        merge_queue_wait: 0,
        person_wait: 0,
        refused_model_call: 0,
        failed_model_request: 0,
        agent_wait: 0,
        command_wait: 0,
        idle: 0,
        interrupted_other: 0,
        cause_unknown: 0,
      },
      parts_unknown: [{ part: "build_wait", reason: "No build wait facts yet." }],
      parts_may_include: [{ part: "waiting", reason: "The lost intervals were not read." }],
      tools: [
        { class: "bash", ms: 2 * sum.bash * hour, work_ms: sum.bash * hour, starts: 10 * hours },
        { class: "edit", ms: 3 * hour * hours, work_ms: hour * hours, starts: 4 * hours },
      ],
      tools_unknown: null,
      tools_work_unknown: null,
    },
    roles: [
      { role: "implementer", parts: { work: sum.implementer * hour }, parts_unknown: [] },
      { role: "reviewer", parts: { work: 2 * hour * hours }, parts_unknown: [] },
    ],
    cost: { usd: sum.usd, usd_unknown: null },
    sources: sources(),
    ...over,
  };
}

/** Before and after at 04:00Z: each selection holds 20 point theorems. */
const beforeAfter = {
  baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
  compared: { ref: "x", from: t0 + 4 * hour, to: t0 + 8 * hour },
  changeAt: t0 + 4 * hour,
};

function find(answer: ComparisonAnswer, name: string) {
  const found = answer.measures.find((m) => m.measure === name);
  if (found === undefined) throw new Error(`no measure ${name}`);
  return found;
}

/**
 * The words of a reason, without commas and a final full stop, so that a number or a measure name
 * is one word.
 */
const words = (reason: string | null | undefined) =>
  (reason ?? "").split(/[\s,]+/).map((word) => word.replace(/\.$/, ""));

/** A reason that the answer gives: a text, not null, not empty. */
function expectReason(reason: string | null | undefined) {
  expect(typeof reason).toBe("string");
  expect((reason ?? "").trim().length).toBeGreaterThan(0);
}

/** A reason that holds `first`, and after it `second`: no reason of one number is lost. */
function expectBoth(reason: string | null | undefined, first: string, second: string) {
  const text = reason ?? "";
  expect(text).toContain(first);
  expect(text).toContain(second);
  expect(text.indexOf(first)).toBeLessThan(text.indexOf(second));
}

/** Each window of the answer: each selection's whole, then its 4 periods. */
const windowsOf = (answer: ComparisonAnswer) => answer.selections.flatMap((s) => [s, ...s.periods]);

/** The reads of one request and its refusal, if any. */
async function attempt(request: ComparisonRequest) {
  let reads = 0;
  try {
    await readComparison((_ref, from, to) => {
      reads++;
      return Promise.resolve(item(from, to));
    }, request);
    return { reads, error: null };
  } catch (error) {
    return { reads, error: error as Error };
  }
}

/**
 * The 20 parts of the item route's `parts`, in the order of the API design ("The experiment
 * routes: the agreed contract", member `parts`). Tests name them here, apart from any fixture and
 * from the comparison's own list.
 */
const apiParts = [
  "work",
  "model_work",
  "failed_request_in_model",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
];

// `met` sets a 40-hour minimum for each time share, which the usual four-hour fixture meets.
const timeSplit = [
  ...apiParts.map((part) => `part_share:${part}`),
  "tool_share:bash",
  "tool_share:edit",
  "role_share:implementer",
  "role_share:reviewer",
];
const forty = Object.fromEntries(timeSplit.map((name) => [name, 40]));
const met: Design = {
  ...design,
  smallestOpenHours: { before_after: forty, two_selections: forty },
};
/** `smallest_open_hours` with no minimum: each time-split measure of the item answer, null. */
const noMinimum: Record<string, number | null> = Object.fromEntries(
  timeSplit.map((name) => [name, null])
);

describe("readComparison", () => {
  test("judges the paired issue shares and displays their held-out rates separately from the aggregate spread", async () => {
    const calibrated: Design = {
      ...design,
      calibration: [
        {
          measure: "part_share:work",
          form: "before_after",
          hours: 4,
          multiplier: 1.5,
          false_alarm: { events: 1, total: 20 },
          detection: { events: 15, total: 25 },
          reason: null,
          unjudged_experiments: [],
        },
        {
          measure: "part_share:waiting",
          form: "before_after",
          hours: 4,
          multiplier: 1.5,
          false_alarm: { events: 1, total: 40 },
          detection: { events: 12, total: 24 },
          reason: null,
          unjudged_experiments: [],
        },
      ],
    };

    const answer = await readComparison(
      async (_ref, from, to) => {
        if (to - from !== 4 * hour) return item(from, to);
        const baseline = from === t0;
        const contributions = (numerators: number[]) =>
          numerators.map((numerator) => ({ numerator, denominator: 16 }));
        return item(from, to, {
          issues: {
            "part_share:work": contributions(baseline ? [12, 14] : [0, 2]),
            "part_share:waiting": contributions(baseline ? [0, 2] : [4, 6]),
          },
        });
      },
      beforeAfter,
      calibrated
    );

    const standardError = Math.SQRT2 / 16;
    const threshold = 1.5 * 4.302652729696 * standardError;
    expect(find(answer, "part_share:work")).toMatchObject({
      baseline: 0.8,
      compared: 0.8,
      difference: 0,
      spread: expect.closeTo(0.04, 12),
      issue_difference: -0.75,
      issue_threshold: expect.closeTo(threshold, 12),
      false_alarm_rate: 0.05,
      false_alarm_rate_reason: null,
      detection_rate: 0.6,
      detection_rate_reason: null,
      verdict: "real",
      reason: null,
    });
    expect(find(answer, "part_share:waiting")).toMatchObject({
      baseline: 0.2,
      compared: 0.2,
      difference: 0,
      spread: expect.closeTo(0.04, 12),
      issue_difference: 0.25,
      issue_threshold: expect.closeTo(threshold, 12),
      false_alarm_rate: 0.025,
      false_alarm_rate_reason: null,
      detection_rate: 0.5,
      detection_rate_reason: null,
      verdict: "too_small_to_tell",
      reason: null,
    });
  });

  test.each([
    [
      "blocks a zero spread",
      "before_after",
      "tool_share:edit",
      {},
      { spread: 0, spread_reason: null, verdict: "not_verifiable", reason: "The spread is 0." },
    ],
    [
      "blocks a missing period denominator",
      "two_selections",
      "tool_share:bash",
      { open_ms: null, open_ms_unknown: "Open time is unavailable." },
      {
        spread: null,
        spread_reason:
          "The spread is unknown: the period from 2026-12-27T05:00:00Z to 2026-12-27T06:00:00Z has no value (Open time is unavailable.).",
        verdict: "not_verifiable",
        reason:
          "The spread is unknown: the period from 2026-12-27T05:00:00Z to 2026-12-27T06:00:00Z has no value (Open time is unavailable.).",
      },
    ],
    [
      "blocks a period with unknown tools",
      "two_selections",
      "tool_share:bash",
      { tools_unknown: "The tool list is incomplete." },
      {
        spread: null,
        spread_reason:
          "The spread is unknown: the period from 2026-12-27T05:00:00Z to 2026-12-27T06:00:00Z has no value (The tool list is incomplete.).",
        verdict: "not_verifiable",
        reason:
          "The spread is unknown: the period from 2026-12-27T05:00:00Z to 2026-12-27T06:00:00Z has no value (The tool list is incomplete.).",
      },
    ],
    [
      "ignores an unknown after period in before and after",
      "before_after",
      "tool_share:bash",
      { tools_unknown: "The tool list is incomplete." },
      { spread: 0.02, spread_reason: null, verdict: "real", reason: null },
    ],
  ] as const)("qualifying calibration %s", async (_name, form, measure, periodFields, expected) => {
    const calibrated: Design = {
      ...design,
      calibration: [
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
      ],
    };
    const answer = await readComparison(
      async (_ref, from, to) => {
        const window = item(from, to);
        if (to - from === 4 * hour) {
          const numerators = from === t0 ? [2, 4] : [12, 14];
          return {
            ...window,
            issues: { [measure]: numerators.map((numerator) => ({ numerator, denominator: 16 })) },
          };
        }
        return from === t0 + 5 * hour
          ? { ...window, total: { ...window.total, ...periodFields } }
          : window;
      },
      { ...beforeAfter, changeAt: form === "before_after" ? beforeAfter.changeAt : null },
      calibrated
    );
    expect(find(answer, measure)).toMatchObject({
      issue_difference: 0.625,
      issue_threshold: expect.closeTo((4.302652729696 * Math.SQRT2) / 16, 12),
      false_alarm_rate: 0.05,
      detection_rate: 0.5,
      ...expected,
    });
  });

  const nativePeriod = (work: number, open_ms: number, workNs: bigint, openNs: bigint) => ({
    work,
    open_ms,
    durationsNs: { open: openNs, parts: new Map([["work", workNs]]) },
  });
  const firstLarge = nativePeriod(
    8_589_934_592.000006,
    17_179_869_184,
    8_589_934_592_000_005n,
    17_179_869_184_000_000n
  );
  const secondLarge = (workNs: bigint) =>
    nativePeriod(17_179_869_184.00001, 34_359_738_368, workNs, 34_359_738_368_000_000n);
  test.each([
    ["equal fractional durations", { work: 1, open_ms: 3 }, { work: 0.3, open_ms: 0.9 }, 0],
    [
      "one extra nanosecond of fractional work",
      { work: 1, open_ms: 3 },
      { work: 0.300001, open_ms: 0.9 },
      1 / 900_000,
    ],
    ["equal large native durations", firstLarge, secondLarge(17_179_869_184_000_010n), 0],
    [
      "one extra nanosecond of large native work",
      firstLarge,
      secondLarge(17_179_869_184_000_011n),
      1 / 34_359_738_368_000_000,
    ],
  ] as const)("calibration judges %s", async (_name, first, second, spread) => {
    const measure = "part_share:work";
    const answer = await readComparison(
      async (_ref, from, to) => {
        const window = item(from, to);
        if (to - from === 4 * hour) {
          const numerators = from === t0 ? [2, 4] : [12, 14];
          return {
            ...window,
            issues: {
              [measure]: numerators.map((numerator) => ({ numerator, denominator: 16 })),
            },
          };
        }
        if (from >= beforeAfter.compared.from) return window;
        const { work, open_ms, ...internal } = from === t0 + hour ? second : first;
        return {
          ...window,
          ...internal,
          total: { ...window.total, open_ms, parts: { ...window.total.parts, work } },
        };
      },
      beforeAfter,
      {
        ...design,
        calibration: [
          {
            measure,
            form: "before_after",
            hours: 4,
            multiplier: 1,
            false_alarm: { events: 1, total: 20 },
            detection: { events: 10, total: 20 },
            reason: null,
            unjudged_experiments: [],
          },
        ],
      }
    );
    expect(answer.selections[0].periods[1]).toMatchObject({
      work_ms: second.work,
      open_ms: second.open_ms,
    });
    expect(find(answer, measure)).toMatchObject({
      spread,
      spread_reason: null,
      verdict: spread === 0 ? "not_verifiable" : "real",
      reason: spread === 0 ? "The spread is 0." : null,
      issue_difference: 0.625,
      false_alarm_rate: 0.05,
      detection_rate: 0.5,
    });
  });

  /**
   * The item route for two experiments whose answers differ: the grader counts 10 point theorems
   * of `exp-alpha-01` in each hour, and for every other experiment the counts of `item`. Each read
   * is logged in `calls`.
   */
  const twoExperiments =
    (calls: string[]): ReadItem =>
    (ref, from, to) => {
      calls.push(`${ref} ${iso(from)} ${iso(to)}`);
      const one = item(from, to);
      if (ref !== "exp-alpha-01") return Promise.resolve(one);
      return Promise.resolve({
        ...one,
        proofs: graded((10 * (to - from)) / hour, null),
      });
    };

  test("reads each selection's whole window and its 4 periods from the item route", async () => {
    const calls: string[] = [];
    const answer = await readComparison(twoExperiments(calls), {
      baseline: { ref: "EXP/experiment:exp-alpha-02", from: t0, to: t0 + 4 * hour },
      compared: { ref: "exp-alpha-01", from: t0 + 8 * hour, to: t0 + 12 * hour },
      changeAt: null,
    });
    expect(calls.sort()).toEqual(
      [
        `EXP/experiment:exp-alpha-02 ${iso(t0)} ${iso(t0 + 4 * hour)}`,
        ...[0, 1, 2, 3].map(
          (i) => `EXP/experiment:exp-alpha-02 ${iso(t0 + i * hour)} ${iso(t0 + (i + 1) * hour)}`
        ),
        `exp-alpha-01 ${iso(t0 + 8 * hour)} ${iso(t0 + 12 * hour)}`,
        ...[8, 9, 10, 11].map(
          (i) => `exp-alpha-01 ${iso(t0 + i * hour)} ${iso(t0 + (i + 1) * hour)}`
        ),
      ].sort()
    );
    // The selection's numbers are the item route's members for the whole window, each from the
    // selection's own experiment.
    const [a, b] = answer.selections;
    expect(answer.selections.map((s) => s.experiment)).toEqual([
      "EXP/experiment:exp-alpha-02",
      "exp-alpha-01",
    ]);
    expect(a?.points).toBe(20);
    expect(a?.work_ms).toBeCloseTo(32 * hour, 3);
    expect(a?.usd).toBe(400);
    expect(a?.periods.map((p) => p.points)).toEqual([4, 5, 5, 6]);
    expect([b?.points, b?.usd]).toEqual([40, 400]);
    expect(b?.periods.map((p) => p.points)).toEqual([10, 10, 10, 10]);
    const first = item(t0, t0 + hour);
    expect(a?.periods[0]?.parts).toEqual(first.total.parts);
    expect(a?.periods[0]?.tools).toEqual(first.total.tools);
    expect(a?.periods[0]?.parts_may_include).toEqual([
      { part: "waiting", reason: "The lost intervals were not read." },
    ]);
    // Each period also shows the inputs of its shares: 10 h open in each 1-hour period.
    expect(a?.periods[0]?.open_ms).toBe(10 * hour);
    expect(a?.periods[0]?.open_ms_unknown).toBeNull();
    expect(a?.periods[0]?.tools_unknown).toBeNull();
    expect(a?.periods[0]?.tools_work_unknown).toBeNull();
    // Two selections: the proof rates have no measured minimum, so they give no verdict.
    expect(answer.method).toMatchObject({ periods: 4 });
    expect(answer.method).not.toHaveProperty("smallest_proofs");
    expect(answer.form).toBe("two_selections");
    expect(answer.change_at).toBeNull();
    expect(find(answer, "points_per_agent_hour").reason).toBe(noGraderMinimum);
  });

  test("two experiments over the same window: each selection is read with its own experiment and holds its own numbers", async () => {
    const calls: string[] = [];
    const answer = await readComparison(twoExperiments(calls), {
      baseline: { ref: "EXP/experiment:exp-alpha-02", from: t0, to: t0 + 4 * hour },
      compared: { ref: "exp-alpha-01", from: t0, to: t0 + 4 * hour },
      changeAt: null,
    });
    const windows = [
      `${iso(t0)} ${iso(t0 + 4 * hour)}`,
      ...[0, 1, 2, 3].map((i) => `${iso(t0 + i * hour)} ${iso(t0 + (i + 1) * hour)}`),
    ];
    expect(calls.sort()).toEqual(
      [
        ...windows.map((w) => `EXP/experiment:exp-alpha-02 ${w}`),
        ...windows.map((w) => `exp-alpha-01 ${w}`),
      ].sort()
    );
    expect(
      answer.selections.map((s) => [s.experiment, s.points, s.periods.map((p) => p.points)])
    ).toEqual([
      ["EXP/experiment:exp-alpha-02", 20, [4, 5, 5, 6]],
      ["exp-alpha-01", 40, [10, 10, 10, 10]],
    ]);
  });

  test("an 8-hour selection is read as its whole window and 4 periods of 2 hours, each period over its whole window", async () => {
    // The framework, "The spread": 4 periods of equal length, each a quarter of the selection. Each
    // 2-hour period holds 20 h of agent time open (10 h in each hour) and the point theorems of its
    // two hours: 4 + 5 = 9 in the first and third, 5 + 6 = 11 in the second and fourth.
    const calls: string[] = [];
    const answer = await readComparison(
      (_ref, from, to) => {
        calls.push(`${iso(from)} ${iso(to)}`);
        return Promise.resolve(item(from, to));
      },
      {
        baseline: { ref: "x", from: t0, to: t0 + 8 * hour },
        compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 16 * hour },
        changeAt: t0 + 8 * hour,
      }
    );
    const windows = (start: number) => [
      `${iso(start)} ${iso(start + 8 * hour)}`,
      ...[0, 1, 2, 3].map((i) => `${iso(start + 2 * i * hour)} ${iso(start + 2 * (i + 1) * hour)}`),
    ];
    expect(calls.sort()).toEqual([...windows(t0), ...windows(t0 + 8 * hour)].sort());
    for (const [s, start] of [
      [answer.selections[0], t0],
      [answer.selections[1], t0 + 8 * hour],
    ] as const) {
      expect([s?.open_ms, s?.points]).toEqual([80 * hour, 40]);
      expect(
        s?.periods.map((p) => [Date.parse(p.from), Date.parse(p.to), p.open_ms, p.points])
      ).toEqual(
        [9, 11, 9, 11].map((proofs, i) => [
          start + 2 * i * hour,
          start + 2 * (i + 1) * hour,
          20 * hour,
          proofs,
        ])
      );
    }
  });

  test("each selection and each period shows its window's share inputs, its null parts with their reasons, and its own sources", async () => {
    // The build wait is null in every window, with the item route's reason. Each read's session
    // records are read an hour after its window ends and its merge
    // facts two hours after, so each window has sources of its own, each read through its end.
    // Each read's `parts_may_include` names its own window, so each window shows its own note.
    const own = (to: number) =>
      sources({ sessions: source(to + hour), merges: source(to + 2 * hour) });
    const mayInclude = (from: number, to: number) => [
      { part: "waiting", reason: `LOST-${iso(from)}-${iso(to)}` },
    ];
    const answer = await readComparison((_ref, from, to) => {
      const one = item(from, to, { sources: own(to) });
      return Promise.resolve({
        ...one,
        total: { ...one.total, parts_may_include: mayInclude(from, to) },
      });
    }, beforeAfter);
    // Each window's bounds as RFC 3339 UTC times, with no fraction at a whole second (API design,
    // "The comparison"): the whole window first, then its 4 periods.
    expect(answer.selections.map((s) => [s, ...s.periods].map((w) => [w.from, w.to]))).toEqual([
      [
        ["2026-12-27T00:00:00Z", "2026-12-27T04:00:00Z"],
        ["2026-12-27T00:00:00Z", "2026-12-27T01:00:00Z"],
        ["2026-12-27T01:00:00Z", "2026-12-27T02:00:00Z"],
        ["2026-12-27T02:00:00Z", "2026-12-27T03:00:00Z"],
        ["2026-12-27T03:00:00Z", "2026-12-27T04:00:00Z"],
      ],
      [
        ["2026-12-27T04:00:00Z", "2026-12-27T08:00:00Z"],
        ["2026-12-27T04:00:00Z", "2026-12-27T05:00:00Z"],
        ["2026-12-27T05:00:00Z", "2026-12-27T06:00:00Z"],
        ["2026-12-27T06:00:00Z", "2026-12-27T07:00:00Z"],
        ["2026-12-27T07:00:00Z", "2026-12-27T08:00:00Z"],
      ],
    ]);
    for (const s of answer.selections) {
      for (const w of [s, ...s.periods]) {
        const [wFrom, wTo] = [Date.parse(w.from), Date.parse(w.to)];
        const { total } = item(wFrom, wTo);
        expect(w.open_ms).toBe(total.open_ms);
        expect(w.open_ms_unknown).toBeNull();
        expect(w.parts).toEqual(total.parts);
        expect(w.parts_unknown).toEqual([
          { part: "build_wait", reason: "No build wait facts yet." },
        ]);
        expect(w.parts_may_include).toEqual(mayInclude(wFrom, wTo));
        expect(w.tools).toEqual(total.tools);
        expect([w.tools_unknown, w.tools_work_unknown]).toEqual([null, null]);
        // Each source was read through the window's end: no number was read short.
        expect([w.open_ms_reason, w.parts_reason, w.tools_reason]).toEqual([null, null, null]);
        expect(w.sources).toEqual(own(wTo));
      }
    }
  });

  test("parts_unknown lists each null part once with its reason, and no known part", async () => {
    // The item route sends a note beside the known work, and model work null with no reason.
    const answer = await readComparison((_ref, from, to) => {
      const one = item(from, to);
      return Promise.resolve({
        ...one,
        total: {
          ...one.total,
          parts: { ...one.total.parts, model_work: null },
          parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "a stale note" }],
        },
      });
    }, beforeAfter);
    expect(windowsOf(answer)).toHaveLength(10);
    // The API design gives `parts_unknown` as a set of parts: compared in any order.
    for (const w of windowsOf(answer)) {
      const byPart = new Map(w.parts_unknown.map((u) => [u.part, u.reason]));
      expect(w.parts_unknown).toHaveLength(2);
      expect([...byPart.keys()].sort()).toEqual(["build_wait", "model_work"]);
      expectReason(byPart.get("model_work"));
      expect(byPart.get("build_wait")).toBe("No build wait facts yet.");
    }
    expectReason(find(answer, "part_share:model_work").baseline_reason);
  });

  test("parts_may_include keeps a known part's note and omits notes for null or missing parts", async () => {
    const waitingNote = { part: "waiting", reason: "The lost intervals were not read." };
    const answer = await readComparison(async (_ref, from, to) => {
      const one = item(from, to);
      const { stalled: _omitted, ...parts } = one.total.parts;
      return {
        ...one,
        total: {
          ...one.total,
          parts,
          parts_may_include: [
            { part: "build_wait", reason: "A note for a part that is null." },
            waitingNote,
            { part: "stalled", reason: "A note for a part that was left out." },
            { part: "ghost_wait", reason: "A note for a part that no window gives." },
          ],
        },
      };
    }, beforeAfter);
    for (const w of windowsOf(answer)) {
      expect(w.parts.build_wait).toBeNull();
      expect(w.parts.stalled).toBeNull();
      expect(w.parts_may_include).toEqual([waitingNote]);
    }
  });

  test("the shipped design: smallest_open_hours names each time-split measure with null, and none has a verdict", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter
    );
    // Each of the 20 parts, the 2 tool classes and the 2 roles, each with no minimum.
    expect(answer.method.smallest_open_hours).toEqual(noMinimum);
    const shares = answer.measures.filter(
      (m) => !proofRates.includes(m.measure) && m.measure !== mergeRate
    );
    expect(shares).toHaveLength(24);
    const reasons: Record<string, string> = {
      "part_share:build_wait": "No build wait facts yet.",
      "part_share:work": noCalibration,
      "part_share:model_work": noCalibration,
      "part_share:waiting": noCalibration,
      "tool_share:bash": noCalibration,
      "role_share:implementer": noCalibration,
      "role_share:reviewer": noCalibration,
    };
    for (const m of shares) {
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe(reasons[m.measure] ?? "The spread is 0.");
    }
    expect(find(answer, "points_per_agent_hour")).toMatchObject({
      baseline: 0.625,
      verdict: "not_verifiable",
      reason: noGraderMinimum,
    });
    expect(find(answer, "points_per_dollar")).toMatchObject({
      baseline: 0.05,
      verdict: "not_verifiable",
      reason: noGraderMinimum,
    });
    // 1, 2, 2 and 3 merged pull requests in 7.8, 8, 8 and 8.2 h of work in each selection: 8 in
    // 32 h (0.25) in both wholes, and in the before periods a range of 3/8.2 - 1/7.8 = 380/1599.
    // With no calibration record, the merge rate has no spread threshold and no verdict.
    expect(find(answer, mergeRate)).toMatchObject({
      baseline: 0.25,
      compared: 0.25,
      difference: 0,
      spread: expect.closeTo(380 / 1599, 12),
      spread_threshold: null,
      verdict: "not_verifiable",
      reason: noCalibration,
    });
  });

  for (const [form, changeAt] of [
    ["before_after", beforeAfter.changeAt],
    ["two_selections", null],
  ] as const) {
    test(`equal points per dollar in each period give zero spread with large decimal costs (${form})`, async () => {
      const periods = [
        [9, 3_600_000_000.000144],
        [10, 4_000_000_000.00016],
        [10, 4_000_000_000.00016],
        [11, 4_400_000_000.000176],
      ] as const;
      const answer = await readComparison(
        async (_ref, from, to) => {
          const compared = from >= beforeAfter.compared.from;
          const start = compared ? beforeAfter.compared.from : beforeAfter.baseline.from;
          const inputs =
            to - from === 4 * hour
              ? ([40, 16_000_000_000.00064] as const)
              : periods[(from - start) / hour];
          if (inputs === undefined)
            throw new Error(`Unexpected comparison window ${from} to ${to}`);
          const [proofs, usd] = inputs;
          return item(from, to, {
            proofs: graded(compared ? 2 * proofs : proofs, null),
            cost: {
              usd,
              usd_unknown: null,
              ...(to - from === 4 * hour ? { usd_decimal: "16000000000.00064" } : {}),
            },
          });
        },
        { ...beforeAfter, changeAt }
      );
      const rate = find(answer, "points_per_dollar");
      expect(answer.form).toBe(form);
      expect(rate).toMatchObject({
        difference: null,
        spread: 0,
        spread_reason: null,
        verdict: "not_verifiable",
      });
      expect(rate.reason).toBe(noGraderMinimum);
      expect(rate.baseline_reason).toContain("exact model cost");
    });

    for (const [mode, wholeExact, periodExact] of [
      ["exact costs", true, true],
      ["numeric periods", true, false],
      ["numeric whole windows", false, true],
    ] as const) {
      test(`costs beyond the numeric range with ${mode} (${form})`, async () => {
        const periods = [
          [6, "3798231814.492868"],
          [18, "11394695443.478604"],
          [24, "15192927257.971472"],
          [6, "3798231814.492868"],
        ] as const;
        const answer = await readComparison(
          async (_ref, from, to) => {
            const compared = from >= beforeAfter.compared.from;
            const start = compared ? beforeAfter.compared.from : beforeAfter.baseline.from;
            const whole = to - from === 4 * hour;
            const exact = whole ? wholeExact : periodExact;
            const inputs = whole
              ? ([54, "34184086330.435812"] as const)
              : periods[(from - start) / hour];
            if (!inputs) throw new Error(`Unexpected comparison window ${from} to ${to}`);
            const [proofs, amount] = inputs;
            return item(from, to, {
              proofs: graded(compared ? 2 * proofs : proofs, null),
              cost: {
                usd: Number(amount),
                usd_unknown: null,
                ...(exact ? { usd_decimal: amount } : {}),
              },
            });
          },
          { ...beforeAfter, changeAt }
        );
        const rate = find(answer, "points_per_dollar");
        expect(answer.form).toBe(form);
        expect(typeof answer.selections[0].usd).toBe("number");
        expect(rate.verdict).toBe("not_verifiable");
        expect(rate.baseline).toBeNull();
        expect(rate.baseline_reason).toContain("exact model cost");
        expect(rate.spread).toBeNull();
        expect(rate.spread_reason).toContain("exact model cost");
      });
    }

    test(`proof rates use the same rounded USD amount shown for each period (${form})`, async () => {
      const costs = [1.0000004, 0.9999996, 1, 1];
      const answer = await readComparison(
        async (_ref, from, to) => {
          const compared = from >= beforeAfter.compared.from;
          const whole = to - from === 4 * hour;
          const usd = whole ? 4 : costs[((from - t0) / hour) % 4];
          if (usd === undefined) throw new Error(`Unexpected comparison window ${from} to ${to}`);
          return item(from, to, {
            proofs: graded((compared ? 20 : 10) * (whole ? 4 : 1), null),
            cost: { usd, usd_unknown: null },
          });
        },
        { ...beforeAfter, changeAt }
      );
      for (const selection of answer.selections) {
        expect(selection.usd).toBe(4);
        expect(selection.periods.map((period) => period.usd)).toEqual([1, 1, 1, 1]);
      }
      const rate = find(answer, "points_per_dollar");
      expect(rate).toMatchObject({
        baseline: 10,
        compared: 20,
        spread: 0,
        verdict: "not_verifiable",
        spread_reason: null,
        reason: noGraderMinimum,
        detection_rate: null,
        detection_rate_reason: "The detection rate has not been measured.",
      });
    });

    for (const [first, second] of [
      ["8589934592.000001", "8589934592.000002"],
      ["10000000000.000001", "10000000000.000002"],
    ] as const) {
      test(`adjacent costs ${first} and ${second} give the precision reason (${form})`, async () => {
        const answer = await readComparison(
          async (_ref, from, to) => {
            const compared = from >= beforeAfter.compared.from;
            const whole = to - from === 4 * hour;
            const usd_decimal = from === t0 ? first : second;
            return item(from, to, {
              proofs: graded((compared ? 20 : 10) * (whole ? 4 : 1), null),
              cost: { usd: Number(usd_decimal), usd_unknown: null, usd_decimal },
            });
          },
          { ...beforeAfter, changeAt }
        );
        for (const selection of answer.selections) {
          expect(selection.usd).toBe(Number(second));
          expect(selection.periods.map((period) => period.usd)).toEqual(
            Array(4).fill(Number(second))
          );
        }
        const rate = find(answer, "points_per_dollar");
        expect(rate).toMatchObject({
          baseline: null,
          compared: null,
          spread: null,
          verdict: "not_verifiable",
        });
        expect(rate.reason).toBe(noGraderMinimum);
        for (const reason of [rate.baseline_reason, rate.compared_reason, rate.spread_reason]) {
          expect(reason).toContain("8,589,934,592 USD");
        }
      });
    }
  }

  test("a finite negative cost gives a signed proof rate", async () => {
    for (const cost of [
      { usd: -1, usd_unknown: null },
      { usd: -1, usd_unknown: null, usd_decimal: "-1.000000" },
    ]) {
      const answer = await readComparison(
        async (_ref, from, to) => item(from, to, { cost }),
        beforeAfter
      );
      expect(find(answer, "points_per_dollar")).toMatchObject({
        baseline: -20,
        baseline_reason: null,
        compared: -20,
        compared_reason: null,
        spread: 2,
        verdict: "not_verifiable",
        reason: noGraderMinimum,
      });
    }
  });

  test("the numeric USD precision limit applies with or without a matching decimal", async () => {
    for (const [usd, hasRate, usd_decimal] of [
      [8_589_934_591.999999, true, undefined],
      [-8_589_934_591.999999, true, "-8589934591.999999"],
      [8_589_934_592, false, undefined],
      [8_589_934_592, false, "8589934592"],
      [-8_589_934_592, false, "-8589934592"],
    ] as const) {
      const answer = await readComparison(
        async (_ref, from, to) => item(from, to, { cost: { usd, usd_unknown: null, usd_decimal } }),
        beforeAfter
      );
      const rate = find(answer, "points_per_dollar");
      expect(rate.baseline !== null).toBe(hasRate);
      if (!hasRate) {
        expect(rate.verdict).toBe("not_verifiable");
        expect(rate.reason).toBe(noGraderMinimum);
        expect(rate.baseline_reason).toContain("8,589,934,592 USD");
      }
    }
  });

  test("an invalid exact decimal cost gives a reason instead of using the displayed cost", async () => {
    for (const usd_decimal of [
      "invalid",
      "1e3",
      "+1",
      ".5",
      "1.",
      " 1",
      "",
      "1x",
      "x1",
      1,
      null,
      "1.0000004",
    ]) {
      const answer = await readComparison(
        async (_ref, from, to) =>
          item(from, to, {
            cost: { usd: 1, usd_unknown: null, usd_decimal: usd_decimal as string },
          }),
        beforeAfter
      );
      const rate = find(answer, "points_per_dollar");
      expect(rate).toMatchObject({ baseline: null, verdict: "not_verifiable" });
      expect(rate.reason).toBe(noGraderMinimum);
      expect(rate.baseline_reason).toContain("invalid exact decimal model cost");
    }
  });

  test("invalid decimal syntax takes precedence over the numeric precision limit", async () => {
    const answer = await readComparison(
      async (_ref, from, to) =>
        item(from, to, {
          cost: { usd: 8_589_934_592, usd_unknown: null, usd_decimal: "8589934592.0000001" },
        }),
      beforeAfter
    );
    const rate = find(answer, "points_per_dollar");
    expect(rate.verdict).toBe("not_verifiable");
    expect(rate.reason).toBe(noGraderMinimum);
    expect(rate.baseline_reason).toContain("invalid exact decimal model cost");
  });

  test("conflicting exact costs give a reason and leave the displayed cost numeric", async () => {
    for (const [usd, usd_decimal] of [
      [1, "2"],
      [2, "1"],
    ] as const) {
      const answer = await readComparison(
        async (_ref, from, to) => item(from, to, { cost: { usd, usd_unknown: null, usd_decimal } }),
        beforeAfter
      );
      expect(answer.selections[0].usd).toBe(usd);
      const rate = find(answer, "points_per_dollar");
      expect(rate).toMatchObject({ baseline: null, verdict: "not_verifiable" });
      expect(rate.reason).toBe(noGraderMinimum);
      expect(rate.baseline_reason).toContain("does not match");
      expect(rate.baseline_reason).toContain("six decimal places");
    }
  });

  test("half a micro-dollar rounds away from zero for both signs", async () => {
    for (const [usd, usd_decimal] of [
      [0.0000005, "0.000001"],
      [-4.0000005, "-4.000001"],
    ] as const) {
      const answer = await readComparison(
        async (_ref, from, to) => item(from, to, { cost: { usd, usd_unknown: null, usd_decimal } }),
        beforeAfter
      );
      const displayed = Number(usd_decimal);
      expect(answer.selections[0].usd).toBe(displayed);
      expect(find(answer, "points_per_dollar").baseline).toBeCloseTo(20 / displayed, 12);
    }
  });

  test("a matching short decimal uses the same units as the displayed cost", async () => {
    const answer = await readComparison(
      async (_ref, from, to) =>
        item(from, to, { cost: { usd: 2.5, usd_unknown: null, usd_decimal: "2.5" } }),
      beforeAfter
    );
    expect(answer.selections[0].usd).toBe(2.5);
    expect(find(answer, "points_per_dollar").baseline).toBe(8);
  });

  test("nullable, non-finite and stale model costs keep their source reasons with decimal text", async () => {
    const calls = source(t0 + 6 * hour, "the store's model calls are behind");
    for (const [usd, expected] of [
      [null, "COST-NOT-IN-STORE"],
      [Infinity, "finite"],
      [1, "the store's model calls are behind"],
    ] as const) {
      const answer = await readComparison(
        async (_ref, from, to) =>
          item(from, to, {
            cost: { usd, usd_unknown: usd === null ? expected : null, usd_decimal: "2" },
            sources: sources(usd === 1 ? { calls } : {}),
          }),
        beforeAfter
      );
      const rate = find(answer, "points_per_dollar");
      expect(rate.verdict).toBe("not_verifiable");
      const reason = usd === 1 ? rate.compared_reason : rate.baseline_reason;
      expect(reason).toContain(expected);
      expect(reason).not.toContain("exact model cost");
    }
  });

  test("without an hours minimum, an unknown whole-window agent time gives its own reason", async () => {
    const unknown = "OPEN-UNKNOWN";
    const answer = await readComparison((_ref, from, to) => {
      const one = item(from, to);
      return Promise.resolve(
        from === t0 && to === t0 + 4 * hour
          ? { ...one, total: { ...one.total, open_ms: null, open_ms_unknown: unknown } }
          : one
      );
    }, beforeAfter);
    for (const name of ["part_share:work", "tool_share:bash"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe(unknown);
      expect(m.baseline).toBeNull();
      expect(m.baseline_reason).toContain(unknown);
    }
  });

  test("smallest_open_hours gives the minimum of the answer's form for each time-split measure, or null", async () => {
    const d: Design = {
      ...design,
      smallestOpenHours: {
        before_after: { "part_share:work": 30, "tool_share:bash": 40 },
        two_selections: { "part_share:work": 300 },
      },
    };
    const none = noMinimum;
    const before = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter,
      d
    );
    expect(before.method.smallest_open_hours).toEqual({
      ...none,
      "part_share:work": 30,
      "tool_share:bash": 40,
    });
    // 40 h open in each selection meets 30 h and 40 h. Work: 32 h of 40 h = 0.8 in both, periods
    // 0.78 to 0.82; bash: 8 h of 40 h = 0.2 in both, periods 0.19 to 0.21.
    expect(find(before, "part_share:work")).toMatchObject({ baseline: 0.8, reason: noCalibration });
    expect(find(before, "tool_share:bash")).toMatchObject({ baseline: 0.2, reason: noCalibration });
    const two = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      { ...beforeAfter, changeAt: null },
      d
    );
    expect(two.method.smallest_open_hours).toEqual({ ...none, "part_share:work": 300 });
    // The baseline's 40 hours are under 300, the minimum with two selections.
    const work = find(two, "part_share:work");
    expect(work.verdict).toBe("not_verifiable");
    expect(words(work.reason)).toEqual(
      expect.arrayContaining(["baseline", "40", "300", "part_share:work"])
    );
    expect(words(work.reason)).not.toContain("compared");
    expect(work.reason).toContain("two-selection");
  });

  test("the shipped design: with two selections, smallest_open_hours gives 4096 for the share of waiting, and 1 ms under it is not verifiable", async () => {
    // Each 4-hour whole window holds `open` of agent time open; each 1-hour period keeps 10 h.
    // Waiting is 8 h in each whole (2.2, 2, 2 and 1.8 h by hour), so both shares are 8 / 4,096
    // and the difference is 0. The period shares range from 0.18 to 0.22.
    const withOpen = (baselineOpen: number) => (_ref: string, from: number, to: number) => {
      const answer = item(from, to);
      if (to - from !== 4 * hour) return Promise.resolve(answer);
      const open = from === t0 ? baselineOpen : 4096 * hour;
      return Promise.resolve({ ...answer, total: { ...answer.total, open_ms: open } });
    };
    const two = { ...beforeAfter, changeAt: null };
    const at = await readComparison(withOpen(4096 * hour), two);
    expect(at.method.smallest_open_hours["part_share:waiting"]).toBe(4096);
    expect(at.method.smallest_open_hours["part_share:work"]).toBeNull();
    expect(find(at, "part_share:waiting")).toMatchObject({
      baseline: 8 / 4096,
      compared: 8 / 4096,
      difference: 0,
      reason: noCalibration,
    });
    const under = find(await readComparison(withOpen(4096 * hour - 1), two), "part_share:waiting");
    expect(under.verdict).toBe("not_verifiable");
    expect(words(under.reason)).toEqual(
      expect.arrayContaining(["baseline", "4095.99", "4096", "part_share:waiting"])
    );
    expect(words(under.reason)).not.toContain("compared");
  });

  describe("a short read decides a time-split measure only at case 4, after its hours minimum", () => {
    // API design, "The comparison": the sample is case 3, the baseline's and then the
    // compared selection's `open_ms` under the measure's entry, and a number read short is case 4,
    // looked at in the baseline, then the compared selection. Two selections and the shipped design:
    // `part_share:waiting` needs 4,096 hours, `part_share:work` has no minimum. The compared
    // selection's session records are read only through 10:00Z, 2 hours before its end; its open
    // hours stay as read.
    const short = "the sessions stopped early";
    const two = (baselineOpen: number, comparedOpen: number, baselineWaiting = "") =>
      readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          const compared = from >= t0 + 8 * hour;
          const withSources = compared
            ? { ...one, sources: sources({ sessions: source(t0 + 10 * hour, short) }) }
            : one;
          if (to - from !== 4 * hour) return Promise.resolve(withSources);
          const total = { ...one.total, open_ms: (compared ? comparedOpen : baselineOpen) * hour };
          if (baselineWaiting === "" || compared) return Promise.resolve({ ...withSources, total });
          return Promise.resolve({
            ...withSources,
            total: {
              ...total,
              parts: { ...total.parts, waiting: null },
              parts_unknown: [...total.parts_unknown, { part: "waiting", reason: baselineWaiting }],
            },
          });
        },
        {
          baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        }
      );

    test("a baseline of 4,000 hours, beside a compared selection read short, gives the 4,096-hour reason, not the short read", async () => {
      const waiting = find(await two(4000, 5000), "part_share:waiting");
      expect(waiting.verdict).toBe("not_verifiable");
      expect(words(waiting.reason)).toEqual(
        expect.arrayContaining(["baseline", "4000", "4096", "part_share:waiting"])
      );
      expect(waiting.reason).not.toContain(short);
      expect(waiting.compared_reason).toContain(short);
    });

    test("a compared selection read short with 4,000 hours as read gives the 4,096-hour reason", async () => {
      const waiting = find(await two(5000, 4000), "part_share:waiting");
      expect(waiting.verdict).toBe("not_verifiable");
      expect(words(waiting.reason)).toEqual(
        expect.arrayContaining(["compared", "4000", "4096", "part_share:waiting"])
      );
      expect(waiting.reason).not.toContain(short);
      expect(waiting.compared_reason).toContain(short);
    });

    test("with both selections over 4,096 hours, a null baseline part comes before the compared selection's short read", async () => {
      const waiting = find(await two(5000, 5000, "BASELINE-WAITING"), "part_share:waiting");
      expect(waiting.verdict).toBe("not_verifiable");
      expect(waiting.reason).toBe("BASELINE-WAITING");
      expect(waiting.compared_reason).toContain(short);
      // The control: with the baseline part known, the short read decides, at case 4.
      const alone = find(await two(5000, 5000), "part_share:waiting");
      expect(alone.verdict).toBe("not_verifiable");
      expect(alone.reason).toContain(short);
    });

    test("a measure with no hours minimum gives the whole-window short-read reason", async () => {
      const work = find(await two(5000, 5000), "part_share:work");
      expect(work.verdict).toBe("not_verifiable");
      expect(work.reason).toBe(work.compared_reason);
      expect(work.reason).toContain(short);
    });
  });

  describe("a short read of the record readings keeps a grader count as read, and the proof rate's reason stays the grader-count reason", () => {
    // A proof rate has no measured minimum for grader counts, so its reason is that, unless the
    // change time crosses a selection. A short read keeps the count as read, and its reason shows
    // in the number's own reason, beside the rate's reason. Two selections: the baseline runs from
    // 00:00Z to 04:00Z, and its record readings are read only through 02:30Z, inside it, unless
    // `readShort` is false; the compared selection runs from 08:00Z to 12:00Z and is read through
    // its end. Each whole holds the count given here.
    const short = "the record readings stopped early";
    const two = (baselinePoints: number, comparedPoints: number, readShort = true) =>
      readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          const compared = from >= t0 + 8 * hour;
          const read =
            compared || !readShort
              ? one
              : { ...one, sources: sources({ record: source(t0 + 2.5 * hour, short) }) };
          if (to - from !== 4 * hour) return Promise.resolve(read);
          const points = compared ? comparedPoints : baselinePoints;
          return Promise.resolve({ ...read, proofs: graded(points, null) });
        },
        {
          baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        }
      );

    test("a baseline read short keeps its count as read, with the short read in the number's reason", async () => {
      const shortRead = `The record readings are read only through ${iso(t0 + 2.5 * hour)}: ${short}.`;
      const answer = await two(40, 39);
      const baseline = answer.selections[0];
      expect([baseline?.points, baseline?.functions]).toEqual([40, 80]);
      expect(baseline?.points_reason).toBe(shortRead);
      expect(baseline?.functions_reason).toBe(shortRead);
      expect(answer.selections[1]?.points_reason).toBeNull();
      for (const name of proofRates) {
        const m = find(answer, name);
        expect(m.verdict).toBe("not_verifiable");
        expect(m.reason).toBe(noGraderMinimum);
        expect(m.baseline).toBeNull();
        expect(m.baseline_reason).toBe(shortRead);
        expect(m.compared).not.toBeNull();
        expect(m.compared_reason).toBeNull();
      }
      // Control: read through its end, the baseline's rates are known, and the reason is the same.
      for (const name of proofRates) {
        const m = find(await two(40, 39, false), name);
        expect(m.baseline).not.toBeNull();
        expect(m.baseline_reason).toBeNull();
        expect(m.reason).toBe(noGraderMinimum);
      }
    });

    test("a baseline read short: each period keeps its own reason, and the spread names the first period read short", async () => {
      const answer = await two(39, 45);
      const baseline = answer.selections[0];
      expect(baseline?.points).toBe(39);
      expect(baseline?.points_reason).toContain(short);
      // The record readings are read through 02:30Z: the first two periods are covered, and the
      // last two are read short.
      expect(baseline?.periods.map((p) => p.points_reason)).toEqual([
        null,
        null,
        expect.stringContaining(short),
        expect.stringContaining(short),
      ]);
      const third = baseline?.periods[2];
      if (third === undefined) throw new Error("The baseline has no third period.");
      expect([Date.parse(third.from), Date.parse(third.to)]).toEqual([
        t0 + 2 * hour,
        t0 + 3 * hour,
      ]);
      for (const name of proofRates) {
        const m = find(answer, name);
        expect(m.verdict).toBe("not_verifiable");
        expect(m.reason).toBe(noGraderMinimum);
        expect(m.baseline).toBeNull();
        expect(m.baseline_reason).toContain(short);
        expect(m.baseline_reason).toContain(iso(t0 + 2.5 * hour));
        expect(m.compared).not.toBeNull();
        expect(m.compared_reason).toBeNull();
        expect(m.spread).toBeNull();
        for (const named of [third.from, third.to, short]) expect(m.spread_reason).toContain(named);
      }
    });

    test("a null cost whose model calls were read short keeps both reasons in the number, not in the rate's reason", async () => {
      const calls = "the model calls stopped early";
      const costAnswer = await readComparison(
        (_ref, from, to) => {
          const points = to - from === 4 * hour ? 40 : 10;
          const one = { ...item(from, to), proofs: graded(points, null) };
          if (from >= t0 + 8 * hour) return Promise.resolve(one);
          return Promise.resolve({
            ...one,
            cost: { usd: null, usd_unknown: "COST-NOT-IN-STORE" },
            sources: sources({ calls: source(t0 + 2.5 * hour, calls) }),
          });
        },
        {
          baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        }
      );
      const costReason = `The model calls are read only through ${iso(t0 + 2.5 * hour)}: ${calls}. COST-NOT-IN-STORE`;
      for (const name of ["points_per_dollar", "functions_per_dollar"]) {
        const dollar = find(costAnswer, name);
        expect([dollar.verdict, dollar.reason, dollar.baseline_reason]).toEqual([
          "not_verifiable",
          noGraderMinimum,
          costReason,
        ]);
      }
      for (const name of ["points_per_agent_hour", "functions_per_agent_hour"]) {
        expect(find(costAnswer, name)).toMatchObject({
          baseline_reason: null,
          reason: noGraderMinimum,
        });
      }
    });

    test("a known count, cost or agent time with a note from the item route is used, not read as a short read", async () => {
      // Every source covers the windows, and each number is known despite the note.
      const noted = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          return Promise.resolve({
            ...one,
            proofs: graded(one.proofs.points.added, "POINTS-NOTE"),
            cost: { ...one.cost, usd_unknown: "USD-NOTE" },
            total: { ...one.total, open_ms_unknown: "OPEN-NOTE" },
          });
        },
        beforeAfter,
        met
      );
      for (const name of [
        "points_per_agent_hour",
        "points_per_dollar",
        "part_share:work",
        "tool_share:bash",
      ]) {
        const m = find(noted, name);
        expect(m.baseline).not.toBeNull();
        expect([m.baseline_reason, m.compared_reason, m.reason]).toEqual([
          null,
          null,
          proofRates.includes(name) ? noGraderMinimum : noCalibration,
        ]);
      }
      // A note beside a known number is no reason of it, so `points_reason` and `usd_reason` stay
      // null. The API keeps the agent time's note in `open_ms_unknown`, as the item route gives it,
      // and `open_ms_reason` names only a short read.
      expect(
        noted.selections.map((s) => [
          s.points_reason,
          s.usd_reason,
          s.open_ms_unknown,
          s.open_ms_reason,
        ])
      ).toEqual([
        [null, null, "OPEN-NOTE", null],
        [null, null, "OPEN-NOTE", null],
      ]);
    });
  });

  describe("a short read of the model calls stays in the proof rates per dollar's own numbers", () => {
    // Two selections: the baseline runs from 00:00Z to 04:00Z and the compared selection from
    // 08:00Z to 12:00Z; the model calls of the selection that `short` names are read only through 2
    // hours after its start, so its third and fourth periods are read short too. A proof rate's
    // reason is the grader-count reason; the short read shows in the number, the spread, and no
    // rate per agent hour.
    const calls = "the model calls stopped early";
    const starts = { baseline: t0, compared: t0 + 8 * hour };

    test("whichever selection's calls are read short, the short read is in that selection's number and the spread", async () => {
      for (const short of ["baseline", "compared"] as const) {
        const answer = await readComparison(
          (_ref, from, to) => {
            const compared = from >= t0 + 8 * hour;
            const one = item(from, to);
            return Promise.resolve(
              compared === (short === "compared")
                ? { ...one, sources: sources({ calls: source(starts[short] + 2 * hour, calls) }) }
                : one
            );
          },
          {
            baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
            compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
            changeAt: null,
          }
        );
        const shortRead = `The model calls are read only through ${iso(starts[short] + 2 * hour)}: ${calls}.`;
        const from = new Date(starts[short] + 2 * hour).toISOString().replace(".000Z", "Z");
        const to = new Date(starts[short] + 3 * hour).toISOString().replace(".000Z", "Z");
        for (const name of ["points_per_dollar", "functions_per_dollar"]) {
          const m = find(answer, name);
          expect({
            verdict: m.verdict,
            baseline_reason: m.baseline_reason,
            compared_reason: m.compared_reason,
            spread_reason: m.spread_reason,
            reason: m.reason,
          }).toEqual({
            verdict: "not_verifiable",
            baseline_reason: short === "baseline" ? shortRead : null,
            compared_reason: short === "compared" ? shortRead : null,
            spread_reason: `The spread is unknown: the period from ${from} to ${to} has no value (${shortRead}).`,
            reason: noGraderMinimum,
          });
        }
        for (const name of ["points_per_agent_hour", "functions_per_agent_hour"]) {
          expect(find(answer, name)).toMatchObject({
            baseline_reason: null,
            compared_reason: null,
            spread_reason: null,
            reason: noGraderMinimum,
          });
        }
      }
    });
  });

  test("the rule describes held-out evidence and where each form reads the spread", async () => {
    const before = await readComparison(async (_ref, from, to) => item(from, to), beforeAfter);
    const two = await readComparison(async (_ref, from, to) => item(from, to), {
      ...beforeAfter,
      changeAt: null,
    });
    for (const { method } of [before, two]) {
      expect(method.periods).toBe(4);
      expect(method.rule).toContain("issue-assigned shares");
      expect(method.rule).toContain("5% false-alarm limit in every held-out experiment");
      expect(method.rule).toContain(
        "merged pull requests per agent hour is real when its absolute value exceeds the calibrated multiplier times the spread"
      );
      expect(method.rule).toContain("at least half of the doubled values");
      expect(method.rule).toContain("crosses the change");
    }
    expect(before.method.rule).toContain("four equal periods of the before selection");
    expect(two.method.rule).toContain("larger of the two within-selection ranges");
  });

  test("the item route's parts always hold the part work: a null work keeps the route's reason, in the whole and in a role", async () => {
    // API design, "The comparison": `work_ms` is `total.parts.work`, and a role's `work_ms` is its
    // `parts.work`; an unknown work is null with its reason in `parts_unknown`. A share whose own
    // input and divisor are both null names both reasons, its own input's first.
    // The type check holds the member: a time split without `work` is a type error.
    // @ts-expect-error: `work` is a member of every time split that the item route gives.
    const _withoutWork: ItemParts = { waiting: hour };
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const unknownWork: ItemParts = { ...one.total.parts, work: null };
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            parts: unknownWork,
            parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "WORK-NULL" }],
          },
          roles: one.roles.map((r) =>
            r.role === "reviewer"
              ? {
                  ...r,
                  parts: { work: null },
                  parts_unknown: [{ part: "work", reason: "ROLE-NULL" }],
                }
              : r
          ),
        });
      },
      beforeAfter,
      met
    );
    const [baseline] = answer.selections;
    expect([baseline.work_ms, baseline.work_ms_reason]).toEqual([null, "WORK-NULL"]);
    expect(baseline.roles.find((r) => r.role === "reviewer")).toEqual({
      role: "reviewer",
      work_ms: null,
      work_ms_reason: "ROLE-NULL",
    });
    expect(find(answer, "points_per_agent_hour").baseline_reason).toBe("WORK-NULL");
    expect(find(answer, "role_share:reviewer").baseline_reason).toBe("ROLE-NULL; WORK-NULL");
    expect(find(answer, "role_share:implementer").baseline_reason).toBe("WORK-NULL");
  });

  test("before and after, the smallest number is 20, and the answer gives the change time", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter
    );
    expect(answer.form).toBe("before_after");
    // The request's change time, 04:00Z.
    expect(answer.change_at).toBe("2026-12-27T04:00:00Z");
    // 20 / 32 h = 0.625 in both selections.
    expect(find(answer, "points_per_agent_hour").baseline).toBeCloseTo(0.625, 12);
    expect(find(answer, "points_per_agent_hour").reason).toBe(noGraderMinimum);
  });

  test("a change time at a minute is shown at that minute", async () => {
    // API design: `change_at` is an RFC 3339 time "at any minute"; the answer gives it.
    const answer = await readComparison((_ref, from, to) => Promise.resolve(item(from, to)), {
      baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
      compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
      changeAt: t0 + 6 * hour + 13 * 60_000,
    });
    expect([answer.form, answer.change_at]).toEqual(["before_after", "2026-12-27T06:13:00Z"]);
  });

  test("a role's share is its work over the whole work", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter,
      met
    );
    // implementer: 24 h of 32 h = 0.75 both; periods 5.8/7.8, 6/8, 6/8, 6.2/8.2 vary.
    const implementer = find(answer, "role_share:implementer");
    expect(implementer.baseline).toBeCloseTo(0.75, 12);
    expect(implementer.compared).toBeCloseTo(0.75, 12);
  });

  test("part and tool shares divide by the agent time open, and a null part is not verifiable", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter,
      met
    );
    // bash: 8 h of tool work of 40 h = 0.2, not the 16 h its calls were open (0.4).
    // Model work: 20 h of 40 h = 0.5.
    expect(find(answer, "tool_share:bash").baseline).toBeCloseTo(0.2, 12);
    expect(find(answer, "part_share:model_work").baseline).toBeCloseTo(0.5, 12);
    const buildWait = find(answer, "part_share:build_wait");
    expect(buildWait.verdict).toBe("not_verifiable");
    expect(buildWait.baseline).toBeNull();
    expect(buildWait.reason).toContain("No build wait facts yet.");
  });

  test("an incomplete tool list in a before period leaves the tool shares' spread unknown", async () => {
    const reason = "1 of 8 sessions has no hour row in the window.";
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        return Promise.resolve(
          from === t0 + hour && to === t0 + 2 * hour
            ? { ...one, total: { ...one.total, tools_unknown: reason } }
            : one
        );
      },
      beforeAfter,
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.spread_reason).toContain(reason);
      expect(m.reason).toBe(m.spread_reason);
    }
    expect(find(answer, "part_share:work").spread).toBeCloseTo(0.04, 12);
    // The answer shows that period's reason; the other periods' lists are complete.
    expect(answer.selections[0]?.periods.map((p) => p.tools_unknown)).toEqual([
      null,
      reason,
      null,
      null,
    ]);
  });

  describe("the tools of one period unknown", () => {
    // The period from 05:00Z to 06:00Z has one tool flag set: its tool list not complete
    // (`tools_unknown`), or its tool work unknown (`tools_work_unknown`, with each class's work_ms
    // null). That period is in the compared selection, from 04:00Z to 08:00Z.
    const flags = ["tools_unknown", "tools_work_unknown"] as const;
    const flagged =
      (flag: (typeof flags)[number], reason: string) =>
      (_ref: string, from: number, to: number) => {
        const one = item(from, to);
        if (from !== t0 + 5 * hour || to !== t0 + 6 * hour) return Promise.resolve(one);
        const total =
          flag === "tools_unknown"
            ? { ...one.total, tools_unknown: reason }
            : {
                ...one.total,
                tools: one.total.tools.map((t) => ({ ...t, work_ms: null })),
                tools_work_unknown: reason,
              };
        return Promise.resolve({ ...one, total });
      };
    const tools = ["tool_share:bash", "tool_share:edit"];

    test("before and after ignores an unknown after period in the tool-share spread", async () => {
      const plain = await readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to)),
        beforeAfter,
        met
      );
      for (const flag of flags) {
        const reason = `AFTER-PERIOD-${flag}`;
        const answer = await readComparison(flagged(flag, reason), beforeAfter, met);
        expect(answer.selections[1]?.periods[1]?.[flag]).toBe(reason);
        for (const name of tools) {
          const m = find(answer, name);
          expect(m).toEqual(find(plain, name));
          expect(JSON.stringify(m)).not.toContain(reason);
        }
        expect(find(answer, "tool_share:bash").spread).toBeCloseTo(0.02, 12);
        expect(find(answer, "tool_share:edit").spread).toBe(0);
      }
    });

    test("with two selections, an unknown period gives the tool shares' spread reason", async () => {
      const two = { ...beforeAfter, changeAt: null };
      for (const flag of flags) {
        const reason = `COMPARED-PERIOD-${flag}`;
        const answer = await readComparison(flagged(flag, reason), two, met);
        for (const name of tools) {
          const m = find(answer, name);
          expect(m.verdict).toBe("not_verifiable");
          expect([m.baseline_reason, m.compared_reason]).toEqual([null, null]);
          expect(m.spread_reason).toContain(reason);
          expect(m.reason).toBe(m.spread_reason);
        }
        expect(find(answer, "part_share:work").spread).toBeCloseTo(0.04, 12);
      }
    });
  });

  test("an unknown open time makes each part and tool share not verifiable", async () => {
    // With `met`, the hours minimum gives each time-split measure its reason first: the agent time
    // is unknown, with the item route's reason.
    const reason = "The open time of 2 sessions is unknown.";
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        return Promise.resolve({
          ...one,
          total: { ...one.total, open_ms: null, open_ms_unknown: reason },
        });
      },
      beforeAfter,
      met
    );
    const shares = answer.measures.filter((m) => /^(part|tool)_share:/.test(m.measure));
    // The 20 parts and the 2 tool classes.
    expect(shares).toHaveLength(22);
    for (const m of shares) {
      expect([m.baseline, m.compared, m.verdict]).toEqual([null, null, "not_verifiable"]);
      expect(m.reason).toBe(`The baseline selection's agent time is unknown: ${reason}`);
      // A part that is null too names its own reason first.
      expect(m.baseline_reason).toBe(
        m.measure === "part_share:build_wait" ? `No build wait facts yet. ${reason}` : reason
      );
    }
    // A role share divides by the work, which is known: the implementer's 24 h of 32 h.
    expect(find(answer, "role_share:implementer").baseline).toBeCloseTo(0.75, 12);
    expect(answer.selections[0]?.periods[0]?.open_ms).toBeNull();
    expect(answer.selections[0]?.periods[0]?.open_ms_unknown).toBe(reason);
  });

  test("model calls not read through a window's end make its cost measures not verifiable", async () => {
    const behind = source(t0 + 6 * hour, "the store's model calls are behind");
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources({ calls: behind }) })),
      beforeAfter
    );
    const perDollar = find(answer, "points_per_dollar");
    expect(perDollar.verdict).toBe("not_verifiable");
    expect(perDollar.compared).toBeNull();
    expect(perDollar.reason).toBe(noGraderMinimum);
    expect(perDollar.compared_reason).toContain("the store's model calls are behind");
    // The baseline's hours end at 04:00Z, before the calls' read at 06:00Z: 20 / $400 = 0.05.
    expect(perDollar.baseline).toBeCloseTo(20 / 400, 12);
    // The selection shows the item route's own number; its sources show the calls' age.
    expect(answer.selections[1]?.usd).toBe(400);
    expect(answer.selections[1]?.sources.calls).toEqual(behind);
    expect(find(answer, "points_per_agent_hour")).toMatchObject({
      compared: 0.625,
      compared_reason: null,
      reason: noGraderMinimum,
    });
  });

  test("session records never read make the time measures not verifiable", async () => {
    // With `met`, each selection's agent time, 40 h as read, meets the hours minimum (case 3), so
    // the session records never read decide each time measure at case 4, with their reason.
    const never = source(null, "the session records were never read");
    const answer = await readComparison(
      (_ref, from, to) =>
        Promise.resolve(item(from, to, { sources: sources({ sessions: never }) })),
      beforeAfter,
      met
    );
    for (const name of ["part_share:work", "tool_share:bash", "role_share:reviewer"]) {
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain("the session records were never read");
    }
    for (const name of ["points_per_agent_hour", "functions_per_agent_hour"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe(noGraderMinimum);
      expect(m.baseline_reason).toContain("the session records were never read");
      expect(m.compared_reason).toContain("the session records were never read");
    }
    expect(answer.selections[0]?.work_ms).toBeCloseTo(32 * hour, 3);
    expect(find(answer, "points_per_dollar")).toMatchObject({
      baseline: 0.05,
      baseline_reason: null,
      reason: noGraderMinimum,
    });
  });

  test("session records are checked at each window's end, not its start", async () => {
    // The session records were read through 06:00Z, inside the compared selection
    // (04:00Z to 08:00Z), so that selection's time measures are not verifiable; the baseline ends
    // at 04:00Z, before the read, and keeps its numbers.
    const answer = await readComparison(
      (_ref, from, to) =>
        Promise.resolve(
          item(from, to, {
            sources: sources({ sessions: source(t0 + 6 * hour, "SESSIONS-TO-06") }),
          })
        ),
      beforeAfter,
      met
    );
    for (const name of ["part_share:work", "tool_share:bash", "role_share:implementer"]) {
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain("SESSIONS-TO-06");
    }
    expect(find(answer, "points_per_agent_hour")).toMatchObject({
      verdict: "not_verifiable",
      baseline_reason: null,
      compared_reason: expect.stringContaining("SESSIONS-TO-06"),
      reason: noGraderMinimum,
    });
    // 20 / 32 h before.
    expect(find(answer, "points_per_agent_hour").baseline).toBeCloseTo(0.625, 12);
  });

  test("record readings not read through a window's end put the short read in each proof rate's number, and nowhere else", async () => {
    // Each selection holds 20 point theorems as read. The short read affects the proof rates alone.
    const behind = source(t0 + 6 * hour, "the record readings are behind");
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources({ record: behind }) })),
      beforeAfter,
      met
    );
    // The compared selection ends at 08:00Z, after the record's read at 06:00Z.
    for (const name of proofRates) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe(noGraderMinimum);
      expect(m.baseline_reason).toBeNull();
      expect(m.compared_reason).toContain(behind.observed_at as string);
      expect(m.compared_reason).toContain("the record readings are behind");
    }
    for (const [name, compared] of [
      ["part_share:work", 0.8],
      ["tool_share:bash", 0.2],
      ["role_share:implementer", 0.75],
    ] as const)
      expect(find(answer, name)).toMatchObject({
        compared,
        compared_reason: null,
        reason: noCalibration,
      });
    expect(answer.selections[1]?.points).toBe(20);
    expect(answer.selections[1]?.points_reason).toContain("the record readings are behind");
    expect(answer.selections[1]?.functions_reason).toContain("the record readings are behind");
  });

  test("a source read exactly at a window's end covers that window, and one read 1 ms before its end does not", async () => {
    // The compared selection ends at 08:00Z, and the model calls were read through 08:00Z.
    const answer = await readComparison(
      (_ref, from, to) =>
        Promise.resolve(item(from, to, { sources: sources({ calls: source(t0 + 8 * hour) }) })),
      beforeAfter
    );
    expect(find(answer, "points_per_dollar")).toMatchObject({
      compared: 0.05,
      compared_reason: null,
      reason: noGraderMinimum,
    });
    expect(answer.selections[1]?.usd_reason).toBeNull();
    // Read through 07:59:59.999Z, 1 ms before the compared selection's end: the compared whole and
    // its last period are read short, and the proof rate per dollar is not verifiable (case 4).
    const early = await readComparison(
      (_ref, from, to) =>
        Promise.resolve(item(from, to, { sources: sources({ calls: source(t0 + 8 * hour - 1) }) })),
      beforeAfter
    );
    const shortRead = "The model calls are read only through 2026-12-27T07:59:59.999Z.";
    const [, compared] = early.selections;
    expect([compared?.usd, compared?.usd_reason]).toEqual([400, shortRead]);
    expect(compared?.periods.map((p) => p.usd_reason)).toEqual([null, null, null, shortRead]);
    const dollar = find(early, "points_per_dollar");
    expect([dollar.verdict, dollar.compared_reason, dollar.reason]).toEqual([
      "not_verifiable",
      shortRead,
      noGraderMinimum,
    ]);
  });

  test("the grade facts read short change no number, reason or verdict, and the merge facts never read change only the merges' reasons and the merge rate", async () => {
    // API design, `sources`: `calls` gives the cost, `record` the grader's counts, `merges` the
    // merged pull requests, and `sessions` the agent time, the parts, the tools and the roles;
    // `grades` gives no number of the comparison. Each window shows its sources as read.
    const gradesLate = sources({ grades: source(t0 + hour, "GRADES-SHORT") });
    const unmerged = sources({ merges: source(null, "MERGES-NEVER") });
    const read = (given: ItemSources) =>
      readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to, { sources: given })),
        beforeAfter,
        met
      );
    const [grades, merges, all] = [
      await read(gradesLate),
      await read(unmerged),
      await read(sources()),
    ];
    const withoutSources = (answer: ComparisonAnswer) =>
      answer.selections.map(({ sources: _s, periods, ...s }) => ({
        ...s,
        periods: periods.map(({ sources: _p, ...p }) => p),
      }));
    expect(withoutSources(grades)).toEqual(withoutSources(all));
    expect(grades.measures).toEqual(all.measures);
    for (const w of windowsOf(grades)) expect(w.sources).toEqual(gradesLate);
    // Each window keeps its merges as read, with the merge facts' reason beside them, and every
    // other number and reason as with each source read through the window's end.
    const never = "The merge facts are never read: MERGES-NEVER.";
    const withoutMergeReasons = (answer: ComparisonAnswer) =>
      withoutSources(answer).map(({ merges_reason: _s, periods, ...s }) => ({
        ...s,
        periods: periods.map(({ merges_reason: _p, ...p }) => p),
      }));
    expect(withoutMergeReasons(merges)).toEqual(withoutMergeReasons(all));
    expect(windowsOf(merges).map((w) => [w.merges, w.merges_reason])).toEqual([
      [8, never],
      [1, never],
      [2, never],
      [2, never],
      [3, never],
      [8, never],
      [1, never],
      [2, never],
      [2, never],
      [3, never],
    ]);
    expect(windowsOf(all).map((w) => w.merges_reason)).toEqual(Array(10).fill(null));
    for (const w of windowsOf(merges)) expect(w.sources).toEqual(unmerged);
    // The merge rate reads the merges, so it has no value in any window, and its baseline's reason
    // decides its verdict. Every other measure is as with each source read through its window's end.
    const others = (answer: ComparisonAnswer) =>
      answer.measures.filter((m) => m.measure !== mergeRate);
    expect(others(merges)).toEqual(others(all));
    expect(find(merges, mergeRate)).toEqual({
      measure: mergeRate,
      baseline: null,
      baseline_reason: never,
      compared: null,
      compared_reason: never,
      difference: null,
      spread: null,
      spread_reason: `The spread is unknown: the period from 2026-12-27T00:00:00Z to 2026-12-27T01:00:00Z has no value (${never}).`,
      issue_difference: null,
      issue_threshold: null,
      spread_threshold: null,
      false_alarm_rate: null,
      false_alarm_rate_reason: "The false-alarm rate has not been measured.",
      detection_rate: null,
      detection_rate_reason: "The detection rate has not been measured.",
      unjudged_experiments: [],
      verdict: "not_verifiable",
      reason: never,
    });
    // The control: read through each window's end, the merge rate has its values.
    expect(find(all, mergeRate)).toMatchObject({
      baseline: 0.25,
      baseline_reason: null,
      compared: 0.25,
      compared_reason: null,
      spread_reason: null,
      reason: noCalibration,
    });
  });

  test("a source behind gives its reason before the item route's tool reasons, and keeps both", async () => {
    // In the before period from 01:00Z to 02:00Z, the session records were read only through
    // 01:30Z, and the item route says that its tool list, or its tool work, is not complete. For
    // the tool shares, as for each other number, the session records' reason comes first and the
    // route's reason follows it; the work share has only the short read.
    for (const tools of ["tools_unknown", "tools_work_unknown"] as const) {
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          if (from !== t0 + hour || to !== t0 + 2 * hour) return Promise.resolve(one);
          return Promise.resolve({
            ...one,
            total:
              tools === "tools_unknown"
                ? { ...one.total, tools_unknown: "ROUTE-TOOL-REASON" }
                : { ...one.total, tools_work_unknown: "ROUTE-TOOL-REASON" },
            sources: sources({ sessions: source(t0 + 1.5 * hour, "SESSIONS-BEHIND") }),
          });
        },
        beforeAfter,
        met
      );
      for (const name of ["tool_share:bash", "tool_share:edit"]) {
        const m = find(answer, name);
        expect(m.verdict).toBe("not_verifiable");
        expectBoth(m.spread_reason, "SESSIONS-BEHIND", "ROUTE-TOOL-REASON");
      }
      const work = find(answer, "part_share:work");
      expect(work.verdict).toBe("not_verifiable");
      expect(work.spread_reason).toContain("SESSIONS-BEHIND");
      expect(work.spread_reason).not.toContain("ROUTE-TOOL-REASON");
    }
  });

  test("agent time from session records read before the window's end meets the hours minimum as read, and the short read still blocks the measure", async () => {
    // The baseline's session records are read only through 03:00Z, before its end
    // at 04:00Z. Its 40 h of agent time open stays as read. Under a minimum of 50 h, the hours
    // decide at case 3; at a minimum of 40 h, the short read decides at case 4.
    const read = (smallest: number) =>
      readComparison(
        (_ref, from, to) =>
          Promise.resolve(
            from === t0 && to === t0 + 4 * hour
              ? item(from, to, {
                  sources: sources({ sessions: source(t0 + 3 * hour, "SESSIONS-BEHIND") }),
                })
              : item(from, to)
          ),
        beforeAfter,
        {
          ...design,
          smallestOpenHours: { before_after: { "part_share:work": smallest }, two_selections: {} },
        }
      );
    const under = await read(50);
    expect(under.selections[0]?.open_ms).toBe(40 * hour);
    const m = find(under, "part_share:work");
    expect(m.verdict).toBe("not_verifiable");
    expect(words(m.reason)).toEqual(expect.arrayContaining(["baseline", "40", "50"]));
    expect(m.reason).not.toContain("SESSIONS-BEHIND");
    expect(m.baseline_reason).toContain("SESSIONS-BEHIND");
    const at = find(await read(40), "part_share:work");
    expect(at.verdict).toBe("not_verifiable");
    expect(at.reason).toContain("SESSIONS-BEHIND");
  });

  test("a role whose work is null is not verifiable with its work's reason, never 0", async () => {
    // Each role's waiting is null too, with its own reason: the implementer lists it before its
    // work and the reviewer after, so only the reason of the part `work` is the reason of the
    // role's work, whichever comes first.
    const answer = await readComparison(
      (_ref, from, to) =>
        Promise.resolve({
          ...item(from, to),
          roles: [
            {
              role: "implementer",
              parts: { work: null, waiting: null },
              parts_unknown: [
                { part: "waiting", reason: "IMPLEMENTER-WAITING" },
                { part: "work", reason: "IMPLEMENTER-WORK" },
              ],
            },
            {
              role: "reviewer",
              parts: { work: null, waiting: null },
              parts_unknown: [
                { part: "work", reason: "REVIEWER-WORK" },
                { part: "waiting", reason: "REVIEWER-WAITING" },
              ],
            },
          ],
        }),
      beforeAfter,
      met
    );
    for (const role of ["implementer", "reviewer"]) {
      const share = find(answer, `role_share:${role}`);
      expect(share.verdict).toBe("not_verifiable");
      expect(share.baseline).toBeNull();
      const work = `${role.toUpperCase()}-WORK`;
      for (const why of [share.baseline_reason, share.compared_reason, share.reason]) {
        expect(why).toBe(work);
      }
    }
  });

  test("unknown grader counts carry the item route's reason into each proof rate's numbers", async () => {
    // The time shares' inputs are independent of the grader's counts.
    const reason = "no graded commit in the window";
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to, { proofs: graded(null, reason) })),
      beforeAfter,
      met
    );
    expect(answer.selections[0]?.points).toBeNull();
    expect(answer.selections[0]?.points_reason).toBe(reason);
    expect(answer.selections[0]?.functions).toBeNull();
    expect(answer.selections[0]?.functions_reason).toBe(reason);
    for (const name of proofRates) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe(noGraderMinimum);
      expect(m.baseline).toBeNull();
      expect(m.baseline_reason).toContain(reason);
      expect(m.compared_reason).toContain(reason);
    }
    expect(find(answer, "part_share:work")).toMatchObject({ baseline: 0.8, reason: noCalibration });
    expect(find(answer, "role_share:implementer")).toMatchObject({
      baseline: 0.75,
      reason: noCalibration,
    });
  });

  test("unknown tool work in a before period leaves the spread unknown and preserves the calls' open time", async () => {
    const reason = "session hours give no tool work by class";
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        if (from !== t0 + hour || to !== t0 + 2 * hour) return Promise.resolve(one);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            tools: one.total.tools.map((t) => ({ ...t, work_ms: null })),
            tools_work_unknown: reason,
          },
        });
      },
      beforeAfter,
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.spread_reason).toContain(reason);
      expect(m.reason).toBe(m.spread_reason);
    }
    expect(find(answer, "part_share:work").spread).toBeCloseTo(0.04, 12);
    const periods = answer.selections[0]?.periods ?? [];
    expect(periods.map((p) => p.tools_work_unknown)).toEqual([null, reason, null, null]);
    // 01:00Z is hour 1 (f = 0): bash calls were open 4 h with 10 starts, and edit calls 3 h with 4
    // starts. A null work_ms leaves `ms` and `starts` known and shown (API design, `tools`).
    expect(periods[1]?.tools.map((t) => [t.class, t.ms, t.work_ms, t.starts])).toEqual([
      ["bash", 4 * hour, null, 10],
      ["edit", 3 * hour, null, 4],
    ]);
  });

  test("a class whose tool work is null with no reason makes each tool share not verifiable, never 0", async () => {
    // The item route nulls every class's work_ms with tools_work_unknown; a lone
    // null with no reason leaves the classes' sum unknown, so no class share is shown as known.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            tools: one.total.tools.map((t) => (t.class === "edit" ? { ...t, work_ms: null } : t)),
          },
        });
      },
      beforeAfter,
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.baseline).toBeNull();
      // The reason names the class whose work is unknown.
      expect(words(m.reason)).toContain("edit");
    }
  });

  test("a tool item with no work_ms member is unknown, never 0", async () => {
    // An item answer whose class edit has no work_ms at all, and no tool reason.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const tools = one.total.tools.map((t) => {
          if (t.class !== "edit") return t;
          const { work_ms: _absent, ...rest } = t;
          return rest as ToolTime;
        });
        return Promise.resolve({ ...one, total: { ...one.total, tools } });
      },
      beforeAfter,
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.baseline).toBeNull();
      expect(words(m.baseline_reason)).toContain("edit");
    }
    // The answer shows the class's tool work as null, with a reason.
    for (const w of windowsOf(answer)) {
      expect(w.tools.find((t) => t.class === "edit")?.work_ms).toBeNull();
      expectReason(w.tools_work_unknown);
    }
  });

  test("a null agent time or tool work with no reason from the item route still carries a reason", async () => {
    // In the before period from 01:00Z to 02:00Z, open_ms is
    // null with no open_ms_unknown, and the class edit's work_ms is null with neither
    // tools_unknown nor tools_work_unknown.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        if (from !== t0 + hour || to !== t0 + 2 * hour) return Promise.resolve(one);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            open_ms: null,
            open_ms_unknown: null,
            tools: one.total.tools.map((t) => (t.class === "edit" ? { ...t, work_ms: null } : t)),
          },
        });
      },
      beforeAfter,
      met
    );
    const [first, second] = answer.selections[0]?.periods ?? [];
    expect(second?.open_ms).toBeNull();
    expectReason(second?.open_ms_unknown);
    expect(second?.tools.find((t) => t.class === "edit")?.work_ms).toBeNull();
    expect(second?.tools_unknown).toBeNull();
    expectReason(second?.tools_work_unknown);
    expect(words(second?.tools_work_unknown)).toContain("edit");
    // A period whose numbers are known has no reason beside them.
    expect([first?.open_ms_unknown, first?.tools_work_unknown]).toEqual([null, null]);
  });

  test("a window whose tool list is not complete shows tools_work_unknown as null when the item route leaves the member out", async () => {
    // API design, "The comparison": each selection and period has `tools_work_unknown`. An item
    // answer that sends `tools_unknown` and no `tools_work_unknown` member still gives the member,
    // null, in each window of the answer.
    const answer = await readComparison((_ref, from, to) => {
      const { tools_work_unknown: _left, ...total } = item(from, to).total;
      const listOnly = { ...total, tools_unknown: "LIST-UNKNOWN" } as ItemNumbers["total"];
      return Promise.resolve({ ...item(from, to), total: listOnly });
    }, beforeAfter);
    const shown = JSON.parse(JSON.stringify(answer)) as ComparisonAnswer;
    for (const s of shown.selections)
      for (const w of [s, ...s.periods]) {
        expect(w.tools_unknown).toBe("LIST-UNKNOWN");
        expect(Object.hasOwn(w, "tools_work_unknown")).toBe(true);
        expect(w.tools_work_unknown).toBeNull();
      }
  });

  describe("each selection and period gives a reason beside each null number, and none beside a known one", () => {
    const fields = [
      {
        field: "points",
        reasonField: "points_reason",
        unknown: (one: ItemNumbers, reason: string | null): ItemNumbers => ({
          ...one,
          proofs: graded(null, reason),
        }),
        noted: (one: ItemNumbers): ItemNumbers => ({
          ...one,
          proofs: graded(one.proofs.points.added, "a note beside a known count"),
        }),
      },
      {
        field: "work_ms",
        reasonField: "work_ms_reason",
        unknown: (one: ItemNumbers, reason: string | null): ItemNumbers => ({
          ...one,
          total: {
            ...one.total,
            parts: { ...one.total.parts, work: null },
            parts_unknown: [
              ...one.total.parts_unknown,
              ...(reason === null ? [] : [{ part: "work", reason }]),
            ],
          },
        }),
        noted: (one: ItemNumbers): ItemNumbers => ({
          ...one,
          total: {
            ...one.total,
            parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "a stale note" }],
          },
        }),
      },
      {
        field: "usd",
        reasonField: "usd_reason",
        unknown: (one: ItemNumbers, reason: string | null): ItemNumbers => ({
          ...one,
          cost: { usd: null, usd_unknown: reason },
        }),
        noted: (one: ItemNumbers): ItemNumbers => ({
          ...one,
          cost: { ...one.cost, usd_unknown: "a note beside a known cost" },
        }),
      },
      {
        field: "merges",
        reasonField: "merges_reason",
        unknown: (one: ItemNumbers, reason: string | null): ItemNumbers => ({
          ...one,
          merged_pulls: { merges: null, reason },
        }),
        noted: (one: ItemNumbers): ItemNumbers => ({
          ...one,
          merged_pulls: { ...one.merged_pulls, reason: "a note beside a known count" },
        }),
      },
    ] as const;

    for (const { field, reasonField, unknown, noted } of fields) {
      test(`${field}: a null number carries the item route's reason`, async () => {
        const reason = `the ${field} read failed`;
        const answer = await readComparison(
          (_ref, from, to) => Promise.resolve(unknown(item(from, to), reason)),
          beforeAfter
        );
        // 2 selections, each with its whole window and 4 periods.
        expect(windowsOf(answer)).toHaveLength(10);
        for (const w of windowsOf(answer)) {
          expect(w[field]).toBeNull();
          expect(w[reasonField]).toBe(reason);
        }
      });

      test(`${field}: a null number with no reason from the item route still carries one`, async () => {
        const answer = await readComparison(
          (_ref, from, to) => Promise.resolve(unknown(item(from, to), null)),
          beforeAfter
        );
        for (const w of windowsOf(answer)) {
          expect(w[field]).toBeNull();
          expectReason(w[reasonField]);
        }
      });

      test(`${field}: a known number has a null reason, even when the item route sends a note`, async () => {
        for (const read of [item, (from: number, to: number) => noted(item(from, to))]) {
          const answer = await readComparison(
            (_ref, from, to) => Promise.resolve(read(from, to)),
            beforeAfter
          );
          expect(windowsOf(answer)).toHaveLength(10);
          for (const w of windowsOf(answer)) {
            expect(typeof w[field]).toBe("number");
            expect(w[reasonField]).toBeNull();
          }
        }
      });
    }
  });

  test("a count, a cost, an agent time or a work that the item route leaves out is null with a reason, never shown as it came", async () => {
    // The API design: a number that is not known is null, with its reason beside it. Each window's
    // answer here leaves out the grader's counts, `cost.usd`, `total.open_ms` and the part `work`.
    const answer = await readComparison((_ref, from, to) => {
      const one = item(from, to);
      const { work: _work, ...parts } = one.total.parts;
      return Promise.resolve({
        ...one,
        proofs: { points: { reason: null }, functions: { reason: null } },
        cost: { usd_unknown: null },
        total: { ...one.total, open_ms: undefined, parts },
      } as unknown as ItemNumbers);
    }, beforeAfter);
    expect(windowsOf(answer)).toHaveLength(10);
    for (const w of windowsOf(answer)) {
      for (const n of [w.points, w.functions, w.usd, w.open_ms, w.work_ms]) expect(n).toBeNull();
      for (const reason of [
        w.points_reason,
        w.functions_reason,
        w.usd_reason,
        w.open_ms_unknown,
        w.work_ms_reason,
      ])
        expectReason(reason);
    }
    for (const name of [...proofRates, "part_share:waiting"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.baseline).toBeNull();
      expectReason(m.baseline_reason);
    }
  });

  describe("a number whose source was read only to a time before its window's end", () => {
    // The compared selection runs from 04:00Z to 08:00Z,
    // and one source was read through 06:00Z. Each number stays as read; the reason beside it
    // names the source and that time, and each measure that uses it is not verifiable with that
    // reason. The baseline ends at 04:00Z and the compared periods to 06:00Z are covered. The
    // same reason stands beside the agent time open, the parts and the tool list, which the
    // session records give.
    const at = t0 + 6 * hour;
    const cases = [
      {
        source: "record",
        names: "record",
        field: "points",
        reasonField: "points_reason",
        asRead: (one: ItemNumbers) => one.proofs.points.added,
        measures: ["points_per_agent_hour", "points_per_dollar"],
      },
      {
        source: "record",
        names: "record",
        field: "functions",
        reasonField: "functions_reason",
        asRead: (one: ItemNumbers) => one.proofs.functions.added,
        measures: ["functions_per_agent_hour", "functions_per_dollar"],
      },
      {
        source: "merges",
        names: "merge",
        field: "merges",
        reasonField: "merges_reason",
        asRead: (one: ItemNumbers) => one.merged_pulls.merges,
        measures: ["merged_pulls_per_agent_hour"],
      },
      {
        source: "calls",
        names: "model",
        field: "usd",
        reasonField: "usd_reason",
        asRead: (one: ItemNumbers) => one.cost.usd,
        measures: ["points_per_dollar", "functions_per_dollar"],
      },
      {
        source: "sessions",
        names: "session",
        field: "work_ms",
        reasonField: "work_ms_reason",
        asRead: (one: ItemNumbers) => one.total.parts.work ?? null,
        measures: [
          "points_per_agent_hour",
          "functions_per_agent_hour",
          "merged_pulls_per_agent_hour",
          "part_share:work",
          "tool_share:bash",
          "role_share:reviewer",
        ],
      },
      {
        source: "sessions",
        names: "session",
        field: "open_ms",
        reasonField: "open_ms_reason",
        asRead: (one: ItemNumbers) => one.total.open_ms,
        measures: ["part_share:work", "part_share:waiting", "tool_share:edit"],
      },
      {
        source: "sessions",
        names: "session",
        field: "parts",
        reasonField: "parts_reason",
        asRead: (one: ItemNumbers) => one.total.parts,
        measures: ["part_share:model_work", "part_share:waiting"],
      },
      {
        source: "sessions",
        names: "session",
        field: "tools",
        reasonField: "tools_reason",
        asRead: (one: ItemNumbers) => one.total.tools,
        measures: ["tool_share:bash", "tool_share:edit"],
      },
    ] as const;

    for (const c of cases) {
      test(`${c.source}, ${c.reasonField}: the number stays as read, with the source and its time beside it`, async () => {
        const why = `the ${c.source} are behind`;
        const behind = source(at, why);
        const answer = await readComparison(
          (_ref, from, to) =>
            Promise.resolve(item(from, to, { sources: sources({ [c.source]: behind }) })),
          beforeAfter,
          met
        );
        const [before, after] = answer.selections;
        if (before === undefined || after === undefined) throw new Error("two selections");
        for (const w of [before, ...before.periods, after.periods[0], after.periods[1]])
          expect(w?.[c.reasonField]).toBeNull();
        for (const w of [after, after.periods[2], after.periods[3]]) {
          if (w === undefined) throw new Error("a compared window");
          const one = item(Date.parse(w.from), Date.parse(w.to));
          expect(w[c.field]).toEqual(c.asRead(one));
          expect(words(w[c.reasonField])).toContain(c.names);
          expect(w[c.reasonField]).toContain(behind.observed_at as string);
          expect(w[c.reasonField]).toContain(why);
        }
        for (const name of c.measures) {
          const m = find(answer, name);
          expect(m.verdict).toBe("not_verifiable");
          expect(m.compared).toBeNull();
          expect(m.compared_reason).toContain(why);
          if (proofRates.includes(name)) expect(m.reason).toBe(noGraderMinimum);
          else expect(m.reason).toContain(why);
          expect(m.baseline_reason).toBeNull();
        }
      });
    }

    test("each short read changes the reasons only for numbers and measures that use its source", async () => {
      // The framework, "The verdict": the session records give the time, the model calls the cost,
      // and the experiment's record the grader's counts. The API design: a short read of the model
      // cost alone touches none of the agent time, the parts and the tools; each number stays as
      // read. The merge facts give the merged pull requests, and the grade facts give no number.
      const feeds = {
        record: {
          reasons: ["points_reason", "functions_reason"],
          roles: false,
          uses: (name: string) => proofRates.includes(name),
        },
        calls: {
          reasons: ["usd_reason"],
          roles: false,
          uses: (name: string) => name.endsWith("_per_dollar"),
        },
        sessions: {
          reasons: ["work_ms_reason", "open_ms_reason", "parts_reason", "tools_reason"],
          roles: true,
          uses: (name: string) => !name.endsWith("_per_dollar"),
        },
        merges: {
          reasons: ["merges_reason"],
          roles: false,
          uses: (name: string) => name === mergeRate,
        },
        grades: { reasons: [], roles: false, uses: (_name: string) => false },
      } as const;
      const read = (over: Partial<ItemSources>) =>
        readComparison(
          (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources(over) })),
          beforeAfter,
          met
        );
      const fresh = await read({});
      const reasonFields = [
        "points_reason",
        "functions_reason",
        "merges_reason",
        "work_ms_reason",
        "usd_reason",
        "open_ms_reason",
        "parts_reason",
        "tools_reason",
      ] as const;
      for (const [name, feed] of Object.entries(feeds)) {
        const answer = await read({ [name]: source(at, "BEHIND") });
        const windows = windowsOf(answer);
        const before = windowsOf(fresh);
        windows.forEach((w, i) => {
          const was = before[i] as WindowAnswer;
          // 04:00Z to 08:00Z and its last two periods end after 06:00Z.
          const short = Date.parse(w.to) > at;
          for (const field of reasonFields) {
            const fed = short && (feed.reasons as readonly string[]).includes(field);
            expect([name, w.to, field, w[field] !== was[field]]).toEqual([name, w.to, field, fed]);
          }
          expect(w.roles.map((r) => r.work_ms_reason !== null)).toEqual(
            w.roles.map(() => short && feed.roles)
          );
          const numbers = (x: WindowAnswer) => [
            x.points,
            x.functions,
            x.merges,
            x.work_ms,
            x.usd,
            x.open_ms,
            x.parts,
            x.tools,
          ];
          expect(numbers(w)).toEqual(numbers(was));
        });
        for (const m of answer.measures) {
          const same = find(fresh, m.measure);
          if (feed.uses(m.measure)) {
            // A missing baseline value takes precedence over a short read of the compared whole,
            // and a proof rate's reason is the grader-count reason.
            expect([name, m.measure, m.verdict]).toEqual([name, m.measure, "not_verifiable"]);
            expect(m.compared_reason).toContain("BEHIND");
            if (same.baseline_reason !== null || proofRates.includes(m.measure))
              expect(m.reason).toBe(same.reason);
            else expect(m.reason).toContain("BEHIND");
          } else expect([name, m]).toEqual([name, same]);
        }
      }
    });

    // A short read and a null number each keep their own reason. The reason of a
    // null agent time, a null part (the build wait) and an unknown tool list stays where the item
    // route puts it; the short-read reasons name only the source.
    for (const [name, behind] of [
      ["every source read through the window's end", null],
      ["the session records read only through 06:00Z", source(at, "the sessions are behind")],
    ] as const) {
      test(`a null agent time, a null part and an unknown tool list, with ${name}: each reason stays in its own member`, async () => {
        const answer = await readComparison((_ref, from, to) => {
          const one = item(
            from,
            to,
            behind === null ? {} : { sources: sources({ sessions: behind }) }
          );
          return Promise.resolve({
            ...one,
            total: {
              ...one.total,
              open_ms: null,
              open_ms_unknown: "OPEN-ROUTE",
              tools_unknown: "TOOLS-ROUTE",
            },
          });
        }, beforeAfter);
        const after = answer.selections[1];
        if (after === undefined) throw new Error("two selections");
        for (const w of [after, after.periods[2], after.periods[3]]) {
          if (w === undefined) throw new Error("a compared window");
          expect(w.open_ms).toBeNull();
          expect(w.open_ms_unknown).toBe("OPEN-ROUTE");
          expect(w.parts_unknown).toEqual([
            { part: "build_wait", reason: "No build wait facts yet." },
          ]);
          expect(w.tools_unknown).toBe("TOOLS-ROUTE");
          for (const reason of [w.open_ms_reason, w.parts_reason, w.tools_reason]) {
            if (behind === null) {
              expect(reason).toBeNull();
              continue;
            }
            expect(words(reason)).toContain("session");
            expect(reason).toContain(behind.observed_at as string);
            expect(reason).toContain("the sessions are behind");
            expect(reason).not.toContain("ROUTE");
            expect(reason).not.toContain("build wait");
          }
        }
      });
    }

    // The framework, "The verdict": for one number, the reason of a source that was not read
    // through the window's end comes before the reason that the item route gives, and no reason is
    // lost. Here the route gives the number null with its own reason in each compared window. Each
    // `*_reason` of a number holds both, the short read first; `open_ms_reason` and `parts_reason`
    // name only the short read, and the route's reason stays in `open_ms_unknown` and
    // `parts_unknown` (`own`). The verdict's reason holds both. The agent time is a divisor whose
    // numerators come from the same session records, so a share's compared value is unknown first
    // by its numerator's short read (`divisor`).
    const both: {
      number: string;
      source: string;
      route: (one: ItemNumbers) => ItemNumbers;
      shown: (w: WindowAnswer) => (string | null)[];
      own?: (w: WindowAnswer) => string | null | undefined;
      divisor?: true;
      measures: string[];
    }[] = [
      {
        number: "the grader's counts",
        source: "record",
        route: (one) => ({ ...one, proofs: graded(null, "ROUTE-REASON") }),
        shown: (w) => [w.points_reason, w.functions_reason],
        measures: [...proofRates],
      },
      {
        number: "the merged pull requests",
        source: "merges",
        route: (one) => ({ ...one, merged_pulls: { merges: null, reason: "ROUTE-REASON" } }),
        shown: (w) => [w.merges_reason],
        measures: [mergeRate],
      },
      {
        number: "the model cost",
        source: "calls",
        route: (one) => ({ ...one, cost: { usd: null, usd_unknown: "ROUTE-REASON" } }),
        shown: (w) => [w.usd_reason],
        measures: ["points_per_dollar"],
      },
      {
        number: "the agent time open",
        source: "sessions",
        route: (one) => ({
          ...one,
          total: { ...one.total, open_ms: null, open_ms_unknown: "ROUTE-REASON" },
        }),
        shown: (w) => [w.open_ms_reason],
        own: (w) => w.open_ms_unknown,
        divisor: true,
        measures: ["part_share:work", "tool_share:bash"],
      },
      {
        number: "the agent work",
        source: "sessions",
        route: (one) => ({
          ...one,
          total: {
            ...one.total,
            parts: { ...one.total.parts, work: null },
            parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "ROUTE-REASON" }],
          },
        }),
        shown: (w) => [w.work_ms_reason],
        measures: ["points_per_agent_hour", mergeRate, "part_share:work"],
      },
      {
        number: "a part",
        source: "sessions",
        route: (one) => ({
          ...one,
          total: {
            ...one.total,
            parts: { ...one.total.parts, waiting: null },
            parts_unknown: [
              ...one.total.parts_unknown,
              { part: "waiting", reason: "ROUTE-REASON" },
            ],
          },
        }),
        shown: (w) => [w.parts_reason],
        own: (w) => w.parts_unknown.find((u) => u.part === "waiting")?.reason,
        measures: ["part_share:waiting"],
      },
      {
        number: "a role's work",
        source: "sessions",
        route: (one) => ({
          ...one,
          roles: one.roles.map((r) =>
            r.role === "reviewer"
              ? {
                  ...r,
                  parts: { work: null },
                  parts_unknown: [{ part: "work", reason: "ROUTE-REASON" }],
                }
              : r
          ),
        }),
        shown: (w) => w.roles.filter((r) => r.role === "reviewer").map((r) => r.work_ms_reason),
        measures: ["role_share:reviewer"],
      },
    ];

    for (const c of both) {
      test(`${c.number}: the reason of a source read short comes before the item route's reason, and both are kept`, async () => {
        const why = `the ${c.source} are behind`;
        const answer = await readComparison(
          (_ref, from, to) => {
            const one = item(from, to, { sources: sources({ [c.source]: source(at, why) }) });
            return Promise.resolve(from >= t0 + 4 * hour ? c.route(one) : one);
          },
          beforeAfter,
          met
        );
        const after = answer.selections[1];
        if (after === undefined) throw new Error("two selections");
        for (const w of [after, after.periods[2], after.periods[3]]) {
          if (w === undefined) throw new Error("a compared window");
          const reasons = c.shown(w);
          expect(reasons.length).toBeGreaterThan(0);
          for (const reason of reasons) {
            if (c.own === undefined) expectBoth(reason, why, "ROUTE-REASON");
            else {
              expect(reason).toContain(why);
              expect(reason).not.toContain("ROUTE-REASON");
            }
          }
          if (c.own !== undefined) expect(c.own(w)).toBe("ROUTE-REASON");
        }
        for (const name of c.measures) {
          const m = find(answer, name);
          expect(m.verdict).toBe("not_verifiable");
          if (proofRates.includes(name)) expect(m.reason).toBe(noGraderMinimum);
          else expectBoth(m.reason, why, "ROUTE-REASON");
          if (c.divisor) expect(m.compared_reason).toContain(why);
          else expectBoth(m.compared_reason, why, "ROUTE-REASON");
        }
      });
    }

    test("a short read of the model calls alone affects only the cost and the proof rates per dollar", async () => {
      // API design, "The comparison": the agent time open,
      // the parts and the tool list come from the session records alone, so a short read of the
      // model calls touches none of them. Each window's numbers and reasons come from its own read.
      const behind = source(at, "the calls are behind");
      const read = (short: boolean) =>
        readComparison(
          (_ref, from, to) =>
            Promise.resolve(item(from, to, short ? { sources: sources({ calls: behind }) } : {})),
          beforeAfter,
          met
        );
      const fresh = await read(false);
      const short = await read(true);
      // The calls are read through 06:00Z: the compared whole and its last two periods are read
      // short, and no other window.
      const shortRead = `The model calls are read only through ${behind.observed_at}: the calls are behind.`;
      expect(short.selections.map((s) => [s, ...s.periods].map((w) => w.usd_reason))).toEqual([
        [null, null, null, null, null],
        [shortRead, null, null, shortRead, shortRead],
      ]);
      // The grader's counts come from the record, the merged pull requests from the merge facts,
      // and the agent time, the parts, the tools and each role's work from the session records: no
      // other reason of any window names the calls.
      for (const w of windowsOf(short)) {
        expect([
          w.points_reason,
          w.functions_reason,
          w.merges_reason,
          w.work_ms_reason,
          w.open_ms_reason,
          w.parts_reason,
          w.tools_reason,
        ]).toEqual([null, null, null, null, null, null, null]);
        expect(w.roles.map((r) => r.work_ms_reason)).toEqual([null, null]);
      }
      const perDollar = ["points_per_dollar", "functions_per_dollar"];
      for (const name of perDollar) {
        const m = find(short, name);
        expect(m.verdict).toBe("not_verifiable");
        expect([m.compared_reason, m.reason]).toEqual([shortRead, noGraderMinimum]);
      }
      expect(find(fresh, "points_per_dollar").compared).toBe(0.05);
      expect(find(fresh, "functions_per_dollar").compared).toBe(0.1);
      const others = fresh.measures.filter((m) => !perDollar.includes(m.measure));
      expect(find(fresh, "part_share:work").compared).toBe(0.8);
      expect(short.measures.filter((m) => !perDollar.includes(m.measure))).toEqual(others);
    });
  });

  describe("each number of a measure comes with its own reason", () => {
    test("a null part keeps the source's reason in each number and the verdict", async () => {
      const answer = await readComparison((_ref, from, to) => {
        const one = item(from, to);
        const points = (one.proofs.points.added ?? 0) - (to - from) / hour;
        return Promise.resolve({ ...one, proofs: graded(points, null) });
      }, beforeAfter);
      const m = find(answer, "part_share:build_wait");
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toBe("No build wait facts yet.");
      for (const reason of [m.baseline_reason, m.compared_reason, m.spread_reason])
        expect(reason).toContain("No build wait facts yet.");
      // The grader-count reason decides each proof rate; its numbers are known, so beside them is
      // no reason: 16 / 32 h = 0.5.
      const rate = find(answer, "points_per_agent_hour");
      expect(rate.verdict).toBe("not_verifiable");
      expect(rate.reason).toBe(noGraderMinimum);
      expect(rate.baseline).toBeCloseTo(0.5, 12);
      expect([rate.baseline_reason, rate.compared_reason, rate.spread_reason]).toEqual([
        null,
        null,
        null,
      ]);
    });

    test("a null baseline keeps its own reason when the change time decides", async () => {
      // The change is at 04:30Z, so the compared selection starts before it; the
      // baseline whole's agent time is null with the item route's reason.
      const why = "OPEN-REASON-A";
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          return Promise.resolve(
            from === t0 && to === t0 + 4 * hour
              ? { ...one, total: { ...one.total, open_ms: null, open_ms_unknown: why } }
              : one
          );
        },
        { ...beforeAfter, changeAt: t0 + 4.5 * hour }
      );
      const m = find(answer, "part_share:work");
      expect(m.reason).toContain("starts before the change");
      expect(m.baseline).toBeNull();
      expect(m.baseline_reason).toContain(why);
      expect(m.difference).toBeNull();
      // The selection shows its own agent time, and the reason beside it.
      expect(answer.selections[0]?.open_ms).toBeNull();
      expect(answer.selections[0]?.open_ms_unknown).toBe(why);
    });

    test("two null wholes each keep their own reason", async () => {
      // Both wholes' agent time is null, with different reasons.
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          if (to - from !== 4 * hour) return Promise.resolve(one);
          const why = from === t0 ? "OPEN-REASON-BASE" : "OPEN-REASON-COMPARED";
          return Promise.resolve({
            ...one,
            total: { ...one.total, open_ms: null, open_ms_unknown: why },
          });
        },
        beforeAfter,
        met
      );
      const m = find(answer, "part_share:work");
      expect(m.baseline_reason).toContain("OPEN-REASON-BASE");
      expect(m.compared_reason).toContain("OPEN-REASON-COMPARED");
      expect(m.difference).toBeNull();
      expect(answer.selections.map((s) => s.open_ms_unknown)).toEqual([
        "OPEN-REASON-BASE",
        "OPEN-REASON-COMPARED",
      ]);
    });
  });

  describe("the sources", () => {
    test("each selection and period passes on every source the item route sends, as sent", async () => {
      // The five sources of the item route's contract, and one more.
      const extra = {
        observed_at: iso(t0 + 50 * hour),
        version: "extra-1",
        published_at: iso(t0 + 49 * hour),
        reason: "not read here",
      };
      const answer = await readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to, { sources: { ...sources(), extra } })),
        beforeAfter
      );
      expect(find(answer, "points_per_agent_hour").baseline).toBe(0.625);
      expect(find(answer, "points_per_dollar").baseline).toBe(0.05);
      for (const w of windowsOf(answer)) expect(w.sources).toEqual({ ...sources(), extra });
    });

    test("a source with no time of reading that can be read is behind, with a reason that says so", async () => {
      // A time of reading that is missing, not a time, or a number.
      const broken = [
        { version: null, reason: null },
        { observed_at: "yesterday", version: null, reason: null },
        { observed_at: t0 + 48 * hour, version: null, reason: null },
      ] as unknown as ItemSource[];
      for (const record of broken) {
        const answer = await readComparison(
          (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources({ record }) })),
          beforeAfter
        );
        for (const name of proofRates) {
          const m = find(answer, name);
          expect(m.verdict).toBe("not_verifiable");
          expect(m.baseline).toBeNull();
          expect(m.reason).toBe(noGraderMinimum);
          // The reason names the record readings, and no time that is not one.
          expect(words(m.baseline_reason)).toContain("record");
          expect(m.baseline_reason).not.toMatch(/undefined|NaN|Invalid/);
        }
        expect(words(answer.selections[0]?.points_reason)).toContain("record");
        expect(words(answer.selections[0]?.functions_reason)).toContain("record");
      }
    });

    test("the answer, its method, each selection, period, measure, role, tool, null part and source have the members of the API design", async () => {
      // API design, "The comparison" and `sources`: each member list, as the answer's JSON gives it.
      const shown = JSON.parse(
        JSON.stringify(
          await readComparison((_ref, from, to) => Promise.resolve(item(from, to)), beforeAfter)
        )
      ) as ComparisonAnswer;
      const keys = (o: object) => Object.keys(o).sort();
      const window = [
        "from",
        "to",
        "points",
        "points_reason",
        "functions",
        "functions_reason",
        "merges",
        "merges_reason",
        "work_ms",
        "work_ms_reason",
        "usd",
        "usd_reason",
        "open_ms",
        "open_ms_unknown",
        "open_ms_reason",
        "parts",
        "parts_unknown",
        "parts_reason",
        "parts_may_include",
        "tools",
        "tools_unknown",
        "tools_work_unknown",
        "tools_reason",
        "roles",
        "sources",
      ];
      expect(keys(shown)).toEqual(["change_at", "form", "measures", "method", "selections"]);
      expect(keys(shown.method)).toEqual(["margin", "periods", "rule", "smallest_open_hours"]);
      expect(shown.selections).toHaveLength(2);
      for (const s of shown.selections) {
        expect(keys(s)).toEqual([...window, "experiment", "periods"].sort());
        expect(s.periods).toHaveLength(4);
        for (const p of s.periods) expect(keys(p)).toEqual([...window].sort());
      }
      for (const w of windowsOf(shown)) {
        // Each window of the fixture lists 2 roles, 2 tool classes and 1 null part, and its parts
        // are the 20 of the API design.
        expect([w.roles.length, w.tools.length, w.parts_unknown.length]).toEqual([2, 2, 1]);
        expect(keys(w.parts)).toEqual([...apiParts].sort());
        for (const r of w.roles) expect(keys(r)).toEqual(["role", "work_ms", "work_ms_reason"]);
        for (const t of w.tools) expect(keys(t)).toEqual(["class", "ms", "starts", "work_ms"]);
        for (const u of w.parts_unknown) expect(keys(u)).toEqual(["part", "reason"]);
        expect(keys(w.sources)).toEqual(["calls", "grades", "merges", "record", "sessions"]);
        for (const s of Object.values(w.sources))
          expect(keys(s)).toEqual(["observed_at", "published_at", "reason", "version"]);
      }
      // 4 proof rates, the merge rate, and the shares of the 20 parts, the 2 tool classes and the 2
      // roles.
      expect(shown.measures).toHaveLength(29);
      for (const m of shown.measures)
        expect(keys(m)).toEqual([
          "baseline",
          "baseline_reason",
          "compared",
          "compared_reason",
          "detection_rate",
          "detection_rate_reason",
          "difference",
          "false_alarm_rate",
          "false_alarm_rate_reason",
          "issue_difference",
          "issue_threshold",
          "measure",
          "reason",
          "spread",
          "spread_reason",
          "spread_threshold",
          "unjudged_experiments",
          "verdict",
        ]);
    });

    test("a source's time of reading decides whether it covers a window, not its newest publication", async () => {
      // Each window's sources are read at the window's end exactly, with the newest publication an
      // hour before it. Each source covers its window, so no number has a reason.
      const atEnd = (to: number): ItemSource => ({
        observed_at: iso(to),
        version: "v-1",
        published_at: iso(to - hour),
        reason: "the store is late",
      });
      const answer = await readComparison(
        (_ref, from, to) =>
          Promise.resolve(
            item(from, to, {
              sources: sources({
                sessions: atEnd(to),
                calls: atEnd(to),
                merges: atEnd(to),
                record: atEnd(to),
              }),
            })
          ),
        beforeAfter
      );
      for (const w of windowsOf(answer))
        expect([
          w.points_reason,
          w.functions_reason,
          w.merges_reason,
          w.work_ms_reason,
          w.usd_reason,
          w.open_ms_reason,
          w.parts_reason,
          w.tools_reason,
        ]).toEqual([null, null, null, null, null, null, null, null]);
      expect(find(answer, "points_per_agent_hour").baseline).toBe(0.625);
      expect(find(answer, "points_per_dollar").baseline).toBe(0.05);
      expect(find(answer, "functions_per_agent_hour").baseline).toBe(1.25);
      expect(find(answer, mergeRate).baseline).toBe(0.25);
    });

    describe("a source read short gives its reason in the framework's words, with its note after a colon", () => {
      // Framework, "The verdict": `The <source> are read only through <time>.`, `The <source> are
      // never read.`, `The <source> come with no time of reading.` and `The <source> come with a
      // time of reading that is not a time, <the value in JSON>.`, "with the source's note after a
      // colon when the source gives one". A note that is empty or holds only spaces is no note.
      const through = iso(t0 + 6 * hour);
      // RFC 3339 does not allow the missing or misplaced date and time fields below, the offsets
      // out of range or missing their colon, or the spaces and line break around the times.
      const notTimes = [
        "2026-12-27",
        "2026-12-27T12:00:00",
        "2026-12-27 12:00:00Z",
        "2026-12-27T24:00:00Z",
        "2026-02-29T12:00:00Z",
        "2100-02-29T12:00:00Z",
        "2026-02-30T12:00:00Z",
        "2026-12-31T23:59:60Z",
        "2026-13-01T00:00:00Z",
        "2026-12-27T12:00:00+24:00",
        "2026-12-27T12:00:00+05:60",
        "2026-12-27T12:00:00+0530",
        " 2026-12-27T12:00:00Z",
        "2026-12-27T12:00:00Z\n",
      ];
      // Each a valid RFC 3339 time before the compared whole's end, 2026-12-27T08:00:00Z, shown as
      // sent: 1 ms before it with an offset, lowercase letters, the offset -00:00, a fraction past
      // the millisecond, and a leap day.
      const shortTimes = [
        "2026-12-27T08:59:59.999+01:00",
        "2026-12-27t07:00:00z",
        "2026-12-27T07:00:00-00:00",
        "2026-12-27T07:59:59.9999999Z",
        "2000-02-29T00:00:00Z",
      ];
      const forms: [object, string][] = [
        [{ observed_at: through }, `are read only through ${through}`],
        [{ observed_at: null }, "are never read"],
        [{}, "come with no time of reading"],
        [
          { observed_at: "yesterday" },
          'come with a time of reading that is not a time, "yesterday"',
        ],
        [
          { observed_at: t0 + 48 * hour },
          `come with a time of reading that is not a time, ${t0 + 48 * hour}`,
        ],
      ];
      for (const text of notTimes)
        forms.push([
          { observed_at: text },
          `come with a time of reading that is not a time, ${JSON.stringify(text)}`,
        ]);
      for (const text of shortTimes)
        forms.push([{ observed_at: text }, `are read only through ${text}`]);
      const feeds = [
        ["sessions", "session records", (w: WindowAnswer) => w.open_ms_reason],
        ["calls", "model calls", (w: WindowAnswer) => w.usd_reason],
        ["merges", "merge facts", (w: WindowAnswer) => w.merges_reason],
        ["record", "record readings", (w: WindowAnswer) => w.points_reason],
      ] as const;
      for (const [form, state] of forms)
        test(`the form "${state}"`, async () => {
          for (const [name, what, shownReason] of feeds)
            for (const note of [null, "the facts are late", "", "  ", 5, { text: "x" }, true]) {
              const sent = {
                version: null,
                published_at: null,
                ...form,
                reason: note,
              } as unknown as ItemSource;
              const answer = await readComparison(
                (_ref, from, to) =>
                  Promise.resolve(item(from, to, { sources: sources({ [name]: sent }) })),
                beforeAfter
              );
              // The compared whole, 04:00Z to 08:00Z, is short in each form.
              // The framework, "The verdict": a note that is empty, of spaces only or not a text is no note.
              const said = note === "the facts are late" ? `: ${note}` : "";
              expect(shownReason(answer.selections[1])).toBe(`The ${what} ${state}${said}.`);
            }
        });
    });

    describe("a time of reading is an RFC 3339 time, read strictly", () => {
      // Before and after at 2026-02-27T04:00Z, and two selections over the same windows. Each hour
      // holds 10 h of agent time open, all of it work, and $10 of model cost; the grader counts 9,
      // 10, 10 and 11 point theorems over the baseline's hours, and 20 over each of the compared
      // selection's. Each point rate is 1 before and 2 after; its spread is 0.2 (0.9 to 1.1 over
      // the baseline's periods, and 0 over the compared selection's) and its difference is 1.
      const start = Date.parse("2026-02-27T00:00:00Z");
      const beforeAfterAt = {
        baseline: { ref: "x", from: start, to: start + 4 * hour },
        compared: { ref: "x", from: start + 4 * hour, to: start + 8 * hour },
        changeAt: start + 4 * hour,
      };
      const forms = [beforeAfterAt, { ...beforeAfterAt, changeAt: null }];
      const rates = ["points_per_agent_hour", "points_per_dollar"];
      const readAt = (observed_at: string): ItemSource => ({
        observed_at,
        version: null,
        published_at: null,
        reason: null,
      });
      /** The item route for the windows here, with `over` as its sources, fresh where not given. */
      const witness =
        (over: Partial<ItemSources>, baselinePoints = [9, 10, 10, 11]): ReadItem =>
        (_ref, from, to) => {
          const one = item(from, to);
          let points = 0;
          for (let at = from; at < to; at += hour) {
            const h = Math.round((at - start) / hour);
            points += h < 4 ? (baselinePoints[h] ?? Number.NaN) : 20;
          }
          return Promise.resolve({
            ...one,
            proofs: graded(points, null),
            total: { ...one.total, parts: { ...one.total.parts, work: 10 * (to - from) } },
            cost: { usd: (10 * (to - from)) / hour, usd_unknown: null },
            sources: sources(over),
          });
        };
      const impossible = "2026-02-30T12:00:00Z";

      test("record readings read at 2026-03-02T12:00Z cover the windows and give both point rates", async () => {
        // The control: the time a forgiving parser makes of 30 February 2026.
        for (const request of forms) {
          const answer = await readComparison(
            witness({ record: readAt("2026-03-02T12:00:00Z") }),
            request
          );
          for (const name of rates)
            expect(find(answer, name)).toMatchObject({
              baseline: 1,
              compared: 2,
              difference: 1,
              spread: 0.2,
              verdict: "not_verifiable",
              reason: noGraderMinimum,
            });
        }
      });

      test("record readings read on 30 February 2026 have no time of reading, and each proof rate's numbers give that reason, in both forms", async () => {
        const said = `The record readings come with a time of reading that is not a time, "${impossible}".`;
        for (const request of forms) {
          const answer = await readComparison(witness({ record: readAt(impossible) }), request);
          for (const name of proofRates)
            expect([name, find(answer, name)]).toMatchObject([
              name,
              {
                baseline: null,
                baseline_reason: said,
                compared: null,
                compared_reason: said,
                verdict: "not_verifiable",
                reason: noGraderMinimum,
              },
            ]);
          for (const w of windowsOf(answer)) {
            expect(w.points_reason).toBe(said);
            expect(w.functions_reason).toBe(said);
          }
        }
      });

      test("an impossible date in one source makes only the numbers from that source unknown", async () => {
        // The session records give the agent time and the work; the model calls the cost; the
        // merge facts the merged pull requests; the record the grader's counts. Each time-split
        // measure has a minimum the windows meet.
        const cases = [
          ["sessions", "session records", ["points_per_agent_hour", mergeRate, "part_share:work"]],
          ["calls", "model calls", ["points_per_dollar"]],
          ["merges", "merge facts", [mergeRate]],
          ["record", "record readings", ["points_per_agent_hour", "points_per_dollar"]],
        ] as const;
        for (const [name, what, dependents] of cases) {
          const said = `The ${what} come with a time of reading that is not a time, "${impossible}".`;
          const answer = await readComparison(
            witness({ [name]: readAt(impossible) }),
            beforeAfterAt,
            met
          );
          for (const measure of [
            "points_per_agent_hour",
            "points_per_dollar",
            mergeRate,
            "part_share:work",
          ]) {
            const m = find(answer, measure);
            const affected = (dependents as readonly string[]).includes(measure);
            expect([name, measure, m.baseline_reason, m.compared_reason]).toEqual([
              name,
              measure,
              affected ? said : null,
              affected ? said : null,
            ]);
          }
        }
      });

      test("a valid time of reading at or after a window's end covers it, in each RFC 3339 form", async () => {
        // The compared whole ends at 2026-02-27T08:00:00Z. These include that instant with offsets
        // in both directions, including -05:30, a fraction after the end, and a leap day.
        for (const at of [
          "2026-02-27T08:00:00Z",
          "2026-02-27t08:00:00z",
          "2026-02-27T08:00:00-00:00",
          "2026-02-27T09:00:00+01:00",
          "2026-02-27T02:00:00-06:00",
          "2026-02-27T02:30:00-05:30",
          "2026-02-27T08:00:00.000000001Z",
          "2028-02-29T00:00:00Z",
        ])
          for (const name of ["sessions", "calls", "record"] as const) {
            const answer = await readComparison(witness({ [name]: readAt(at) }), beforeAfterAt);
            for (const w of windowsOf(answer))
              expect([at, name, w.open_ms_reason, w.usd_reason, w.points_reason]).toEqual([
                at,
                name,
                null,
                null,
                null,
              ]);
            for (const rate of rates)
              expect([at, name, find(answer, rate).compared]).toEqual([at, name, 2]);
          }
      });

      test("a valid time of reading before a window's end is a short read that keeps the time as sent", async () => {
        // 1 ms before the compared whole's end with an offset, and a fraction short of it by less
        // than a millisecond.
        for (const at of [
          "2026-02-27T08:59:59.999+01:00",
          "2026-02-27T13:29:59.999+05:30",
          "2026-02-27T07:59:59.9999999Z",
        ]) {
          const answer = await readComparison(witness({ record: readAt(at) }), beforeAfterAt);
          expect([at, answer.selections[1]?.points_reason]).toEqual([
            at,
            `The record readings are read only through ${at}.`,
          ]);
          // The baseline ends at 04:00Z, before each time here.
          expect([at, answer.selections[0]?.points_reason]).toEqual([at, null]);
        }
      });

      test("a time of reading inside a millisecond is compared exactly with a period end inside a millisecond", async () => {
        // Two selections of 1 ms from 2026-01-01T19:09:00Z: the baseline's first period ends at
        // 19:09:00.00025Z, and its second at 19:09:00.0005Z.
        const request = {
          baseline: { ref: "x", from: 1767294540000, to: 1767294540001 },
          compared: { ref: "x", from: 1767294540001, to: 1767294540002 },
          changeAt: null,
        };
        for (const [at, covers] of [
          ["2026-01-01T19:09:00.00025Z", true],
          ["2026-01-01T19:09:00.000250Z", true],
          ["2026-01-01T19:09:00.000250001Z", true],
          ["2026-01-01T19:09:00.0002Z", false],
          ["2026-01-01T19:09:00.000249999Z", false],
        ] as const) {
          const answer = await readComparison(
            (_ref, from, to) =>
              Promise.resolve(item(from, to, { sources: sources({ sessions: readAt(at) }) })),
            request
          );
          const short = `The session records are read only through ${at}.`;
          const periods = answer.selections[0]?.periods ?? [];
          expect([at, periods[0]?.open_ms_reason, periods[1]?.open_ms_reason]).toEqual([
            at,
            covers ? null : short,
            short,
          ]);
        }
      });

      test("a time of reading finer than a nanosecond is not a time, as the routes' parser reads it", async () => {
        // Each is after the compared whole's end, 2026-02-27T08:00:00Z, so only its tenth fraction
        // digit, which the routes refuse, keeps it from covering the windows.
        for (const at of ["2026-02-27T08:00:00.0000000001Z", "2026-02-27T09:00:00.1234567891Z"]) {
          const answer = await readComparison(witness({ record: readAt(at) }), beforeAfterAt);
          const said = `The record readings come with a time of reading that is not a time, "${at}".`;
          expect([at, answer.selections[1]?.points_reason]).toEqual([at, said]);
        }
      });
    });

    test("the record readings and the model calls both read short: each number keeps its own short read, and each proof rate per dollar names both", async () => {
      const at = t0 + 6 * hour;
      const answer = await readComparison(
        (_ref, from, to) =>
          Promise.resolve(
            item(from, to, {
              sources: sources({
                record: source(at, "RECORD-LATE"),
                calls: source(at, "CALLS-LATE"),
              }),
            })
          ),
        beforeAfter
      );
      const record = `The record readings are read only through ${iso(at)}: RECORD-LATE.`;
      const calls = `The model calls are read only through ${iso(at)}: CALLS-LATE.`;
      const compared = answer.selections[1];
      expect([compared.points_reason, compared.functions_reason, compared.usd_reason]).toEqual([
        record,
        record,
        calls,
      ]);
      // The measure divides the grader's count by the cost: the count's reason first.
      for (const name of ["points_per_dollar", "functions_per_dollar"])
        expect(find(answer, name)).toMatchObject({
          compared: null,
          compared_reason: `${record} ${calls}`,
          verdict: "not_verifiable",
          reason: noGraderMinimum,
        });
      for (const name of ["points_per_agent_hour", "functions_per_agent_hour"])
        expect(find(answer, name)).toMatchObject({
          compared: null,
          compared_reason: record,
        });
    });
  });

  describe("a number of the item route that is not finite is shown as null, with a reason that names it", () => {
    // JSON has no form for such a number (it would read as null with no reason), so the answer shows
    // null, and the reason names what the route gave and the number. Each is in the compared whole
    // (04:00Z to 08:00Z) only; with `met`, each measure that it feeds is not verifiable.
    interface Kind {
      kind: string;
      set: (one: ItemNumbers, n: number) => ItemNumbers;
      shown: (w: WindowAnswer) => [unknown, string | null | undefined];
      names: string[];
      measures: string[];
      /** Gives the number the route's reason "ROUTE-NOTE"; null where the route has no reason of its own for it. */
      note: ((one: ItemNumbers) => ItemNumbers) | null;
    }
    const roleOf = (w: WindowAnswer) => w.roles.find((r) => r.role === "implementer");
    const kinds: Kind[] = [
      {
        kind: "the grader's point theorems",
        set: (one, n) => ({ ...one, proofs: graded(n, null) }),
        shown: (w) => [w.points, w.points_reason],
        names: ["point", "theorems"],
        measures: ["points_per_agent_hour", "points_per_dollar"],
        note: (one) => ({ ...one, proofs: graded(one.proofs.points.added, "ROUTE-NOTE") }),
      },
      {
        kind: "the model cost",
        set: (one, n) => ({ ...one, cost: { usd: n, usd_unknown: null } }),
        shown: (w) => [w.usd, w.usd_reason],
        names: ["model", "cost"],
        measures: ["points_per_dollar"],
        note: (one) => ({ ...one, cost: { ...one.cost, usd_unknown: "ROUTE-NOTE" } }),
      },
      {
        kind: "the agent time",
        set: (one, n) => ({ ...one, total: { ...one.total, open_ms: n } }),
        shown: (w) => [w.open_ms, w.open_ms_unknown],
        names: ["agent", "time"],
        measures: ["part_share:waiting", "tool_share:bash"],
        note: (one) => ({ ...one, total: { ...one.total, open_ms_unknown: "ROUTE-NOTE" } }),
      },
      {
        kind: "a part",
        set: (one, n) => ({
          ...one,
          total: { ...one.total, parts: { ...one.total.parts, waiting: n } },
        }),
        shown: (w) => [
          w.parts.waiting,
          w.parts_unknown.find((u) => u.part === "waiting")?.reason ?? null,
        ],
        names: ["part", "waiting"],
        measures: ["part_share:waiting"],
        note: (one) => ({
          ...one,
          total: {
            ...one.total,
            parts_unknown: [...one.total.parts_unknown, { part: "waiting", reason: "ROUTE-NOTE" }],
          },
        }),
      },
      {
        kind: "the work",
        set: (one, n) => ({
          ...one,
          total: { ...one.total, parts: { ...one.total.parts, work: n } },
        }),
        shown: (w) => [w.work_ms, w.work_ms_reason],
        names: ["agent", "work"],
        measures: ["part_share:work", "points_per_agent_hour", "role_share:implementer"],
        note: (one) => ({
          ...one,
          total: {
            ...one.total,
            parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "ROUTE-NOTE" }],
          },
        }),
      },
      {
        kind: "a class's tool work",
        set: (one, n) => ({
          ...one,
          total: {
            ...one.total,
            tools: one.total.tools.map((t) => (t.class === "bash" ? { ...t, work_ms: n } : t)),
          },
        }),
        shown: (w) => [w.tools.find((t) => t.class === "bash")?.work_ms, w.tools_work_unknown],
        names: ["tool", "work", "bash"],
        measures: ["tool_share:bash", "tool_share:edit"],
        // API design: a tool item has no reason of its own.
        note: null,
      },
      {
        kind: "a class's tool ms",
        set: (one, n) => ({
          ...one,
          total: {
            ...one.total,
            tools: one.total.tools.map((t) => (t.class === "bash" ? { ...t, ms: n } : t)),
          },
        }),
        shown: (w) => [w.tools.find((t) => t.class === "bash")?.ms, w.tools_unknown],
        names: ["tool", "ms", "bash"],
        measures: ["tool_share:bash", "tool_share:edit"],
        note: null,
      },
      {
        kind: "a class's tool starts",
        set: (one, n) => ({
          ...one,
          total: {
            ...one.total,
            tools: one.total.tools.map((t) => (t.class === "bash" ? { ...t, starts: n } : t)),
          },
        }),
        shown: (w) => [w.tools.find((t) => t.class === "bash")?.starts, w.tools_unknown],
        names: ["tool", "starts", "bash"],
        measures: ["tool_share:bash", "tool_share:edit"],
        note: null,
      },
      {
        kind: "a role's work",
        set: (one, n) => ({
          ...one,
          roles: one.roles.map((r) =>
            r.role === "implementer" ? { ...r, parts: { work: n } } : r
          ),
        }),
        shown: (w) => [roleOf(w)?.work_ms, roleOf(w)?.work_ms_reason],
        names: ["role", "implementer"],
        measures: ["role_share:implementer"],
        note: (one) => ({
          ...one,
          roles: one.roles.map((r) =>
            r.role === "implementer"
              ? { ...r, parts_unknown: [{ part: "work", reason: "ROUTE-NOTE" }] }
              : r
          ),
        }),
      },
    ];
    for (const k of kinds)
      test(k.kind, async () => {
        for (const n of [Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY, Number.NaN]) {
          const answer = await readComparison(
            (_ref, from, to) => {
              const one = item(from, to);
              const comparedWhole = from === t0 + 4 * hour && to === t0 + 8 * hour;
              return Promise.resolve(comparedWhole ? k.set(one, n) : one);
            },
            beforeAfter,
            met
          );
          const [value, reason] = k.shown(answer.selections[1]);
          expect(value).toBeNull();
          for (const word of [...k.names, String(n)]) expect(words(reason)).toContain(word);
          expect(reason).toContain("not a finite number");
          for (const name of k.measures)
            expect(find(answer, name)).toMatchObject({
              compared: null,
              compared_reason: reason,
              verdict: "not_verifiable",
            });
          // The baseline whole's number is known, with no reason.
          const [known, none] = k.shown(answer.selections[0]);
          expect([typeof known, none]).toEqual(["number", null]);
        }
      });
    for (const k of kinds)
      test(`${k.kind}, given as a text, as true or as an object`, async () => {
        // The framework, "The verdict": a number that the route gives as anything other than a
        // finite number is unknown, and its reason names the number and the value as given.
        for (const [n, given] of [
          ["12", '"12"'],
          [true, "true"],
          [{ text: "x" }, '{"text":"x"}'],
        ] as const) {
          const answer = await readComparison(
            (_ref, from, to) => {
              const one = item(from, to);
              const comparedWhole = from === t0 + 4 * hour && to === t0 + 8 * hour;
              return Promise.resolve(comparedWhole ? k.set(one, n as unknown as number) : one);
            },
            beforeAfter,
            met
          );
          const [value, reason] = k.shown(answer.selections[1]);
          expect(value).toBeNull();
          for (const word of k.names) expect(words(reason)).toContain(word);
          expect(reason).toContain(` as ${given},`);
          expect(reason).toContain("not a finite number");
          for (const name of k.measures)
            expect(find(answer, name)).toMatchObject({
              compared: null,
              compared_reason: reason,
              verdict: "not_verifiable",
            });
        }
      });
    for (const k of kinds) {
      const note = k.note;
      if (note !== null)
        test(`${k.kind}, beside a reason of the route`, async () => {
          // The framework, "The verdict": the reason names the number and the value as given and
          // says that it is not a finite number; the route's reason is neither used nor added.
          for (const [n, given] of [
            [Number.POSITIVE_INFINITY, "Infinity"],
            ["12", '"12"'],
          ] as const) {
            const answer = await readComparison(
              (_ref, from, to) => {
                const one = item(from, to);
                const comparedWhole = from === t0 + 4 * hour && to === t0 + 8 * hour;
                return Promise.resolve(
                  comparedWhole ? note(k.set(one, n as unknown as number)) : one
                );
              },
              beforeAfter,
              met
            );
            const [value, reason] = k.shown(answer.selections[1]);
            expect(value).toBeNull();
            for (const word of k.names) expect(words(reason)).toContain(word);
            expect(reason).toContain(` as ${given},`);
            expect(reason).toContain("not a finite number");
            expect(reason).not.toContain("ROUTE-NOTE");
            for (const name of k.measures)
              expect(find(answer, name)).toMatchObject({
                compared: null,
                compared_reason: reason,
                verdict: "not_verifiable",
              });
          }
        });
    }
    test("a tool item whose work_ms is not a finite number keeps its class, ms and starts as given, with work_ms null", async () => {
      // API design: a tool item shows `ms` and `starts` as the route gives them; only its `work_ms`
      // is null when the route gives it as anything other than a finite number.
      const [from0, to0] = [t0 + 4 * hour, t0 + 8 * hour];
      const sent = item(from0, to0).total.tools.find((t) => t.class === "bash");
      if (sent === undefined) throw new Error("The fixture lists the class bash.");
      expect([typeof sent.ms === "number" && sent.ms > 0, (sent.starts ?? 0) > 0]).toEqual([
        true,
        true,
      ]);
      for (const n of [Number.POSITIVE_INFINITY, Number.NaN, "12"]) {
        const answer = await readComparison(
          (_ref, from, to) => {
            const one = item(from, to);
            const tools = one.total.tools.map((t) =>
              t.class === "bash" ? { ...t, work_ms: n as unknown as number } : t
            );
            const compared = from === from0 && to === to0;
            return Promise.resolve(compared ? { ...one, total: { ...one.total, tools } } : one);
          },
          beforeAfter,
          met
        );
        expect(answer.selections[1].tools.find((t) => t.class === "bash")).toEqual({
          ...sent,
          work_ms: null,
        });
      }
    });
  });

  test("each duration the item gives exactly is shown with the same decimal, in each selection, period and role", async () => {
    // The double nearest 8589934592.000001 prints as 8589934592.000002.
    const exact = new ExactMs(8_589_934_592_000_001n);
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            open_ms: exact,
            parts: { ...one.total.parts, work: exact, waiting: exact },
            tools: one.total.tools.map((tool) => ({ ...tool, ms: exact, work_ms: exact })),
          },
          roles: one.roles.map((role) => ({ ...role, parts: { ...role.parts, work: exact } })),
        });
      },
      beforeAfter,
      met
    );
    const windows = answer.selections.flatMap((selection) => [selection, ...selection.periods]);
    // Two selections of 4 periods each, so the checks below cannot pass on no window.
    expect(windows).toHaveLength(10);
    for (const window of windows) {
      expect([window.tools.length > 0, window.roles.length > 0]).toEqual([true, true]);
      const shown = [
        window.work_ms,
        window.open_ms,
        window.parts.work,
        window.parts.waiting,
        ...window.tools.flatMap((tool) => [tool.ms, tool.work_ms]),
        ...window.roles.map((role) => role.work_ms),
      ];
      expect(shown.map((ms) => JSON.stringify(ms))).toEqual(shown.map(() => "8589934592.000001"));
    }
  });

  describe("a reason of the item route that is empty, holds only spaces or is not a text is no reason", () => {
    // The framework, "The verdict": a reason given as empty text, as text of spaces only, or as
    // anything other than text counts as no reason. API design, "The comparison": no null number
    // goes without its reason, so the answer is the same as with no reason, which still names one.
    const notText: unknown[] = [5, { text: "x" }, true];
    interface Place {
      place: string;
      set: (one: ItemNumbers, reason: string | null) => ItemNumbers;
      shown: (w: WindowAnswer) => string | null | undefined;
    }
    const places: Place[] = [
      {
        place: "the grader's counts",
        set: (one, reason) => ({ ...one, proofs: graded(null, reason) }),
        shown: (w) => w.points_reason,
      },
      {
        place: "the model cost",
        set: (one, reason) => ({ ...one, cost: { usd: null, usd_unknown: reason } }),
        shown: (w) => w.usd_reason,
      },
      {
        place: "the agent time",
        set: (one, reason) => ({
          ...one,
          total: { ...one.total, open_ms: null, open_ms_unknown: reason },
        }),
        shown: (w) => w.open_ms_unknown,
      },
      {
        place: "a part",
        set: (one, reason) => ({
          ...one,
          total: {
            ...one.total,
            parts: { ...one.total.parts, waiting: null },
            parts_unknown: [
              ...one.total.parts_unknown,
              ...(reason === null ? [] : [{ part: "waiting", reason }]),
            ],
          },
        }),
        shown: (w) => w.parts_unknown.find((u) => u.part === "waiting")?.reason,
      },
      {
        place: "a role's work",
        set: (one, reason) => ({
          ...one,
          roles: one.roles.map((r) =>
            r.role === "implementer"
              ? {
                  ...r,
                  parts: { work: null },
                  parts_unknown: reason === null ? [] : [{ part: "work", reason }],
                }
              : r
          ),
        }),
        shown: (w) => w.roles.find((r) => r.role === "implementer")?.work_ms_reason,
      },
    ];
    const read = async (set: (one: ItemNumbers) => ItemNumbers) =>
      JSON.stringify(
        await readComparison(
          (_ref, from, to) => Promise.resolve(set(item(from, to))),
          beforeAfter,
          met
        )
      );
    for (const p of places)
      test(`for ${p.place}`, async () => {
        const none = await read((one) => p.set(one, null));
        for (const w of windowsOf(JSON.parse(none) as ComparisonAnswer)) expectReason(p.shown(w));
        for (const blank of ["", "  ", ...notText])
          expect(await read((one) => p.set(one, blank as string))).toBe(none);
      });

    test("a tool flag set with an empty reason, one of spaces or one that is not a text still gives the fixed reason, and each tool share is null with it", async () => {
      const fixed: Record<string, string | null> = {};
      const flags = [
        ["tools_unknown", ["tool", "list"]],
        ["tools_work_unknown", ["tool", "work"]],
      ] as const;
      for (const [flag, named] of flags)
        for (const blank of ["", "  ", ...notText]) {
          const answer = await readComparison(
            (_ref, from, to) => {
              const one = item(from, to);
              // The item route nulls each class's work_ms with tools_work_unknown.
              const tools =
                flag === "tools_work_unknown"
                  ? one.total.tools.map((t) => ({ ...t, work_ms: null }))
                  : one.total.tools;
              return Promise.resolve({
                ...one,
                total: { ...one.total, tools, [flag]: blank as string },
              });
            },
            beforeAfter,
            met
          );
          for (const w of windowsOf(answer)) {
            expectReason(w[flag]);
            for (const word of named) expect(words(w[flag])).toContain(word);
          }
          const reason = answer.selections[0][flag];
          // The fixed reason, as for an empty one (the first sent).
          fixed[flag] ??= reason;
          expect(reason).toBe(fixed[flag]);
          for (const name of ["tool_share:bash", "tool_share:edit"])
            expect(find(answer, name)).toMatchObject({
              baseline: null,
              baseline_reason: reason,
              verdict: "not_verifiable",
            });
        }
    });

    test("a note of the item route beside a known agent time is shown as sent, and a blank one or one that is not a text as null", async () => {
      for (const [note, shown] of [
        ["NOTE", "NOTE"],
        ["", null],
        ["  ", null],
        [5, null],
        [{ text: "x" }, null],
        [true, null],
      ] as const) {
        const answer = await readComparison(
          (_ref, from, to) => {
            const one = item(from, to);
            return Promise.resolve({
              ...one,
              total: { ...one.total, open_ms_unknown: note as string | null },
            });
          },
          beforeAfter,
          met
        );
        for (const w of windowsOf(answer)) {
          expect(typeof w.open_ms).toBe("number");
          expect(w.open_ms_unknown).toBe(shown);
        }
        // A note beside a known number is not its reason: 32 h of work of 40 h open.
        expect(find(answer, "part_share:work")).toMatchObject({ baseline_reason: null });
        expect(find(answer, "part_share:work").baseline).toBeCloseTo(0.8, 12);
      }
    });
  });

  test("with tools_unknown set, tools_work_unknown still gives the tool work's reason: the item route's member, or else the reason of a class whose tool work is null", async () => {
    // API design: `tools_work_unknown` starts with `total.tools_work_unknown`, which covers a class
    // whose tool work is null; with no such member, it gives that class's own reason. With
    // `tools_unknown` set, each tool share is null with that reason (`tools_unknown` first).
    const noBashWork = "The item route gives no tool work for the class bash and no reason.";
    for (const [sent, shown] of [
      [undefined, noBashWork],
      [null, noBashWork],
      ["WORK-UNKNOWN", "WORK-UNKNOWN"],
    ] as const) {
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          const { tools_work_unknown: _left, ...total } = one.total;
          const listed = {
            ...total,
            ...(sent === undefined ? {} : { tools_work_unknown: sent }),
            tools: one.total.tools.map((t) => (t.class === "bash" ? { ...t, work_ms: null } : t)),
            tools_unknown: "LIST-UNKNOWN",
          } as ItemNumbers["total"];
          return Promise.resolve({ ...one, total: listed });
        },
        beforeAfter,
        met
      );
      for (const w of windowsOf(answer)) {
        expect([w.tools_unknown, w.tools_work_unknown]).toEqual(["LIST-UNKNOWN", shown]);
        expect(w.tools.map((t) => [t.class, t.work_ms === null])).toEqual([
          ["bash", true],
          ["edit", false],
        ]);
      }
      for (const name of ["tool_share:bash", "tool_share:edit"])
        expect(find(answer, name)).toMatchObject({
          baseline: null,
          baseline_reason: "LIST-UNKNOWN",
          compared_reason: "LIST-UNKNOWN",
          verdict: "not_verifiable",
        });
    }
  });

  describe("each number of a tool item that is not a finite number is shown as null, with a reason that names its class and its member", () => {
    // API design, `tools`: each item gives `ms`, `work_ms` and `starts`. A number that the item
    // route gives as null, leaves out, or gives as anything other than a finite number is shown as
    // null. The reasons for `ms` and `starts` follow the route's `tools_unknown` reason in
    // `tools_unknown`, item by item in the order sent, `ms` before `starts`; the reasons for
    // `work_ms` follow the route's `tools_work_unknown` reason in `tools_work_unknown`, and that
    // reason covers a null or missing `work_ms`. `tools_reason` gives only the session records'
    // short read. Each change is in the compared whole (04:00Z to 08:00Z) alone, and each answer
    // is read as its JSON gives it.
    type Total = ItemNumbers["total"];
    const compared = { from: t0 + 4 * hour, to: t0 + 8 * hour };
    /** The answer, as its JSON gives it, with `change` made to the compared whole's totals. */
    async function readWith(change: (total: Total) => Total, over: Partial<ItemNumbers> = {}) {
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to, over);
          const whole = from === compared.from && to === compared.to;
          return Promise.resolve(whole ? { ...one, total: change(one.total) } : one);
        },
        beforeAfter,
        met
      );
      return JSON.parse(JSON.stringify(answer)) as ComparisonAnswer;
    }
    /** The totals with each member in `set` set on the class `name`; undefined leaves it out. */
    const setTool =
      (name: string, set: Record<string, unknown>) =>
      (total: Total): Total => ({
        ...total,
        tools: total.tools.map((t) => {
          if (t.class !== name) return t;
          const changed: Record<string, unknown> = { ...t, ...set };
          for (const [member, value] of Object.entries(set))
            if (value === undefined) delete changed[member];
          return changed as unknown as ToolTime;
        }),
      });
    const notFinite = (member: string, name: string, given: string) =>
      `The item route gives tool ${member} for the class ${name} as ${given}, which is not a finite number.`;
    const noValue = (member: string, name: string) =>
      `The item route gives no tool ${member} for the class ${name} and no reason.`;
    /** The tool item of the class `name` in the compared whole, as the item route sends it. */
    const sentTool = (name: string) => {
      const found = item(compared.from, compared.to).total.tools.find((t) => t.class === name);
      if (found === undefined) throw new Error(`The fixture lists the class ${name}.`);
      return found;
    };
    const shownTool = (answer: ComparisonAnswer, name: string) =>
      answer.selections[1].tools.find((t) => t.class === name);
    const expectToolShares = (answer: ComparisonAnswer, reason: string) => {
      for (const name of ["tool_share:bash", "tool_share:edit"])
        expect([name, find(answer, name)]).toMatchObject([
          name,
          { compared: null, compared_reason: reason, verdict: "not_verifiable" },
        ]);
    };

    test("an ms given as NaN and starts given as Infinity are each null, with their reasons in tools_unknown, and no other tool reason", async () => {
      // The fault of the red team's report: each reason member of the window was null.
      const answer = await readWith(
        setTool("bash", { ms: Number.NaN, starts: Number.POSITIVE_INFINITY })
      );
      const whole = answer.selections[1];
      expect(shownTool(answer, "bash")).toEqual({
        ...sentTool("bash"),
        ms: null,
        starts: null,
      });
      const reason = `${notFinite("ms", "bash", "NaN")} ${notFinite("starts", "bash", "Infinity")}`;
      expect([whole.tools_unknown, whole.tools_work_unknown, whole.tools_reason]).toEqual([
        reason,
        null,
        null,
      ]);
      expectToolShares(answer, reason);
    });

    for (const member of ["ms", "starts"] as const)
      test(`a class's tool ${member} given as null, left out, or as any value that is not a finite number is null with its reason, and 0 is known`, async () => {
        for (const [value, reason] of [
          [Number.NaN, notFinite(member, "bash", "NaN")],
          [Number.POSITIVE_INFINITY, notFinite(member, "bash", "Infinity")],
          [Number.NEGATIVE_INFINITY, notFinite(member, "bash", "-Infinity")],
          ["12", notFinite(member, "bash", '"12"')],
          [true, notFinite(member, "bash", "true")],
          [{}, notFinite(member, "bash", "{}")],
          [null, noValue(member, "bash")],
          [undefined, noValue(member, "bash")],
        ] as const) {
          const answer = await readWith(setTool("bash", { [member]: value }));
          const whole = answer.selections[1];
          expect([String(value), shownTool(answer, "bash")]).toEqual([
            String(value),
            { ...sentTool("bash"), [member]: null },
          ]);
          // The class edit, and the baseline whole, are as sent.
          expect(shownTool(answer, "edit")).toEqual(sentTool("edit"));
          expect(answer.selections[0].tools_unknown).toBeNull();
          expect([String(value), whole.tools_unknown, whole.tools_work_unknown]).toEqual([
            String(value),
            reason,
            null,
          ]);
          expect(whole.tools_reason).toBeNull();
          expectToolShares(answer, reason);
        }
        // The control: 0 is a known number, with no reason, and each tool share stays known.
        const zero = await readWith(setTool("bash", { [member]: 0 }));
        expect(shownTool(zero, "bash")).toEqual({ ...sentTool("bash"), [member]: 0 });
        expect(zero.selections[1].tools_unknown).toBeNull();
        for (const name of ["tool_share:bash", "tool_share:edit"])
          expect(typeof find(zero, name).compared).toBe("number");
      });

    test("in two classes, the reasons for ms and starts are in the order of the items, ms before starts in each", async () => {
      // The item route sends edit before bash.
      const answer = await readWith((total) => {
        const reversed = { ...total, tools: [...total.tools].reverse() };
        const edit = setTool("edit", { ms: "12", starts: Number.POSITIVE_INFINITY })(reversed);
        return setTool("bash", { ms: Number.NaN, starts: null })(edit);
      });
      const reason = [
        notFinite("ms", "edit", '"12"'),
        notFinite("starts", "edit", "Infinity"),
        notFinite("ms", "bash", "NaN"),
        noValue("starts", "bash"),
      ].join(" ");
      expect(answer.selections[1].tools_unknown).toBe(reason);
      expect(answer.selections[1].tools.map((t) => [t.class, t.ms, t.starts])).toEqual([
        ["edit", null, null],
        ["bash", null, null],
      ]);
      expectToolShares(answer, reason);
    });

    test("with all three numbers of a class not finite and no flag of the route, tools_unknown and tools_work_unknown each give their own reasons", async () => {
      const answer = await readWith(
        setTool("bash", { ms: Number.NaN, starts: null, work_ms: Number.POSITIVE_INFINITY })
      );
      const whole = answer.selections[1];
      const list = `${notFinite("ms", "bash", "NaN")} ${noValue("starts", "bash")}`;
      expect([whole.tools_unknown, whole.tools_work_unknown, whole.tools_reason]).toEqual([
        list,
        notFinite("work", "bash", "Infinity"),
        null,
      ]);
      expect(shownTool(answer, "bash")).toEqual({
        class: "bash",
        ms: null,
        starts: null,
        work_ms: null,
      });
      // tools_unknown first.
      expectToolShares(answer, list);
    });

    test("the route's tools_unknown comes first in tools_unknown, and a class's work_ms that is not finite still gives its reason in tools_work_unknown", async () => {
      const answer = await readWith((total) => {
        const listed = { ...total, tools_unknown: "LIST-UNKNOWN" };
        return setTool("bash", { starts: Number.NaN, work_ms: Number.NaN })(listed);
      });
      const whole = answer.selections[1];
      const list = `LIST-UNKNOWN; ${notFinite("starts", "bash", "NaN")}`;
      expect([whole.tools_unknown, whole.tools_work_unknown, whole.tools_reason]).toEqual([
        list,
        notFinite("work", "bash", "NaN"),
        null,
      ]);
      expectToolShares(answer, list);
    });

    test("a tool field reason that repeats the route's reason appears once in each reason field", async () => {
      const list = notFinite("ms", "bash", "NaN");
      const work = notFinite("work", "bash", "NaN");
      const starts = notFinite("starts", "bash", "Infinity");
      const answer = await readWith((total) =>
        setTool("bash", {
          ms: Number.NaN,
          work_ms: Number.NaN,
          starts: Number.POSITIVE_INFINITY,
        })({ ...total, tools_unknown: list, tools_work_unknown: work })
      );
      const whole = answer.selections[1];
      expect(whole.tools_unknown).toBe(`${list} ${starts}`);
      expect(whole.tools_work_unknown).toBe(work);
    });

    test("in two classes, the reasons for work_ms are in the order of the items", async () => {
      const answer = await readWith((total) => {
        const reversed = { ...total, tools: [...total.tools].reverse() };
        const edit = setTool("edit", { work_ms: "12" })(reversed);
        return setTool("bash", { work_ms: Number.NaN })(edit);
      });
      const reason = `${notFinite("work", "edit", '"12"')} ${notFinite("work", "bash", "NaN")}`;
      const whole = answer.selections[1];
      expect([whole.tools_unknown, whole.tools_work_unknown]).toEqual([null, reason]);
      expectToolShares(answer, reason);
    });

    test("the route's tools_work_unknown covers null and omitted work_ms and precedes a malformed field's reason", async () => {
      const nulled = (total: Total) => ({
        ...total,
        tools: total.tools.map((t) => ({ ...t, work_ms: null })),
        tools_work_unknown: "WORK-UNKNOWN",
      });
      const covered = await readWith(nulled);
      expect(covered.selections[1].tools_work_unknown).toBe("WORK-UNKNOWN");
      expectToolShares(covered, "WORK-UNKNOWN");
      const omitted = await readWith((total) =>
        setTool("bash", { work_ms: undefined })(nulled(total))
      );
      expect(omitted.selections[1].tools_work_unknown).toBe("WORK-UNKNOWN");
      expect(shownTool(omitted, "bash")?.work_ms).toBeNull();
      expectToolShares(omitted, "WORK-UNKNOWN");
      const both = await readWith((total) =>
        setTool("bash", { work_ms: Number.NaN })(nulled(total))
      );
      const reason = `WORK-UNKNOWN; ${notFinite("work", "bash", "NaN")}`;
      expect(both.selections[1].tools_work_unknown).toBe(reason);
      expectToolShares(both, reason);
    });

    test("zero work_ms stays zero in JSON and gives the class a tool share of zero", async () => {
      const answer = await readWith(setTool("bash", { work_ms: 0 }));
      expect(shownTool(answer, "bash")?.work_ms).toBe(0);
      expect(answer.selections[1].tools_work_unknown).toBeNull();
      expect(find(answer, "tool_share:bash")).toMatchObject({
        compared: 0,
        compared_reason: null,
      });
    });

    test("tools_reason keeps the session records' short read beside a tool number that is not finite", async () => {
      // The session records are read only through 06:00Z, before the compared whole's end.
      const through = iso(t0 + 6 * hour);
      const answer = await readWith(setTool("bash", { ms: Number.NaN }), {
        sources: sources({ sessions: source(t0 + 6 * hour) }),
      });
      const whole = answer.selections[1];
      const short = `The session records are read only through ${through}.`;
      expect([whole.tools_reason, whole.tools_unknown]).toEqual([
        short,
        notFinite("ms", "bash", "NaN"),
      ]);
      // The short read comes first in the reason of a tool share's value.
      for (const name of ["tool_share:bash", "tool_share:edit"])
        expect(find(answer, name).compared_reason).toBe(
          `${short} ${notFinite("ms", "bash", "NaN")}`
        );
    });
  });

  describe("an unknown whole-window tool list or tool work supplies the verdict reason", () => {
    const work = "session hours give no tool work by class";
    type Total = ItemNumbers["total"];
    const states: [string, (total: Total) => Total][] = [
      [
        work,
        (total) => ({
          ...total,
          tools: total.tools.map((t) => ({ ...t, work_ms: null })),
          tools_work_unknown: work,
        }),
      ],
      ["LIST-UNKNOWN", (total) => ({ ...total, tools_unknown: "LIST-UNKNOWN" })],
    ];
    const forms: [string, ComparisonRequest][] = [
      ["before and after", beforeAfter],
      [
        "two-selection",
        {
          baseline: beforeAfter.baseline,
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        },
      ],
    ];
    for (const [form, request] of forms)
      for (const [why, set] of states)
        test(`the ${form} form, with "${why}" in each window`, async () => {
          const answer = await readComparison((_ref, from, to) => {
            const one = item(from, to);
            return Promise.resolve({ ...one, total: set(one.total) });
          }, request);
          for (const tool of ["bash", "edit"]) {
            const name = `tool_share:${tool}`;
            expect(find(answer, name)).toMatchObject({
              baseline: null,
              baseline_reason: why,
              compared: null,
              compared_reason: why,
              verdict: "not_verifiable",
              reason: why,
            });
          }
        });
  });

  test("a role listed with work 0 shows work_ms 0 with no reason, and its share is 0", async () => {
    // API design: `work_ms` is the role's `parts.work`, and a known number has no reason.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const planner = { role: "planner", parts: { work: 0 }, parts_unknown: [] };
        return Promise.resolve({ ...one, roles: [...one.roles, planner] });
      },
      beforeAfter,
      met
    );
    for (const w of windowsOf(answer))
      expect(w.roles.find((r) => r.role === "planner")).toEqual({
        role: "planner",
        work_ms: 0,
        work_ms_reason: null,
      });
    const m = find(answer, "role_share:planner");
    expect([m.baseline, m.baseline_reason, m.compared, m.compared_reason]).toEqual([
      0,
      null,
      0,
      null,
    ]);
  });

  test("an error of the item read reaches the caller as it is", async () => {
    // API design, "The comparison": the route answers with the 404 that the item route gives for
    // each selection.
    const failure = new Error("NOT-FOUND");
    let caught: unknown = null;
    try {
      await readComparison(
        (_ref, from, to) =>
          from >= beforeAfter.compared.from
            ? Promise.reject(failure)
            : Promise.resolve(item(from, to)),
        beforeAfter
      );
    } catch (error) {
      caught = error;
    }
    expect(caught).toBe(failure);
  });

  test("each of the 20 parts of the API design shows its own time and gets its own share of the agent time open", async () => {
    // A hand-worked item answer: the minutes of each part in each hour of 600 minutes (10 h) of
    // agent time open, each part a different number. The work and the 6 other parts of the time
    // open fill it: 300 + 150 + 30 + 40 + 50 + 20 + 10 = 600. The waiting, the interruptions, the
    // time outside the classifier and the failed requests in model work are the time of the 11
    // causes: 150 + 40 + 50 + 12 = 252 = 6 + 18 + 24 + 36 + 8 + 28 + 32 + 42 + 22 + 2 + 34.
    const minutes: Record<string, number> = {
      work: 300,
      model_work: 180,
      failed_request_in_model: 12,
      waiting: 150,
      stalled: 30,
      interrupted: 40,
      outside_classifier: 50,
      residual_gap: 20,
      unknown: 10,
      build_wait: 24,
      ci_wait: 36,
      merge_queue_wait: 8,
      person_wait: 28,
      refused_model_call: 6,
      failed_model_request: 18,
      agent_wait: 32,
      command_wait: 42,
      idle: 22,
      interrupted_other: 2,
      cause_unknown: 34,
    };
    // Each part's share, worked by hand: its minutes in an hour over the 600 minutes open.
    const shares: [string, number][] = [
      ["work", 300 / 600],
      ["model_work", 180 / 600],
      ["failed_request_in_model", 12 / 600],
      ["waiting", 150 / 600],
      ["stalled", 30 / 600],
      ["interrupted", 40 / 600],
      ["outside_classifier", 50 / 600],
      ["residual_gap", 20 / 600],
      ["unknown", 10 / 600],
      ["build_wait", 24 / 600],
      ["ci_wait", 36 / 600],
      ["merge_queue_wait", 8 / 600],
      ["person_wait", 28 / 600],
      ["refused_model_call", 6 / 600],
      ["failed_model_request", 18 / 600],
      ["agent_wait", 32 / 600],
      ["command_wait", 42 / 600],
      ["idle", 22 / 600],
      ["interrupted_other", 2 / 600],
      ["cause_unknown", 34 / 600],
    ];
    expect(shares.map(([part]) => part)).toEqual(apiParts);
    const minute = 60_000;
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const hours = (to - from) / hour;
        const parts = Object.fromEntries(
          Object.entries(minutes).map(([part, m]) => [part, m * minute * hours])
        ) as ItemParts;
        return Promise.resolve({ ...one, total: { ...one.total, parts, parts_unknown: [] } });
      },
      beforeAfter,
      met
    );
    for (const w of windowsOf(answer)) {
      const hours = (Date.parse(w.to) - Date.parse(w.from)) / hour;
      expect(Object.keys(w.parts).sort()).toEqual([...apiParts].sort());
      for (const [part] of shares)
        expect([part, w.parts[part]]).toEqual([
          part,
          (minutes[part] ?? Number.NaN) * minute * hours,
        ]);
      expect(w.parts_unknown).toEqual([]);
    }
    expect(
      answer.measures.filter((m) => m.measure.startsWith("part_share:")).map((m) => m.measure)
    ).toEqual(apiParts.map((part) => `part_share:${part}`).sort());
    for (const [part, share] of shares) {
      const m = find(answer, `part_share:${part}`);
      expect([part, m.baseline, m.baseline_reason, m.compared, m.compared_reason]).toEqual([
        part,
        share,
        null,
        share,
        null,
      ]);
    }
  });

  test("a part given as 0 shows 0 with no reason, and its share is 0", async () => {
    // The fixture gives each part other than the work, the model work, the waiting and the build
    // waits as 0.
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter,
      met
    );
    for (const part of ["stalled", "idle", "cause_unknown"]) {
      for (const w of windowsOf(answer)) {
        expect([part, w.parts[part]]).toEqual([part, 0]);
        expect(w.parts_unknown.map((u) => u.part)).not.toContain(part);
      }
      const m = find(answer, `part_share:${part}`);
      expect([m.baseline, m.baseline_reason, m.compared, m.compared_reason]).toEqual([
        0,
        null,
        0,
        null,
      ]);
    }
  });

  test("a part that the item route's parts only inherit is left out: null, with its reason", async () => {
    // A callback can build the parts on a prototype; only the parts' own members are given parts.
    // Here `stalled` is a member of the prototype alone.
    const noStalled = "The item route gives no time for the part stalled and no reason.";
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const { stalled: _inherited, ...own } = one.total.parts;
        const parts = Object.assign(Object.create({ stalled: 60_000 }), own) as ItemParts;
        return Promise.resolve({ ...one, total: { ...one.total, parts } });
      },
      beforeAfter,
      met
    );
    for (const w of windowsOf(answer)) {
      expect(w.parts.stalled).toBeNull();
      expect(w.parts_unknown).toContainEqual({ part: "stalled", reason: noStalled });
    }
    expect(find(answer, "part_share:stalled")).toMatchObject({
      baseline: null,
      baseline_reason: noStalled,
      verdict: "not_verifiable",
    });
  });

  test("an extra part owned by one period is listed, while an inherited extra part is omitted", async () => {
    const answer = await readComparison(
      async (_ref, from, to) => {
        const one = item(from, to);
        if (from !== t0 + hour || to !== t0 + 2 * hour) return one;
        const parts = Object.assign(Object.create({ ghost_wait: 120_000 }), one.total.parts, {
          extra_wait: 60_000,
        }) as ItemParts;
        return { ...one, total: { ...one.total, parts } };
      },
      beforeAfter,
      met
    );
    const shown = JSON.parse(JSON.stringify(answer)) as ComparisonAnswer;
    const period = shown.selections[0].periods[1];
    expect(period?.parts.extra_wait).toBe(60_000);
    expect(period?.parts).not.toHaveProperty("ghost_wait");
    expect(find(shown, "part_share:extra_wait")).toBeDefined();
    expect(shown.measures.map((m) => m.measure)).not.toContain("part_share:ghost_wait");
  });

  test("when all ten item answers leave out every part, each of the 20 parts shows as null with its reason, and each share is unknown with that reason", async () => {
    // API design, `parts`: each of the 20 parts is a member of every window. Here no item answer
    // gives a part, and the item route gives a reason for the stalled time alone. The work keeps
    // the reason of the agent work, which the proof rate per agent hour reads too.
    const stalled = "STALLED-NOT-READ";
    const noWork = "The item route gives no agent work and no reason.";
    const reasonOf = (part: string) =>
      part === "stalled"
        ? stalled
        : part === "work"
          ? noWork
          : `The item route gives no time for the part ${part} and no reason.`;
    let reads = 0;
    const answer = await readComparison(
      (_ref, from, to) => {
        reads++;
        const one = item(from, to);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            parts: {} as ItemParts,
            parts_unknown: [{ part: "stalled", reason: stalled }],
          },
        });
      },
      beforeAfter,
      met
    );
    expect(reads).toBe(10);
    const emptyParts: ItemParts = {
      work: null,
      ...Object.fromEntries(apiParts.map((part) => [part, null])),
    };
    for (const w of windowsOf(answer)) {
      expect(w.parts).toEqual(emptyParts);
      // The API design gives `parts_unknown` as a set of parts: compared in any order, once each.
      expect(w.parts_unknown).toHaveLength(20);
      expect(new Map(w.parts_unknown.map((u) => [u.part, u.reason]))).toEqual(
        new Map(apiParts.map((part) => [part, reasonOf(part)]))
      );
    }
    expect(
      answer.measures.filter((m) => m.measure.startsWith("part_share:")).map((m) => m.measure)
    ).toEqual(apiParts.map((part) => `part_share:${part}`).sort());
    for (const part of apiParts) {
      const m = find(answer, `part_share:${part}`);
      expect([part, m.baseline, m.baseline_reason, m.compared, m.compared_reason]).toEqual([
        part,
        null,
        reasonOf(part),
        null,
        reasonOf(part),
      ]);
      expect([m.verdict, m.reason]).toEqual(["not_verifiable", reasonOf(part)]);
    }
    const perHour = find(answer, "points_per_agent_hour");
    expect([perHour.baseline, perHour.baseline_reason]).toEqual([null, noWork]);
  });

  test("a part that one period leaves out makes only the spread unknown; a part that a whole leaves out makes only that selection's value unknown", async () => {
    // The baseline's second period, 01:00Z to 02:00Z, leaves out the idle time, which every other
    // window gives as 0; the baseline's whole leaves out the CI waits, which each of its periods
    // gives as 0.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const left =
          from === t0 + hour && to === t0 + 2 * hour
            ? "idle"
            : from === t0 && to === t0 + 4 * hour
              ? "ci_wait"
              : null;
        const parts = Object.fromEntries(
          Object.entries(one.total.parts).filter(([name]) => name !== left)
        ) as ItemParts;
        return Promise.resolve({ ...one, total: { ...one.total, parts } });
      },
      beforeAfter,
      met
    );
    const [baseline, compared] = answer.selections;
    const noIdle = "The item route gives no time for the part idle and no reason.";
    const noCi = "The item route gives no time for the part ci_wait and no reason.";
    expect([baseline?.parts.ci_wait, baseline?.parts.idle]).toEqual([null, 0]);
    expect(baseline?.parts_unknown).toContainEqual({ part: "ci_wait", reason: noCi });
    expect(baseline?.periods.map((p) => p.parts.idle)).toEqual([0, null, 0, 0]);
    expect(baseline?.periods.map((p) => p.parts.ci_wait)).toEqual([0, 0, 0, 0]);
    expect(baseline?.periods[1]?.parts_unknown).toContainEqual({ part: "idle", reason: noIdle });
    expect([compared?.parts.ci_wait, compared?.parts.idle]).toEqual([0, 0]);
    const idle = find(answer, "part_share:idle");
    expect(idle).toMatchObject({
      baseline: 0,
      baseline_reason: null,
      compared: 0,
      compared_reason: null,
      spread: null,
      spread_reason: `The spread is unknown: the period from 2026-12-27T01:00:00Z to 2026-12-27T02:00:00Z has no value (${noIdle}).`,
      verdict: "not_verifiable",
    });
    const ci = find(answer, "part_share:ci_wait");
    expect(ci).toMatchObject({
      baseline: null,
      baseline_reason: noCi,
      compared: 0,
      compared_reason: null,
      spread_reason: null,
      verdict: "not_verifiable",
      reason: noCi,
    });
  });

  test("a tool class and a role named only in the periods of a selection whose whole read failed each get a measure, with the whole's reason", async () => {
    // API design: when the sessions read fails, `roles` is empty and each role share is null with
    // the `work_ms_reason` of the selection or period. Here the compared whole's sessions read
    // failed, and only its periods list the tool class grep and the role planner.
    const failed = "SESSIONS-FAILED";
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        if (from < beforeAfter.compared.from) return Promise.resolve(one);
        if (to - from === 4 * hour)
          return Promise.resolve({
            ...one,
            total: {
              ...one.total,
              open_ms: null,
              open_ms_unknown: failed,
              parts: { work: null },
              parts_unknown: [{ part: "work", reason: failed }],
              tools: [],
              tools_unknown: failed,
            },
            roles: [],
            sources: sources({ sessions: source(null, failed) }),
          });
        const grep = { class: "grep", ms: hour, work_ms: hour / 2, starts: 2 };
        const planner = { role: "planner", parts: { work: hour }, parts_unknown: [] };
        return Promise.resolve({
          ...one,
          total: { ...one.total, tools: [...one.total.tools, grep] },
          roles: [...one.roles, planner],
        });
      },
      beforeAfter,
      met
    );
    const never = `The session records are never read: ${failed}.`;
    const whole = `${never} ${failed}`;
    expect(answer.selections[1].work_ms_reason).toBe(whole);
    for (const name of ["tool_share:grep", "role_share:planner"])
      expect(find(answer, name)).toMatchObject({
        baseline: 0,
        baseline_reason: null,
        compared: null,
        compared_reason: whole,
        verdict: "not_verifiable",
      });
  });

  describe("a name from the item route is read as an own name, whatever it is", () => {
    // A part, a tool class and a role named like a member of every JavaScript object, in the
    // compared selection's windows only. In each compared hour: 2 h of that part, 1 h of that
    // class's tool work, and 2 h of that role's work. So the compared whole has 8 h of the part and
    // 4 h of the class's tool work of 40 h open (0.2 and 0.1), and 8 h of the role's work of 32 h
    // (0.25). Before, the class and the role have no time (0); the part is not in the baseline's
    // parts at all, so it is unknown there, never a number taken from elsewhere.
    for (const name of ["constructor", "toString", "__proto__"]) {
      test(`a part, a tool class and a role named ${name} in one selection only`, async () => {
        const answer = await readComparison(
          (_ref, from, to) => {
            const one = item(from, to);
            if (from < beforeAfter.compared.from) return Promise.resolve(one);
            const hours = (to - from) / hour;
            return Promise.resolve({
              ...one,
              total: {
                ...one.total,
                parts: { ...one.total.parts, ...Object.fromEntries([[name, 2 * hour * hours]]) },
                tools: [
                  ...one.total.tools,
                  { class: name, ms: 2 * hour * hours, work_ms: hour * hours, starts: hours },
                ],
              },
              roles: [
                ...one.roles,
                { role: name, parts: { work: 2 * hour * hours }, parts_unknown: [] },
              ],
            });
          },
          beforeAfter,
          met
        );
        const tool = find(answer, `tool_share:${name}`);
        expect(tool.baseline).toBe(0);
        expect(tool.compared).toBeCloseTo(0.1, 12);
        const role = find(answer, `role_share:${name}`);
        expect(role.baseline).toBe(0);
        expect(role.compared).toBeCloseTo(0.25, 12);
        const part = find(answer, `part_share:${name}`);
        expect(part.baseline).toBeNull();
        expect(part.compared).toBeCloseTo(0.2, 12);
        expect(part.verdict).toBe("not_verifiable");
        for (const m of [tool, role, part]) {
          expect(m.difference === null || Number.isFinite(m.difference)).toBe(true);
          expect(m.spread === null || Number.isFinite(m.spread)).toBe(true);
        }
      });
    }
  });

  describe("a selection is any whole number of milliseconds long, cut into 4 exact quarters", () => {
    // The phase-one comparison plan uses whole-millisecond bounds in years 0000 through 9999.
    // Each period is an exact quarter, so its bounds may fall inside a millisecond. The bounds
    // below are worked by hand from 2026-01-01T19:09:00Z = 1767294540000 ms. The answer gives RFC
    // 3339 UTC times with no fraction at a whole second, three digits for a whole millisecond,
    // and extra digits where the quarter needs them.

    type Bounds<T> = readonly [T, T, T, T, T];

    /**
     * Reads `request` with each read logged, and checks the 10 reads and the windows that the
     * answer shows: each selection whole, then its 4 periods in time order. `bounds` gives the 5
     * bounds of each selection in ms, and `shown` the same bounds as the answer shows them.
     */
    async function expectExact(
      request: ComparisonRequest,
      bounds: [Bounds<number>, Bounds<number>],
      shown: [Bounds<string>, Bounds<string>],
      readItem: ReadItem = (_ref, from, to) => Promise.resolve(item(from, to))
    ) {
      const calls: [string, number, number][] = [];
      const answer = await readComparison((ref, from, to) => {
        calls.push([ref, from, to]);
        return readItem(ref, from, to);
      }, request);
      const windows = <T>([a, b, c, d, e]: Bounds<T>): [T, T][] => [
        [a, e],
        [a, b],
        [b, c],
        [c, d],
        [d, e],
      ];
      const selections: [string, Bounds<number>][] = [
        [request.baseline.ref, bounds[0]],
        [request.compared.ref, bounds[1]],
      ];
      expect(calls).toEqual(
        selections.flatMap(([ref, edges]) =>
          windows(edges).map(([from, to]): [string, number, number] => [ref, from, to])
        )
      );
      expect(
        answer.selections.map((s) => [[s.from, s.to], ...s.periods.map((p) => [p.from, p.to])])
      ).toEqual(shown.map(windows));
      return answer;
    }

    test("two selections of 21,600,000 ms that start at 19:09Z are read whole and as 4 periods of 90 minutes, in both forms", async () => {
      for (const changeAt of [1767316140000, null]) {
        const answer = await expectExact(
          {
            baseline: { ref: "x", from: 1767294540000, to: 1767316140000 },
            compared: { ref: "x", from: 1767316140000, to: 1767337740000 },
            changeAt,
          },
          [
            [1767294540000, 1767299940000, 1767305340000, 1767310740000, 1767316140000],
            [1767316140000, 1767321540000, 1767326940000, 1767332340000, 1767337740000],
          ],
          [
            [
              "2026-01-01T19:09:00Z",
              "2026-01-01T20:39:00Z",
              "2026-01-01T22:09:00Z",
              "2026-01-01T23:39:00Z",
              "2026-01-02T01:09:00Z",
            ],
            [
              "2026-01-02T01:09:00Z",
              "2026-01-02T02:39:00Z",
              "2026-01-02T04:09:00Z",
              "2026-01-02T05:39:00Z",
              "2026-01-02T07:09:00Z",
            ],
          ]
        );
        expect([answer.form, answer.change_at]).toEqual(
          changeAt === null ? ["two_selections", null] : ["before_after", "2026-01-02T01:09:00Z"]
        );
        // 6 hours of 10 h open each: 60 h in each whole, 15 h in each period.
        expect(answer.selections.map((s) => [s.open_ms, s.periods.map((p) => p.open_ms)])).toEqual([
          [60 * hour, [15 * hour, 15 * hour, 15 * hour, 15 * hour]],
          [60 * hour, [15 * hour, 15 * hour, 15 * hour, 15 * hour]],
        ]);
        expect(answer.measures).toHaveLength(29);
      }
    });

    test("two selections of 21,600,001 ms are read with period bounds a quarter, a half and three quarters of a millisecond past the minute, in both forms", async () => {
      for (const changeAt of [1767316140001, null]) {
        const answer = await expectExact(
          {
            baseline: { ref: "x", from: 1767294540000, to: 1767316140001 },
            compared: { ref: "x", from: 1767316140001, to: 1767337740002 },
            changeAt,
          },
          [
            [1767294540000, 1767299940000.25, 1767305340000.5, 1767310740000.75, 1767316140001],
            [1767316140001, 1767321540001.25, 1767326940001.5, 1767332340001.75, 1767337740002],
          ],
          [
            [
              "2026-01-01T19:09:00Z",
              "2026-01-01T20:39:00.00025Z",
              "2026-01-01T22:09:00.0005Z",
              "2026-01-01T23:39:00.00075Z",
              "2026-01-02T01:09:00.001Z",
            ],
            [
              "2026-01-02T01:09:00.001Z",
              "2026-01-02T02:39:00.00125Z",
              "2026-01-02T04:09:00.0015Z",
              "2026-01-02T05:39:00.00175Z",
              "2026-01-02T07:09:00.002Z",
            ],
          ]
        );
        expect([answer.form, answer.change_at]).toEqual(
          changeAt === null
            ? ["two_selections", null]
            : ["before_after", "2026-01-02T01:09:00.001Z"]
        );
      }
    });

    test("two selections of 1 ms are read as 4 periods of a quarter millisecond", async () => {
      await expectExact(
        {
          baseline: { ref: "x", from: 1767294540000, to: 1767294540001 },
          compared: { ref: "x", from: 1767294540001, to: 1767294540002 },
          changeAt: null,
        },
        [
          [1767294540000, 1767294540000.25, 1767294540000.5, 1767294540000.75, 1767294540001],
          [1767294540001, 1767294540001.25, 1767294540001.5, 1767294540001.75, 1767294540002],
        ],
        [
          [
            "2026-01-01T19:09:00Z",
            "2026-01-01T19:09:00.00025Z",
            "2026-01-01T19:09:00.0005Z",
            "2026-01-01T19:09:00.00075Z",
            "2026-01-01T19:09:00.001Z",
          ],
          [
            "2026-01-01T19:09:00.001Z",
            "2026-01-01T19:09:00.00125Z",
            "2026-01-01T19:09:00.0015Z",
            "2026-01-01T19:09:00.00175Z",
            "2026-01-01T19:09:00.002Z",
          ],
        ]
      );
    });

    test("a 1 ms selection from 1969-12-31T23:59:59.999Z shows its quarters counted up from that millisecond, before and after a change at 1970", async () => {
      // A bound before 1970 is a negative number of ms: -0.75 ms is 0.25 ms after -1 ms, so its
      // millisecond is 23:59:59.999, not 00:00:00.000.
      const answer = await expectExact(
        {
          baseline: { ref: "x", from: -1, to: 0 },
          compared: { ref: "x", from: 0, to: 1 },
          changeAt: 0,
        },
        [
          [-1, -0.75, -0.5, -0.25, 0],
          [0, 0.25, 0.5, 0.75, 1],
        ],
        [
          [
            "1969-12-31T23:59:59.999Z",
            "1969-12-31T23:59:59.99925Z",
            "1969-12-31T23:59:59.9995Z",
            "1969-12-31T23:59:59.99975Z",
            "1970-01-01T00:00:00Z",
          ],
          [
            "1970-01-01T00:00:00Z",
            "1970-01-01T00:00:00.00025Z",
            "1970-01-01T00:00:00.0005Z",
            "1970-01-01T00:00:00.00075Z",
            "1970-01-01T00:00:00.001Z",
          ],
        ]
      );
      expect(answer.change_at).toBe("1970-01-01T00:00:00Z");
    });

    test("two selections of 1 ms that end at the last millisecond of 9999 are read with their quarters", async () => {
      // 9999-12-31T23:59:59.997Z; each bound below is exact in a double.
      const last = 253402300799997;
      await expectExact(
        {
          baseline: { ref: "x", from: 253402300799997, to: 253402300799998 },
          compared: { ref: "x", from: 253402300799998, to: 253402300799999 },
          changeAt: null,
        },
        [
          [last, last + 0.25, last + 0.5, last + 0.75, last + 1],
          [last + 1, last + 1.25, last + 1.5, last + 1.75, last + 2],
        ],
        [
          [
            "9999-12-31T23:59:59.997Z",
            "9999-12-31T23:59:59.99725Z",
            "9999-12-31T23:59:59.9975Z",
            "9999-12-31T23:59:59.99775Z",
            "9999-12-31T23:59:59.998Z",
          ],
          [
            "9999-12-31T23:59:59.998Z",
            "9999-12-31T23:59:59.99825Z",
            "9999-12-31T23:59:59.9985Z",
            "9999-12-31T23:59:59.99875Z",
            "9999-12-31T23:59:59.999Z",
          ],
        ]
      );
    });

    test("a spread reason names a period bound inside a millisecond as the answer shows it", async () => {
      // Two selections of 21,600,001 ms; the baseline's second period gives the grader's counts as
      // null.
      const pointsUnknown = "POINTS-NOT-READ";
      const answer = await expectExact(
        {
          baseline: { ref: "x", from: 1767294540000, to: 1767316140001 },
          compared: { ref: "x", from: 1767316140001, to: 1767337740002 },
          changeAt: null,
        },
        [
          [1767294540000, 1767299940000.25, 1767305340000.5, 1767310740000.75, 1767316140001],
          [1767316140001, 1767321540001.25, 1767326940001.5, 1767332340001.75, 1767337740002],
        ],
        [
          [
            "2026-01-01T19:09:00Z",
            "2026-01-01T20:39:00.00025Z",
            "2026-01-01T22:09:00.0005Z",
            "2026-01-01T23:39:00.00075Z",
            "2026-01-02T01:09:00.001Z",
          ],
          [
            "2026-01-02T01:09:00.001Z",
            "2026-01-02T02:39:00.00125Z",
            "2026-01-02T04:09:00.0015Z",
            "2026-01-02T05:39:00.00175Z",
            "2026-01-02T07:09:00.002Z",
          ],
        ],
        (_ref, from, to) =>
          Promise.resolve(
            from === 1767299940000.25
              ? { ...item(from, to), proofs: graded(null, pointsUnknown) }
              : item(from, to)
          )
      );
      for (const name of proofRates)
        expect([name, find(answer, name).spread_reason]).toEqual([
          name,
          `The spread is unknown: the period from 2026-01-01T20:39:00.00025Z to 2026-01-01T22:09:00.0005Z has no value (${pointsUnknown}).`,
        ]);
    });
  });

  /** The first and the last millisecond of the four-digit years of RFC 3339. */
  const earliest = -62_167_219_200_000;
  const latest = 253_402_300_799_999;
  const boundRule =
    /start and end at whole milliseconds from 0000-01-01T00:00:00Z to 9999-12-31T23:59:59\.999Z, and end after it starts/;
  const changeRule =
    /change time must be a whole millisecond from 0000-01-01T00:00:00Z to 9999-12-31T23:59:59\.999Z/;

  test("each request rule refuses each bound of each selection before any read, naming the rule", async () => {
    // The API design requires a refusal that names the rule. The phase-one comparison plan also
    // requires whole-millisecond request bounds in the four-digit RFC 3339 year range.
    const w = (from: number, to: number, ref = "x") => ({ ref, from, to });
    const four = 4 * hour;
    const at8 = t0 + 8 * hour;
    const rows: [string, ComparisonRequest, string | RegExp][] = [
      [
        "baseline start inside a millisecond",
        { baseline: w(t0 + 0.5, t0 + four), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "baseline end inside a millisecond",
        { baseline: w(t0, t0 + four + 0.25), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared start inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(at8 + 0.75, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared end inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(at8, at8 + four + 0.5), changeAt: null },
        boundRule,
      ],
      [
        "baseline start not a number",
        { baseline: w(Number.NaN, t0 + four), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "baseline end infinite",
        {
          baseline: w(t0, Number.POSITIVE_INFINITY),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared start infinite",
        {
          baseline: w(t0, t0 + four),
          compared: w(Number.NEGATIVE_INFINITY, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared end not a number",
        { baseline: w(t0, t0 + four), compared: w(at8, Number.NaN), changeAt: null },
        boundRule,
      ],
      [
        "baseline start 1 ms before 0000",
        {
          baseline: w(earliest - 1, earliest - 1 + four),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "baseline end 1 ms after 9999",
        {
          baseline: w(latest + 1 - four, latest + 1),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared start 1 ms before 0000",
        {
          baseline: w(t0, t0 + four),
          compared: w(earliest - 1, earliest - 1 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared end 1 ms after 9999",
        {
          baseline: w(t0, t0 + four),
          compared: w(latest + 1 - four, latest + 1),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "baseline of zero length",
        { baseline: w(t0, t0), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared of zero length",
        { baseline: w(t0, t0 + four), compared: w(at8, at8), changeAt: null },
        boundRule,
      ],
      [
        "baseline that ends 1 ms before it starts",
        { baseline: w(t0 + 1, t0), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared that ends 4 hours before it starts",
        { baseline: w(t0, t0 + four), compared: w(at8 + four, at8), changeAt: null },
        boundRule,
      ],
      [
        "baseline of 168 hours and 1 ms",
        {
          baseline: w(t0, t0 + 168 * hour + 1),
          compared: w(t0 + 200 * hour, t0 + 368 * hour + 1),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "compared of 168 hours and 1 ms",
        {
          baseline: w(t0, t0 + four),
          compared: w(t0 + 200 * hour, t0 + 368 * hour + 1),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "21,600,000 ms against 21,600,001 ms",
        {
          baseline: w(t0, t0 + 21_600_000),
          compared: w(at8, at8 + 21_600_001),
          changeAt: null,
        },
        "The two selections must be of equal length.",
      ],
      [
        "another experiment with a change time",
        {
          baseline: w(t0, t0 + four),
          compared: w(t0 + four, at8, "y"),
          changeAt: t0 + four,
        },
        "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's.",
      ],
      [
        "a change time inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: t0 + four + 0.5 },
        changeRule,
      ],
      [
        "a change time not a number",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: Number.NaN },
        changeRule,
      ],
      [
        "a change time 1 ms after 9999",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: latest + 1 },
        changeRule,
      ],
      [
        "a change time 1 ms before 0000",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: earliest - 1 },
        changeRule,
      ],
    ];
    for (const [name, request, text] of rows) {
      const { reads, error } = await attempt(request);
      expect([name, error?.message, reads]).toEqual([
        name,
        typeof text === "string" ? text : expect.stringMatching(text),
        0,
      ]);
      expect(error).toBeInstanceOf(RangeError);
    }
    // The controls: equal selections off the whole hour, 168 hours long, and a change time at a
    // millisecond off the hour, are read and answered.
    for (const request of [
      { baseline: w(t0 + 1, t0 + four + 1), compared: w(at8 + 7, at8 + four + 7), changeAt: null },
      {
        baseline: w(t0, t0 + 168 * hour),
        compared: w(t0 + 200 * hour, t0 + 368 * hour),
        changeAt: null,
      },
      { baseline: w(t0, t0 + four), compared: w(t0 + four + 1, at8 + 1), changeAt: t0 + four + 1 },
    ]) {
      const answered = await attempt(request);
      expect([answered.error, answered.reads]).toEqual([null, 10]);
    }
  });

  test("two valid selections of unequal length are refused before any read, with the rule's words", async () => {
    // 4 hours against 8; 1 ms against 2 ms; and 21,600,000 ms against 21,600,001 ms.
    const of = (from: number, ms: number) => ({ ref: "x", from, to: from + ms });
    for (const [a, b] of [
      [4 * hour, 8 * hour],
      [8 * hour, 4 * hour],
      [1, 2],
      [21_600_000, 21_600_001],
      [21_600_001, 21_600_000],
    ] as const) {
      const { reads, error } = await attempt({
        baseline: of(t0, a),
        compared: of(t0 + 8 * hour, b),
        changeAt: null,
      });
      expect(error).toBeInstanceOf(RangeError);
      // The refusal names its rule (API design, "The comparison").
      expect([a, b, error?.message]).toEqual([a, b, "The two selections must be of equal length."]);
      expect(reads).toBe(0);
    }
    // The controls: 8 hours against 8, and 21,600,001 ms against 21,600,001 ms, are read, 5 windows
    // each, and answered.
    for (const ms of [8 * hour, 21_600_001]) {
      const control = await attempt({
        baseline: of(t0, ms),
        compared: of(t0 + 8 * hour, ms),
        changeAt: null,
      });
      expect([ms, control]).toEqual([ms, { reads: 10, error: null }]);
    }
  });

  test("the first and the last millisecond of the four-digit years are read, and 1 ms outside them is refused before any read", async () => {
    // API design, "The comparison": a bound or a change time is an RFC 3339 UTC time, which has a
    // four-digit year: from 0000-01-01T00:00:00Z (-62167219200000 ms) to 9999-12-31T23:59:59.999Z
    // (253402300799999 ms).
    const four = 4 * hour;
    const first = { ref: "x", from: earliest, to: earliest + four };
    const last = { ref: "x", from: latest - four, to: latest };
    const answer = await readComparison((_ref, from, to) => Promise.resolve(item(from, to)), {
      baseline: first,
      compared: last,
      changeAt: null,
    });
    expect(answer.selections.map((s) => [s.from, s.to])).toEqual([
      ["0000-01-01T00:00:00Z", "0000-01-01T04:00:00Z"],
      ["9999-12-31T19:59:59.999Z", "9999-12-31T23:59:59.999Z"],
    ]);
    for (const changeAt of [earliest, latest]) {
      const changed = await readComparison((_ref, from, to) => Promise.resolve(item(from, to)), {
        ...beforeAfter,
        changeAt,
      });
      expect(changed.change_at).toBe(
        changeAt === earliest ? "0000-01-01T00:00:00Z" : "9999-12-31T23:59:59.999Z"
      );
    }
    // Each selection 1 ms outside: starting 1 ms before 0000, or ending 1 ms after 9999.
    const before = { ref: "x", from: earliest - 1, to: earliest - 1 + four };
    const after = { ref: "x", from: latest + 1 - four, to: latest + 1 };
    const pairs: [ComparisonRequest["baseline"], ComparisonRequest["compared"]][] = [
      [before, last],
      [first, after],
      [after, first],
      [last, before],
    ];
    for (const [baseline, compared] of pairs) {
      const far = await attempt({ baseline, compared, changeAt: null });
      expect([far.reads, far.error?.message]).toEqual([0, expect.stringMatching(boundRule)]);
      expect(far.error).toBeInstanceOf(RangeError);
    }
    for (const changeAt of [latest + 1, earliest - 1, Number.NaN, Number.POSITIVE_INFINITY]) {
      const far = await attempt({ ...beforeAfter, changeAt });
      expect([changeAt, far.reads, far.error?.message]).toEqual([
        changeAt,
        0,
        expect.stringMatching(changeRule),
      ]);
      expect(far.error).toBeInstanceOf(RangeError);
    }
  });

  test("before and after compares one experiment: another experiment is refused before any read", async () => {
    // API design, "The comparison": with a change time, a compared experiment that is
    // not the baseline's is refused, and experiment values compare as written.
    for (const ref of ["y", "EXP/experiment:x"]) {
      const { reads, error } = await attempt({
        ...beforeAfter,
        compared: { ...beforeAfter.compared, ref },
      });
      expect(reads).toBe(0);
      expect(error).toBeInstanceOf(RangeError);
      expect(error?.message).toContain("one experiment");
    }
    // The controls: one experiment before and after, and two experiments with no change time.
    expect(await attempt(beforeAfter)).toEqual({ reads: 10, error: null });
    expect(
      await attempt({
        ...beforeAfter,
        compared: { ...beforeAfter.compared, ref: "y" },
        changeAt: null,
      })
    ).toEqual({ reads: 10, error: null });
  });

  /** Two selections of `ms` ms each, 200 hours apart, with no change time. */
  const twoOf = (ms: number): ComparisonRequest => ({
    baseline: { ref: "x", from: t0, to: t0 + ms },
    compared: { ref: "x", from: t0 + 200 * hour, to: t0 + 200 * hour + ms },
    changeAt: null,
  });

  test("a selection longer than 168 hours (7 days) is refused before any read, and one of 168 hours is read and answered", async () => {
    // The framework, "The comparison": a window is up to 7 days (168 hours); a longer one, such as
    // 172 hours or 168 hours and 1 ms, is refused.
    expect(await attempt(twoOf(168 * hour))).toEqual({ reads: 10, error: null });
    for (const ms of [172 * hour, 168 * hour + 1]) {
      const refused = await attempt(twoOf(ms));
      expect(refused.reads).toBe(0);
      expect(refused.error).toBeInstanceOf(RangeError);
      expect([ms, refused.error?.message]).toEqual([
        ms,
        "A selection must be at most 168 hours (7 days) long.",
      ]);
    }
  });

  test("a selection of zero or negative length is refused before any read, and one of positive length is read", async () => {
    // A window's start is before its end (API design, the item route's windows), and the
    // refusal names that rule.
    expect(await attempt(twoOf(4 * hour))).toEqual({ reads: 10, error: null });
    for (const ms of [0, -1, -4 * hour]) {
      const refused = await attempt(twoOf(ms));
      expect(refused.reads).toBe(0);
      expect(refused.error?.message).toContain("end after it starts");
    }
  });

  test("a selection of any whole number of milliseconds from 1 to 168 hours is read and answered", async () => {
    // API design, "The comparison": a length needs only to be positive and at most 168 hours; it
    // need not be a whole number of hours, nor a multiple of 4 hours or of 4 ms.
    for (const ms of [6 * hour, 5 * hour, 3 * hour, 7 * 60_000, 1_001, 3, 2, 1])
      expect([ms, await attempt(twoOf(ms))]).toEqual([ms, { reads: 10, error: null }]);
  });

  test("the method preserves the numeric margin field", async () => {
    for (const margin of [1, 1.5, 1.25]) {
      const d = { ...design, margin };
      const answer = await readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to)),
        beforeAfter,
        d
      );
      expect(answer.method.margin).toBe(margin);
    }
  });

  test("with both tool flags set, a tool share's value reason is tools_unknown, and the verdict's reason follows the case order", async () => {
    // The API design: tools_unknown first. Two selections, so every period counts. The
    // compared whole has both flags; the baseline period from 01:00Z to 02:00Z has
    // tools_work_unknown alone. Case 4 looks at the compared whole before any period.
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const total =
          from === t0 + 4 * hour && to === t0 + 8 * hour
            ? { ...one.total, tools_unknown: "LIST-WHOLE", tools_work_unknown: "WORK-WHOLE" }
            : from === t0 + hour && to === t0 + 2 * hour
              ? { ...one.total, tools_work_unknown: "WORK-PERIOD" }
              : one.total;
        return Promise.resolve({ ...one, total });
      },
      { ...beforeAfter, changeAt: null },
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = find(answer, name);
      expect([m.verdict, m.compared]).toEqual(["not_verifiable", null]);
      expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.reason]).toEqual([
        null,
        "LIST-WHOLE",
        "The spread is unknown: the period from 2026-12-27T01:00:00Z to 2026-12-27T02:00:00Z has no value (WORK-PERIOD).",
        "LIST-WHOLE",
      ]);
    }
  });

  describe("each selection and period shows its roles' work", () => {
    test("a role with known work, read through the window's end, has a null reason", async () => {
      const answer = await readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to)),
        beforeAfter
      );
      expect(windowsOf(answer)).toHaveLength(10);
      for (const w of windowsOf(answer)) {
        const { roles } = item(Date.parse(w.from), Date.parse(w.to));
        expect(w.roles).toEqual(
          roles.map((r) => ({ role: r.role, work_ms: r.parts.work ?? null, work_ms_reason: null }))
        );
      }
    });

    test("a role whose work is null keeps its work's reason from the item route, or gets one when the route gives none", async () => {
      // Each role's waiting is null too, with its own reason listed first: only the reason of the
      // part `work` is the reason of the role's work.
      const answer = await readComparison((_ref, from, to) => {
        const one = item(from, to);
        return Promise.resolve({
          ...one,
          roles: [
            {
              role: "implementer",
              parts: { work: null, waiting: null },
              parts_unknown: [
                { part: "waiting", reason: "IMPLEMENTER-WAITING" },
                { part: "work", reason: "IMPLEMENTER-WORK" },
              ],
            },
            {
              role: "reviewer",
              parts: { work: null, waiting: null },
              parts_unknown: [{ part: "waiting", reason: "REVIEWER-WAITING" }],
            },
          ],
        });
      }, beforeAfter);
      for (const w of windowsOf(answer)) {
        const [implementer, reviewer] = w.roles;
        expect(implementer).toEqual({
          role: "implementer",
          work_ms: null,
          work_ms_reason: "IMPLEMENTER-WORK",
        });
        expect(reviewer?.work_ms).toBeNull();
        expectReason(reviewer?.work_ms_reason);
        expect(words(reviewer?.work_ms_reason)).toContain("reviewer");
        expect(reviewer?.work_ms_reason).not.toContain("REVIEWER-WAITING");
      }
    });

    test("when a window's session read fails, its roles are empty and each role share there is null with the window's work reason", async () => {
      // Two selections, so each period gives the spread: in the baseline
      // period from 01:00Z to 02:00Z the item route gives no roles and no work.
      const answer = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          if (from !== t0 + hour || to !== t0 + 2 * hour) return Promise.resolve(one);
          return Promise.resolve({
            ...one,
            total: {
              ...one.total,
              parts: { ...one.total.parts, work: null },
              parts_unknown: [
                ...one.total.parts_unknown,
                { part: "work", reason: "SESSIONS-READ-FAILED" },
              ],
            },
            roles: [],
          });
        },
        { ...beforeAfter, changeAt: null },
        met
      );
      const period = answer.selections[0]?.periods[1];
      expect(period?.roles).toEqual([]);
      expect(period?.work_ms_reason).toBe("SESSIONS-READ-FAILED");
      for (const name of ["role_share:implementer", "role_share:reviewer"]) {
        const m = find(answer, name);
        expect(m.verdict).toBe("not_verifiable");
        expect(m.spread_reason).toContain("SESSIONS-READ-FAILED");
        expect(m.reason).toBe(m.spread_reason);
      }
    });

    test("when the session records are read short or never read, each share keeps the reasons of its inputs", async () => {
      // API design, "The comparison": when `open_ms` is null, each part and tool share is null with
      // `open_ms_unknown` as its reason, and when the share's own input is null too, with both, the
      // input's own first; when the sessions read fails, each role share is null with the work's
      // reason. In the baseline, from 00:00Z to 04:00Z, the agent time open and the work are null,
      // the item route gives no roles, and the session records are read short or never read.
      const cases = [
        [
          source(t0 + 2 * hour, "SESSIONS-SHORT"),
          `The session records are read only through ${iso(t0 + 2 * hour)}: SESSIONS-SHORT.`,
        ],
        [source(null, "SESSIONS-FAILED"), "The session records are never read: SESSIONS-FAILED."],
      ] as const;
      for (const [sessions, short] of cases) {
        const answer = await readComparison(
          (_ref, from, to) => {
            const one = item(from, to);
            if (from >= t0 + 4 * hour) return Promise.resolve(one);
            return Promise.resolve({
              ...one,
              total: {
                ...one.total,
                open_ms: null,
                open_ms_unknown: "OPEN-NULL",
                parts: { ...one.total.parts, work: null },
                parts_unknown: [...one.total.parts_unknown, { part: "work", reason: "WORK-NULL" }],
              },
              roles: [],
              sources: sources({ sessions }),
            });
          },
          beforeAfter,
          met
        );
        const [baseline] = answer.selections;
        expect([baseline?.open_ms_unknown, baseline?.roles]).toEqual(["OPEN-NULL", []]);
        expect(baseline?.work_ms_reason).toBe(`${short} WORK-NULL`);
        const reasons = Object.fromEntries(
          answer.measures.map((m) => [m.measure, m.baseline_reason])
        );
        expect(reasons).toMatchObject({
          "part_share:waiting": `${short} OPEN-NULL`,
          "tool_share:bash": `${short} OPEN-NULL`,
          "part_share:build_wait": `${short} No build wait facts yet. OPEN-NULL`,
          "role_share:implementer": `${short} WORK-NULL`,
          "role_share:reviewer": `${short} WORK-NULL`,
        });
      }
    });

    test("two reasons of the item route stay apart: a reason with no full stop is followed by a semicolon, a sentence by a space", async () => {
      const work = "the work recovery read failed for 2 sessions";
      const open =
        "the store does not yet show whether its records of which sessions belong to the experiment are complete";
      const unread = "the tool calls of box-1 were not read";
      const answer = await readComparison((_ref, from, to) => {
        const one = item(from, to);
        if (from >= t0 + 4 * hour) return Promise.resolve(one);
        return Promise.resolve({
          ...one,
          total: {
            ...one.total,
            open_ms: null,
            open_ms_unknown: open,
            parts: { ...one.total.parts, work: null },
            parts_unknown: [...one.total.parts_unknown, { part: "work", reason: work }],
            tools: one.total.tools.map((tool) =>
              tool.class === "bash"
                ? { ...tool, ms: "y" as unknown as number, starts: "x" as unknown as number }
                : tool
            ),
            tools_unknown: unread,
          },
        });
      }, beforeAfter);
      expect(find(answer, "part_share:work").baseline_reason).toBe(
        "the work recovery read failed for 2 sessions; the store does not yet show whether its records of which sessions belong to the experiment are complete"
      );
      expect(answer.selections[0]?.tools_unknown).toBe(
        'the tool calls of box-1 were not read; The item route gives tool ms for the class bash as "y", which is not a finite number. The item route gives tool starts for the class bash as "x", which is not a finite number.'
      );
      expect([work, open, unread].every((reason) => !reason.endsWith("."))).toBe(true);
    });

    test("a role's work from session records read short of the window's end stays as read, with the source and its time beside it", async () => {
      // The compared selection runs from 04:00Z to 08:00Z; the session records were read through
      // 06:00Z, so the compared whole and its last two periods are cut short.
      const behind = source(t0 + 6 * hour, "the sessions are behind");
      const answer = await readComparison(
        (_ref, from, to) =>
          Promise.resolve(item(from, to, { sources: sources({ sessions: behind }) })),
        beforeAfter
      );
      const [before, after] = answer.selections;
      if (before === undefined || after === undefined) throw new Error("two selections");
      for (const w of [before, ...before.periods, after.periods[0], after.periods[1]])
        for (const r of w?.roles ?? []) expect(r.work_ms_reason).toBeNull();
      for (const w of [after, after.periods[2], after.periods[3]]) {
        if (w === undefined) throw new Error("a compared window");
        const { roles } = item(Date.parse(w.from), Date.parse(w.to));
        expect(w.roles.map((r) => r.work_ms)).toEqual(roles.map((r) => r.parts.work ?? null));
        for (const r of w.roles) {
          expect(words(r.work_ms_reason)).toContain("session");
          expect(r.work_ms_reason).toContain(behind.observed_at as string);
          expect(r.work_ms_reason).toContain("the sessions are behind");
        }
      }
    });
  });
});
