import { expect, test } from "bun:test";
import { fitCalibration, type ObservedPair } from "./calibration";
import { diagnoseCalibration, heldOut } from "./calibration-diagnosis";

const hourMs = 3_600_000;

function pairs(
  experiment: string,
  unchanged: readonly number[],
  doubled: (score: number) => number
): ObservedPair[] {
  return unchanged.map((score, i) => ({
    experiment,
    measure: "part_share:work",
    form: "before_after",
    baseline: [i * 8 * hourMs, (i * 8 + 4) * hourMs],
    compared: [(i * 8 + 4) * hourMs, (i + 1) * 8 * hourMs],
    unchanged: score,
    doubled: doubled(score),
    unchanged_reason: null,
    doubled_reason: null,
  }));
}

const scores = (scale: number) => Array.from({ length: 20 }, (_, i) => scale * (1 + i / 20));

async function fixture(name: string): Promise<ObservedPair[]> {
  const bytes = await Bun.file(new URL(name, import.meta.url)).arrayBuffer();
  return new TextDecoder()
    .decode(Bun.gunzipSync(new Uint8Array(bytes)))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as ObservedPair);
}

test("a doubling far above every own limit is within reach of the oracle, the fit and a few experiments", () => {
  const rows = ["a", "b", "c"].flatMap((e, k) => pairs(e, scores(k + 1), (s) => s * 1000));
  const cell = diagnoseCalibration(rows).find((d) => d.hours === 4);
  expect(cell?.oracle).toEqual({ events: 60, total: 60 });
  expect(cell?.doubled_below).toEqual({ events: 0, total: 60 });
  expect(cell?.experiments_needed).toBe(3);
  expect(cell?.self_scaled.qualifies).toBe(true);
});

test("a score that the doubling does not move detects only the 5% its own limits let through, and no number of experiments helps", () => {
  const rows = ["a", "b", "c"].flatMap((e, k) => pairs(e, scores(k + 1), (s) => s));
  const cell = diagnoseCalibration(rows).find((d) => d.hours === 4);
  // Each experiment's largest score is the one score of 20 above its own limit.
  expect(cell?.oracle).toEqual({ events: 3, total: 60 });
  expect(cell?.doubled_equal).toEqual({ events: 60, total: 60 });
  expect(cell?.experiments_needed).toBeNull();
  // The pooled row over every length holds the same pairs here.
  expect(diagnoseCalibration(rows).find((d) => d.hours === null)?.oracle).toEqual({
    events: 3,
    total: 60,
  });
});

test("the held-out rules agree with fitCalibration on every recorded cell", async () => {
  const rows = [
    ...(await fixture("share-pairs.fixture.ndjson.gz")),
    ...(await fixture("merge-rate-pairs.fixture.ndjson.gz")),
  ];
  for (const cell of fitCalibration(rows)) {
    const inCell = rows.filter(
      (p) =>
        p.measure === cell.measure &&
        p.form === cell.form &&
        (p.baseline[1] - p.baseline[0]) / hourMs === cell.hours
    );
    const experiments = new Map<string, { unchanged: number[]; doubled: number[] }>();
    for (const p of inCell) {
      const s = experiments.get(p.experiment) ?? { unchanged: [], doubled: [] };
      experiments.set(p.experiment, s);
      if (p.unchanged !== null) s.unchanged.push(p.unchanged);
      if (p.doubled !== null) s.doubled.push(p.doubled);
    }
    const mine = heldOut(experiments);
    expect([
      cell.measure,
      cell.form,
      cell.hours,
      mine.counted,
      mine.detection,
      mine.qualifies,
    ]).toEqual([
      cell.measure,
      cell.form,
      cell.hours,
      cell.folds.filter((f) => f.counted).length,
      cell.detection,
      cell.reason === null,
    ]);
  }
});

test("in the recorded cells that meet the false-alarm limit, even the oracle detects under half, but for one", async () => {
  const rows = [
    ...(await fixture("share-pairs.fixture.ndjson.gz")),
    ...(await fixture("merge-rate-pairs.fixture.ndjson.gz")),
  ];
  const diagnoses = diagnoseCalibration(rows);
  const oracle = (measure: string, hours: number) =>
    diagnoses.find((d) => d.measure === measure && d.form === "two_selections" && d.hours === hours)
      ?.oracle;
  expect(oracle("part_share:work", 4)).toEqual({ events: 124, total: 806 });
  expect(oracle("part_share:waiting", 4)).toEqual({ events: 227, total: 806 });
  expect(oracle("role_share:implementer", 4)).toEqual({ events: 82, total: 806 });
  expect(oracle("tool_share:tool:eval", 4)).toEqual({ events: 430, total: 806 });
  expect(oracle("merged_pulls_per_agent_hour", 8)).toEqual({ events: 18, total: 1659 });
  expect(oracle("merged_pulls_per_agent_hour", 12)).toEqual({ events: 46, total: 1290 });
  expect(oracle("merged_pulls_per_agent_hour", 16)).toEqual({ events: 36, total: 1188 });
  const merge8 = diagnoses.find(
    (d) =>
      d.measure === "merged_pulls_per_agent_hour" && d.form === "two_selections" && d.hours === 8
  );
  // The two-selection spread grows with the compared merges, so doubling them often leaves the score
  // as it was, or lowers it.
  expect(merge8?.doubled_equal).toEqual({ events: 623, total: 1659 });
  expect(merge8?.doubled_below).toEqual({ events: 845, total: 1659 });
  expect(diagnoses.filter((d) => d.experiments_needed !== null)).toEqual([]);
});
