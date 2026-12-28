import { describe, expect, test } from "bun:test";
import { type ComparisonRequest, type Design, design, type MeasureResult } from "./method";
import {
  type ComparisonAnswer,
  type ItemNumbers,
  type ItemParts,
  type ItemSource,
  type ItemSources,
  type ReadItem,
  readComparison,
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
// the measures it feeds not verifiable, with its reason; the proof minimum blocks only the proof
// rates, and each time-split measure needs its own hours minimum, which
// `method.smallest_open_hours` shows.

const hour = 3_600_000;
const t0 = Date.parse("2026-12-27T00:00:00Z");
const iso = (ms: number) => new Date(ms).toISOString();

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
 * f = -1, 0, 0, 1 for h mod 4 = 0, 1, 2, 3: 5 + f delivered proofs; 10 h of agent time open; work
 * 8 + 0.2f h, of it model work 5 + 0.1f h; waiting 2 - 0.2f h; bash calls open 4 + 0.2f h with
 * 2 + 0.1f h of tool work, and edit calls open 3 h with 1 h of tool work; the implementer's work
 * 6 + 0.2f h and the reviewer's 2 h; $100 + 10f. Build waits are null. A whole 4-hour selection
 * holds 20 proofs, 40 h open, 32 h of work (20 h model work), 8 h of waiting, bash work 8 h (16 h
 * open), edit work 4 h (12 h open), the implementer 24 h, the reviewer 8 h, and $400.
 */
function item(from: number, to: number, over: Partial<ItemNumbers> = {}): ItemNumbers {
  const sum = { proofs: 0, work: 0, model: 0, waiting: 0, bash: 0, implementer: 0, usd: 0 };
  const hours = (to - from) / hour;
  for (let start = from; start < to; start += hour) {
    const h = Math.round((start - t0) / hour);
    const f = [-1, 0, 0, 1][((h % 4) + 4) % 4] as number;
    sum.proofs += 5 + f;
    sum.work += 8 + 0.2 * f;
    sum.model += 5 + 0.1 * f;
    sum.waiting += 2 - 0.2 * f;
    sum.bash += 2 + 0.1 * f;
    sum.implementer += 6 + 0.2 * f;
    sum.usd += 100 + 10 * f;
  }
  return {
    delivered: { proofs: sum.proofs, reason: null },
    total: {
      open_ms: 10 * hour * hours,
      open_ms_unknown: null,
      parts: {
        work: sum.work * hour,
        model_work: sum.model * hour,
        waiting: sum.waiting * hour,
        build_wait: null,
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

/** Before and after at 04:00Z: the smallest number is 20, and each selection holds 20. */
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

// The shipped design gives an hours minimum only to the share of waiting with two selections
// (4,096 h, which a selection here holds only where a test gives it that much agent time), so a
// test that expects a time-split verdict, or the reason of an unknown input to one, passes `met`
// (except the tests of the shipped design itself): a minimum of 40 h for each time-split measure of
// the item answer, which each 4-hour selection's 40 h of agent time open meets exactly.
const timeSplit = [
  "part_share:work",
  "part_share:model_work",
  "part_share:waiting",
  "part_share:build_wait",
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

describe("readComparison", () => {
  /**
   * The item route for two experiments whose answers differ: `exp-alpha-01` delivers 10 proofs in
   * each hour, every other experiment the proofs of `item`. Each read is logged in `calls`.
   */
  const twoExperiments =
    (calls: string[]): ReadItem =>
    (ref, from, to) => {
      calls.push(`${ref} ${iso(from)} ${iso(to)}`);
      const one = item(from, to);
      if (ref !== "exp-alpha-01") return Promise.resolve(one);
      return Promise.resolve({
        ...one,
        delivered: { proofs: (10 * (to - from)) / hour, reason: null },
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
    expect(a?.proofs).toBe(20);
    expect(a?.work_ms).toBeCloseTo(32 * hour, 3);
    expect(a?.usd).toBe(400);
    expect(a?.periods.map((p) => p.proofs)).toEqual([4, 5, 5, 6]);
    expect([b?.proofs, b?.usd]).toEqual([40, 400]);
    expect(b?.periods.map((p) => p.proofs)).toEqual([10, 10, 10, 10]);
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
    // Two selections: the smallest number is 40, so 20 proofs give no verdict.
    expect(answer.method).toMatchObject({ periods: 4, smallest_proofs: 40 });
    expect(answer.form).toBe("two_selections");
    expect(answer.change_at).toBeNull();
    expect(words(find(answer, "proofs_per_agent_hour").reason)).toContain("40");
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
      answer.selections.map((s) => [s.experiment, s.proofs, s.periods.map((p) => p.proofs)])
    ).toEqual([
      ["EXP/experiment:exp-alpha-02", 20, [4, 5, 5, 6]],
      ["exp-alpha-01", 40, [10, 10, 10, 10]],
    ]);
  });

  test("an 8-hour selection is read as its whole window and 4 periods of 2 hours, each period over its whole window", async () => {
    // The framework, "The spread": 4 periods of equal length, each a whole number of hours. Each
    // 2-hour period holds 20 h of agent time open (10 h in each hour) and the proofs of its two
    // hours: 4 + 5 = 9 in the first and third, 5 + 6 = 11 in the second and fourth.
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
      expect([s?.open_ms, s?.proofs]).toEqual([80 * hour, 40]);
      expect(
        s?.periods.map((p) => [Date.parse(p.from), Date.parse(p.to), p.open_ms, p.proofs])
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
    // Each window's bounds as RFC 3339 UTC times, each a whole hour (API design, "The
    // comparison"): the whole window first, then its 4 periods.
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

  test("the shipped design: smallest_open_hours names each time-split measure with null, and none has a verdict", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter
    );
    expect(answer.method.smallest_open_hours).toEqual({
      "part_share:build_wait": null,
      "part_share:model_work": null,
      "part_share:waiting": null,
      "part_share:work": null,
      "role_share:implementer": null,
      "role_share:reviewer": null,
      "tool_share:bash": null,
      "tool_share:edit": null,
    });
    const shares = answer.measures.filter((m) => !m.measure.startsWith("proofs_"));
    expect(shares).toHaveLength(8);
    for (const m of shares) {
      // The reason names the measure and the form, and says in the framework's words (case 3)
      // that the measure has no smallest agent time open.
      expect(m.verdict).toBe("not_verifiable");
      expect(words(m.reason)).toContain(m.measure);
      expect(m.reason).toContain("before and after");
      expect(m.reason).toContain("no smallest agent time open");
    }
    // 20 / 32 h = 0.625 and 20 / $400 = 0.05 in both selections: the proof rates keep their
    // verdicts.
    expect(find(answer, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
    expect(find(answer, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
  });

  test("a measure with no hours minimum gives that reason before an unknown agent time, which stays its value's reason", async () => {
    // Case 3 for a time-split measure (framework and API design, "The comparison"): the measure
    // has no smallest agent time open for the form, then a selection's agent time open is
    // unknown. The shipped design has no minimum before and after; the item route gives
    // the baseline's agent time as null, with its reason.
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
      expect(m.reason).toContain("no smallest agent time open");
      expect(m.reason).not.toContain(unknown);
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
    const none = {
      "part_share:build_wait": null,
      "part_share:model_work": null,
      "part_share:waiting": null,
      "part_share:work": null,
      "role_share:implementer": null,
      "role_share:reviewer": null,
      "tool_share:bash": null,
      "tool_share:edit": null,
    };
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
    // 0.78 to 0.82; bash: 8 h of 40 h = 0.2 in both, periods 0.19 to 0.21: too small to tell.
    expect(find(before, "part_share:work").verdict).toBe("too_small_to_tell");
    expect(find(before, "tool_share:bash").verdict).toBe("too_small_to_tell");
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
    // and the difference is 0, inside the periods' range 0.22 - 0.18: too small to tell.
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
    expect(find(at, "part_share:waiting").verdict).toBe("too_small_to_tell");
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

    test("a measure with no hours minimum gives that reason, not the short read", async () => {
      const work = find(await two(5000, 5000), "part_share:work");
      expect(work.verdict).toBe("not_verifiable");
      expect(work.reason).toContain("no smallest agent time open");
      expect(work.reason).not.toContain(short);
    });
  });

  describe("a short read of the merge facts decides a proof rate only at case 4, after the proof minimum", () => {
    // API design, "The comparison": case 3 for a proof rate is the
    // baseline's and then the compared selection's `proofs` null or under `smallest_proofs`, and a
    // short read keeps `proofs` as read and decides only at case 4. Two selections and the shipped
    // design: 40 delivered proofs. The baseline runs from 00:00Z to 04:00Z, and its merge facts are
    // read only through 02:30Z, inside it, unless `readShort` is false; the compared selection runs
    // from 08:00Z to 12:00Z and is read through its end. Each whole holds the count given here.
    const short = "the merge facts stopped early";
    const two = (baselineProofs: number, comparedProofs: number, readShort = true) =>
      readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          const compared = from >= t0 + 8 * hour;
          const read =
            compared || !readShort
              ? one
              : { ...one, sources: sources({ merges: source(t0 + 2.5 * hour, short) }) };
          if (to - from !== 4 * hour) return Promise.resolve(read);
          const proofs = compared ? comparedProofs : baselineProofs;
          return Promise.resolve({ ...read, delivered: { proofs, reason: null } });
        },
        {
          baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        }
      );
    const rates = (answer: ComparisonAnswer) =>
      ["proofs_per_agent_hour", "proofs_per_dollar"].map((name) => find(answer, name));

    test("a baseline of 40 read short and a compared selection of 39: the reason names the compared selection's 39, fewer than 40", async () => {
      const answer = await two(40, 39);
      expect(answer.selections[0]?.proofs).toBe(40);
      expect(answer.selections[0]?.proofs_reason).toContain(short);
      for (const m of rates(answer)) {
        expect(m.verdict).toBe("not_verifiable");
        expect(words(m.reason)).toEqual(expect.arrayContaining(["compared", "39", "40"]));
        expect(m.reason).not.toContain(short);
        expect(m.baseline_reason).toContain(short);
      }
    });

    test("a baseline of 39 read short: the reason is its 39 delivered proofs, fewer than 40, not unknown proofs", async () => {
      for (const m of rates(await two(39, 40))) {
        expect(m.verdict).toBe("not_verifiable");
        expect(words(m.reason)).toEqual(expect.arrayContaining(["baseline", "39", "40"]));
        expect(m.reason).not.toContain("unknown");
        expect(m.reason).not.toContain(short);
      }
    });

    test("a baseline of 39 read short and a compared selection of 45: case 3 gives the baseline's count as read, and each number keeps its own reason", async () => {
      const answer = await two(39, 45);
      const baseline = answer.selections[0];
      expect(baseline?.proofs).toBe(39);
      expect(baseline?.proofs_reason).toContain(short);
      // The merge facts are read through 02:30Z: the first two periods are covered, and the last
      // two are read short.
      expect(baseline?.periods.map((p) => p.proofs_reason)).toEqual([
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
      for (const m of rates(answer)) {
        // Case 3 decides: the baseline's 39 delivered proofs, as read, are fewer than 40.
        expect(m.verdict).toBe("not_verifiable");
        expect(words(m.reason)).toEqual(expect.arrayContaining(["baseline", "39", "40"]));
        expect(m.reason).toContain("fewer than 40");
        expect(words(m.reason)).not.toContain("compared");
        // Beside it, each number keeps its own reason: the baseline's whole is read short to the
        // time its merge facts give, the compared selection's is known, and the spread is unknown
        // at the first period read short.
        expect(m.baseline).toBeNull();
        expect(m.baseline_reason).toContain(short);
        expect(m.baseline_reason).toContain(iso(t0 + 2.5 * hour));
        expect(m.compared).not.toBeNull();
        expect(m.compared_reason).toBeNull();
        expect(m.spread).toBeNull();
        for (const named of [third.from, third.to, short]) expect(m.spread_reason).toContain(named);
      }
    });

    test("at or above 40, the short read still blocks both proof rates, at case 4", async () => {
      // Case 4 of the framework: a number the measure needs was read only to a time before the end
      // of the window. The reason names the source and the time it was read through, then the
      // source's own reason, then the item route's reason for the number, which a known count
      // does not have.
      const shortRead = `The merge facts are read only through ${iso(t0 + 2.5 * hour)}: ${short}.`;
      for (const baseline of [40, 45]) {
        for (const m of rates(await two(baseline, 40))) {
          expect(m.verdict).toBe("not_verifiable");
          expect(m.reason).toBe(shortRead);
          expect(m.baseline_reason).toBe(shortRead);
        }
      }
      // A null cost whose model calls were read short: 40 proofs in each selection, read through
      // the end, so case 4 decides the proofs per dollar with the cost's two reasons, the short
      // read first and the item route's after it.
      const calls = "the model calls stopped early";
      const costAnswer = await readComparison(
        (_ref, from, to) => {
          const proofs = to - from === 4 * hour ? 40 : 10;
          const one = { ...item(from, to), delivered: { proofs, reason: null } };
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
      const dollar = find(costAnswer, "proofs_per_dollar");
      const costReason = `The model calls are read only through ${iso(t0 + 2.5 * hour)}: ${calls}. COST-NOT-IN-STORE`;
      expect([dollar.verdict, dollar.reason, dollar.baseline_reason]).toEqual([
        "not_verifiable",
        costReason,
        costReason,
      ]);
      // The control: read through its end, the same baseline of 40 gets a verdict.
      for (const m of rates(await two(40, 40, false))) expect(m.verdict).not.toBe("not_verifiable");
    });

    test("a known count, cost or agent time with a note from the item route is used, not read as a short read", async () => {
      // The framework: a number is unknown when the route gives it as null. Before and after with
      // every minimum met, so each measure that the note could block has a verdict.
      const noted = await readComparison(
        (_ref, from, to) => {
          const one = item(from, to);
          return Promise.resolve({
            ...one,
            delivered: { ...one.delivered, reason: "PROOFS-NOTE" },
            cost: { ...one.cost, usd_unknown: "USD-NOTE" },
            total: { ...one.total, open_ms_unknown: "OPEN-NOTE" },
          });
        },
        beforeAfter,
        met
      );
      for (const name of [
        "proofs_per_agent_hour",
        "proofs_per_dollar",
        "part_share:work",
        "tool_share:bash",
      ]) {
        const m = find(noted, name);
        expect(m.verdict).not.toBe("not_verifiable");
        expect([m.baseline_reason, m.compared_reason, m.reason]).toEqual([null, null, null]);
      }
      // A note beside a known number is no reason of it, so `proofs_reason` and `usd_reason` stay
      // null. The API keeps the agent time's note in `open_ms_unknown`, as the item route gives it,
      // and `open_ms_reason` names only a short read.
      expect(
        noted.selections.map((s) => [
          s.proofs_reason,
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

  describe("a short read of the model calls decides the proof rate per dollar only at case 4, after the proof minimum", () => {
    // API design, "The comparison": case 3 for a proof rate is the baseline's and then the compared
    // selection's `proofs` null or under `smallest_proofs`, and a short read keeps the cost as read
    // and decides only at case 4. Two selections and the shipped design: 40 delivered proofs. The
    // baseline runs from 00:00Z to 04:00Z and the compared selection from 08:00Z to 12:00Z; the
    // model calls of the selection that `short` names are read only through 2 hours after its
    // start, so its third and fourth periods are read short too. Each whole holds the count given.
    const calls = "the model calls stopped early";
    const two = (baselineProofs: number, comparedProofs: number, short: "baseline" | "compared") =>
      readComparison(
        (_ref, from, to) => {
          const compared = from >= t0 + 8 * hour;
          const start = compared ? t0 + 8 * hour : t0;
          const one = item(from, to);
          const read =
            compared === (short === "compared")
              ? { ...one, sources: sources({ calls: source(start + 2 * hour, calls) }) }
              : one;
          if (to - from !== 4 * hour) return Promise.resolve(read);
          const proofs = compared ? comparedProofs : baselineProofs;
          return Promise.resolve({ ...read, delivered: { proofs, reason: null } });
        },
        {
          baseline: { ref: "x", from: t0, to: t0 + 4 * hour },
          compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
          changeAt: null,
        }
      );
    const fewer = (name: string, proofs: number) =>
      `The ${name} selection has ${proofs} delivered proofs, fewer than 40, the smallest number for the two-selection form.`;
    const starts = { baseline: t0, compared: t0 + 8 * hour };
    const shortRead = (short: "baseline" | "compared") =>
      `The model calls are read only through ${iso(starts[short] + 2 * hour)}: ${calls}.`;
    const spreadReason = (short: "baseline" | "compared") => {
      const from = new Date(starts[short] + 2 * hour).toISOString().replace(".000Z", "Z");
      const to = new Date(starts[short] + 3 * hour).toISOString().replace(".000Z", "Z");
      return `The spread is unknown: the period from ${from} to ${to} has no value (${shortRead(short)}).`;
    };
    const reasons = (m: MeasureResult) => ({
      verdict: m.verdict,
      baseline_reason: m.baseline_reason,
      compared_reason: m.compared_reason,
      spread_reason: m.spread_reason,
      reason: m.reason,
    });

    test("a baseline of 39 delivered proofs gives its case-3 reason, whichever selection's calls are read short", async () => {
      for (const short of ["baseline", "compared"] as const) {
        const answer = await two(39, 45, short);
        expect(reasons(find(answer, "proofs_per_dollar"))).toEqual({
          verdict: "not_verifiable",
          baseline_reason: short === "baseline" ? shortRead(short) : null,
          compared_reason: short === "compared" ? shortRead(short) : null,
          spread_reason: spreadReason(short),
          reason: fewer("baseline", 39),
        });
        expect(find(answer, "proofs_per_agent_hour").reason).toBe(fewer("baseline", 39));
      }
    });

    test("a compared selection of 39 delivered proofs gives its case-3 reason, whichever selection's calls are read short", async () => {
      for (const short of ["baseline", "compared"] as const) {
        const answer = await two(40, 39, short);
        expect(reasons(find(answer, "proofs_per_dollar"))).toEqual({
          verdict: "not_verifiable",
          baseline_reason: short === "baseline" ? shortRead(short) : null,
          compared_reason: short === "compared" ? shortRead(short) : null,
          spread_reason: spreadReason(short),
          reason: fewer("compared", 39),
        });
        expect(find(answer, "proofs_per_agent_hour").reason).toBe(fewer("compared", 39));
      }
    });

    test("at 40 delivered proofs in each selection, the short read decides the proof rate per dollar at case 4, and only it", async () => {
      for (const short of ["baseline", "compared"] as const) {
        const answer = await two(40, 40, short);
        expect(reasons(find(answer, "proofs_per_dollar"))).toEqual({
          verdict: "not_verifiable",
          baseline_reason: short === "baseline" ? shortRead(short) : null,
          compared_reason: short === "compared" ? shortRead(short) : null,
          spread_reason: spreadReason(short),
          reason: shortRead(short),
        });
        expect(find(answer, "proofs_per_agent_hour").verdict).not.toBe("not_verifiable");
      }
    });
  });

  test("the rule states the design's margin, and the minimum and the spread of the answer's form, in the framework's terms", async () => {
    // The framework, "The comparison": a difference is real only when its absolute value is larger
    // than the margin times the spread; the spread is the before selection's before and after, and
    // the larger of the two selections' spreads with two selections; 4 periods; the proof minimum
    // of the form, 20 before and after and 40 with two selections. Case 4 includes a number whose
    // source "was read only to a time before the end of the window".
    const rule = async (d: Design, changeAt: number | null) =>
      (
        await readComparison(
          (_ref, from, to) => Promise.resolve(item(from, to)),
          { ...beforeAfter, changeAt },
          d
        )
      ).method.rule;
    const before = await rule(design, beforeAfter.changeAt);
    const two = await rule(design, null);
    for (const text of [before, two]) {
      expect(text).toContain("larger than");
      expect(text).toContain("read only to a time before the end of the window");
    }
    expect(before).toContain("before selection");
    expect(two).toContain("larger of the two selections' spreads");
    expect(words(before)).toEqual(expect.arrayContaining(["4", "20"]));
    expect(words(before)).not.toContain("40");
    expect(words(two)).toEqual(expect.arrayContaining(["4", "40"]));
    expect(words(two)).not.toContain("20");
    expect(before).toContain("fewer than 20");
    expect(two).toContain("fewer than 40");
    const other = {
      ...design,
      margin: 1.5,
      smallestProofs: { before_after: 24, two_selections: 48 },
    };
    const otherBefore = await rule(other, beforeAfter.changeAt);
    const otherTwo = await rule(other, null);
    expect(otherBefore).toContain("fewer than 24");
    expect(otherTwo).toContain("fewer than 48");
    expect(words(otherBefore)).toContain("1.5");
    expect(words(otherTwo)).toContain("1.5");
    for (const shipped of ["20", "40"]) {
      expect(words(otherBefore)).not.toContain(shipped);
      expect(words(otherTwo)).not.toContain(shipped);
    }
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
    expect(find(answer, "proofs_per_agent_hour").baseline_reason).toBe("WORK-NULL");
    expect(find(answer, "role_share:reviewer").baseline_reason).toBe("ROLE-NULL WORK-NULL");
    expect(find(answer, "role_share:implementer").baseline_reason).toBe("WORK-NULL");
  });

  test("before and after, the smallest number is 20, and the answer gives the change time", async () => {
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to)),
      beforeAfter
    );
    expect(answer.method.smallest_proofs).toBe(20);
    expect(answer.form).toBe("before_after");
    // The request's change time, 04:00Z.
    expect(answer.change_at).toBe("2026-12-27T04:00:00Z");
    // 20 / 32 h = 0.625 both; periods 4/7.8, 5/8, 5/8, 6/8.2 vary: too small to tell.
    expect(find(answer, "proofs_per_agent_hour").baseline).toBeCloseTo(0.625, 12);
    expect(find(answer, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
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
    expect(implementer.verdict).toBe("too_small_to_tell");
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

  test("a period whose tool list is not complete makes each tool share not verifiable", async () => {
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
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain(reason);
    }
    expect(find(answer, "part_share:work").verdict).not.toBe("not_verifiable");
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

    test("before and after, the flag in an after period decides no verdict, and its reason is in no member of a tool share", async () => {
      // Each tool share is the same as with no flag. Bash varies by period: 8 h of 40 h in both
      // selections, too small to tell. Edit has the same share in every period, so case 5 decides.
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
        expect(find(answer, "tool_share:bash").verdict).toBe("too_small_to_tell");
        expect(find(answer, "tool_share:edit").reason).toContain("same value");
      }
    });

    test("with two selections, the flag in one period makes each tool share not verifiable with that reason", async () => {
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
        expect(find(answer, "part_share:work").verdict).not.toBe("not_verifiable");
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
    // 4 parts and 2 tool classes.
    expect(shares).toHaveLength(6);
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
    const perDollar = find(answer, "proofs_per_dollar");
    expect(perDollar.verdict).toBe("not_verifiable");
    expect(perDollar.compared).toBeNull();
    expect(perDollar.reason).toContain("the store's model calls are behind");
    // The baseline's hours end at 04:00Z, before the calls' read at 06:00Z: 20 / $400 = 0.05.
    expect(perDollar.baseline).toBeCloseTo(20 / 400, 12);
    // The selection shows the item route's own number; its sources show the calls' age.
    expect(answer.selections[1]?.usd).toBe(400);
    expect(answer.selections[1]?.sources.calls).toEqual(behind);
    expect(find(answer, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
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
    for (const name of [
      "proofs_per_agent_hour",
      "part_share:work",
      "tool_share:bash",
      "role_share:reviewer",
    ]) {
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain("the session records were never read");
    }
    expect(answer.selections[0]?.work_ms).toBeCloseTo(32 * hour, 3);
    expect(find(answer, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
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
    for (const name of [
      "proofs_per_agent_hour",
      "part_share:work",
      "tool_share:bash",
      "role_share:implementer",
    ]) {
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain("SESSIONS-TO-06");
    }
    // 20 / 32 h before.
    expect(find(answer, "proofs_per_agent_hour").baseline).toBeCloseTo(0.625, 12);
  });

  test("merge facts not read through a window's end make each proof rate not verifiable", async () => {
    // Merge facts feed only the delivered proofs (API design: eligibility is per measure), so
    // merge facts behind make the two proof rates not verifiable, and each time-split measure, whose
    // hours minimum (40 h in `met`) each selection meets, keeps its verdict. Each selection holds 20
    // proofs as read, so the short read decides at case 4, with a reason that
    // names the source and its time (framework, "The verdict").
    const behind = source(t0 + 6 * hour, "the merge facts are behind");
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources({ merges: behind }) })),
      beforeAfter,
      met
    );
    // The compared selection ends at 08:00Z, after the merge facts' read at 06:00Z.
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.baseline_reason).toBeNull();
      expect(m.compared_reason).toBe(m.reason);
      expect(m.reason).toContain(behind.observed_at as string);
      expect(m.reason).toContain("the merge facts are behind");
    }
    // Work: 32 h of 40 h = 0.8 in both selections, periods 0.78 to 0.82: too small to tell.
    expect(find(answer, "part_share:work").verdict).toBe("too_small_to_tell");
    expect(find(answer, "tool_share:bash").verdict).toBe("too_small_to_tell");
    expect(find(answer, "role_share:implementer").verdict).toBe("too_small_to_tell");
    expect(answer.selections[1]?.proofs).toBe(20);
    expect(answer.selections[1]?.proofs_reason).toContain("the merge facts are behind");
  });

  test("a source read exactly at a window's end covers that window, and one read 1 ms before its end does not", async () => {
    // The compared selection ends at 08:00Z, and the model calls were read through 08:00Z.
    const answer = await readComparison(
      (_ref, from, to) =>
        Promise.resolve(item(from, to, { sources: sources({ calls: source(t0 + 8 * hour) }) })),
      beforeAfter
    );
    expect(find(answer, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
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
    const dollar = find(early, "proofs_per_dollar");
    expect([dollar.verdict, dollar.compared_reason, dollar.reason]).toEqual([
      "not_verifiable",
      shortRead,
      shortRead,
    ]);
  });

  test("the grade facts and the record read short, or never read, change no number, reason or verdict", async () => {
    // API design, `sources`: `calls` gives the cost, `merges` the delivered proofs and `sessions`
    // the agent time, the parts, the tools and the roles; `grades` and `record` give no number of
    // the comparison. Each window shows its sources as read.
    const late = sources({
      grades: source(t0 + hour, "GRADES-SHORT"),
      record: source(null, "RECORD-NEVER"),
    });
    const read = (given: ItemSources) =>
      readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to, { sources: given })),
        beforeAfter,
        met
      );
    const [short, all] = [await read(late), await read(sources())];
    const withoutSources = (answer: ComparisonAnswer) =>
      answer.selections.map(({ sources: _s, periods, ...s }) => ({
        ...s,
        periods: periods.map(({ sources: _p, ...p }) => p),
      }));
    expect(withoutSources(short)).toEqual(withoutSources(all));
    expect(short.measures).toEqual(all.measures);
    for (const w of windowsOf(short)) expect(w.sources).toEqual(late);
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
        expectBoth(m.reason, "SESSIONS-BEHIND", "ROUTE-TOOL-REASON");
      }
      const work = find(answer, "part_share:work");
      expect(work.verdict).toBe("not_verifiable");
      expect(work.reason).toContain("SESSIONS-BEHIND");
      expect(work.reason).not.toContain("ROUTE-TOOL-REASON");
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

  test("unknown delivered proofs carry the item route's reason into each proof rate", async () => {
    // An unknown proof count blocks only the two proof rates (API design: eligibility is per
    // measure); each time-split measure, whose hours minimum (40 h in `met`) each selection meets,
    // keeps its verdict.
    const reason = "no merge facts in the store yet";
    const answer = await readComparison(
      (_ref, from, to) => Promise.resolve(item(from, to, { delivered: { proofs: null, reason } })),
      beforeAfter,
      met
    );
    expect(answer.selections[0]?.proofs).toBeNull();
    expect(answer.selections[0]?.proofs_reason).toBe(reason);
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      const m = find(answer, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(words(m.reason)).toContain("baseline");
      expect(m.reason).toContain(reason);
    }
    expect(find(answer, "part_share:work").verdict).toBe("too_small_to_tell");
    expect(find(answer, "role_share:implementer").verdict).toBe("too_small_to_tell");
  });

  test("a period whose tool work is unknown makes each tool share not verifiable, and still shows each class's open time", async () => {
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
      expect(find(answer, name).verdict).toBe("not_verifiable");
      expect(find(answer, name).reason).toContain(reason);
    }
    expect(find(answer, "part_share:work").verdict).not.toBe("not_verifiable");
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
        field: "proofs",
        reasonField: "proofs_reason",
        unknown: (one: ItemNumbers, reason: string | null): ItemNumbers => ({
          ...one,
          delivered: { proofs: null, reason },
        }),
        noted: (one: ItemNumbers): ItemNumbers => ({
          ...one,
          delivered: { ...one.delivered, reason: "a note beside a known count" },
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
    // answer here leaves out `delivered.proofs`, `cost.usd`, `total.open_ms` and the part `work`.
    const answer = await readComparison((_ref, from, to) => {
      const one = item(from, to);
      const { work: _work, ...parts } = one.total.parts;
      return Promise.resolve({
        ...one,
        delivered: { reason: null },
        cost: { usd_unknown: null },
        total: { ...one.total, open_ms: undefined, parts },
      } as unknown as ItemNumbers);
    }, beforeAfter);
    expect(windowsOf(answer)).toHaveLength(10);
    for (const w of windowsOf(answer)) {
      for (const n of [w.proofs, w.usd, w.open_ms, w.work_ms]) expect(n).toBeNull();
      for (const reason of [w.proofs_reason, w.usd_reason, w.open_ms_unknown, w.work_ms_reason])
        expectReason(reason);
    }
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar", "part_share:waiting"]) {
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
        source: "merges",
        names: "merge",
        field: "proofs",
        reasonField: "proofs_reason",
        asRead: (one: ItemNumbers) => one.delivered.proofs,
        measures: ["proofs_per_agent_hour", "proofs_per_dollar"],
      },
      {
        source: "calls",
        names: "model",
        field: "usd",
        reasonField: "usd_reason",
        asRead: (one: ItemNumbers) => one.cost.usd,
        measures: ["proofs_per_dollar"],
      },
      {
        source: "sessions",
        names: "session",
        field: "work_ms",
        reasonField: "work_ms_reason",
        asRead: (one: ItemNumbers) => one.total.parts.work ?? null,
        measures: [
          "proofs_per_agent_hour",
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
          expect(m.reason).toContain(why);
          expect(m.baseline_reason).toBeNull();
        }
      });
    }

    test("each source read short changes the reasons of the numbers it gives and no other, and the verdicts only of the measures that use them", async () => {
      // The framework, "The verdict": the session records give the time, the model calls the cost,
      // and the merge facts the delivered proofs. The API design: a short read of the model cost
      // alone touches none of the agent time, the parts and the tools; each number stays as read.
      const feeds = {
        merges: {
          reasons: ["proofs_reason"],
          roles: false,
          uses: (name: string) => name.startsWith("proofs_per_"),
        },
        calls: {
          reasons: ["usd_reason"],
          roles: false,
          uses: (name: string) => name === "proofs_per_dollar",
        },
        sessions: {
          reasons: ["work_ms_reason", "open_ms_reason", "parts_reason", "tools_reason"],
          roles: true,
          uses: (name: string) => name !== "proofs_per_dollar",
        },
      } as const;
      const read = (over: Partial<ItemSources>) =>
        readComparison(
          (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources(over) })),
          beforeAfter,
          met
        );
      const fresh = await read({});
      const reasonFields = [
        "proofs_reason",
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
            x.proofs,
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
            // The compared whole was read short (case 4). A null baseline value comes first in case
            // 4 and still decides; a spread of 0 (case 5) comes after it.
            expect([name, m.measure, m.verdict]).toEqual([name, m.measure, "not_verifiable"]);
            expect(m.compared_reason).toContain("BEHIND");
            if (same.baseline_reason !== null) expect(m.reason).toBe(same.reason);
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
        number: "the delivered proofs",
        source: "merges",
        route: (one) => ({ ...one, delivered: { proofs: null, reason: "ROUTE-REASON" } }),
        shown: (w) => [w.proofs_reason],
        measures: ["proofs_per_agent_hour", "proofs_per_dollar"],
      },
      {
        number: "the model cost",
        source: "calls",
        route: (one) => ({ ...one, cost: { usd: null, usd_unknown: "ROUTE-REASON" } }),
        shown: (w) => [w.usd_reason],
        measures: ["proofs_per_dollar"],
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
        measures: ["proofs_per_agent_hour", "part_share:work"],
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
          expectBoth(m.reason, why, "ROUTE-REASON");
          if (c.divisor) expect(m.compared_reason).toContain(why);
          else expectBoth(m.compared_reason, why, "ROUTE-REASON");
        }
      });
    }

    test("a short read of the model calls alone sets only usd_reason, and only proofs_per_dollar loses its verdict", async () => {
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
      // The delivered proofs come from the merge facts, and the agent time, the parts, the tools and
      // each role's work from the session records: no other reason of any window names the calls.
      for (const w of windowsOf(short)) {
        expect([
          w.proofs_reason,
          w.work_ms_reason,
          w.open_ms_reason,
          w.parts_reason,
          w.tools_reason,
        ]).toEqual([null, null, null, null, null]);
        expect(w.roles.map((r) => r.work_ms_reason)).toEqual([null, null]);
      }
      const perDollar = find(short, "proofs_per_dollar");
      expect(perDollar.verdict).toBe("not_verifiable");
      expect([perDollar.compared_reason, perDollar.reason]).toEqual([shortRead, shortRead]);
      // Every other measure is as with every source read through: the time shares and the proof
      // rate per agent hour keep their verdicts, and some time shares have one.
      const others = fresh.measures.filter((m) => m.measure !== "proofs_per_dollar");
      expect(
        others.some((m) => m.measure.includes("_share:") && m.verdict !== "not_verifiable")
      ).toBe(true);
      expect(short.measures.filter((m) => m.measure !== "proofs_per_dollar")).toEqual(others);
    });
  });

  describe("each number of a measure comes with its own reason", () => {
    test("a null part keeps its reason beside each null number when another reason decides", async () => {
      // 16 delivered proofs in each selection, under 20, and the build wait null in every window
      // with the item route's reason. Under the shipped design the build wait's share has no hours
      // minimum, which decides its verdict.
      const answer = await readComparison((_ref, from, to) => {
        const one = item(from, to);
        const proofs = (one.delivered.proofs ?? 0) - (to - from) / hour;
        return Promise.resolve({ ...one, delivered: { proofs, reason: null } });
      }, beforeAfter);
      const m = find(answer, "part_share:build_wait");
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).not.toContain("No build wait facts yet.");
      for (const reason of [m.baseline_reason, m.compared_reason, m.spread_reason])
        expect(reason).toContain("No build wait facts yet.");
      // The proof minimum decides each proof rate; its numbers are known, so beside them is no
      // reason: 16 / 32 h = 0.5.
      const rate = find(answer, "proofs_per_agent_hour");
      expect(rate.verdict).toBe("not_verifiable");
      expect(words(rate.reason)).toContain("16");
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
      // Each source's observed_at is after every window's end, so each number is covered and each
      // proof rate has its verdict.
      expect(find(answer, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
      expect(find(answer, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
      for (const w of windowsOf(answer)) expect(w.sources).toEqual({ ...sources(), extra });
    });

    test("a source with no time of reading that can be read is behind, with a reason that says so", async () => {
      // A time of reading that is missing, not a time, or a number.
      const broken = [
        { version: null, reason: null },
        { observed_at: "yesterday", version: null, reason: null },
        { observed_at: t0 + 48 * hour, version: null, reason: null },
      ] as unknown as ItemSource[];
      for (const merges of broken) {
        const answer = await readComparison(
          (_ref, from, to) => Promise.resolve(item(from, to, { sources: sources({ merges }) })),
          beforeAfter
        );
        for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
          const m = find(answer, name);
          expect(m.verdict).toBe("not_verifiable");
          expect(m.baseline).toBeNull();
          // The reason names the merge facts, and no time that is not one.
          expect(words(m.reason)).toContain("merge");
          expect(m.reason).not.toMatch(/undefined|NaN|Invalid/);
          expect(words(m.baseline_reason)).toContain("merge");
          expect(m.baseline_reason).not.toMatch(/undefined|NaN|Invalid/);
        }
        expect(words(answer.selections[0]?.proofs_reason)).toContain("merge");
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
        "proofs",
        "proofs_reason",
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
      expect(keys(shown.method)).toEqual([
        "margin",
        "periods",
        "rule",
        "smallest_open_hours",
        "smallest_proofs",
      ]);
      expect(shown.selections).toHaveLength(2);
      for (const s of shown.selections) {
        expect(keys(s)).toEqual([...window, "experiment", "periods"].sort());
        expect(s.periods).toHaveLength(4);
        for (const p of s.periods) expect(keys(p)).toEqual([...window].sort());
      }
      for (const w of windowsOf(shown)) {
        // Each window of the fixture lists 2 roles, 2 tool classes and 1 null part.
        expect([w.roles.length, w.tools.length, w.parts_unknown.length]).toEqual([2, 2, 1]);
        for (const r of w.roles) expect(keys(r)).toEqual(["role", "work_ms", "work_ms_reason"]);
        for (const t of w.tools) expect(keys(t)).toEqual(["class", "ms", "starts", "work_ms"]);
        for (const u of w.parts_unknown) expect(keys(u)).toEqual(["part", "reason"]);
        expect(keys(w.sources)).toEqual(["calls", "grades", "merges", "record", "sessions"]);
        for (const s of Object.values(w.sources))
          expect(keys(s)).toEqual(["observed_at", "published_at", "reason", "version"]);
      }
      expect(shown.measures).toHaveLength(10);
      for (const m of shown.measures)
        expect(keys(m)).toEqual([
          "baseline",
          "baseline_reason",
          "compared",
          "compared_reason",
          "difference",
          "measure",
          "reason",
          "spread",
          "spread_reason",
          "verdict",
        ]);
    });

    test("a source's time of reading decides whether it covers a window, not its newest publication", async () => {
      // Each window's sources are read at the window's end exactly, with the newest publication an
      // hour before it: each source covers its window (framework, "The verdict"), so no number has
      // a reason, the source's note is no reason, and both proof rates have a verdict.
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
              sources: sources({ sessions: atEnd(to), calls: atEnd(to), merges: atEnd(to) }),
            })
          ),
        beforeAfter
      );
      for (const w of windowsOf(answer))
        expect([
          w.proofs_reason,
          w.work_ms_reason,
          w.usd_reason,
          w.open_ms_reason,
          w.parts_reason,
          w.tools_reason,
        ]).toEqual([null, null, null, null, null, null]);
      expect(find(answer, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
      expect(find(answer, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
    });

    describe("a source read short gives its reason in the framework's words, with its note after a colon", () => {
      // Framework, "The verdict": `The <source> are read only through <time>.`, `The <source> are
      // never read.`, `The <source> come with no time of reading.` and `The <source> come with a
      // time of reading that is not a time, <the value in JSON>.`, "with the source's note after a
      // colon when the source gives one". A note that is empty or holds only spaces is no note.
      const through = iso(t0 + 6 * hour);
      const forms = [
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
      ] as const;
      const feeds = [
        ["sessions", "session records", (w: WindowAnswer) => w.open_ms_reason],
        ["calls", "model calls", (w: WindowAnswer) => w.usd_reason],
        ["merges", "merge facts", (w: WindowAnswer) => w.proofs_reason],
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

    test("the merge facts and the model calls both read short: each number keeps its own short read, and proofs_per_dollar names both", async () => {
      const at = t0 + 6 * hour;
      const answer = await readComparison(
        (_ref, from, to) =>
          Promise.resolve(
            item(from, to, {
              sources: sources({
                merges: source(at, "MERGES-LATE"),
                calls: source(at, "CALLS-LATE"),
              }),
            })
          ),
        beforeAfter
      );
      const merges = `The merge facts are read only through ${iso(at)}: MERGES-LATE.`;
      const calls = `The model calls are read only through ${iso(at)}: CALLS-LATE.`;
      const compared = answer.selections[1];
      expect([compared.proofs_reason, compared.usd_reason]).toEqual([merges, calls]);
      // The measure divides the proofs by the cost: the proofs' reason first.
      expect(find(answer, "proofs_per_dollar")).toMatchObject({
        compared: null,
        compared_reason: `${merges} ${calls}`,
        verdict: "not_verifiable",
      });
      expect(find(answer, "proofs_per_agent_hour")).toMatchObject({
        compared: null,
        compared_reason: merges,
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
        kind: "the delivered proofs",
        set: (one, n) => ({ ...one, delivered: { proofs: n, reason: null } }),
        shown: (w) => [w.proofs, w.proofs_reason],
        names: ["delivered", "proofs"],
        measures: ["proofs_per_agent_hour", "proofs_per_dollar"],
        note: (one) => ({ ...one, delivered: { ...one.delivered, reason: "ROUTE-NOTE" } }),
      },
      {
        kind: "the model cost",
        set: (one, n) => ({ ...one, cost: { usd: n, usd_unknown: null } }),
        shown: (w) => [w.usd, w.usd_reason],
        names: ["model", "cost"],
        measures: ["proofs_per_dollar"],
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
        measures: ["part_share:work", "proofs_per_agent_hour", "role_share:implementer"],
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
      test(`${k.kind}, given as a text or as true`, async () => {
        // The framework, "The verdict": a number that the route gives as anything other than a
        // finite number is unknown, and its reason names the number and the value as given.
        for (const [n, given] of [
          ["12", '"12"'],
          [true, "true"],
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
      expect([sent.ms > 0, sent.starts > 0]).toEqual([true, true]);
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
        place: "the delivered proofs",
        set: (one, reason) => ({ ...one, delivered: { proofs: null, reason } }),
        shown: (w) => w.proofs_reason,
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

  test("with tools_unknown set, tools_work_unknown is the item route's member, also when a class's tool work is null", async () => {
    // API design: `tools_work_unknown` is `total.tools_work_unknown`; with `tools_unknown` set,
    // each tool share is null with that reason (`tools_unknown` first).
    for (const [sent, shown] of [
      [undefined, null],
      [null, null],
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

  describe("under the shipped design, a tool share with no hours minimum gives that reason before an unknown tool list or tool work", () => {
    // Framework, case 3 before case 4; API design: the one reason is the first in the framework's
    // order. The shipped design gives no tool share a minimum, and the item route sends each
    // class's work_ms null with "session hours give no tool work by class" until the session hours
    // carry it (API design, `tools`).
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
              reason: `The measure ${name} has no smallest agent time open for the ${form} form in the design that this comparison applies.`,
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

  test("each of the 20 parts of the API design gets its share, and each shows in parts", async () => {
    // API design, the item route's `parts`: 20 members. Each part that the fixture leaves out or
    // gives as null holds 1 ms in each hour here.
    const names = [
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
    const answer = await readComparison(
      (_ref, from, to) => {
        const one = item(from, to);
        const all = names.map((p) => [p, one.total.parts[p] ?? (to - from) / hour]);
        const parts = { work: one.total.parts.work, ...Object.fromEntries(all) };
        return Promise.resolve({ ...one, total: { ...one.total, parts, parts_unknown: [] } });
      },
      beforeAfter,
      met
    );
    for (const w of windowsOf(answer))
      expect(Object.keys(w.parts).sort()).toEqual([...names].sort());
    const shares = answer.measures.filter((m) => m.measure.startsWith("part_share:"));
    expect(shares.map((m) => m.measure).sort()).toEqual(names.map((p) => `part_share:${p}`).sort());
    // The 1 ms parts: 4 ms of 40 h open in each whole.
    expect(find(answer, "part_share:cause_unknown").baseline).toBe(4 / (40 * hour));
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

  test("selections whose bounds are off the whole hour are refused before any read", async () => {
    // Two equal four-hour selections, offset by nine minutes; then two equal selections that start
    // on the hour and end 9 minutes, or 1 ms, past it. API design, "The comparison": a bound that is
    // not a whole UTC hour is refused, and the refusal names the rule.
    const offset = 9 * 60_000;
    const nine = { ref: "x", from: t0 + offset, to: t0 + 4 * hour + offset };
    const later = { ref: "x", from: t0 + 4 * hour + offset, to: t0 + 8 * hour + offset };
    const onHour = { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour };
    const endsPast = (past: number) => ({
      baseline: { ref: "x", from: t0, to: t0 + 4 * hour + past },
      compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour + past },
      changeAt: null,
    });
    for (const request of [
      { baseline: nine, compared: later, changeAt: null },
      { baseline: nine, compared: onHour, changeAt: null },
      { baseline: onHour, compared: nine, changeAt: null },
      endsPast(offset),
      endsPast(1),
    ]) {
      const { reads, error } = await attempt(request);
      expect(error).toBeInstanceOf(RangeError);
      expect(error?.message).toBe(
        "A selection must start and end on whole UTC hours from -271821-04-20T00:00:00Z to +275760-09-13T00:00:00Z, end after it starts, and have a length that is a multiple of 4 hours."
      );
      expect(reads).toBe(0);
    }
  });

  test("each request rule refuses each bound of each selection before any read, with the rule's words", async () => {
    // The API design, "The comparison": 400 with the text that names the rule, before any read. Each
    // row breaks one rule at one place; L is the farthest time from 1970 that a Date holds.
    const L = 8.64e15;
    const nine = 9 * 60_000;
    const w = (from: number, to: number, ref = "x") => ({ ref, from, to });
    const wholeHours =
      "A selection must start and end on whole UTC hours from -271821-04-20T00:00:00Z to +275760-09-13T00:00:00Z, end after it starts, and have a length that is a multiple of 4 hours.";
    const rows: [string, ComparisonRequest, string][] = [
      [
        "baseline start off the hour",
        {
          baseline: w(t0 + nine, t0 + 4 * hour + nine),
          compared: w(t0 + 8 * hour, t0 + 12 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline end off the hour",
        {
          baseline: w(t0, t0 + 4 * hour + nine),
          compared: w(t0 + 8 * hour, t0 + 12 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared start off the hour",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour + nine, t0 + 12 * hour + nine),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared end off the hour",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour, t0 + 12 * hour + nine),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline start before the earliest Date",
        {
          baseline: w(-L - 4 * hour, -L + 4 * hour),
          compared: w(t0, t0 + 8 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline end after the latest Date",
        { baseline: w(L - 4 * hour, L + 4 * hour), compared: w(t0, t0 + 8 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "compared start before the earliest Date",
        {
          baseline: w(t0, t0 + 8 * hour),
          compared: w(-L - 4 * hour, -L + 4 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared end after the latest Date",
        { baseline: w(t0, t0 + 8 * hour), compared: w(L - 4 * hour, L + 4 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "baseline of zero length",
        { baseline: w(t0, t0), compared: w(t0 + 8 * hour, t0 + 12 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "compared of negative length",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 12 * hour, t0 + 8 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline of 6 hours",
        {
          baseline: w(t0, t0 + 6 * hour),
          compared: w(t0 + 8 * hour, t0 + 14 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline of 172 hours",
        {
          baseline: w(t0, t0 + 172 * hour),
          compared: w(t0 + 200 * hour, t0 + 372 * hour),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "4 hours against 8",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour, t0 + 16 * hour),
          changeAt: null,
        },
        "The two selections must be of equal length.",
      ],
      [
        "another experiment with a change time",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 4 * hour, t0 + 8 * hour, "y"),
          changeAt: t0 + 4 * hour,
        },
        "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's.",
      ],
      [
        "a change time after the latest Date",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 4 * hour, t0 + 8 * hour),
          changeAt: L + hour,
        },
        "The change time must be a time from -271821-04-20T00:00:00Z to +275760-09-13T00:00:00Z.",
      ],
    ];
    for (const [name, request, text] of rows) {
      const { reads, error } = await attempt(request);
      expect([name, error?.message, reads]).toEqual([name, text, 0]);
      expect(error).toBeInstanceOf(RangeError);
    }
    // The control: the same shapes on whole hours, of equal length, are read and answered.
    const answered = await attempt({
      baseline: w(t0, t0 + 4 * hour),
      compared: w(t0 + 8 * hour, t0 + 12 * hour),
      changeAt: null,
    });
    expect([answered.error, answered.reads]).toEqual([null, 10]);
  });

  test("two valid selections of unequal length are refused before any read, with the rule's words", async () => {
    // 4 hours against 8, each on whole hours with a length that is a multiple of 4.
    const four = (from: number) => ({ ref: "x", from, to: from + 4 * hour });
    const eight = (from: number) => ({ ref: "x", from, to: from + 8 * hour });
    for (const [baseline, compared] of [
      [four(t0), eight(t0 + 8 * hour)],
      [eight(t0), four(t0 + 8 * hour)],
    ]) {
      const { reads, error } = await attempt({
        baseline: baseline as (typeof beforeAfter)["baseline"],
        compared: compared as (typeof beforeAfter)["compared"],
        changeAt: null,
      });
      expect(error).toBeInstanceOf(RangeError);
      // The refusal names its rule (API design, "The comparison").
      expect(error?.message).toContain("equal length");
      expect(reads).toBe(0);
    }
    // The control: 8 hours against 8 is read, 5 windows each, and answered.
    const control = await attempt({
      baseline: eight(t0),
      compared: eight(t0 + 8 * hour),
      changeAt: null,
    });
    expect(control).toEqual({ reads: 10, error: null });
  });

  test("times outside the dates a Date holds are refused before any read, with the rule's message", async () => {
    // A Date holds 8.64e15 ms either side of 1970, a whole number of hours. As RFC 3339 UTC times
    // on the whole hour, with the expanded years those dates need, the two limits are these.
    const limit = 8.64e15;
    const limits = ["-271821-04-20T00:00:00Z", "+275760-09-13T00:00:00Z"];
    const offHour = await attempt({
      baseline: { ref: "x", from: t0 + 9 * 60_000, to: t0 + 4 * hour + 9 * 60_000 },
      compared: { ref: "x", from: t0 + 8 * hour, to: t0 + 12 * hour },
      changeAt: null,
    });
    expect(offHour.error?.message).toBe(
      `A selection must start and end on whole UTC hours from ${limits[0]} to ${limits[1]}, end after it starts, and have a length that is a multiple of 4 hours.`
    );
    // Each selection either starts past a limit, or starts inside it and ends past it.
    const inside = { ref: "x", from: limit - 24 * hour, to: limit - 16 * hour };
    const across = { ref: "x", from: limit - 4 * hour, to: limit + 4 * hour };
    for (const request of [
      ...[limit + hour, -limit - 12 * hour].map((from) => ({
        baseline: { ref: "x", from, to: from + 4 * hour },
        compared: { ref: "x", from: from + 8 * hour, to: from + 12 * hour },
        changeAt: null,
      })),
      { baseline: inside, compared: across, changeAt: null },
      { baseline: across, compared: inside, changeAt: null },
    ]) {
      const far = await attempt(request);
      expect(far.reads).toBe(0);
      expect(far.error).toBeInstanceOf(RangeError);
      // The same rule as a selection off the whole hour.
      expect(far.error?.message).toBe(offHour.error?.message as string);
    }
    for (const changeAt of [limit + 1, -limit - 1, Number.NaN]) {
      const far = await attempt({ ...beforeAfter, changeAt });
      expect(far.reads).toBe(0);
      expect(far.error).toBeInstanceOf(RangeError);
      expect(far.error?.message).toBe(
        `The change time must be a time from ${limits[0]} to ${limits[1]}.`
      );
    }
    // The control: the last whole hours a Date holds are read.
    const last = await attempt({
      baseline: { ref: "x", from: limit - 12 * hour, to: limit - 8 * hour },
      compared: { ref: "x", from: limit - 4 * hour, to: limit },
      changeAt: null,
    });
    expect(last).toEqual({ reads: 10, error: null });
    // At the limits themselves: a selection that starts at the earliest time a Date holds, and a
    // change time at either limit, are read and answered.
    const first = await attempt({
      baseline: { ref: "x", from: -limit, to: -limit + 4 * hour },
      compared: { ref: "x", from: -limit + 8 * hour, to: -limit + 12 * hour },
      changeAt: null,
    });
    expect(first).toEqual({ reads: 10, error: null });
    for (const changeAt of [limit, -limit])
      expect(await attempt({ ...beforeAfter, changeAt })).toEqual({ reads: 10, error: null });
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

  /** Two selections of `hours` hours each, 200 hours apart, with no change time. */
  const twoOf = (hours: number): ComparisonRequest => ({
    baseline: { ref: "x", from: t0, to: t0 + hours * hour },
    compared: { ref: "x", from: t0 + 200 * hour, to: t0 + (200 + hours) * hour },
    changeAt: null,
  });

  test("a selection longer than 168 hours (7 days) is refused before any read, and one of 168 hours is read and answered", async () => {
    // The framework, "The comparison": a window is up to 7 days (168 hours); a longer one, such as
    // 172 hours, is refused.
    expect(await attempt(twoOf(168))).toEqual({ reads: 10, error: null });
    const refused = await attempt(twoOf(172));
    expect(refused.reads).toBe(0);
    expect(refused.error).toBeInstanceOf(RangeError);
    expect(refused.error?.message).toContain("168 hours");
  });

  test("a selection of zero or negative length is refused before any read, and one of positive length is read", async () => {
    // A window's start is before its end (API design, the item route's windows), and the
    // refusal names that rule.
    expect(await attempt(twoOf(4))).toEqual({ reads: 10, error: null });
    for (const hours of [0, -4]) {
      const refused = await attempt(twoOf(hours));
      expect(refused.reads).toBe(0);
      expect(refused.error?.message).toContain("end after it starts");
    }
  });

  test("a length on whole hours that is not a multiple of 4 hours is refused before any read, and 8 hours is read", async () => {
    // API design, "The comparison": "a length that is not a multiple of 4 hours, because the method
    // cuts each selection into 4 periods of whole hours". Two 6-hour selections start and end on
    // whole hours, so only that rule refuses them.
    expect(await attempt(twoOf(8))).toEqual({ reads: 10, error: null });
    const refused = await attempt(twoOf(6));
    expect(refused.reads).toBe(0);
    expect(refused.error?.message).toContain("multiple of 4 hours");
  });

  test("the method gives the margin as a number beside the rule, and the rule states it", async () => {
    // The API design: `method` has `margin` beside `rule`, and `margin` is 1 today. A margin is read
    // as the decimal a person writes, two places too. The framework: a difference is real only
    // when its absolute value is larger than the margin times the spread.
    const cases: [Design, number, string][] = [
      [design, 1, "larger than the spread"],
      [{ ...design, margin: 1.5 }, 1.5, "larger than 1.5 times the spread"],
      [{ ...design, margin: 1.25 }, 1.25, "larger than 1.25 times the spread"],
    ];
    for (const [d, margin, phrase] of cases) {
      const answer = await readComparison(
        (_ref, from, to) => Promise.resolve(item(from, to)),
        beforeAfter,
        d
      );
      expect(answer.method.margin).toBe(margin);
      expect(answer.method.rule).toContain(phrase);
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
        expect(m.reason).toContain("SESSIONS-READ-FAILED");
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
