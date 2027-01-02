export const calibrationLengths = [4, 8, 12, 16, 20, 24];
export const calibrationHourMs = 3_600_000;

export interface Counts {
  events: number;
  total: number;
}

/** A held-out experiment that could not be judged, with the number of its judged pairs. */
export interface UnjudgedExperiment {
  experiment: string;
  judged_pairs: number;
}

export interface Calibration {
  measure: string;
  form: "before_after" | "two_selections";
  hours: number;
  multiplier: number | null;
  false_alarm: Counts | null;
  detection: Counts | null;
  reason: string | null;
  /**
   * Each held-out experiment whose fold does not count: fewer than `minimumJudgedPairs` judged
   * pairs, or too few other experiments with enough of them to fit its multiplier. Empty when every
   * fold counts, so a record that qualifies never hides an experiment it could not judge.
   */
  unjudged_experiments: UnjudgedExperiment[];
}

export interface ObservedPair {
  experiment: string;
  measure: string;
  form: Calibration["form"];
  baseline: readonly [number, number];
  compared: readonly [number, number];
  unchanged: number | null;
  doubled: number | null;
  unchanged_reason: string | null;
  doubled_reason: string | null;
}

type Case = "unchanged" | "doubled";

function count(pairs: readonly ObservedPair[], kind: Case, multiplier: number): Counts | null {
  let total = 0;
  let events = 0;
  for (const pair of pairs) {
    const score = pair[kind];
    if (score === null) continue;
    total++;
    if (score > multiplier) events++;
  }
  return total === 0 ? null : { events, total };
}

/**
 * The smallest of `scores` with at most 5% of them above it: the sorted score with floor(n / 20)
 * scores after it. A multiplier at or above it gives at most 5% false alarms on these scores, and a
 * multiplier below it gives more: exactly the count that the false-alarm limit applies. Sorts
 * `scores` in place.
 */
export function ownLimit(scores: number[]): number | undefined {
  scores.sort((a, b) => a - b);
  return scores.at(-Math.floor(scores.length / 20) - 1);
}

/** One-sided 95% quantiles of Student's t with 1 to 30 degrees of freedom. */
const t95Table = [
  6.3138, 2.92, 2.3534, 2.1318, 2.015, 1.9432, 1.8946, 1.8595, 1.8331, 1.8125, 1.7959, 1.7823,
  1.7709, 1.7613, 1.7531, 1.7459, 1.7396, 1.7341, 1.7291, 1.7247, 1.7207, 1.7171, 1.7139, 1.7109,
  1.7081, 1.7056, 1.7033, 1.7011, 1.6991, 1.6973,
];

/** The one-sided 95% quantile of Student's t; over 30 degrees of freedom, the Cornish-Fisher series. */
export function t95(df: number): number {
  const tabled = t95Table[df - 1];
  if (tabled !== undefined) return tabled;
  const z = 1.6448536269514722;
  return (
    z +
    (z ** 3 + z) / (4 * df) +
    (5 * z ** 5 + 16 * z ** 3 + 3 * z) / (96 * df ** 2) +
    (3 * z ** 7 + 19 * z ** 5 + 17 * z ** 3 - 15 * z) / (384 * df ** 3)
  );
}

/**
 * A held-out experiment counts toward a cell's verdict only with at least this many judged pairs:
 * with fewer, a single false alarm is already over 5%, so its fold can show neither that the limit
 * holds nor that it fails.
 */
export const minimumJudgedPairs = 20;

/**
 * The floor of an own limit before its log. It keeps an own limit of 0 finite on the log scale, but
 * for such a limit the floor's value, not the data, sets how far the bound widens (own limits 0.98,
 * 1, 1.05, 0.95 and 0 give 338 with a floor of 1e-3 and 1.3e10 with 1e-12). Every positive own
 * limit above it enters as it is.
 */
const ownLimitFloor = 1e-6;

/**
 * The multiplier that bounds a new experiment's false alarms. An experiment has at most 5% false
 * alarms exactly when the multiplier is at least its own limit (`ownLimit` of its unchanged
 * scores), so the multiplier is the one-sided 95% upper prediction bound for the own limit of
 * one more experiment. It uses the observed mean and standard deviation on a log scale and
 * t(k - 1) * sqrt(1 + 1/k) for the actual or projected count k. The multiplier is at least 1
 * (a difference under one spread is never read as real). Null under two observed experiments,
 * which give no standard deviation.
 */
export function boundMultiplier(
  ownLimits: readonly number[],
  projectedExperiments = ownLimits.length
): number | null {
  const logs = ownLimits.map((limit) => Math.log(Math.max(ownLimitFloor, limit)));
  const k = logs.length;
  if (k < 2) return null;
  const mean = logs.reduce((a, b) => a + b, 0) / k;
  const sd = Math.sqrt(logs.reduce((a, b) => a + (b - mean) ** 2, 0) / (k - 1));
  const bound = Math.exp(
    mean + t95(projectedExperiments - 1) * sd * Math.sqrt(1 + 1 / projectedExperiments)
  );
  // exp(log x) can round to just below x, and a score equal to the multiplier is not a false alarm:
  // an own limit that the bound equals up to rounding is the bound.
  const equal = ownLimits.filter((limit) => Math.abs(bound - limit) <= 1e-12 * limit);
  return Math.max(1, bound, ...equal);
}

/** The unchanged scores of the pairs that have one, by experiment. */
function judgedScores(pairs: readonly ObservedPair[]) {
  const byExperiment = new Map<string, number[]>();
  for (const { experiment, unchanged } of pairs) {
    if (unchanged === null) continue;
    const scores = byExperiment.get(experiment);
    if (scores === undefined) byExperiment.set(experiment, [unchanged]);
    else scores.push(unchanged);
  }
  return byExperiment;
}

