interface Interval {
  readonly lo: number;
  readonly hi: number;
}

type Decision = "passed" | "failed" | "undecided";

function quantile(sorted: ArrayLike<number>, p: number): number {
  const index = (sorted.length - 1) * p;
  const low = Math.floor(index);
  const left = sorted[low];
  return left + (index - low) * (sorted[Math.ceil(index)] - left);
}

/** Independent bootstrap draws of the two empirical distributions, in milliseconds. */
export function percentileDiffInterval(
  a: number[],
  b: number[],
  p: number,
  resamples = 10_000,
  seed: number
): Interval {
  if (
    a.length === 0 ||
    b.length === 0 ||
    !a.every(Number.isFinite) ||
    !b.every(Number.isFinite) ||
    !(p >= 0 && p <= 1) ||
    !Number.isSafeInteger(resamples) ||
    resamples < 1 ||
    !Number.isSafeInteger(seed)
  ) {
    throw new Error(
      "bootstrap requires finite samples, a percentile in [0, 1], an integer seed and positive resample count"
    );
  }
  let state = seed >>> 0;
  function sample(source: number[], sorted: Float64Array): number {
    for (let i = 0; i < sorted.length; i++) {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      sorted[i] = source[Math.floor((state / 0x100000000) * source.length)];
    }
    sorted.sort();
    return quantile(sorted, p);
  }
  const drawA = new Float64Array(a.length);
  const drawB = new Float64Array(b.length);
  const diffs = new Array<number>(resamples);
  for (let i = 0; i < diffs.length; i++) diffs[i] = sample(a, drawA) - sample(b, drawB);
  diffs.sort((a, b) => a - b);
  return { lo: quantile(diffs, 0.025), hi: quantile(diffs, 0.975) };
}

export function decide(candidate: Interval, baseline: Interval, floorHi: number): Decision {
  for (const { lo, hi } of [candidate, baseline]) {
    if (!Number.isFinite(lo) || !Number.isFinite(hi) || lo > hi) {
      throw new Error("invalid bootstrap interval");
    }
  }
  if (floorHi !== baseline.hi) throw new Error("the noise floor must be the A/A upper bound");
  if (candidate.hi <= floorHi) return "passed";
  if (candidate.lo > floorHi) return "failed";
  return "undecided";
}

export const arms = ["baseline", "aa", "delay150", "candidate"] as const;
export type Arm = (typeof arms)[number];
export const measures = [
  "cold-screen",
  "warm-comment",
  "cold-ask",
  "warm-screen",
  "cold-mention",
  "cold-agent",
  "approval-j",
] as const;
export type Measure = (typeof measures)[number];
export interface SpeedSample {
  arm: Arm;
  measure: Measure;
  sample: number;
  fixture: string;
  ms: number;
}

interface SummaryCell {
  measure: Measure;
  percentile: number;
  samples: number;
  ms: { [arm: string]: number };
  gate: boolean;
  aa?: Interval;
  floorHi?: number;
  delayed?: Interval;
  treatment?: Interval;
  controlResult?: Decision;
  provisionalCandidate?: Decision;
  roadmapMs?: number;
  candidateMinusRoadmapMs?: number;
}

export function summarize(samples: SpeedSample[], screens: number, opens: number) {
  const expected = arms.length * (2 * screens + 5 * opens);
  if (samples.length !== expected) {
    throw new Error(`expected ${expected} samples, found ${samples.length}`);
  }
  const cells: SummaryCell[] = [];
  for (const [index, measure] of measures.entries()) {
    const n = measure.endsWith("-screen") ? screens : opens;
    const grouped = arms.map((arm) =>
      samples
        .filter((row) => row.arm === arm && row.measure === measure)
        .sort((a, b) => a.sample - b.sample)
    );
    const reference = grouped[0];
    for (const [armIndex, group] of grouped.entries()) {
      if (
        group.length !== n ||
        group.some(
          (row, i) =>
            row.sample !== i ||
            row.fixture === "" ||
            row.fixture !== reference[i]?.fixture ||
            !Number.isFinite(row.ms) ||
            row.ms <= 0
        )
      ) {
        throw new Error(
          `${measure}/${arms[armIndex]}: expected ${n} finite samples in matched fixture order, found ${group.length}`
        );
      }
    }
    const values = grouped.map((group) => group.map((row) => row.ms));
    const sorted = values.map((group) => [...group].sort((a, b) => a - b));
    for (const p of [0.5, 0.9]) {
      const base = {
        measure,
        percentile: p * 100,
        samples: n,
        ms: Object.fromEntries(arms.map((arm, i) => [arm, quantile(sorted[i], p)])),
      };
      if (index >= 3) {
        cells.push({ ...base, gate: false });
        continue;
      }
      const seed = 1152 + index * 100 + p * 100;
      const aa = percentileDiffInterval(values[1], values[0], p, 10_000, seed);
      const delayed = percentileDiffInterval(values[2], values[0], p, 10_000, seed);
      const treatment = percentileDiffInterval(values[3], values[0], p, 10_000, seed);
      const controlResult = decide(delayed, aa, aa.hi);
      const candidateResult = decide(treatment, aa, aa.hi);
      cells.push({
        ...base,
        gate: true,
        aa,
        floorHi: aa.hi,
        delayed,
        treatment,
        controlResult,
        provisionalCandidate: candidateResult,
        ...(measure === "cold-ask" && p === 0.9
          ? { roadmapMs: 200, candidateMinusRoadmapMs: quantile(sorted[3], p) - 200 }
          : {}),
      });
    }
  }
  const gating = cells.filter((cell) => cell.gate);
  const controlFailed = gating.every((cell) => cell.controlResult === "failed");
  const results = cells.map(({ provisionalCandidate, ...cell }) => ({
    ...cell,
    ...(cell.gate ? { candidateResult: controlFailed ? provisionalCandidate : "undecided" } : {}),
  }));
  let decision: Decision = "undecided";
  if (controlFailed && !gating.some((cell) => cell.provisionalCandidate === "undecided")) {
    decision = gating.some((cell) => cell.provisionalCandidate === "failed") ? "failed" : "passed";
  }
  return { decision, results };
}

if (import.meta.main) {
  try {
    const [file, screenArg, openArg] = Bun.argv.slice(2);
    const screens = Number(screenArg);
    const opens = Number(openArg);
    if (
      !Number.isSafeInteger(screens) ||
      screens < 1 ||
      !Number.isSafeInteger(opens) ||
      opens < 2 ||
      opens % 2 !== 0
    ) {
      throw new Error("usage: bun bootstrap.ts samples.jsonl <screen-count> <even-open-count>");
    }
    const text = (await Bun.file(file).text()).trim();
    const rows = text === "" ? [] : text.split("\n").map((line) => JSON.parse(line) as SpeedSample);
    const { decision, results } = summarize(rows, screens, opens);
    for (const cell of results) console.log(JSON.stringify(cell));
    console.log(`felt-speed: ${decision}`);
    process.exitCode = { passed: 0, failed: 1, undecided: 2 }[decision];
  } catch (error) {
    console.error(error);
    process.exitCode = 70;
  }
}
