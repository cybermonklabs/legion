import { expect, test } from "bun:test";

import {
  type ActReading,
  type ActResult,
  type Build,
  buildOrder,
  COMMIT_VARIABLES,
  carriesDocumentCookie,
  compare,
  failed,
  flaggedSide,
  LONG_TASK_FLOOR_MS,
  longestTaskSample,
  MAX_ROUNDS,
  MIN_ROUNDS,
  mayStop,
  narrow,
  type Pair,
  pairedInterval,
  pairsOf,
  problems,
  type Round,
  report,
  reportJson,
  runOf,
  servingOf,
  sideOf,
  timeoutsOf,
  tQuantile,
  withoutPass,
} from "../acts-interval";

// Row A30 (check `c-acts`) fails a head that is measurably slower than the base and passes one that
// is not, on the paired interval these functions compute: a quantile that is off, a half-width read
// from the wrong side, a timed-out round counted as a pair, a stopping rule that stops early, or an
// A/A run read one-sided changes which heads pass, so each is held against numbers worked by hand
// here.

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

test("the quantile is the table's at 9 and 99 degrees, the least and the most the paired interval reads for 10 and for 100 rounds", () => {
  // 9 is n - 1 for 10 pairs; 99 is n - 1 for 100.
  expect(upper(9)).toBeCloseTo(2.262, 3);
  expect(upper(99)).toBeCloseTo(1.984, 3);
});

/** A reading that is a timeout. */
const hit = (words = "the load did not end"): ActReading => ({ timedOut: words });

/** Rounds from each round's `[base, head]` readings. */
const roundsOf = (readings: readonly (readonly [ActReading, ActReading])[]): Round[] =>
  readings.map(([base, head]) => ({ base, head }));

/** `count` rounds of a base of 100 ms whose head is `exp(centre ± spread)` times it, by turns: the
 *  rounds' logs are `centre - spread` and `centre + spread` alternately, so for an even count their
 *  mean is `centre` and their sample standard deviation is `spread * sqrt(count / (count - 1))`. */
function swing(count: number, centre: number, spread: number): Round[] {
  return Array.from({ length: count }, (_, at) => ({
    base: 100,
    head: 100 * Math.exp(centre + (at % 2 === 0 ? -spread : spread)),
  }));
}

/** `count` rounds whose paired interval is under 1 % on either side. */
const tight = (count: number) => swing(count, 0, 0.01);

/** `count` rounds whose logs swing by 0.5 either way: at 100 rounds the interval's upper side is
 *  still about 10 %, over `NARROW`. */
const wide = (count: number) => swing(count, 0, 0.5);

/** `count` rounds in which the head is 30 % slower, with a spread of 0.02 in its log. */
const slower = (count: number) => swing(count, Math.log(1.3), 0.02);

/** `count` rounds in which the head is 30 % faster. */
const faster = (count: number) => swing(count, Math.log(0.7), 0.02);

/** `count` rounds that hold 0 %: the head's change swings by 0.3 either way about none. */
const same = (count: number) => swing(count, 0, 0.3);

/** A comparison that must exist: the rounds hold at least two pairs. */
function compared(rounds: readonly Round[]) {
  const comparison = compare(rounds);
  if (comparison === undefined) throw new Error("the rounds hold fewer than two pairs");
  return comparison;
}

