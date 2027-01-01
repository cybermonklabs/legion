import { expect, test } from "bun:test";
import type { Calibration } from "./calibration";
import records from "./calibration-records.json";
import {
  type Comparison,
  compare,
  type Design,
  design,
  mergeRate,
  type Selection,
  type SourceNumber,
  type WindowNumbers,
} from "./method";

// Controls of the merge rate's verdict on the real method and the shipped calibration. Each period
// of 2 hours holds 20 h of agent work, so its merge rate is its merged pull requests / 20. Values
// worked by hand: the baseline's periods 20, 22, 18, 20 merges give 1.0, 1.1, 0.9, 1.0 per agent
// hour, a range of 0.2; the planted selection's 80, 82, 78, 80 give 4.0, 4.1, 3.9, 4.0, the same
// range, and a difference of 3.0, 15 times the spread; the noise selection's 21, 19, 20, 20 give
// 1.05, 0.95, 1.0, 1.0, and a difference of 0.

const hour = 3_600_000;
const t0 = Date.parse("2026-12-20T00:00:00Z");
const known = (value: number): SourceNumber => ({ value, unknown: null, short: null });

function window(from: number, hours: number, merges: number): WindowNumbers {
  return {
    from,
    to: from + hours * hour,
    points: known(0),
    functions: known(0),
    usd: known(100 * hours),
    merges: known(merges),
    openMs: known(12 * hour * hours),
    parts: { ms: new Map([["work", { value: 10 * hour * hours, unknown: null }]]), short: null },
    tools: { ms: new Map(), unknown: null, short: null },
    roleWork: { ms: new Map(), short: null },
  };
}

function selection(ref: string, from: number, periodMerges: number[]): Selection {
  return {
    ref,
    whole: window(
      from,
      8,
      periodMerges.reduce((a, b) => a + b, 0)
    ),
    periods: periodMerges.map((merges, k) => window(from + 2 * k * hour, 2, merges)),
  };
}

const baseline = selection("EXP/experiment:exp-a", t0, [20, 22, 18, 20]);
const planted = selection("EXP/experiment:exp-b", t0 + 24 * hour, [80, 82, 78, 80]);
const noise = selection("EXP/experiment:exp-b", t0 + 24 * hour, [21, 19, 20, 20]);

const rate = (result: Comparison) => {
  const found = result.measures.find((m) => m.measure === mergeRate);
  if (found === undefined) throw new Error("no merge rate");
  return found;
};

const shippedCell = (records as Calibration[]).find(
  (r) => r.measure === mergeRate && r.form === "two_selections" && r.hours === 8
);

const qualifying: Design = {
  ...design,
  calibration: [
    {
      measure: mergeRate,
      form: "two_selections",
      hours: 8,
      multiplier: 2,
      false_alarm: { events: 1, total: 20 },
      detection: { events: 15, total: 20 },
      reason: null,
      unjudged_experiments: [],
    },
  ],
};

test("the shipped merge-rate cell of two 8-hour selections does not qualify", () => {
  expect(shippedCell?.multiplier).toBeNull();
  expect(typeof shippedCell?.reason).toBe("string");
});

test("a planted difference of 15 spreads reads real under a qualifying record", () => {
  const m = rate(compare({ baseline, compared: planted, changeAt: null }, qualifying));
  expect(m).toMatchObject({ baseline: 1, compared: 4, verdict: "real", reason: null });
  expect(m.difference).toBeCloseTo(3, 12);
  expect(m.spread).toBeCloseTo(0.2, 12);
  // 2 times the spread of 0.2.
  expect(m.spread_threshold).toBeCloseTo(0.4, 12);
  expect(m.issue_threshold).toBeNull();
});

test("the same planted difference reads not_verifiable with the shipped calibration's reason", () => {
  const m = rate(compare({ baseline, compared: planted, changeAt: null }));
  expect(m).toMatchObject({
    verdict: "not_verifiable",
    reason: shippedCell?.reason,
    spread_threshold: null,
  });
  expect(m.difference).toBeCloseTo(3, 12);
});

test("pure noise reads not_verifiable with the shipped calibration and too_small_to_tell under a qualifying record", () => {
  const shipped = rate(compare({ baseline, compared: noise, changeAt: null }));
  expect([shipped.verdict, shipped.reason]).toEqual(["not_verifiable", shippedCell?.reason ?? ""]);
  const calibrated = rate(compare({ baseline, compared: noise, changeAt: null }, qualifying));
  expect([calibrated.verdict, calibrated.reason, calibrated.difference]).toEqual([
    "too_small_to_tell",
    null,
    0,
  ]);
});

test("a difference equal to the threshold is not real", () => {
  // Compared periods 1.2, 1.3, 1.1, 1.2 per agent hour: the same range, a difference of 0.2 and,
  // with a multiplier of 1, a threshold of 0.2.
  const equal = selection("EXP/experiment:exp-b", t0 + 24 * hour, [24, 26, 22, 24]);
  const one: Design = {
    ...design,
    calibration: [{ ...(qualifying.calibration?.[0] as Calibration), multiplier: 1 }],
  };
  const m = rate(compare({ baseline, compared: equal, changeAt: null }, one));
  expect(m.verdict).toBe("too_small_to_tell");
  expect(m.spread_threshold).toBeCloseTo(0.2, 12);
});

test("a difference of 1.5 spreads under a multiplier of 2 is too small to tell", () => {
  // Compared periods 1.3, 1.4, 1.2, 1.3 per agent hour: the same range of 0.2 and a difference of
  // 0.3, above one spread but under the threshold of 2 spreads, 0.4.
  const between = selection("EXP/experiment:exp-b", t0 + 24 * hour, [26, 28, 24, 26]);
  const m = rate(compare({ baseline, compared: between, changeAt: null }, qualifying));
  expect(m.difference).toBeCloseTo(0.3, 12);
  expect(m.spread).toBeCloseTo(0.2, 12);
  expect(m.spread_threshold).toBeCloseTo(0.4, 12);
  expect([m.verdict, m.reason]).toEqual(["too_small_to_tell", null]);
});

test("a selection that crosses the change blocks a merge rate that would qualify", () => {
  const before = selection("EXP/experiment:exp-a", t0, [20, 22, 18, 20]);
  const after = selection("EXP/experiment:exp-a", t0 + 8 * hour, [80, 82, 78, 80]);
  const beforeAfter: Design = {
    ...design,
    calibration: [{ ...(qualifying.calibration?.[0] as Calibration), form: "before_after" }],
  };
  const control = rate(
    compare({ baseline: before, compared: after, changeAt: t0 + 8 * hour }, beforeAfter)
  );
  expect([control.verdict, control.reason]).toEqual(["real", null]);
  const crossing = rate(
    compare(
      { baseline: before, compared: after, changeAt: t0 + 8 * hour + 30 * 60_000 },
      beforeAfter
    )
  );
  expect(crossing.verdict).toBe("not_verifiable");
  expect(crossing.reason).toContain("starts before the change");
});
