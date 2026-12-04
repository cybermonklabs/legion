import { expect, test } from "bun:test";

import {
  type ActResult,
  buildOrder,
  compare,
  failed,
  flagged,
  MAX_SAMPLES,
  MIN_SAMPLES,
  mayStop,
  narrow,
  problems,
  report,
  reportJson,
  type TimeoutRecord,
  timedOut,
  tQuantile,
  welchInterval,
  withoutPass,
} from "../acts-interval";

// Row A30 (check `c-acts`) fails a head that is measurably slower than the base and passes one that
// is not, on the interval these functions compute: a quantile that is off, or a stopping rule that
// stops early, changes which heads pass, so each is held against numbers worked by hand here.

/** The 97.5 % quantile of Student's t, the one a 95 % two-sided interval reads. */
const upper = (degrees: number) => tQuantile(0.975, degrees);

test("the 97.5 % quantile of t at 1, 10 and 30 degrees is the table's, to 3 decimals", () => {
  expect(upper(1)).toBeCloseTo(12.706, 3);
  expect(upper(10)).toBeCloseTo(2.228, 3);
  expect(upper(30)).toBeCloseTo(2.042, 3);
});

test("the 97.5 % quantile of t falls towards 1.960 as the degrees grow", () => {
  const degrees = [1, 2, 5, 10, 30, 100, 1_000, 100_000, 1_000_000];
  const quantiles = degrees.map(upper);
  for (let at = 1; at < quantiles.length; at += 1) {
    expect(quantiles[at]).toBeLessThan(quantiles[at - 1] ?? 0);
  }
  // The normal distribution's own 97.5 % quantile is 1.95996.
  for (const quantile of quantiles) expect(quantile).toBeGreaterThan(1.95996);
  expect(upper(100)).toBeCloseTo(1.984, 3);
  expect(upper(1_000)).toBeCloseTo(1.962, 3);
  expect(upper(1_000_000)).toBeCloseTo(1.96, 3);
});

test("the quantile reads degrees that are not whole, and the lower tail as the upper one's mirror", () => {
  // Between the table's 5 and 6 degrees, 2.571 and 2.447.
  expect(upper(5.5)).toBeLessThan(2.5706);
  expect(upper(5.5)).toBeGreaterThan(2.4469);
  expect(tQuantile(0.025, 10)).toBeCloseTo(-2.228, 3);
  expect(tQuantile(0.5, 10)).toBe(0);
});

test("a quantile asked for a probability outside 0 and 1, or degrees of 0, is refused", () => {
  expect(() => tQuantile(1, 10)).toThrow(RangeError);
  expect(() => tQuantile(0, 10)).toThrow(RangeError);
  expect(() => tQuantile(0.975, 0)).toThrow(RangeError);
});

test("the quantile is the table's at 9 and 78 degrees, the least and the most Welch's reads for 10 and for 40 samples of each build", () => {
  // 9 is n - 1 for 10 samples; 78 is 2 * (40 - 1) for 40 samples of each build.
  expect(upper(9)).toBeCloseTo(2.262, 3);
  expect(upper(18)).toBeCloseTo(2.101, 3);
  expect(upper(78)).toBeCloseTo(1.991, 3);
});

test("ten samples of one build against ten that do not vary read 9 degrees, and forty against forty of equal spread read 78", () => {
  // The base swings 90, 110, ...: ten deviations of 10 about a mean of 100, so its variance is
  // 1,000 / 9 and its term s^2 / n is 100 / 9. The head is 120 every time, with no variance.
  // The degrees are (100 / 9)^2 / ((100 / 9)^2 / 9 + 0) = 9, the standard error sqrt(100 / 9) =
  // 10 / 3, and the interval reaches 2.262157 * 10 / 3 = 7.5405 either side of 20.
  const base = Array.from({ length: 10 }, (_, at) => (at % 2 === 0 ? 90 : 110));
  const nine = welchInterval(
    Array.from({ length: 10 }, () => 120),
    base
  );
  expect(nine.degrees).toBeCloseTo(9, 9);
  expect(nine.standardError).toBeCloseTo(10 / 3, 12);
  expect(nine.halfWidth).toBeCloseTo((2.262157 * (10 / 3)) / 100, 6);
  expect(nine.low).toBeCloseTo((20 - 2.262157 * (10 / 3)) / 100, 6);

  // Forty each, every one 10 from its build's mean of 100: variance 4,000 / 39 in each, a term of
  // 4,000 / (39 * 40) in each, so the degrees are 2 * 39 = 78 and the standard error is
  // sqrt(2 * 4,000 / 1,560). The table's 97.5 % quantile at 78 is 1.990847.
  const swing = (centre: number) =>
    Array.from({ length: 40 }, (_, at) => (at % 2 === 0 ? centre - 10 : centre + 10));
  const seventyEight = welchInterval(swing(100), swing(100));
  expect(seventyEight.degrees).toBeCloseTo(78, 9);
  expect(seventyEight.standardError).toBeCloseTo(Math.sqrt((2 * 4000) / 1560), 12);
  expect(seventyEight.halfWidth).toBeCloseTo((1.990847 * Math.sqrt((2 * 4000) / 1560)) / 100, 6);
});