test("the paired interval on three rounds of known logs is the one worked by hand", () => {
  // Three rounds, each a base and a head: 50 and 50, 100 and 200, 80 and 320. The head over the
  // base is 1, 2 and 4, so the logs are 0, ln 2 and 2 ln 2 (0, 0.693147, 1.386294).
  // Their mean is m = ln 2, so the change is exp(m) - 1 = 2 - 1 = 100 %. (The head's mean over the
  // base's, 570 / 230 - 1 = 147.8 %, is what unpaired means would read.)
  // The deviations are -ln 2, 0 and ln 2: their squares add to 2 (ln 2)^2, the variance is
  // 2 (ln 2)^2 / (3 - 1) = (ln 2)^2, so sd = ln 2, and the standard error is ln 2 / sqrt(3) =
  // 0.400189. The degrees are 3 - 1 = 2, and the table's 97.5 % quantile at 2 degrees is 4.302653,
  // so r = 4.302653 * 0.400189 = 1.721873.
  // Low is exp(m - r) - 1 = exp(-1.028726) - 1 = 0.357462 - 1 = -0.642538, and high is
  // exp(m + r) - 1 = exp(2.415020) - 1 = 11.190000 - 1 = 10.190000. The interval's upper side,
  // high - change, is 9.190000; its lower side, change - low, is 1.642538.
  const pairs: Pair[] = [
    { base: 50, head: 50 },
    { base: 100, head: 200 },
    { base: 80, head: 320 },
  ];
  const interval = pairedInterval(pairs);
  expect(interval.degrees).toBe(2);
  expect(interval.mean).toBeCloseTo(Math.LN2, 12);
  expect(interval.standardError).toBeCloseTo(Math.LN2 / Math.sqrt(3), 12);
  expect(interval.change).toBeCloseTo(1, 12);
  expect(interval.low).toBeCloseTo(-0.642538, 5);
  expect(interval.high).toBeCloseTo(10.19, 4);
  expect(interval.halfWidth).toBeCloseTo(9.19, 4);
  expect(interval.change - interval.low).toBeCloseTo(1.642538, 5);
  // The same three rounds as `compare` reads them.
  const comparison = compared(roundsOf(pairs.map(({ base, head }) => [base, head])));
  expect(comparison.pairs).toBe(3);
  expect(comparison.rounds).toBe(3);
  expect(comparison.interval).toEqual(interval);
});

test("a drift the two builds share in a round does not widen the paired interval", () => {
  // Ten rounds whose base runs 100, 200, 400, ... 51,200 ms, the head 10 % slower every time: every
  // log is ln 1.1, so the standard error is 0 and the interval is the change alone, +10 %. Means
  // taken over the builds' samples would span the drift and read an interval of thousands of
  // percent.
  const rounds = Array.from({ length: 10 }, (_, at) => ({
    base: 100 * 2 ** at,
    head: 110 * 2 ** at,
  }));
  const { interval } = compared(rounds);
  expect(interval.change).toBeCloseTo(0.1, 12);
  expect(interval.halfWidth).toBeCloseTo(0, 12);
  expect(interval.low).toBeCloseTo(0.1, 12);
  expect(interval.high).toBeCloseTo(0.1, 12);
  expect(narrow(compare(rounds))).toBe(true);
  expect(flaggedSide(compare(rounds), "A/B")).toBe("above");
});

test("the half-width is the interval's upper side, the larger one, and it is what the 5 % holds", () => {
  // Ten rounds with logs of 0.0663 either side of 0: sd = 0.0663 * sqrt(10 / 9) = 0.069886, the
  // standard error 0.069886 / sqrt(10) = 0.022100, and r = 2.262157 * 0.022100 = 0.049994, so the
  // interval is exp(-0.049994) - 1 = -4.876 % to exp(0.049994) - 1 = +5.126 % around 0 %: its lower
  // side is within 5 % and its upper side is not. The interval is not within 5 % on either side.
  const comparison = compared(swing(10, 0, 0.0663));
  const { change, halfWidth, high, low } = comparison.interval;
  expect(change).toBeCloseTo(0, 12);
  expect(high - change).toBe(halfWidth);
  expect(halfWidth).toBeCloseTo(0.051264, 5);
  expect(change - low).toBeCloseTo(0.048765, 5);
  expect(change - low).toBeLessThan(0.05);
  expect(halfWidth).toBeGreaterThan(0.05);
  expect(narrow(comparison)).toBe(false);
  // A little narrower, both sides are within 5 %, and the interval is narrow.
  expect(narrow(compare(swing(10, 0, 0.06)))).toBe(true);
});

