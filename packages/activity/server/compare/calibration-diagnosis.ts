/**
 * Why a calibration cell detects fewer than half of its doubled values. For each cell, the largest
 * detection that any rule meeting the 5% false-alarm limit could reach on these scores, and what
 * limits it. Reads the same observed pairs as the fit.
 *
 * - `oracle`: detection when each experiment with enough judged pairs is held to its own limit,
 *   the smallest threshold that keeps it at 5% false alarms. A threshold below an experiment's own
 *   limit gives it more than 5%, so no calibration of these scores, pooled or hierarchical, can
 *   detect more in that experiment: under half here means the score, not the fit, is the limit.
 * - `doubled_equal`, `doubled_below`: pairs whose doubled score equals, or is below, the unchanged
 *   one. A score that does not rise with the doubling cannot detect it at any threshold.
 * - `experiments_needed`: the number of experiments with these own limits (their mean and standard
 *   deviation on a log scale) at which the prediction bound would detect half of the doubled
 *   values, up to 1,000; null when no number does.
 * - `self_scaled`: the held-out fit after dividing each experiment's scores by its own median
 *   unchanged score, a candidate that removes differences of scale between experiments.
 */
import {
  boundMultiplier,
  type Calibration,
  type Counts,
  minimumJudgedPairs,
  type ObservedPair,
  ownLimit,
} from "./calibration";

export interface CellDiagnosis {
  measure: string;
  form: Calibration["form"];
  /** A calibration length, or null for every length of the measure and form together. */
  hours: number | null;
  judged_experiments: number;
  oracle: Counts | null;
  doubled_equal: Counts | null;
  doubled_below: Counts | null;
  experiments_needed: number | null;
  self_scaled: HeldOut;
}

export interface HeldOut {
  counted: number;
  false_alarm: Counts | null;
  detection: Counts | null;
  qualifies: boolean;
}

interface Scores {
  unchanged: number[];
  doubled: number[];
}

const median = (values: readonly number[]) => {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2
    ? (sorted[middle] as number)
    : ((sorted[middle - 1] as number) + (sorted[middle] as number)) / 2;
};

function byExperiment(pairs: readonly ObservedPair[]) {
  const experiments = new Map<string, Scores>();
  for (const { experiment, unchanged, doubled } of pairs) {
    const scores = experiments.get(experiment) ?? { unchanged: [], doubled: [] };
    experiments.set(experiment, scores);
    if (unchanged !== null) scores.unchanged.push(unchanged);
    if (doubled !== null) scores.doubled.push(doubled);
  }
  return experiments;
}

function judgedExperiments(experiments: ReadonlyMap<string, Scores>) {
  return [...experiments]
    .filter(([, scores]) => scores.unchanged.length >= minimumJudgedPairs)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
    .map(([, scores]) => scores);
}

/** The held-out rules of `fitCalibration` on scores grouped by experiment. */
export function heldOut(experiments: ReadonlyMap<string, Scores>): HeldOut {
  const judged = judgedExperiments(experiments);
  const limits = judged.map((scores) => ownLimit([...scores.unchanged]) as number);
  let falseAlarm: Counts | null = null;
  const detection = { events: 0, total: 0 };
  let counted = 0;
  for (const [i, scores] of judged.entries()) {
    const multiplier = boundMultiplier(limits.filter((_, j) => j !== i));
    if (multiplier === null) continue;
    counted++;
    const rate = {
      events: scores.unchanged.filter((s) => s > multiplier).length,
      total: scores.unchanged.length,
    };
    if (falseAlarm === null || rate.events * falseAlarm.total > falseAlarm.events * rate.total)
      falseAlarm = rate;
    detection.events += scores.doubled.filter((s) => s > multiplier).length;
    detection.total += scores.doubled.length;
  }
  return {
    counted,
    false_alarm: falseAlarm,
    detection: detection.total === 0 ? null : detection,
    qualifies:
      counted >= 3 &&
      falseAlarm !== null &&
      falseAlarm.events * 20 <= falseAlarm.total &&
      detection.total >= minimumJudgedPairs &&
      detection.events * 2 >= detection.total,
  };
}

function diagnose(
  pairs: readonly ObservedPair[],
  measure: string,
  form: Calibration["form"],
  hours: number | null
): CellDiagnosis {
  const experiments = byExperiment(pairs);
  const judged = judgedExperiments(experiments);
  const limits = judged.map((s) => ownLimit([...s.unchanged]) as number);
  const oracle = { events: 0, total: 0 };
  for (const [i, scores] of judged.entries()) {
    oracle.events += scores.doubled.filter((s) => s > (limits[i] as number)).length;
    oracle.total += scores.doubled.length;
  }
  const equal = { events: 0, total: 0 };
  const below = { events: 0, total: 0 };
  for (const { unchanged, doubled } of pairs) {
    if (unchanged === null || doubled === null) continue;
    equal.total++;
    below.total++;
    if (doubled === unchanged) equal.events++;
    if (doubled < unchanged) below.events++;
  }
  let needed: number | null = null;
  const doubled = judged.flatMap((s) => s.doubled);
  if (doubled.length > 0) {
    for (let k = 3; k <= 1000 && needed === null; k++) {
      const bound = boundMultiplier(limits, k);
      if (bound === null) break;
      if (doubled.filter((s) => s > bound).length * 2 >= doubled.length) needed = k;
    }
  }
  const scaled = new Map<string, Scores>();
  for (const [experiment, scores] of experiments) {
    const scale = scores.unchanged.length > 0 ? median(scores.unchanged) : 0;
    scaled.set(
      experiment,
      scale > 0
        ? {
            unchanged: scores.unchanged.map((s) => s / scale),
            doubled: scores.doubled.map((s) => s / scale),
          }
        : scores
    );
  }
  return {
    measure,
    form,
    hours,
    judged_experiments: judged.length,
    oracle: oracle.total === 0 ? null : oracle,
    doubled_equal: equal.total === 0 ? null : equal,
    doubled_below: below.total === 0 ? null : below,
    experiments_needed: needed,
    self_scaled: heldOut(scaled),
  };
}

/** One diagnosis for each cell of the pairs, then one for each measure and form over every length. */
export function diagnoseCalibration(
  pairs: readonly ObservedPair[],
  hourMs = 3_600_000
): CellDiagnosis[] {
  const cells = new Map<string, ObservedPair[]>();
  for (const pair of pairs) {
    const [start, end] = pair.baseline;
    const [comparedStart, comparedEnd] = pair.compared;
    const hours = (end - start) / hourMs;
    if (![start, end, comparedStart, comparedEnd, hours].every(Number.isFinite)) {
      throw new Error("Calibration needs finite numeric period bounds.");
    }
    for (const key of [
      JSON.stringify([pair.measure, pair.form, hours]),
      JSON.stringify([pair.measure, pair.form, null]),
    ]) {
      const cell = cells.get(key);
      if (cell === undefined) cells.set(key, [pair]);
      else cell.push(pair);
    }
  }
  return [...cells].map(([key, cell]) => {
    const [measure, form, hours] = JSON.parse(key) as [string, Calibration["form"], number | null];
    return diagnose(cell, measure, form, hours);
  });
}