test("the interval on two known samples is the one worked by hand", () => {
  // Head: 9, 11, 13, 15, 17, 19. Its mean is 84 / 6 = 14, its deviations are -5, -3, -1, 1, 3, 5,
  // their squares add to 25 + 9 + 1 + 1 + 9 + 25 = 70, and its variance is 70 / (6 - 1) = 14.
  // Base: 5, 7, 9, 11, 13, 15. The same deviations about a mean of 60 / 6 = 10: variance 14.
  const head = [9, 11, 13, 15, 17, 19];
  const base = [5, 7, 9, 11, 13, 15];
  // The difference of the means is 14 - 10 = 4. The standard error is sqrt(14 / 6 + 14 / 6) =
  // sqrt(28 / 6). The degrees: (28 / 6)^2 / ((14 / 6)^2 / 5 + (14 / 6)^2 / 5) = 10, which is
  // 2 * (6 - 1) for equal variances and sizes. The table's 97.5 % quantile at 10 degrees is
  // 2.228139, so the interval of the difference reaches 2.228139 * sqrt(28 / 6) = 4.8134 either
  // side of 4, and as a share of the base's mean of 10 it is 0.4 -/+ 0.48134.
  const error = Math.sqrt(28 / 6);
  const reach = 2.228139 * error;
  const interval = welchInterval(head, base);
  expect(interval.difference).toBe(4);
  expect(interval.standardError).toBeCloseTo(error, 12);
  expect(interval.degrees).toBeCloseTo(10, 9);
  expect(interval.change).toBeCloseTo(0.4, 12);
  expect(interval.halfWidth).toBeCloseTo(reach / 10, 6);
  expect(interval.low).toBeCloseTo((4 - reach) / 10, 6);
  expect(interval.high).toBeCloseTo((4 + reach) / 10, 6);
  expect(interval.low).toBeCloseTo(-0.08134, 4);
  expect(interval.high).toBeCloseTo(0.88134, 4);
});

test("the degrees of freedom of samples of different sizes and spreads are Welch-Satterthwaite's", () => {
  // Head: 20, 22, 24, mean 22, variance (4 + 0 + 4) / 2 = 4, so s_h^2 / n_h = 4 / 3.
  // Base: nine 10s and one 20, mean 11, variance (9 * 1 + 81) / 9 = 10, so s_b^2 / n_b = 1.
  // Degrees: (4 / 3 + 1)^2 / ((4 / 3)^2 / 2 + 1^2 / 9) = (49 / 9) / (8 / 9 + 1 / 9) = 49 / 9.
  const head = [20, 22, 24];
  const base = [10, 10, 10, 10, 10, 10, 10, 10, 10, 20];
  const interval = welchInterval(head, base);
  expect(interval.degrees).toBeCloseTo(49 / 9, 9);
  expect(interval.difference).toBe(11);
  // The quantile at 49 / 9 = 5.44 degrees lies between the table's at 6 and 5: 2.447 and 2.571.
  const quantile = (interval.halfWidth * 11) / interval.standardError;
  expect(quantile).toBeLessThan(2.5706);
  expect(quantile).toBeGreaterThan(2.4469);
});

test("an interval whose lower end is above 0 flags the act, and one that reaches 0 does not", () => {
  const base = [5, 7, 9, 11, 13, 15];
  // The hand-worked samples: the interval is -8.1 % to +88.1 %, which holds 0.
  expect(flagged(compare([9, 11, 13, 15, 17, 19], base))).toBe(false);
  // Twenty more in every sample: 24 - 10 = 14 less 4.8134, over 10, is +91.9 %.
  expect(flagged(compare([29, 31, 33, 35, 37, 39], base))).toBe(true);
  // A head that is faster is never flagged.
  expect(flagged(compare([1, 3, 5, 7, 9, 11], base))).toBe(false);
});