test("a round where either build timed out is no pair, and the interval takes the pairs", () => {
  // Five rounds (base, head): 100 and 100, 100 and 200, a head that timed out, 100 and 400, a base
  // that timed out. The three that are pairs are the three of the hand-worked test, with the head
  // over the base 1, 2 and 4: change +100 %, low -64.25 %, high +1,019 %, on 2 degrees.
  const rounds = roundsOf([
    [100, 100],
    [100, 200],
    [100, hit()],
    [100, 400],
    [hit(), 150],
  ]);
  expect(pairsOf(rounds)).toEqual([
    { base: 100, head: 100 },
    { base: 100, head: 200 },
    { base: 100, head: 400 },
  ]);
  const comparison = compared(rounds);
  expect(comparison.rounds).toBe(5);
  expect(comparison.pairs).toBe(3);
  expect(comparison.interval.degrees).toBe(2);
  expect(comparison.interval.change).toBeCloseTo(1, 12);
  expect(comparison.interval.low).toBeCloseTo(-0.642538, 5);
  expect(comparison.interval.high).toBeCloseTo(10.19, 4);
});

test("fewer than two pairs have no interval: no comparison, no flag, and not narrow", () => {
  const one = roundsOf([
    [100, 100],
    [hit(), 100],
    [100, hit()],
  ]);
  expect(compare(one)).toBeUndefined();
  expect(compare([])).toBeUndefined();
  expect(flaggedSide(compare(one), "A/A")).toBeUndefined();
  expect(narrow(compare(one))).toBe(false);
  expect(() => pairedInterval(pairsOf(one))).toThrow(RangeError);
});

test("an interval that lies wholly above 0 % flags the act on the above side, in either kind of run", () => {
  const comparison = compared(slower(10));
  expect(comparison.interval.low).toBeGreaterThan(0);
  expect(sideOf(comparison.interval)).toBe("above");
  expect(flaggedSide(comparison, "A/B")).toBe("above");
  expect(flaggedSide(comparison, "A/A")).toBe("above");
});

test("an interval that lies wholly below 0 % flags the act in an A/A run and not in an A/B run", () => {
  const comparison = compared(faster(10));
  expect(comparison.interval.high).toBeLessThan(0);
  expect(sideOf(comparison.interval)).toBe("below");
  expect(flaggedSide(comparison, "A/A")).toBe("below");
  expect(flaggedSide(comparison, "A/B")).toBeUndefined();
});

test("an interval that holds 0 % flags no act, in either kind of run", () => {
  const comparison = compared(same(10));
  expect(comparison.interval.low).toBeLessThan(0);
  expect(comparison.interval.high).toBeGreaterThan(0);
  expect(sideOf(comparison.interval)).toBeUndefined();
  expect(flaggedSide(comparison, "A/B")).toBeUndefined();
  expect(flaggedSide(comparison, "A/A")).toBeUndefined();
});

// `pairedInterval` itself, on readings of 0 ms that A30 no longer compares: it keeps a longest-task
// sample as at least 50 ms (`longestTaskSample`, below).
test("two builds that read 0 ms every round read no change; one that reads 0 ms against a time has no finite interval", () => {
  const nothing = Array.from({ length: 10 }, () => ({ base: 0, head: 0 }));
  const quiet = compared(nothing).interval;
  expect(quiet.change).toBe(0);
  expect(quiet.halfWidth).toBe(0);
  expect(narrow(compare(nothing))).toBe(true);
  // A head that read 0 ms where the base read a time: the log is -Infinity every round, so the
  // change is -100 % and the interval is no number, never within 5 % and never flagged.
  const noTask = Array.from({ length: 10 }, () => ({ base: 100, head: 0 }));
  expect(compared(noTask).interval.change).toBe(-1);
  expect(narrow(compare(noTask))).toBe(false);
  expect(flaggedSide(compare(noTask), "A/A")).toBeUndefined();
  // A base that read 0 ms where the head read a time: the change is infinite, and so is its report.
  const slowerThanNone = Array.from({ length: 10 }, () => ({ base: 0, head: 100 }));
  expect(compared(slowerThanNone).interval.change).toBe(Number.POSITIVE_INFINITY);
  expect(narrow(compare(slowerThanNone))).toBe(false);
  expect(reportJson(report({ first: slowerThanNone }, "A/B"))).toContain('"change":"Infinity"');
});

// Verification version 23: the browser reports a `longtask` entry only for a task of 50 ms or
// more, so a longest-task sample with no such entry, which reads 0, reads 50 ms, on both builds.
test("a longest-task reading of 0 or 30 ms reads 50 ms, one of 50 or 51 ms reads itself, and a timeout is kept", () => {
  expect(LONG_TASK_FLOOR_MS).toBe(50);
  expect([0, 30, 50, 51].map(longestTaskSample)).toEqual([50, 50, 50, 51]);
  const timeout = { timedOut: "Timeout 300000ms exceeded" };
  expect(longestTaskSample(timeout)).toBe(timeout);
});

