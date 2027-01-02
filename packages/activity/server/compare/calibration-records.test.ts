import { expect, test } from "bun:test";
import { type Calibration, fitCalibration, type ObservedPair } from "./calibration";
import records from "./calibration-records.json";
import { mergeRatePairs, recordedRun } from "./merge-rate-pairs";
import { compare, design, mergeRate, type Selection, type WindowNumbers } from "./method";

/** The scored pairs of one recorded study, with each experiment renamed so that it sorts the same. */
async function recordedPairs(name: string): Promise<ObservedPair[]> {
  const bytes = await Bun.file(new URL(name, import.meta.url)).arrayBuffer();
  return new TextDecoder()
    .decode(Bun.gunzipSync(new Uint8Array(bytes)))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
}

// The share pairs of the calibration study of 28 December, as its preparation wrote them, with each
// experiment's windows moved to a made-up epoch (00:00Z on the first of month k + 1 of 2001 for the
// k-th experiment), so no window is a recorded clock hour. The inputs they were scored from are not
// kept, so this fixture is where the false-alarm and detection figures of the shipped share records
// start.
const sharePairs = await recordedPairs("./share-pairs.fixture.ndjson.gz");
// The merge-rate pairs of 1 January, as `scripts/prepare-merge-rate-calibration.ts` scored them from
// five experiments' hourly agent work and merged pull requests, each run at its own made-up epoch in
// 2000. The hourly counts stay out of this repository; the scores are each pair's |difference| /
// spread.
const mergePairs = await recordedPairs("./merge-rate-pairs.fixture.ndjson.gz");

const key = (r: Pick<Calibration, "measure" | "form" | "hours">) =>
  `${r.measure} ${r.form} ${String(r.hours).padStart(2, "0")}`;

function aggregate(pairs: readonly ObservedPair[]): Calibration[] {
  return fitCalibration(pairs)
    .map(({ folds: _, detection_all_pairs: __, ...cell }) => cell)
    .sort((a, b) => key(a).localeCompare(key(b)));
}

const byKey = (cells: Calibration[]) => cells.sort((a, b) => key(a).localeCompare(key(b)));
const shippedAll = byKey([...(records as Calibration[])]);
const shipped = shippedAll.filter((r) => r.measure !== mergeRate);
const shippedMerges = shippedAll.filter((r) => r.measure === mergeRate);

const cellOf = (cells: Calibration[], measure: string, form: string, hours: number) =>
  cells.find((r) => r.measure === measure && r.form === form && r.hours === hours);

test("the shipped share records are the held-out fit of the recorded share pairs", () => {
  expect(sharePairs).toHaveLength(7228);
  expect(aggregate(sharePairs)).toEqual(shipped);
  // Two cells that the framework cites. Three folds count and hold the false alarms, and detection
  // fails. With two experiments of 20 or more judged pairs, neither has two others to fit its
  // multiplier from, so no fold counts: no rate is measured, and the record names all four.
  expect(cellOf(shipped, "part_share:work", "two_selections", 4)).toMatchObject({
    false_alarm: { events: 0, total: 190 },
    detection: { events: 0, total: 806 },
    reason: "The held-out calibration detected fewer than half of the doubled values.",
  });
  expect(cellOf(shipped, "part_share:work", "two_selections", 8)).toEqual({
    measure: "part_share:work",
    form: "two_selections",
    hours: 8,
    multiplier: null,
    false_alarm: null,
    detection: null,
    reason:
      "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each.",
    unjudged_experiments: [
      { experiment: "exp-a", judged_pairs: 105 },
      { experiment: "exp-b", judged_pairs: 6 },
      { experiment: "exp-c", judged_pairs: 3 },
      { experiment: "exp-d", judged_pairs: 325 },
    ],
  });
  expect(shipped.filter((r) => r.multiplier !== null)).toEqual([]);
});

test("the fit can fail: one noisier experiment changes a cell's false alarms", () => {
  // The control: multiply one counted experiment's unchanged scores in a cited cell by 100. Its
  // held-out fold then exceeds the limit, and the records no longer match the shipped ones.
  const inCell = (pair: ObservedPair) =>
    pair.measure === "part_share:work" &&
    pair.form === "two_selections" &&
    pair.baseline[1] - pair.baseline[0] === 4 * 3_600_000;
  const noisier = sharePairs.map((pair) =>
    pair.experiment === "exp-a" && inCell(pair) && pair.unchanged !== null
      ? { ...pair, unchanged: pair.unchanged * 100 }
      : pair
  );
  const cell = cellOf(aggregate(noisier), "part_share:work", "two_selections", 4);
  expect(cell?.reason).toBe("A held-out experiment exceeded the 5% false-alarm limit.");
  expect(aggregate(noisier)).not.toEqual(shipped);
});

