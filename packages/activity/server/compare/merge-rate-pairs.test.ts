import { expect, test } from "bun:test";
import { mergeRatePairs, recordedRun } from "./merge-rate-pairs";
import { mergeRate } from "./method";

const first = Date.UTC(2026, 11, 20);
const hourMs = 3_600_000;

/** A table of consecutive hours from `first`, each with the agent work and merges given. */
function table(rows: readonly (readonly [number, number])[]) {
  return [
    "hour\twork_ms\tmerges",
    ...rows.map(
      ([workMs, merges], h) => `${new Date(first + h * hourMs).toISOString()}\t${workMs}\t${merges}`
    ),
  ].join("\n");
}

test("the pairs of an eight-hour run are scored by hand: |difference| / spread", () => {
  // One agent hour in each clock hour. The only four-hour pair is [0, 4) against [4, 8).
  const run = recordedRun(
    "run-a",
    table([1, 2, 1, 2, 3, 3, 3, 3].map((m) => [hourMs, m] as const))
  );
  const pairs = [...mergeRatePairs(run)];
  // Baseline 6 merges in 4 agent hours, 1.5 an hour; its periods 1, 2, 1, 2 range over 1. The
  // compared selection: 12 merges, 3 an hour, range 0; doubled, 24 merges, 6 an hour, range 0. Both
  // forms take a spread of 1: the larger of the two ranges, or the before selection's range.
  expect(pairs).toEqual(
    (["two_selections", "before_after"] as const).map((form) => ({
      experiment: "run-a",
      measure: mergeRate,
      form,
      baseline: [first, first + 4 * hourMs],
      compared: [first + 4 * hourMs, first + 8 * hourMs],
      unchanged: 1.5,
      doubled: 4.5,
      unchanged_reason: null,
      doubled_reason: null,
    }))
  );
});

test("a compared range larger than the baseline range scores the two forms differently", () => {
  const run = recordedRun(
    "run-a",
    table([1, 2, 1, 2, 2, 4, 2, 4].map((m) => [hourMs, m] as const))
  );
  // Baseline: 1.5 an hour, periods 1, 2, 1, 2, range 1. Compared: 3 an hour, periods 2, 4, 2, 4,
  // range 2; doubled, 6 an hour, range 4. Two selections take the larger range (2, doubled 4), a
  // change at the border takes the before selection's range (1).
  const scores = [...mergeRatePairs(run)].map((pair) => [pair.form, pair.unchanged, pair.doubled]);
  expect(scores).toEqual([
    ["two_selections", 0.75, 1.125],
    ["before_after", 1.5, 4.5],
  ]);
});

test("a pair whose spread is 0 or unknown has no score and gives the reason", () => {
  const steady = [...mergeRatePairs(recordedRun("run-a", table(Array(8).fill([hourMs, 2]))))];
  expect(steady.map((pair) => [pair.unchanged, pair.unchanged_reason])).toEqual([
    [null, "The spread is 0."],
    [null, "The spread is 0."],
  ]);
  // An hour with no agent work has no merge rate, so the spread over its period is unknown.
  const idle = [
    ...mergeRatePairs(
      recordedRun("run-a", table([[0, 0], ...Array(7).fill([hourMs, 1])] as [number, number][]))
    ),
  ];
  expect(idle.every((pair) => pair.unchanged === null && pair.doubled === null)).toBe(true);
  expect(idle[0]?.unchanged_reason).toStartWith("The spread is unknown:");
});

test("a run longer than a calibration length gives each nonoverlapping pair, adjacent ones in both forms", () => {
  const run = recordedRun(
    "run-a",
    table(Array.from({ length: 10 }, (_, h) => [hourMs, 1 + (h % 3)] as const))
  );
  const pairs = [...mergeRatePairs(run)];
  // Length 4 over 10 hours: starts 0..6; pairs (a, b) with b >= a + 4: (0,4) (0,5) (0,6) (1,5)
  // (1,6) (2,6), three of them adjacent. Length 8 leaves no second selection.
  const at = (ms: number) => (ms - first) / hourMs;
  expect(pairs.map((p) => [at(p.baseline[0]), at(p.compared[0]), p.form])).toEqual([
    [0, 4, "two_selections"],
    [0, 4, "before_after"],
    [0, 5, "two_selections"],
    [0, 6, "two_selections"],
    [1, 5, "two_selections"],
    [1, 5, "before_after"],
    [1, 6, "two_selections"],
    [2, 6, "two_selections"],
    [2, 6, "before_after"],
  ]);
});

test("given lengths, the pairs are exactly those of the full enumeration at those lengths", () => {
  const run = recordedRun(
    "run-a",
    table(Array.from({ length: 20 }, (_, h) => [hourMs * (1 + (h % 2)), (h * 7) % 5] as const))
  );
  const all = [...mergeRatePairs(run)];
  const eight = [...mergeRatePairs(run, [8])];
  expect(eight.length).toBeGreaterThan(0);
  expect(eight).toEqual(all.filter((p) => p.baseline[1] - p.baseline[0] === 8 * hourMs));
  expect(all.length).toBeGreaterThan(eight.length);
});

test.each([
  [
    "a skipped hour",
    table([[hourMs, 1]]).concat(`\n${new Date(first + 2 * hourMs).toISOString()}\t1\t1`),
    "skips or misplaces the hour at row 3",
  ],
  [
    "an hour off the clock",
    `hour\twork_ms\tmerges\n${new Date(first + 60_000).toISOString()}\t1\t1`,
    "skips or misplaces the hour at row 2",
  ],
  [
    "a fractional count",
    table([[hourMs, 1]]).replace(/\t1$/, "\t1.5"),
    "not a whole number of 0 or more at row 2",
  ],
  [
    "a negative count",
    table([[hourMs, 1]]).replace(/\t1$/, "\t-1"),
    "not a whole number of 0 or more at row 2",
  ],
  [
    "an empty count",
    table([[hourMs, 1]]).replace(/\t1$/, "\t"),
    "not a whole number of 0 or more at row 2",
  ],
  [
    "a missing column",
    "hour\twork_ms\n2026-12-20T00:00:00.000Z\t1",
    "lacks hour, work_ms or merges",
  ],
  ["no hour", "hour\twork_ms\tmerges", "has no hour"],
])("the hourly table is refused for %s", (_, text, message) => {
  expect(() => recordedRun("run-a", text)).toThrow(message);
});