test("both builds at 50 ms in each of 10 rounds read change 0 with an interval of 0 on either side: no flag, and narrow", () => {
  const floored = Array.from({ length: 10 }, () => ({
    base: longestTaskSample(0),
    head: longestTaskSample(0),
  }));
  const comparison = compared(floored);
  expect(comparison.interval).toMatchObject({ change: 0, halfWidth: 0, high: 0, low: 0 });
  expect(flaggedSide(comparison, "A/B")).toBeUndefined();
  expect(flaggedSide(comparison, "A/A")).toBeUndefined();
  expect(narrow(comparison)).toBe(true);
});

test("a head with no long task, read as 50 ms, against a base of 200 ms every round has a finite interval wholly below 0 %, flagged in an A/A run alone", () => {
  const rounds = Array.from({ length: 10 }, () => ({
    base: longestTaskSample(200),
    head: longestTaskSample(0),
  }));
  const { interval } = compared(rounds);
  for (const end of [interval.change, interval.low, interval.high, interval.halfWidth]) {
    expect(Number.isFinite(end)).toBe(true);
  }
  expect(interval.change).toBeCloseTo(-0.75, 12);
  expect(interval.high).toBeLessThan(0);
  expect(sideOf(interval)).toBe("below");
  expect(flaggedSide(compare(rounds), "A/B")).toBeUndefined();
  expect(flaggedSide(compare(rounds), "A/A")).toBe("below");
});

test("rounds whose head is twice the base in every one read low = high = change = +100 %, at every count from 2 to 100", () => {
  for (let count = 2; count <= MAX_ROUNDS; count += 1) {
    // A different base each round, whose head is twice it: one log, ln 2, in every round. At 25
    // rounds, say, a mean taken through a sum of those logs is not ln 2 again.
    const rounds = Array.from({ length: count }, (_, at) => ({
      base: 100 + 37 * at,
      head: 2 * (100 + 37 * at),
    }));
    const { interval } = compared(rounds);
    expect(
      [interval.low, interval.change, interval.high, interval.halfWidth, interval.standardError],
      `${count} rounds`
    ).toEqual([1, 1, 1, 0, 0]);
    expect(narrow(compare(rounds))).toBe(true);
  }
});

test("a set may not stop at 9 rounds, however narrow its intervals", () => {
  expect(compared(tight(9)).interval.halfWidth).toBeLessThan(0.05);
  expect(mayStop([tight(9)])).toBe(false);
  // One act short of the minimum holds the whole set back, narrow acts included.
  expect(mayStop([tight(MIN_ROUNDS), tight(9)])).toBe(false);
});

test("a set may stop at 10 rounds where every interval is within 5 %, and not where one is wider", () => {
  expect(MIN_ROUNDS).toBe(10);
  expect(mayStop([tight(10)])).toBe(true);
  expect(compared(wide(10)).interval.halfWidth).toBeGreaterThan(0.05);
  expect(mayStop([tight(10), wide(10)])).toBe(false);
});

test("a set stops at 100 rounds whatever its intervals, and not at 99", () => {
  expect(MAX_ROUNDS).toBe(100);
  expect(compared(wide(99)).interval.halfWidth).toBeGreaterThan(0.05);
  expect(mayStop([wide(99)])).toBe(false);
  expect(compared(wide(100)).interval.halfWidth).toBeGreaterThan(0.05);
  expect(mayStop([wide(100)])).toBe(true);
  // One act short of the cap, with a wide interval, holds the set open.
  expect(mayStop([wide(100), wide(99)])).toBe(false);
});