test("the shipped merge-rate records are the held-out fit of the recorded merge-rate pairs", () => {
  expect(mergePairs).toHaveLength(23599);
  expect([...new Set(mergePairs.map((pair) => pair.experiment))]).toEqual([
    "run-a",
    "run-b",
    "run-c",
    "run-d",
    "run-e",
  ]);
  const fitted = aggregate(mergePairs);
  expect(fitted).toEqual(shippedMerges);
  expect(fitted).toHaveLength(12);
  // No cell qualifies.
  expect(fitted.filter((cell) => cell.multiplier !== null)).toEqual([]);
  expect(cellOf(fitted, mergeRate, "two_selections", 8)).toMatchObject({
    false_alarm: { events: 0, total: 105 },
    detection: { events: 0, total: 1659 },
    reason: "The held-out calibration detected fewer than half of the doubled values.",
  });
  // Two experiments have 20 or more judged pairs, so neither can be judged, and no rate is measured.
  expect(cellOf(fitted, mergeRate, "before_after", 4)).toMatchObject({
    false_alarm: null,
    detection: null,
    reason:
      "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each.",
    unjudged_experiments: [
      { experiment: "run-a", judged_pairs: 19 },
      { experiment: "run-b", judged_pairs: 1 },
      { experiment: "run-c", judged_pairs: 11 },
      { experiment: "run-d", judged_pairs: 27 },
      { experiment: "run-e", judged_pairs: 42 },
    ],
  });
  // Experiments under 20 judged pairs fit no multiplier. With them in the fit, run-d's 9 pairs (16
  // hours) and its single pair (20 hours) gave the other folds a multiplier, and a fold exceeded the
  // 5% limit under it; now neither cell has two experiments to fit a third from.
  expect(cellOf(fitted, mergeRate, "before_after", 16)?.unjudged_experiments).toEqual([
    { experiment: "run-c", judged_pairs: 29 },
    { experiment: "run-d", judged_pairs: 9 },
    { experiment: "run-e", judged_pairs: 22 },
  ]);
  expect(cellOf(fitted, mergeRate, "two_selections", 20)?.unjudged_experiments).toEqual([
    { experiment: "run-c", judged_pairs: 823 },
    { experiment: "run-d", judged_pairs: 1 },
    { experiment: "run-e", judged_pairs: 105 },
  ]);
  expect(cellOf(fitted, mergeRate, "two_selections", 4)?.reason).toBe(
    "A held-out experiment exceeded the 5% false-alarm limit."
  );
});

// A control that the merge-rate fit can qualify the measure: five experiments that repeat one steady
// hourly series. Each held-out experiment then scores as its training experiments do, so no cell
// passes the 5% limit by chance, and a doubled merge rate stands far above the spread.
const steadyRuns = ["run-a", "run-b", "run-c", "run-d", "run-e"].map((experiment) =>
  recordedRun(
    experiment,
    [
      "hour\twork_ms\tmerges",
      ...Array.from(
        { length: 24 },
        (_, h) =>
          `${new Date(Date.UTC(2026, 11, 20, h)).toISOString()}\t36000000\t${20 + ((h * 7) % 5) - 2}`
      ),
    ].join("\n")
  )
);

function window(from: number, hours: number, merges: number): WindowNumbers {
  return {
    from,
    to: from + hours * 3_600_000,
    points: { value: 0, unknown: null, short: null },
    functions: { value: 0, unknown: null, short: null },
    usd: { value: 100 * hours, unknown: null, short: null },
    merges: { value: merges, unknown: null, short: null },
    openMs: { value: 12 * 3_600_000 * hours, unknown: null, short: null },
    parts: {
      ms: new Map([["work", { value: 10 * 3_600_000 * hours, unknown: null }]]),
      short: null,
    },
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
      periodMerges.reduce((x, y) => x + y, 0)
    ),
    periods: periodMerges.map((merges, k) => window(from + 2 * k * 3_600_000, 2, merges)),
  };
}

test("a fit of steady hours qualifies the merge rate, and the fitted record judges a planted effect real", () => {
  // Only the 8-hour pairs: each pair is two comparisons, and the other lengths' cells are not read.
  const fitted = aggregate(steadyRuns.flatMap((run) => [...mergeRatePairs(run, [8])]));
  const cell = fitted.find((r) => r.form === "two_selections" && r.hours === 8);
  expect(cell?.reason).toBeNull();
  expect(cell?.multiplier).not.toBeNull();
  expect((cell?.false_alarm?.events ?? 1) / (cell?.false_alarm?.total ?? 1)).toBeLessThanOrEqual(
    0.05
  );
  expect((cell?.detection?.events ?? 0) / (cell?.detection?.total ?? 1)).toBeGreaterThanOrEqual(
    0.5
  );
  const d = { ...design, calibration: fitted };
  const t0 = Date.parse("2026-12-20T00:00:00Z");
  const baseline = selection("EXP/experiment:exp-a", t0, [36, 40, 44, 40]);
  const judged = (periods: number[]) =>
    compare(
      {
        baseline,
        compared: selection("EXP/experiment:exp-b", t0 + 24 * 3_600_000, periods),
        changeAt: null,
      },
      d
    ).measures.find((m) => m.measure === mergeRate);
  // The baseline's rates are 1.8, 2.0, 2.2 and 2.0 per agent hour, a range of 0.4. Doubled, the
  // compared rates range over 0.8, the spread, and the difference is 2.0, 2.5 spreads; unchanged in
  // another order, the difference is 0.
  expect(judged([72, 80, 88, 80])?.verdict).toBe("real");
  expect(judged([40, 36, 40, 44])).toMatchObject({ verdict: "too_small_to_tell", difference: 0 });
  // The shipped records judge the same planted effect not verifiable, with the study's reason.
  expect(
    compare({
      baseline,
      compared: selection("EXP/experiment:exp-b", t0 + 24 * 3_600_000, [72, 80, 88, 80]),
      changeAt: null,
    }).measures.find((m) => m.measure === mergeRate)
  ).toMatchObject({
    verdict: "not_verifiable",
    reason: "The held-out calibration detected fewer than half of the doubled values.",
  });
});