/**
 * The bound from the experiments with at least `minimumJudgedPairs` judged pairs, the same
 * experiments that count as held-out folds: an experiment with fewer has no measured own limit, and
 * one with a single pair near 0 would otherwise move the multiplier by orders of magnitude.
 */
function fit(pairs: readonly ObservedPair[]): number | null {
  return boundMultiplier(
    [...judgedScores(pairs).values()].flatMap((scores) =>
      scores.length < minimumJudgedPairs ? [] : [ownLimit(scores) as number]
    )
  );
}

function exclusions(pairs: readonly ObservedPair[], kind: Case) {
  const counts = new Map<string, number>();
  for (const pair of pairs) {
    const reason = pair[`${kind}_reason`];
    if (reason !== null) counts.set(reason, (counts.get(reason) ?? 0) + 1);
  }
  return Object.fromEntries(counts);
}

function validate(pair: ObservedPair) {
  const [start, middle] = pair.baseline;
  const [next, end] = pair.compared;
  const hours = (middle - start) / calibrationHourMs;
  if (
    !pair.experiment ||
    !pair.measure ||
    ![start, middle, next, end].every((bound) => Number.isSafeInteger(bound / calibrationHourMs)) ||
    !calibrationLengths.includes(hours) ||
    end - next !== middle - start ||
    next < middle ||
    (pair.form === "before_after" && next !== middle) ||
    (pair.form !== "before_after" && pair.form !== "two_selections")
  ) {
    throw new Error("Calibration needs observed pairs of distinct, nonoverlapping, equal periods.");
  }
  for (const kind of ["unchanged", "doubled"] as const) {
    const score = pair[kind];
    const reason = pair[`${kind}_reason`];
    if (
      score === null ? !reason?.trim() : !(Number.isFinite(score) && score >= 0 && reason === null)
    ) {
      throw new Error(`Calibration needs a finite ${kind} score or a reason it is unavailable.`);
    }
  }
  return hours;
}

export function fitCalibration(rows: readonly ObservedPair[]) {
  if (rows.length === 0) throw new Error("No observed period pairs were read.");
  const cells = new Map<
    string,
    { measure: string; form: Calibration["form"]; hours: number; rows: ObservedPair[] }
  >();
  const seen = new Set<string>();
  for (const row of rows) {
    const hours = validate(row);
    const key = JSON.stringify([row.measure, row.form, hours]);
    const identity = JSON.stringify([key, row.experiment, row.baseline, row.compared]);
    if (seen.has(identity)) throw new Error("Duplicate observed period pair.");
    seen.add(identity);
    const cell = cells.get(key) ?? { measure: row.measure, form: row.form, hours, rows: [] };
    cell.rows.push(row);
    cells.set(key, cell);
  }
  return [...cells.values()].map(({ measure, form, hours, rows: pairs }) => {
    const experiments = [...new Set(pairs.map((pair) => pair.experiment))].sort();
    const folds = experiments.map((experiment) => {
      const training = pairs.filter((pair) => pair.experiment !== experiment);
      const test = pairs.filter((pair) => pair.experiment === experiment);
      const multiplier = fit(training);
      const falseAlarm = multiplier === null ? null : count(test, "unchanged", multiplier);
      const judgedPairs = test.filter((pair) => pair.unchanged !== null).length;
      return {
        experiment,
        multiplier,
        pairs: test.length,
        judged_pairs: judgedPairs,
        counted: multiplier !== null && judgedPairs >= minimumJudgedPairs,
        false_alarm: falseAlarm,
        detection: multiplier === null ? null : count(test, "doubled", multiplier),
        unchanged_exclusions: exclusions(test, "unchanged"),
        doubled_exclusions: exclusions(test, "doubled"),
      };
    });
    // Only the folds with enough judged pairs and a fitted multiplier count, for either bar.
    const counted = folds.filter((fold) => fold.counted);
    const unjudged = folds
      .filter((fold) => !fold.counted)
      .map(({ experiment, judged_pairs }) => ({ experiment, judged_pairs }));
    let falseAlarm: Counts | null = null;
    const detectionCounts = { events: 0, total: 0 };
    for (const { false_alarm: rate, detection } of counted) {
      if (
        rate !== null &&
        (falseAlarm === null || rate.events * falseAlarm.total > falseAlarm.events * rate.total)
      ) {
        falseAlarm = rate;
      }
      if (detection !== null) {
        detectionCounts.events += detection.events;
        detectionCounts.total += detection.total;
      }
    }
    const detection = detectionCounts.total === 0 ? null : detectionCounts;
    // The false-alarm bar first: it needs three counted folds, and any counted fold over the limit
    // fails it. Detection is read only for a cell that passes it.
    let reason: string | null = null;
    if (falseAlarm !== null && falseAlarm.events * 20 > falseAlarm.total) {
      reason = "A held-out experiment exceeded the 5% false-alarm limit.";
    } else if (counted.length < 3) {
      reason = `The held-out fit needs at least three held-out experiments with ${minimumJudgedPairs} or more judged pairs each.`;
    } else if (detection !== null && detection.events * 2 < detection.total) {
      reason = "The held-out calibration detected fewer than half of the doubled values.";
    } else if (detectionCounts.total < minimumJudgedPairs) {
      reason = "Too few doubled values could be judged across the held-out experiments.";
    }
    return {
      measure,
      form,
      hours,
      multiplier: reason === null ? fit(pairs) : null,
      false_alarm: falseAlarm,
      detection,
      detection_all_pairs: { events: detectionCounts.events, total: pairs.length },
      reason,
      unjudged_experiments: unjudged,
      folds,
    };
  });
}