test("mayStop ignores a wide act with a timeout, and still waits for MIN_ROUNDS rounds when every act has a timeout", () => {
  // With no timeout, the wide act holds the set open at MIN_ROUNDS.
  expect(mayStop([tight(MIN_ROUNDS), wide(MIN_ROUNDS)])).toBe(false);
  // Once the wide act has a timeout (9 pairs and a round of a timed-out base = 10 rounds), it no
  // longer holds the set open, since it has no pass whatever its interval.
  const timedOutWide = [...wide(MIN_ROUNDS - 1), { base: hit(), head: 100 }];
  expect(timedOutWide).toHaveLength(MIN_ROUNDS);
  expect(mayStop([tight(MIN_ROUNDS), timedOutWide])).toBe(true);
  // The minimum still holds back a set whose every act has a timeout: 9 rounds are too few ...
  const allTimedOut = (count: number) =>
    Array.from({ length: count }, () => ({ base: hit(), head: hit() }));
  expect(mayStop([allTimedOut(MIN_ROUNDS - 1)])).toBe(false);
  // ... and 10 rounds of no pair at all stop it.
  expect(mayStop([allTimedOut(MIN_ROUNDS)])).toBe(true);
});

test("the builds are sampled base first and head first by turns", () => {
  expect([0, 1, 2, 3].map((round) => buildOrder(round).join(" then "))).toEqual([
    "base then head",
    "head then base",
    "base then head",
    "head then base",
  ]);
});

// Verification version 22: whatever tells the two builds' ways in apart, the file a build's page is
// served from and the cookie that asks for it, alternates between the builds every round, so no
// way of serving stays with one build.
const BOTH: readonly Build[] = ["base", "head"];

test("round 0 serves the head from index.html and the base from the document file, and round 1 the other way round", () => {
  expect(servingOf(0)).toEqual({ document: "base", index: "head" });
  expect(servingOf(1)).toEqual({ document: "head", index: "base" });
});

test("every round gives the document cookie to the build it serves from the document file, and to it alone", () => {
  for (let round = 0; round < MAX_ROUNDS; round += 1) {
    expect(
      BOTH.filter((build) => carriesDocumentCookie(build, round)),
      `round ${round}`
    ).toEqual([servingOf(round).document]);
  }
});

test("over any two rounds in a row each build is served from each file once", () => {
  for (let round = 0; round + 1 < MAX_ROUNDS; round += 1) {
    const pair = [servingOf(round), servingOf(round + 1)];
    for (const build of BOTH) {
      expect(
        pair.map((serving) => (serving.index === build ? "index" : "document")).sort(),
        `${build} in rounds ${round} and ${round + 1}`
      ).toEqual(["document", "index"]);
    }
    expect(pair.map((serving) => serving.index === serving.document)).toEqual([false, false]);
  }
});

test("an act fails in an A/B run only where its interval lies wholly above 0 % in the second set as well as the first", () => {
  expect(failed({ first: slower(10), second: slower(10) }, "A/B")).toBe(true);
  expect(failed({ first: slower(10), second: same(10) }, "A/B")).toBe(false);
  expect(failed({ first: same(10) }, "A/B")).toBe(false);
  // A flagged first set with no second one has not failed: it has no pass.
  expect(failed({ first: slower(10) }, "A/B")).toBe(false);
});

test("a faster head is no failure in an A/B run, however often it is confirmed", () => {
  expect(failed({ first: faster(10), second: faster(10) }, "A/B")).toBe(false);
  expect(failed({ first: faster(10) }, "A/B")).toBe(false);
  expect(withoutPass({ first: faster(10) }, "A/B")).toBe(false);
});

test("an act fails in an A/A run where its two sets lie wholly on the same side of 0 %, either side", () => {
  expect(failed({ first: faster(10), second: faster(10) }, "A/A")).toBe(true);
  expect(failed({ first: slower(10), second: slower(10) }, "A/A")).toBe(true);
});

test("a second set on the other side of 0 % does not fail an A/A act, nor does one that holds 0 %", () => {
  expect(failed({ first: faster(10), second: slower(10) }, "A/A")).toBe(false);
  expect(failed({ first: slower(10), second: faster(10) }, "A/A")).toBe(false);
  expect(failed({ first: faster(10), second: same(10) }, "A/A")).toBe(false);
  expect(failed({ first: same(10) }, "A/A")).toBe(false);
});