test("equal samples on both sides give no change, an interval of 0 and no flag", () => {
  const same = Array.from({ length: 10 }, () => 250);
  const comparison = compare(same, [...same]);
  expect(comparison.interval).toEqual({
    change: 0,
    degrees: null,
    difference: 0,
    halfWidth: 0,
    high: 0,
    low: 0,
    standardError: 0,
  });
  expect(flagged(comparison)).toBe(false);
  expect(narrow(comparison)).toBe(true);
  expect(mayStop([{ base: same, head: same }])).toBe(true);
});

test("equal samples that are no exact binary fractions are narrow and unflagged as well", () => {
  // 0.1 is no exact binary fraction, so the mean of ten of them may differ from 0.1 by a rounding;
  // both builds hold the same numbers, so the means are the same and the spread is a rounding at
  // most, nowhere near the 5 % of the base's mean.
  const same = Array.from({ length: 10 }, () => 0.1);
  const comparison = compare(same, [...same]);
  expect(comparison.interval.difference).toBe(0);
  expect(comparison.interval.change).toBe(0);
  expect(narrow(comparison)).toBe(true);
  expect(flagged(comparison)).toBe(false);
});

test("samples that are each constant but differ between the builds give the change as the whole interval", () => {
  const comparison = compare(
    Array.from({ length: 10 }, () => 300),
    Array.from({ length: 10 }, () => 200)
  );
  expect(comparison.interval.change).toBe(0.5);
  expect(comparison.interval.low).toBe(0.5);
  expect(comparison.interval.high).toBe(0.5);
  expect(comparison.interval.halfWidth).toBe(0);
  expect(flagged(comparison)).toBe(true);
});

test("a base that averages 0 ms has no share: no change reads as 0 and any other as infinite", () => {
  const nothing = Array.from({ length: 10 }, () => 0);
  expect(welchInterval(nothing, nothing).halfWidth).toBe(0);
  const slower = Array.from({ length: 10 }, (_, at) => (at % 2 === 0 ? 0 : 100));
  const interval = welchInterval(slower, nothing);
  expect(interval.halfWidth).toBe(Number.POSITIVE_INFINITY);
  expect(interval.change).toBe(Number.POSITIVE_INFINITY);
  // Infinity is no JSON number, so the report writes its word.
  expect(reportJson({ halfWidth: interval.halfWidth })).toBe('{"halfWidth":"Infinity"}');
});

/** `count` samples about 100 ms that differ by 1 ms: an interval a share of a percent wide. */
function tight(count: number): number[] {
  return Array.from({ length: count }, (_, at) => 100 + (at % 2));
}

/** `count` samples that swing from 10 ms to 190 ms: an interval wider than 5 % at 40 samples. */
function wide(count: number): number[] {
  return Array.from({ length: count }, (_, at) => (at % 2 === 0 ? 10 : 190));
}

test("a set may not stop at 9 samples of each build, however narrow its intervals", () => {
  expect(compare(tight(9), tight(9)).interval.halfWidth).toBeLessThan(0.05);
  expect(mayStop([{ base: tight(9), head: tight(9) }])).toBe(false);
  // One act short of the minimum holds the whole set back, narrow acts included.
  expect(
    mayStop([
      { base: tight(MIN_SAMPLES), head: tight(MIN_SAMPLES) },
      { base: tight(9), head: tight(9) },
    ])
  ).toBe(false);
  // The build with fewer samples is the act's count.
  expect(mayStop([{ base: tight(9), head: tight(12) }])).toBe(false);
});

test("a set may stop at 10 samples of each build where every interval is within 5 %, and not where one is wider", () => {
  expect(MIN_SAMPLES).toBe(10);
  expect(mayStop([{ base: tight(10), head: tight(10) }])).toBe(true);
  expect(
    mayStop([
      { base: tight(10), head: tight(10) },
      { base: wide(10), head: wide(10) },
    ])
  ).toBe(false);
  expect(compare(wide(10), wide(10)).interval.halfWidth).toBeGreaterThan(0.05);
});

