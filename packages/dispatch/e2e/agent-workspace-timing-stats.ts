/**
 * How the timed rows of `e2e/agent-workspace-timing.e2e.ts` take and judge their readings
 * (INFRA-7716, R5): a fixed number of readings, every one of them taken - nothing a reading
 * shows ends the sample early - and the median of them held to the row's bound. Nothing here
 * opens a browser, so `e2e/__tests__/agent-workspace-timing-stats.test.ts` holds each case of
 * the rule in well under a second.
 *
 * The median, because of what the row must catch: a page slow on most of its readings fails,
 * even when one of them is fast. Of five readings the median is the third smallest, so three
 * slow ones fail the row whatever the other two read, and one or two slow ones - a slice of the
 * run the machine spent on something else - do not.
 *
 * A sample of any size other than the one the row asked for has no median of that sample to
 * judge, so it throws an error that starts `UNKNOWN` rather than passing on what it has: a row
 * that took no reading at all can never read as a pass.
 */

/** One load of the Agents page: how long it took to paint the list, and the longest task the
 *  page held the main thread for while it did. Both are that one load's. */
export interface Load {
  readonly longestTaskMs: number;
  readonly paintMs: number;
}

/** A row's verdict on its whole sample. */
export interface Verdict<Reading> {
  /** Whether the median is strictly under the bound: what the row asserts. */
  readonly inside: boolean;
  /** The median's score: the reading itself for a row with one bound, and for the Agents row
   *  the larger of the median load's paint and longest task, each over its own bound. */
  readonly median: number;
  /** Every reading, in the order it was taken. */
  readonly readings: readonly Reading[];
  /** Every reading, lowest score first. */
  readonly sorted: readonly Reading[];
  /** The row's summary line: printed once its sample is in, and quoted in its assertion. */
  readonly summary: string;
}

/** Takes `count` readings one at a time and in order, handing `take` each reading's number
 *  counting from one. Every one is taken, however fast or slow the ones before it were. */
export async function takeEvery<Reading>(
  count: number,
  take: (sample: number) => Promise<Reading>
): Promise<Reading[]> {
  const readings: Reading[] = [];
  for (let sample = 1; sample <= count; sample += 1) readings.push(await take(sample));
  return readings;
}

/** One reading's line, printed as it is taken: the row, which reading of how many, and each of
 *  `figures` in the order given, in whole milliseconds, or `null` for a part not measured. */
export function sampleLine(
  row: string,
  sample: number,
  count: number,
  figures: Readonly<Record<string, number | null>>
): string {
  const shown = Object.entries(figures).map(
    ([name, value]) => `${name}=${value === null ? "null" : Math.round(value)}`
  );
  return `TIMING ${row} sample=${sample}/${count} ${shown.join(" ")}`;
}

/** The rule both kinds of row share: `expected` readings or `UNKNOWN`, sorted by `rule.score`,
 *  and the median's score strictly under `rule.bound`. `rule.text` and `rule.show` are how the
 *  summary line writes the rule and each reading. */
function judge<Reading>(
  row: string,
  readings: readonly Reading[],
  expected: number,
  rule: {
    bound: number;
    score: (reading: Reading) => number;
    show: (reading: Reading) => string;
    text: string;
  }
): Verdict<Reading> {
  if (expected < 1 || readings.length !== expected) {
    throw new Error(
      `UNKNOWN: ${row} took ${readings.length} readings of the ${expected} it judges, so it has ` +
        `no median of them to hold to its bound`
    );
  }
  const sorted = [...readings].sort((left, right) => rule.score(left) - rule.score(right));
  const middle = sorted[Math.floor(expected / 2)];
  const median = rule.score(middle);
  const inside = median < rule.bound;
  const summary =
    `TIMING ${row} summary rule=${rule.text} taken=${readings.map(rule.show).join(",")} ` +
    `sorted=${sorted.map(rule.show).join(",")} p50=${rule.show(middle)} ` +
    `verdict=${inside ? "pass" : "fail"}`;
  return { inside, median, readings, sorted, summary };
}

/** A row with one bound, in milliseconds: the median of its `expected` readings strictly
 *  under `boundMs`. */
export function judgeMedian(
  row: string,
  readings: readonly number[],
  expected: number,
  boundMs: number
): Verdict<number> {
  return judge(row, readings, expected, {
    bound: boundMs,
    score: (ms) => ms,
    show: (ms) => String(Math.round(ms)),
    text: `p50<${boundMs}`,
  });
}

/**
 * The Agents row, whose two bounds are one load's: each load is scored by the larger of its
 * paint over the paint bound and its longest task over the task bound, so a load inside both
 * scores under 1 and a load over either scores 1 or more, and the median score must be under 1.
 * That is three of five loads inside both bounds on the same load. A median of each bound on
 * its own would not be: two loads that paint slowly and two others that hold the thread too long
 * leave three fast paints and three short tasks, so both of those medians pass with one clean
 * load of the five.
 */
export function judgeSameLoad(
  row: string,
  loads: readonly Load[],
  expected: number,
  bounds: Load
): Verdict<Load> {
  const score = (load: Load) =>
    Math.max(load.paintMs / bounds.paintMs, load.longestTaskMs / bounds.longestTaskMs);
  return judge(row, loads, expected, {
    bound: 1,
    score,
    show: (load) =>
      `${score(load).toFixed(2)}(paintMs=${Math.round(load.paintMs)},` +
      `longestTaskMs=${Math.round(load.longestTaskMs)})`,
    text: `p50(max(paintMs/${bounds.paintMs},longestTaskMs/${bounds.longestTaskMs}))<1`,
  });
}