test("the A/A kind comes from the two commits, and an A/B run from commits that differ", () => {
  const base = "f3f6e061f920ef824361ed5f8a89dcd0a8d0f435";
  const head = "0123456789abcdef0123456789abcdef01234567";
  const environment = (baseCommit?: string, headCommit?: string) => ({
    [COMMIT_VARIABLES.base]: baseCommit,
    [COMMIT_VARIABLES.head]: headCommit,
  });
  expect(runOf(environment(base, base))).toEqual({ base, head: base, kind: "A/A" });
  expect(runOf(environment(base, head))).toEqual({ base, head, kind: "A/B" });
  // The same commit written in capitals, or with a newline after it, is the same commit.
  expect(runOf(environment(base, `${base.toUpperCase()}\n`)).kind).toBe("A/A");
});

test("a commit variable that is missing or is not 40 hexadecimal characters is refused, naming the variable", () => {
  const base = "f3f6e061f920ef824361ed5f8a89dcd0a8d0f435";
  const environment = (baseCommit?: string, headCommit?: string) => ({
    [COMMIT_VARIABLES.base]: baseCommit,
    [COMMIT_VARIABLES.head]: headCommit,
  });
  expect(() => runOf(environment(undefined, base))).toThrow(/^VIEWS_ACTS_BASE_COMMIT is unset/);
  expect(() => runOf(environment(base, undefined))).toThrow(/^VIEWS_ACTS_HEAD_COMMIT is unset/);
  expect(() => runOf(environment(base, "  "))).toThrow(/^VIEWS_ACTS_HEAD_COMMIT is unset/);
  expect(() => runOf(environment(base.slice(1), base))).toThrow(
    /^VIEWS_ACTS_BASE_COMMIT is "[0-9a-f]{39}", which is not 40 hexadecimal characters/
  );
  expect(() => runOf(environment(base, `${base}0`))).toThrow(
    /^VIEWS_ACTS_HEAD_COMMIT is "[0-9a-f]{41}", which is not 40 hexadecimal characters/
  );
  expect(() => runOf(environment(`${base.slice(1)}g`, base))).toThrow(
    /^VIEWS_ACTS_BASE_COMMIT is ".*g", which is not 40 hexadecimal characters/
  );
  expect(() => runOf(environment("main", base))).toThrow(/^VIEWS_ACTS_BASE_COMMIT is "main"/);
});

test("an act whose interval is wider than 5 % at the cap, in either set, has no pass, and is named with its interval", () => {
  const results = new Map<string, ActResult>([
    ["wide in both", { first: wide(MAX_ROUNDS), second: wide(MAX_ROUNDS) }],
    ["wide in the first", { first: wide(MAX_ROUNDS) }],
    ["wide in the second", { first: slower(10), second: wide(MAX_ROUNDS) }],
    ["flagged with no second set", { first: slower(10) }],
    ["narrow and slower both times", { first: slower(10), second: slower(10) }],
    ["narrow and not slower", { first: tight(10) }],
  ]);
  const { failed: failures, timedOut: timeouts, withoutPass: passless } = problems(results, "A/B");
  expect(passless.map((line) => line.split(":")[0])).toEqual([
    "wide in both",
    "wide in the first",
    "wide in the second",
    "flagged with no second set",
  ]);
  expect(passless[0]).toContain("first set 100 pairs of 100 rounds");
  expect(passless[0]).toContain("second set 100 pairs of 100 rounds");
  expect(passless[0]).toContain("half-width");
  expect(failures).toHaveLength(1);
  expect(failures[0]).toStartWith("narrow and slower both times: wholly above 0 % in both sets; ");
  expect(timeouts).toEqual([]);
});

test("an A/A act that is confirmed below 0 % is named with the side it lies on, an A/B act that is faster is not named", () => {
  const results = new Map<string, ActResult>([
    ["faster", { first: faster(10), second: faster(10) }],
  ]);
  const aa = problems(results, "A/A");
  expect(aa.failed).toHaveLength(1);
  expect(aa.failed[0]).toStartWith(
    "faster: wholly below 0 % in both sets; first set 10 pairs of 10 rounds"
  );
  expect(aa.failed[0]).toContain("change -30.0%");
  expect(problems(results, "A/B")).toEqual({ failed: [], timedOut: [], withoutPass: [] });
});