test("a set stops at 40 samples of each build whatever its intervals, and not at 39", () => {
  expect(MAX_SAMPLES).toBe(40);
  expect(compare(wide(39), wide(39)).interval.halfWidth).toBeGreaterThan(0.05);
  expect(mayStop([{ base: wide(39), head: wide(39) }])).toBe(false);
  expect(compare(wide(40), wide(40)).interval.halfWidth).toBeGreaterThan(0.05);
  expect(mayStop([{ base: wide(40), head: wide(40) }])).toBe(true);
  // One act at 40 does not end a set whose other act holds fewer and is wide.
  expect(
    mayStop([
      { base: wide(40), head: wide(40) },
      { base: wide(30), head: wide(30) },
    ])
  ).toBe(false);
});

test("mayStop ignores a wide act with a timeout, and still waits for MIN_SAMPLES rounds when every act has a timeout", () => {
  const hit: TimeoutRecord = {
    build: "base",
    round: 10,
    set: "first set",
    words: "/issues/VIEWS-1/conversation never ended its load within 300000 ms",
  };
  // With no timeout, the wide act holds the set open at MIN_SAMPLES.
  expect(
    mayStop([
      { base: tight(MIN_SAMPLES), head: tight(MIN_SAMPLES) },
      { base: wide(MIN_SAMPLES), head: wide(MIN_SAMPLES) },
    ])
  ).toBe(false);
  // Once the wide act has a timeout (9 base times + 1 base timeout = 10 rounds), it no longer holds
  // the set open: mayStop decides over the clean acts alone.
  expect(
    mayStop([
      { base: tight(MIN_SAMPLES), head: tight(MIN_SAMPLES) },
      { base: wide(MIN_SAMPLES - 1), head: wide(MIN_SAMPLES), timeouts: [hit] },
    ])
  ).toBe(true);
  // Even when every act has a timeout, the set does not stop before MIN_SAMPLES rounds.
  const earlyHit: TimeoutRecord = { ...hit, round: 9 };
  expect(
    mayStop([{ base: tight(MIN_SAMPLES - 2), head: tight(MIN_SAMPLES - 1), timeouts: [earlyHit] }])
  ).toBe(false);
  // At MIN_SAMPLES rounds, when every act has a timeout, the set may stop.
  expect(
    mayStop([{ base: tight(MIN_SAMPLES - 1), head: tight(MIN_SAMPLES), timeouts: [hit] }])
  ).toBe(true);
  // Also when an act timed out on every single round (zero timed samples).
  const nineEach = (build: "base" | "head"): TimeoutRecord[] =>
    Array.from({ length: MIN_SAMPLES - 1 }, (_, at) => ({ ...hit, build, round: at + 1 }));
  expect(
    mayStop([{ base: [], head: [], timeouts: [...nineEach("base"), ...nineEach("head")] }])
  ).toBe(false);
  expect(
    mayStop([
      {
        base: [],
        head: [],
        timeouts: [...nineEach("base"), hit, ...nineEach("head"), { ...hit, build: "head" }],
      },
    ])
  ).toBe(true);
});

test("the builds are sampled base first and head first by turns", () => {
  expect([0, 1, 2, 3].map((round) => buildOrder(round).join(" then "))).toEqual([
    "base then head",
    "head then base",
    "base then head",
    "head then base",
  ]);
});

/** An act's result from the samples of its first set and, where it has one, its second. */
function result(
  first: [number[], number[]],
  second?: [number[], number[]],
  timeouts?: readonly TimeoutRecord[]
): ActResult {
  return {
    first: compare(first[0], first[1]),
    ...(second === undefined ? {} : { second: compare(second[0], second[1]) }),
    ...(timeouts === undefined ? {} : { timeouts }),
  };
}

/** Samples of 100 ms with a spread of 4 ms, in the head 30 ms slower, as `n` apiece. */
const slower = (count: number): [number[], number[]] => [
  tight(count).map((sample) => sample + 30),
  tight(count),
];
const same = (count: number): [number[], number[]] => [tight(count), tight(count)];