test("an act's timeouts are kept with the set, round and build they happened in, and an act with one is listed as timed out", () => {
  // Round 4's base and round 7's head timed out in the first set, round 2's base in the second.
  const first = tight(10).map((round, at) =>
    at === 3
      ? { ...round, base: hit("base stuck") }
      : at === 6
        ? { ...round, head: hit("head stuck") }
        : round
  );
  const second = slower(10).map((round, at) =>
    at === 1 ? { ...round, base: hit("again") } : round
  );
  expect(timeoutsOf({ first, second })).toEqual([
    { build: "base", round: 4, set: "first set", words: "base stuck" },
    { build: "head", round: 7, set: "first set", words: "head stuck" },
    { build: "base", round: 2, set: "second set", words: "again" },
  ]);
  const results = new Map<string, ActResult>([
    ["stuck", { first }],
    ["steady", { first: tight(10) }],
  ]);
  const { failed: failures, timedOut: timeouts, withoutPass: passless } = problems(results, "A/B");
  // Its interval is narrow and holds 0 %, so it fails nothing and has a pass of its own: it is
  // listed as timed out, with its timeouts and the pairs its interval took.
  expect(failures).toEqual([]);
  expect(passless).toEqual([]);
  expect(timeouts).toHaveLength(1);
  expect(timeouts[0]).toStartWith(
    "stuck: first set round 4 base: base stuck; first set round 7 head: head stuck; first set 8 pairs of 10 rounds, change "
  );
});

test("an act with fewer than two pairs is listed as timed out and named with its pairs, and an act with a timeout that a second set would have confirmed has not 'no pass' on top", () => {
  const timedOutAll = Array.from({ length: 10 }, () => ({ base: hit(), head: 100 }));
  const results = new Map<string, ActResult>([
    ["no pair", { first: timedOutAll }],
    ["flagged with a timeout", { first: [...slower(9), { base: hit(), head: 100 }] }],
  ]);
  const { failed: failures, timedOut: timeouts, withoutPass: passless } = problems(results, "A/B");
  expect(failures).toEqual([]);
  expect(passless).toEqual([]);
  expect(timeouts.map((line) => line.split(":")[0])).toEqual(["no pair", "flagged with a timeout"]);
  expect(timeouts[0]).toContain("first set 0 pairs of 10 rounds, too few for an interval");
});

test("the report of an act holds its rounds, pairs, change, interval and half-width, the flag and its side, the second set and its timeouts", () => {
  const flagged = report({ first: slower(10), second: slower(12) }, "A/B");
  expect(flagged.rounds).toBe(10);
  expect(flagged.pairs).toBe(10);
  expect(flagged.change).toBeCloseTo(0.3, 9);
  expect(flagged.halfWidth).toBeGreaterThan(0);
  expect(flagged.low).toBeGreaterThan(0);
  expect(flagged.high).toBeGreaterThan(flagged.change ?? 0);
  expect(flagged.samples).toHaveLength(10);
  expect(flagged.flagged).toBe(true);
  expect(flagged.side).toBe("above");
  expect(flagged.second?.rounds).toBe(12);
  expect(flagged.second?.pairs).toBe(12);
  expect(flagged.second?.change).toBeCloseTo(0.3, 9);
  expect(flagged.timeouts).toEqual([]);

  // A faster head is flagged in an A/A run, on the below side, and in an A/B run is not.
  expect(report({ first: faster(10) }, "A/A")).toMatchObject({ flagged: true, side: "below" });
  const quiet = report({ first: faster(10) }, "A/B");
  expect(quiet.flagged).toBe(false);
  expect(quiet.side).toBeUndefined();
  expect(quiet.second).toBeUndefined();

  // Rounds that leave fewer than two pairs carry their counts and timeouts and no interval.
  const stuck = report(
    {
      first: roundsOf([
        [100, 100],
        [hit("stuck"), 100],
      ]),
    },
    "A/B"
  );
  expect(stuck.rounds).toBe(2);
  expect(stuck.pairs).toBe(1);
  expect(stuck.change).toBeUndefined();
  expect(stuck.flagged).toBe(false);
  expect(stuck.timeouts).toEqual([{ build: "base", round: 2, set: "first set", words: "stuck" }]);
});