test("an act fails only where its interval lies wholly above 0 % in the second set as well as the first", () => {
  const results = new Map<string, ActResult>([
    ["slow both times", result(slower(10), slower(10))],
    ["slow once", result(slower(10), same(10))],
    ["not slow", result(same(10))],
  ]);
  const { failed: failures, timedOut: timeouts, withoutPass: passless } = problems(results);
  expect(failures).toHaveLength(1);
  expect(failures[0]).toStartWith(
    "slow both times: first set head mean 130.5 ms of 10 samples, base mean 100.5 ms of 10"
  );
  expect(failures[0]).toContain("second set");
  expect(failures[0]).toContain("half-width");
  expect(passless).toEqual([]);
  expect(timeouts).toEqual([]);
  expect(failed(result(slower(10), slower(10)))).toBe(true);
  expect(failed(result(slower(10), same(10)))).toBe(false);
  expect(failed(result(same(10)))).toBe(false);
});

test("an act whose interval is wider than 5 % at the cap, in either set, has no pass, and is named with its interval", () => {
  const wideBoth: [number[], number[]] = [wide(MAX_SAMPLES), wide(MAX_SAMPLES)];
  const results = new Map<string, ActResult>([
    ["wide in the first set", result(wideBoth)],
    [
      "wide in the second set",
      result(slower(10), [wide(MAX_SAMPLES).map((x) => x + 1000), wide(MAX_SAMPLES)]),
    ],
    ["flagged with no second set", result(slower(10))],
    ["narrow", result(same(10))],
  ]);
  const { withoutPass: passless } = problems(results);
  expect(passless.map((line) => line.split(":")[0])).toEqual([
    "wide in the first set",
    "wide in the second set",
    "flagged with no second set",
  ]);
  expect(passless[0]).toMatch(/interval .*% to .*%, half-width \d+\.\d%/);
  expect(withoutPass(result(same(10)))).toBe(false);
});

test("problems lists an act with a timeout even where its interval is narrow and unflagged, naming round, set, build and words", () => {
  const hit: TimeoutRecord = {
    build: "head",
    round: 13,
    set: "first set",
    words: "/issues/VIEWS-1/conversation never ended its load within 300000 ms",
  };
  const noIntervalHit: TimeoutRecord = {
    build: "base",
    round: 1,
    set: "first set",
    words: "locator.focus: Timeout 120000ms exceeded.",
  };
  const narrowTimedOut = result(same(10), undefined, [hit]);
  const results = new Map<string, ActResult>([
    ["narrow with timeout", narrowTimedOut],
    ["too few samples after timeouts", { timeouts: [noIntervalHit] }],
    ["clean", result(same(10))],
  ]);
  const { failed: failures, timedOut: timeouts, withoutPass: passless } = problems(results);
  expect(failures).toEqual([]);
  expect(passless).toEqual([]);
  expect(timeouts).toHaveLength(2);
  expect(timeouts[0]).toContain("narrow with timeout:");
  expect(timeouts[0]).toContain(
    "first set round 13 head: /issues/VIEWS-1/conversation never ended its load within 300000 ms"
  );
  expect(timeouts[0]).toContain(
    "first set head mean 100.5 ms of 10 samples, base mean 100.5 ms of 10"
  );
  expect(timeouts[1]).toBe(
    "too few samples after timeouts: first set round 1 base: locator.focus: Timeout 120000ms exceeded."
  );
  expect(timedOut(narrowTimedOut)).toBe(true);
  expect(timedOut(result(same(10)))).toBe(false);
});

test("the report of an act holds each build's count, mean and samples, the interval, the flag, a flagged act's second set and its timeouts", () => {
  const flaggedAct = report(result(slower(10), slower(10)));
  expect(flaggedAct.flagged).toBe(true);
  expect(flaggedAct.head).toEqual({ count: 10, mean: 130.5, samples: slower(10)[0] ?? [] });
  expect(flaggedAct.base?.count).toBe(10);
  expect(typeof flaggedAct.interval?.halfWidth).toBe("number");
  expect(flaggedAct.second?.head.count).toBe(10);
  expect(flaggedAct.timeouts).toEqual([]);
  const quiet = report(result(same(10)));
  expect(quiet.flagged).toBe(false);
  expect("second" in quiet).toBe(false);
  expect(quiet.timeouts).toEqual([]);
  const hit: TimeoutRecord = {
    build: "head",
    round: 13,
    set: "first set",
    words: "/issues/VIEWS-1/conversation never ended its load within 300000 ms",
  };
  const withTimeout = report(result(same(10), undefined, [hit]));
  expect(withTimeout.timeouts).toEqual([hit]);
  const onlyTimeouts = report({ timeouts: [hit] });
  expect(onlyTimeouts.flagged).toBe(false);
  expect(onlyTimeouts.timeouts).toEqual([hit]);
});
